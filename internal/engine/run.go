package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/process"
	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	defaultCommandTimeout = 10 * time.Minute
	defaultAgentTimeout   = time.Hour
	cancelPoll            = 200 * time.Millisecond
)

var (
	errCancelled = errors.New("cancelled")
	errTimeout   = errors.New("timeout")
)

// blockedError is why an agent that is still running cannot continue.
type blockedError string

func (e blockedError) Error() string { return string(e) }

// RunOptions changes how one attempt runs.
type RunOptions struct {
	Harness, Model, Effort, Feedback string
	Account                          string
	// AcceptChanges lets the step continue on uncommitted changes that
	// another unfinished step left.
	AcceptChanges bool
	// Started, when set, is told the number of the first attempt once it is
	// recorded.
	Started func(attempt int)
}

// AttemptView is an attempt with the location of its full evidence. Its cost
// is the known total, with the estimated part beside it.
type AttemptView struct {
	store.Attempt
	CostUSD          *float64 `json:"cost_usd,omitempty"`
	EstimatedCostUSD *float64 `json:"estimated_cost_usd,omitempty"`
	Evidence         string   `json:"evidence"`
}

// newAttemptView builds the view of an attempt with the costs it knows.
func newAttemptView(a store.Attempt, evidence string) AttemptView {
	v := AttemptView{Attempt: a, Evidence: evidence}
	if a.Harness == "" {
		return v
	}
	reported, estimated := attemptCosts(a, storedUsage(a))
	if estimated != nil {
		v.CostUSD = plus(reported, estimated)
		v.EstimatedCostUSD = estimated
	} else if reported != nil {
		v.CostUSD = reported
	}
	return v
}

// StepResult is the outcome of running or closing a step.
type StepResult struct {
	consolidatedBy       string
	consolidationChanges *consolidationChanges
	joinedByHand         bool
	Step                 string           `json:"step"`
	Status               string           `json:"status"`
	Reason               string           `json:"reason,omitempty"`
	Attempts             []AttemptView    `json:"attempts"`
	Unavailable          []string         `json:"unavailable_harnesses,omitempty"`
	CarriedChanges       []string         `json:"carried_changes,omitempty"`
	Artifacts            []store.Artifact `json:"artifacts,omitempty"`
	Commit               string           `json:"commit,omitempty"`
	DiscardedChanges     []string         `json:"discarded_changes,omitempty"`
	Warning              string           `json:"warning,omitempty"`
	NotInBranch          []string         `json:"not_in_branch,omitempty"`
	// Items says what changed in the items of the lists that the step makes.
	Items       ItemChanges      `json:"items,omitzero"`
	State       *StatusView      `json:"execution"`
	Usage       *UsageSummary    `json:"usage,omitempty"`
	QuotaUsedUp *QuotaUsedUpView `json:"quota_used_up,omitempty"`
	NoActivity  []NoActivityView `json:"no_activity,omitempty"`
}

// RunStep runs one attempt of a step, or several when an agent fails and the
// step declares alternatives.
func (e *Engine) RunStep(ctx context.Context, id, step string, o RunOptions) (*StepResult, error) {
	res, err := e.runStep(ctx, id, step, o)
	if err == nil {
		attempts := make([]store.Attempt, 0, len(res.Attempts))
		for _, a := range res.Attempts {
			attempts = append(attempts, a.Attempt)
		}
		res.QuotaUsedUp = quotaUsedUp(attempts, res.Status, res.Reason)
		res.NoActivity = stoppedForSilence(attempts)
	}
	if err == nil && res.Reason != interrupted {
		e.addQuota(ctx, res.Usage)
	}
	return res, err
}

func (e *Engine) runStep(ctx context.Context, id, step string, o RunOptions) (*StepResult, error) {
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	s.started = o.Started
	st, def, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	if s.flow.Compare != nil {
		if o.Feedback != "" {
			return nil, fail("invalid_argument", "feedback is not accepted in a comparison")
		}
		if isCompareCandidate(def) && (o.Harness != "" || o.Model != "" || o.Effort != "") {
			return nil, fail("invalid_argument", "a candidate runs only with the model chosen for the comparison")
		}
	}
	if done(st.Status) {
		return nil, fail("invalid_state", "%s is %s; reopen it to run it again", step, st.Status)
	}
	if s.waitingConsolidation(st, def) {
		return nil, fail("invalid_state", "%s has no conflict to solve", step)
	}
	if st.Status != running {
		if err := s.checkConsolidationBudget(ctx, def); err != nil {
			return nil, err
		}
	}
	if isCompareAgent(def) && st.Status == awaitingClose {
		return nil, fail("invalid_state", "%s is finished; close it with step complete or skip it", step)
	}
	if err := s.transitionBlocker(ctx, st, def, startStep, nil); err != nil {
		return nil, err
	}
	if hasOwnLock(def) {
		return s.runIndependentStep(ctx, st, def, o)
	}
	plan, err := s.runCandidates(ctx, st, def, o, nil, nil)
	if err != nil {
		return nil, err
	}
	ctx, stop := s.watchCancel(ctx)
	defer stop()
	// Lets 'step cancel' know which step a preparation is for.
	preparing := s.runDir(id, "preparing")
	if err := os.WriteFile(preparing, []byte(step), 0o600); err != nil {
		return nil, err
	}
	err = s.ensureWorktree(ctx, step, st.Attempt+1)
	var scratch string
	if err == nil && def.Type == workflow.Agent {
		// One attempt more, for a session that continues.
		attempts := len(plan.agents)
		if plan.before == nil {
			attempts++
		}
		attempts += len(s.runAccounts.rows)
		if scratch, err = s.prepareScratch(ctx, step, time.Duration(attempts)*timeLimit(def)); err != nil {
			err = s.stopped(ctx, fail("scratch_failed", "preparing the scratch folder of %s: %v", step, err))
		}
	}
	_ = os.Remove(preparing)
	if err != nil {
		return nil, err
	}
	carried, err := s.carriedChanges(ctx, step, o.AcceptChanges)
	if err != nil {
		return nil, s.stopped(ctx, err)
	}
	if err := s.restoreArtifacts(ctx, def); err != nil {
		return nil, err
	}
	res := &StepResult{Step: step, Unavailable: plan.unavailable, Attempts: []AttemptView{}, CarriedChanges: carried}

	feedback := joinFeedback(st, o.Feedback)
	before := plan.before
	for i, rest := 0, plan.agents; len(rest) > 0; i++ {
		c := rest[0]
		if i > 0 {
			before = nil
		}
		rest = rest[1:]
		a, err := s.attempt(ctx, st, def, c, scratch, feedback, before, &rest, nil, nil)
		if err != nil {
			return nil, err
		}
		res.Attempts = append(res.Attempts, newAttemptView(*a, s.evidenceDir(step, a.Number)))
	}
	if err := s.closeCommandStep(ctx, st, def, res); err != nil {
		return nil, err
	}
	if res, err = s.result(ctx, st, res); err != nil {
		return nil, err
	}
	res.Usage, err = s.stepUsage(context.WithoutCancel(ctx), res.State, step)
	return res, err
}

// runIndependentStep takes a step's lock so it can release the execution lock.
func (s *session) runIndependentStep(ctx context.Context, st *store.Step, def *workflow.Step, o RunOptions) (*StepResult, error) {
	step := def.ID
	if running := s.runningInSlots(); usesParallelSlot(def) && len(running) >= s.cfg.MaxParallel {
		kind := "read-only steps"
		if isPart(def) || slices.ContainsFunc(running, func(id string) bool { return isPart(s.flow.Step(id)) }) {
			kind = "steps with their own folders"
		}
		return nil, fail("too_many_running", "%d %s are already running (limit %d): %s", len(running), kind, s.cfg.MaxParallel, strings.Join(running, ", ")).with("steps", running).with("limit", s.cfg.MaxParallel)
	}
	if writer := s.conflictWriter(def); writer != nil {
		if err := s.checkConsolidationStart(ctx, writer, o.AcceptChanges); err != nil {
			return nil, err
		}
	}
	plan, err := s.runCandidates(ctx, st, def, o, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.stepLockPath(step)), 0o700); err != nil {
		return nil, err
	}
	l, ok, err := lock.Try(s.stepLockPath(step))
	if err != nil {
		return nil, err
	}
	if !ok {
		names := s.runningSteps()
		return nil, fail("steps_running", "%s is already running: %s", step, strings.Join(names, ", ")).with("steps", names)
	}
	s.stepLock = l
	defer s.releaseStepLock()
	_ = os.Remove(s.stepCancelPath(step))
	ctx, stop := s.watchStepCancel(ctx, step)
	defer stop()
	return s.runIndependent(ctx, st, plan, o)
}

func (s *session) runIndependent(ctx context.Context, st *store.Step, plan *runCandidatePlan, o RunOptions) (*StepResult, error) {
	def, author, candidates, before := plan.def, plan.author, plan.agents, plan.before
	step := def.ID
	res := &StepResult{Step: step, Unavailable: plan.unavailable, Attempts: []AttemptView{}}
	feedback := joinFeedback(st, o.Feedback)
	forceNew := st.Feedback != ""
	if isCompareAgent(def) && s.flow.Compare != nil {
		if before != nil {
			feedback = ""
		} else {
			feedback = s.flow.Compare.Feedback
		}
	}
	// The copy starts at the tip of the branch, taken once while the
	// execution's lock is held.
	var start, warning string
	writer := s.conflictWriter(def)
	if writer != nil {
		record, err := s.readPartConflict(writer.ID)
		if err != nil {
			return nil, err
		}
		start = record.Tip
	} else if hasOwnFolder(def) {
		start, warning = s.copyStart(ctx, def)
	} else if err := s.ensureWorktree(ctx, step, st.Attempt+1); err != nil {
		return nil, err
	} else if res.CarriedChanges, err = s.carriedChanges(ctx, step, o.AcceptChanges); err != nil {
		return nil, err
	}
	s.copyWarning = warning
	firstWarning := warning
	if plan.warning != "" {
		firstWarning = plan.warning
		if !plan.paused {
			firstWarning = strings.TrimSpace(warning + " " + plan.warning)
		}
	}
	if isPart(def) {
		forceNew = exists(s.partConflictPath(def.ID)) || exists(s.partRetiredPath(def.ID))
	}
	eventCommit := ""
	if before == nil { // a kept copy can be on an older commit
		eventCommit = start
		if isPart(def) && !forceNew {
			if repo, err := s.stepRepo(def.ID); err == nil && exists(repo.Dir) {
				if base, marked := s.copyCommit(def.ID); marked {
					eventCommit = base
				}
			}
		}
	}
	started, dir, err := s.beginAttempt(ctx, st, candidates[0], feedback, eventCommit, firstWarning)
	if err != nil {
		return nil, err
	}
	s.close()
	abort := func(err error) (*StepResult, error) {
		return s.failAttempt(ctx, st, started, dir, err, res)
	}
	if writer != nil {
		s.stepWT, err = s.stepRepo(writer.ID)
		if err != nil {
			return abort(err)
		}
		s.reusedCopy = true
	} else if hasOwnFolder(def) {
		if err := s.ensureCopy(ctx, st, def, forceNew, plan.keepCopy, start); err != nil {
			return abort(err)
		}
	}
	if before != nil && !s.reusedCopy {
		before = nil
	}
	var scratch string
	if def.Type == workflow.Agent {
		if scratch, err = s.prepareScratch(ctx, def.ID, time.Duration(len(candidates)+1+len(s.runAccounts.rows))*timeLimit(def)); err != nil {
			return abort(s.stopped(ctx, fail("scratch_failed", "preparing the scratch folder of %s: %v", def.ID, err)))
		}
	}
	if err := s.restoreArtifacts(ctx, def); err != nil {
		return abort(err)
	}
	if s.freshCopy {
		if err := s.restorePreviousProduced(ctx, st, def); err != nil {
			return abort(err)
		}
	}
	var sessionFailed bool
	for i, rest := 0, candidates; len(rest) > 0; i++ {
		c := rest[0]
		if i > 0 {
			before = nil
			s.freshCopy = false
		}
		var pre *store.Attempt
		if i == 0 {
			pre, started = started, nil
		} else if def.Consolidator {
			fresh, _, err := s.step(step)
			if err != nil {
				return nil, err
			}
			attemptWarning := warning
			if author != nil {
				choice := author.choose(step, c, nil, sessionFailed)
				c, before = choice.agent, choice.before
				attemptWarning = strings.TrimSpace(warning + " " + choice.warning)
			}
			pre, _, err = s.beginAttempt(ctx, fresh, c, feedback, eventCommit, attemptWarning)
			if err != nil {
				return nil, err
			}
		}
		rest = rest[1:]
		a, err := s.attempt(ctx, st, def, c, scratch, feedback, before, &rest, pre, author)
		if err != nil {
			if def.Consolidator && a == nil && pre != nil {
				return s.failAttempt(ctx, st, pre, s.evidenceDir(step, pre.Number), fail("setup_failed", "%v", err), res)
			}
			return nil, err
		}
		res.Attempts = append(res.Attempts, newAttemptView(*a, s.evidenceDir(step, a.Number)))
		sessionFailed = sessionFailed || before != nil && giveWay(a)
		if author != nil && before != nil && author.attempt != nil && c == attemptCandidate(author.attempt) && a.QuotaUsedUp != nil {
			author.accountOut = true
		}
		if def.Consolidator {
			fresh, _, err := s.step(step)
			if err != nil {
				return nil, err
			}
			if fresh.Status != running {
				break
			}
		}
	}
	if err := s.lockState(ctx); err != nil {
		return nil, err
	}
	st, def, err = s.work(step)
	if err != nil {
		return nil, err
	}
	if err := s.closeCommandStep(ctx, st, def, res); err != nil {
		return nil, err
	}
	if res, err = s.result(ctx, st, res); err != nil {
		return nil, err
	}
	res.Usage, err = s.stepUsage(context.WithoutCancel(ctx), res.State, step)
	return res, err
}

type runCandidatePlan struct {
	def         *workflow.Step
	author      *consolidationSession
	agents      []workflow.Candidate
	unavailable []string
	before      *store.Attempt
	paused      bool
	keepCopy    bool
	warning     string
}

// runCandidates resolves the agents the run would try without preparing a
// worktree. Status uses it with the default run options and recorded, the
// accounts it selects from without checking their sign-in; a run passes nil.
func (s *session) runCandidates(ctx context.Context, st *store.Step, def *workflow.Step, o RunOptions, events []store.Event, recorded *runAccounts) (*runCandidatePlan, error) {
	def, author, err := s.consolidationDefinition(ctx, def, events)
	if err != nil {
		return nil, err
	}
	agents, unavailable, err := s.candidates(def, o)
	if err != nil {
		return nil, err
	}
	accounts := recorded
	if recorded == nil {
		s.runAccounts = &runAccounts{}
		if def.Type == workflow.Agent {
			accounts = s.loadRunAccounts(ctx, o.Account)
			s.runAccounts = accounts
		}
	}
	if def.Type != workflow.Agent {
		accounts = nil
	} else if err := accounts.selectCandidates(ctx, agents, o); err != nil {
		return nil, err
	}
	before, agents, err := s.resumeFromPause(ctx, st, agents, o, accounts)
	if err != nil {
		return nil, err
	}
	if before != nil && author != nil {
		folder := def.ID
		if writer := s.conflictWriter(def); writer != nil {
			folder = writer.ID
		}
		before, err = s.consolidationPause(ctx, before, folder)
		if err != nil {
			return nil, err
		}
		if before == nil {
			agents = agents[1:]
		}
	}
	keepCopy := before != nil
	if accounts != nil && (o.Account != "" || len(accounts.rows) > 0) {
		keepCopy = keepCopy || st.Reason == accessNeeded || st.Reason == accessDecided || st.Reason == folderMissing
	}
	plan := &runCandidatePlan{def: def, author: author, agents: agents, unavailable: unavailable, before: before, paused: before != nil, keepCopy: keepCopy}
	if author != nil {
		if a := author.attempt; a != nil {
			author.overridden = o.Harness != "" && o.Harness != a.Harness ||
				o.Model != "" && o.Model != a.Model || o.Effort != "" && o.Effort != a.Effort
			author.accountOut = accounts != nil && accounts.hasRegistered(a.Harness) && accounts.out(attemptCandidate(a))
			if !author.repair {
				repo, err := s.existingStepRepo(author.writer)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				author.sameFolder = err == nil && s.sameAttemptFolder(a, repo.Dir)
			}
		}
		choice := author.choose(def.ID, agents[0], before, false)
		if accounts != nil && o.Account == "" && choice.before == nil && author.attempt != nil &&
			choice.agent.Account != "" && choice.agent == attemptCandidate(author.attempt) {
			// The writer's alias can be kept to resume its session. A fresh
			// repair or consolidation follows the usual account policy.
			c := choice.agent
			c.Account = ""
			choice.agent = accounts.selectCandidate(ctx, c)
		}
		plan.agents[0], plan.before, plan.warning = choice.agent, choice.before, choice.warning
		if plan.before != nil && !plan.paused {
			// If the author's session fails, retry the candidate in a new session.
			plan.agents = append([]workflow.Candidate{choice.agent}, plan.agents...)
		}
	}
	if accounts != nil {
		// Ordinary failover can change models or CLIs. Within a CLI it
		// takes a quota failure to switch away from the selected account.
		selected := make(map[string]string)
		for i, c := range plan.agents {
			if alias, ok := selected[c.Harness]; ok {
				plan.agents[i].Account = alias
			} else {
				selected[c.Harness] = c.Account
			}
		}
		plan.unavailable = accounts.appendWarnings(plan.unavailable)
	}
	return plan, nil
}

// resumeFromPause picks the agent session that can continue after an approval
// and puts its candidate first.
func (s *session) resumeFromPause(ctx context.Context, st *store.Step, candidates []workflow.Candidate, o RunOptions, accounts *runAccounts) (*store.Attempt, []workflow.Candidate, error) {
	before, err := s.paused(ctx, st)
	if err != nil || before == nil {
		return before, candidates, err
	}
	same := attemptCandidate(before)
	_, accountCLI := s.agents[same.Harness].(agent.AccountCLI)
	chosen := o.Harness != "" || o.Model != "" || o.Effort != "" ||
		o.Account != "" && (o.Account != "main" || !accountCLI)
	if o.Account != "" && candidates[0].Account != same.Account {
		return nil, candidates, nil
	}
	if accounts != nil {
		if !accounts.available(ctx, same) {
			return nil, candidates, nil
		}
		// A session whose account ran out is only dropped for another account
		// that takes the step, and never against --account.
		first := candidates[0]
		if accounts.out(same) && (o.Account == "" || first.Account != same.Account) &&
			first.Harness == same.Harness && first.Account != same.Account && !accounts.out(first) {
			return nil, candidates, nil
		}
	}
	if !chosen && slices.ContainsFunc(candidates, func(c workflow.Candidate) bool { return sameAgent(c, same) }) || chosen && sameAgent(candidates[0], same) {
		// If its session cannot continue, the agents start again.
		return before, append([]workflow.Candidate{same}, candidates...), nil
	}
	return nil, candidates, nil
}

// closeCommandStep closes a command that succeeded. If closing fails, the step
// stays failed with the reason instead of returning an error.
func (s *session) closeCommandStep(ctx context.Context, st *store.Step, def *workflow.Step, res *StepResult) error {
	if def.Type != workflow.Command || st.Status != awaitingClose {
		return nil
	}
	if err := s.closeStep(ctx, st, def, "", res, nil); err != nil {
		var known *Error
		if !errors.As(err, &known) {
			return err
		}
		st.Status, st.Reason = failed, known.Code+": "+known.Message
		id := s.exec.ID
		if err := s.st.Update(ctx, func(tx *store.Tx) {
			tx.SaveStep(id, st)
			tx.Event(id, st.ID, "step_failed", map[string]any{"reason": st.Reason})
		}); err != nil {
			return err
		}
	}
	return nil
}

// beginAttempt records an attempt before an independent step prepares its folder,
// so a preparation that fails leaves an attempt with no cost. commit and
// warning, when not empty, say where the copy starts and what it leaves out.
func (s *session) beginAttempt(ctx context.Context, st *store.Step, c workflow.Candidate, feedback, commit, warning string) (*store.Attempt, string, error) {
	a := &store.Attempt{Step: st.ID, Number: st.Attempt + 1, Status: running, Harness: c.Harness, Account: c.Account, Model: c.Model, Effort: c.Effort, Feedback: feedback, Warning: warning}
	dir := s.evidenceDir(st.ID, a.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	id := s.exec.ID
	st.Status, st.Reason, st.Attempt, st.Feedback = running, "", a.Number, ""
	detail := s.runAccounts.startDetail(c, a.Number)
	if commit != "" {
		detail["commit"] = commit
	}
	if warning != "" {
		detail["warning"] = warning
	}
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(id, st)
		tx.CreateAttempt(id, a)
		tx.Event(id, st.ID, "attempt_started", detail)
	}); err != nil {
		return nil, "", err
	}
	s.tellStarted(a.Number)
	return a, dir, nil
}

// tellStarted reports the first attempt of this run to who asked for it.
func (s *session) tellStarted(attempt int) {
	if s.started != nil {
		s.started(attempt)
		s.started = nil
	}
}

func (s *session) failAttempt(ctx context.Context, st *store.Step, a *store.Attempt, dir string, cause error, res *StepResult) (*StepResult, error) {
	record := context.WithoutCancel(ctx)
	status, reason, message, output := failed, "setup_failed", cause.Error(), ""
	var known *Error
	if errors.As(cause, &known) {
		reason, message = known.Code, known.Message
		if text, ok := known.Details["output"].(string); ok {
			output = text
		}
	}
	causeCtx := context.Cause(ctx)
	switch {
	case reason == "cancelled" || errors.Is(causeCtx, errCancelled):
		status, reason = cancelled, "cancelled"
		if message == "" {
			message = "cancelled while preparing " + st.ID
		}
	case causeCtx != nil:
		status, reason, message = interrupted, interrupted, "interrupted while preparing "+st.ID
	}
	a.Status, a.Reason, a.Message, a.Output = status, reason, redact.Visible(message), redact.Visible(output)
	// A read-only step prepares without the execution's lock; take it again
	// and read the state before recording the failure.
	if s.lock == nil {
		if err := s.lockState(ctx); err != nil {
			return nil, err
		}
	}
	if def := s.flow.Step(st.ID); def != nil && hasOwnLock(def) {
		fresh, _, err := s.step(st.ID)
		if err != nil {
			return nil, err
		}
		st = fresh
	}
	st.Status, st.Reason = failed, reason
	id := s.exec.ID
	err := s.st.Update(record, func(tx *store.Tx) {
		tx.FinishAttempt(id, a)
		tx.SaveStep(id, st)
		detail := map[string]any{"attempt": a.Number, "reason": a.Reason}
		if def := s.flow.Step(st.ID); def != nil && def.Consolidator {
			detail["uses_attempt"] = usesConsolidationAttempt(a, false)
		}
		tx.Event(id, st.ID, "attempt_"+a.Status, detail)
	})
	if err != nil {
		return nil, err
	}
	res.Attempts = append(res.Attempts, newAttemptView(*a, dir))
	return s.result(record, st, res)
}

// carriedChanges returns the uncommitted changes that step did not make, which
// would become part of its commit. Changes of another unfinished step were
// never accepted by the orchestrator, so they need an explicit decision.
func (s *session) carriedChanges(ctx context.Context, step string, accept bool) ([]string, error) {
	changes, err := s.wt.Changes(ctx, s.uncommitted())
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	var last store.Attempt
	for _, st := range s.steps {
		if def := s.flow.Step(st.ID); def != nil && hasOwnFolder(def) {
			continue
		}
		attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
		if err != nil {
			return nil, err
		}
		if n := len(attempts); n > 0 && startedAfter(attempts[n-1], last) {
			last = attempts[n-1]
		}
	}
	if last.Step == step {
		return nil, nil
	}
	if last.Step != "" && !accept {
		if owner, _, err := s.step(last.Step); err != nil {
			return nil, err
		} else if !done(owner.Status) {
			return nil, fail("unclosed_changes", "%s left uncommitted changes and is not closed: %s. Close it first, discard them in the worktree, or repeat with --accept-changes to make them part of %s",
				last.Step, brief(changes), step).with("changes", changes).with("worktree", s.wt.Dir)
		}
	}
	return changes, nil
}

// brief joins a list, cutting it when it is too long for a message.
func brief(list []string) string {
	const limit = 10
	if len(list) <= limit {
		return strings.Join(list, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(list[:limit], ", "), len(list)-limit)
}

func startedAfter(a, b store.Attempt) bool {
	at, _ := time.Parse(time.RFC3339Nano, a.StartedAt)
	bt, _ := time.Parse(time.RFC3339Nano, b.StartedAt)
	return at.After(bt)
}

func (s *session) result(ctx context.Context, st *store.Step, res *StepResult) (*StepResult, error) {
	res.Status, res.Reason, res.Commit = shown(*st), st.Reason, st.Commit
	if s.runAccounts != nil {
		res.Unavailable = s.runAccounts.appendWarnings(res.Unavailable)
	}
	var err error
	res.State, err = s.finish(ctx)
	res.NotInBranch = append(res.NotInBranch, s.partExcluded...)
	return res, err
}

// watchCancel ends the context when another process asks to cancel. A
// writing step reads the execution's cancel file.
func (s *session) watchCancel(parent context.Context) (context.Context, func()) {
	return s.watchCancelFile(parent, s.runDir(s.exec.ID, "cancel"), true)
}

// watchStepCancel ends a read-only step only when its own cancel file appears.
func (s *session) watchStepCancel(parent context.Context, step string) (context.Context, func()) {
	return s.watchCancelFile(parent, s.stepCancelPath(step), false)
}

func (s *session) watchCancelFile(parent context.Context, path string, clear bool) (context.Context, func()) {
	if clear {
		_ = os.Remove(path) // a request left by an earlier attempt
	}
	ctx, cancel := context.WithCancelCause(parent)
	finished := make(chan struct{})
	go func() {
		tick := time.NewTicker(cancelPoll)
		defer tick.Stop()
		for {
			select {
			case <-finished:
				return
			case <-tick.C:
				if exists(path) {
					_ = os.Remove(path)
					cancel(errCancelled)
					return
				}
			}
		}
	}()
	return ctx, func() { close(finished); cancel(nil) }
}

// candidates returns the agents to try, in order, and the ones not installed.
func (s *session) candidates(def *workflow.Step, o RunOptions) ([]workflow.Candidate, []string, error) {
	overridden := o.Harness != "" || o.Model != "" || o.Effort != ""
	if def.Type == workflow.Command {
		if o.Account != "" {
			return nil, nil, fail("invalid_argument", "%s is a command step; account does not apply", def.ID)
		}
		if overridden {
			return nil, nil, fail("invalid_argument", "%s is a command step; harness, model and effort do not apply", def.ID)
		}
		if o.Feedback != "" {
			return nil, nil, fail("invalid_argument", "%s is a command step; feedback does not apply", def.ID)
		}
		return []workflow.Candidate{{}}, nil, nil
	}
	list := slices.Clone(def.Agents)
	if overridden {
		// The override goes first; the declared agents remain alternatives.
		first := workflow.Candidate{Harness: cmp.Or(o.Harness, list[0].Harness)}
		if i := slices.IndexFunc(list, func(c workflow.Candidate) bool { return c.Harness == first.Harness }); i >= 0 && o.Model == "" {
			first.Model, first.Effort = list[i].Model, list[i].Effort
		}
		first.Model, first.Effort = cmp.Or(o.Model, first.Model), cmp.Or(o.Effort, first.Effort)
		if err := first.Validate(s.known); err != nil {
			return nil, nil, fail("invalid_argument", "%v", err)
		}
		if isCompareJudge(def) {
			var candidates []workflow.Candidate
			for i := range s.flow.Steps {
				if c := &s.flow.Steps[i]; isCompareCandidate(c) && len(c.Agents) > 0 {
					candidates = append(candidates, c.Agents[0])
				}
			}
			if err := judgeConflict(first, candidates); err != nil {
				return nil, nil, err
			}
			list = []workflow.Candidate{first}
		} else {
			list = append([]workflow.Candidate{first}, slices.DeleteFunc(list, func(c workflow.Candidate) bool { return c == first })...)
		}
	}
	var available []workflow.Candidate
	var missing []string
	for _, c := range list {
		if _, err := exec.LookPath(s.binary(c.Harness)); err != nil {
			missing = append(missing, fmt.Sprintf("%s: %v", c.Harness, err))
			continue
		}
		available = append(available, c)
	}
	if len(available) == 0 {
		return nil, nil, fail("no_agent_available", "none of the agents for %s is installed", def.ID).with("harnesses", missing)
	}
	return available, missing, nil
}

func (e *Engine) binary(harness string) string {
	return cmp.Or(e.cfg.Harnesses[harness].Binary, e.agents[harness].Binary())
}

// giveWay reports whether the next declared agent should be tried. A missing
// permission or a cancellation is for the orchestrator to resolve.
func giveWay(a *store.Attempt) bool {
	return a.Status == failed && a.Harness != "" && (a.Reason == "agent_failed" || a.Reason == "timeout" || a.Reason == noActivity)
}

// following returns the agents to try after an attempt. One that continued a
// session starts again if it could not, but not because its time ended.
func following(a *store.Attempt, continued bool, rest []workflow.Candidate) []workflow.Candidate {
	if !giveWay(a) {
		return nil
	}
	if continued && (a.Reason == "timeout" || a.Reason == noActivity) {
		same := attemptCandidate(a)
		return slices.DeleteFunc(slices.Clone(rest), func(c workflow.Candidate) bool { return sameAgent(c, same) })
	}
	return rest
}

// lastLine is usually where a program says why it was not progressing.
func lastLine(text string) string {
	text = strings.TrimSpace(text)
	return redact.Bound(text[strings.LastIndex(text, "\n")+1:], 1000)
}

func (s *session) evidenceDir(step string, number int) string {
	return s.attemptDir(s.exec.ID, step, number)
}

func (e *Engine) attemptDir(id, step string, number int) string {
	return e.runDir(id, "attempts", step, strconv.Itoa(number))
}

// invocation is what the CLI of an agent needs to know, except the prompt.
func (s *session) invocation(c workflow.Candidate, access []agent.Access, scratch string) agent.Invocation {
	h := s.cfg.Harnesses[c.Harness]
	self, _ := os.Executable() // without it, the agent only lacks git
	var places, commands []agent.Access
	for _, a := range access {
		if a.Command != "" {
			commands = append(commands, a)
		} else {
			places = append(places, a)
		}
	}
	in := agent.Invocation{Model: c.Model, Effort: c.Effort, Agent: h.Agent, Allow: h.Allow, Git: h.Git, Haro: self, AnyCommand: s.cfg.Commands.Allow != "", Forbid: s.cfg.Commands.Forbid,
		Worktree: s.active().Dir, Checkout: s.offLimits(), Access: places, Commands: commands, Scratch: scratch, Env: h.Env, NoPersonalSetup: h.NoPersonalSetup()}
	if usable, _ := s.agents[c.Harness].Scratch(in); !usable {
		in.Scratch = ""
	}
	return in
}

// ceilingVariable lists the folders where git stops looking for a repository.
const ceilingVariable = "GIT_CEILING_DIRECTORIES"

// ceiling keeps git, run in a scratch folder, from using a repository above it,
// such as the user's home.
func ceiling(in agent.Invocation) string {
	list, ok := in.Env[ceilingVariable]
	if !ok {
		list = os.Getenv(ceilingVariable)
	}
	if list != "" {
		list += string(filepath.ListSeparator)
	}
	return ceilingVariable + "=" + list + filepath.Dir(in.Scratch)
}

// timeLimit is how long one attempt of a step can take.
func timeLimit(def *workflow.Step) time.Duration {
	if def.TimeoutSeconds > 0 {
		return time.Duration(def.TimeoutSeconds) * time.Second
	}
	if def.Type == workflow.Agent {
		return defaultAgentTimeout
	}
	return defaultCommandTimeout
}

// attempt runs a step once and records the outcome. A prior attempt supplies
// the session after an approval pause or when the writer solves its conflict.
func (s *session) attempt(ctx context.Context, st *store.Step, def *workflow.Step, c workflow.Candidate, scratch, feedback string, before *store.Attempt, rest *[]workflow.Candidate, started *store.Attempt, author *consolidationSession) (*store.Attempt, error) {
	// Recording an attempt must not be cut short; execute sees the cancellation.
	record := context.WithoutCancel(ctx)
	// An independent step does not hold the execution's lock while it builds its
	// context or runs the agent.
	if hasOwnLock(def) && s.lock != nil {
		s.close()
	}
	previous, err := s.readProduced(def)
	if err != nil {
		return nil, err
	}
	var prompt string
	var in agent.Invocation
	if def.Type == workflow.Agent {
		if before != nil && before.Account != c.Account {
			before = nil
		}
		access, err := s.access(record, def, c.Harness)
		if err != nil {
			return nil, err
		}
		in = s.invocation(c, access, scratch)
		if before != nil {
			in.Session = before.SessionID
		}
		if before != nil && (before.Reason == accessNeeded || before.Reason == folderMissing) {
			var changes string
			if !discardsChanges(def) {
				changes, err = s.changesSoFar(record, def, true)
				if err != nil {
					return nil, err
				}
			}
			prompt = s.continuation(before, in, feedback, changes)
		} else if prompt, err = s.prompt(record, def, c.Harness, in, feedback, previous); err != nil {
			return nil, err
		} else if before != nil {
			prompt = fmt.Sprintf("You wrote %s in this session, and that step has ended. This is another step: the rules, task, files to write and scratch folder below replace the earlier ones. Files may have changed: read them again. The branch's version is accepted work too: do not prefer yours.\n\n", before.Step) + prompt
		}
	}
	a := started
	if a == nil {
		if hasOwnLock(def) {
			if err := s.lockState(ctx); err != nil {
				return nil, err
			}
			fresh, freshDef, err := s.step(st.ID)
			if err != nil {
				return nil, err
			}
			st, def = fresh, freshDef
		}
		a = &store.Attempt{Step: st.ID, Number: st.Attempt + 1, Status: running, Harness: c.Harness, Account: c.Account, Model: c.Model, Effort: c.Effort, Feedback: feedback, Warning: s.copyWarning}
	}
	dir := s.evidenceDir(st.ID, a.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if prompt != "" {
		if err := os.WriteFile(filepath.Join(dir, "prompt.md"), []byte(prompt), 0o600); err != nil {
			return nil, err
		}
	}
	if isPart(def) {
		policyStep := def
		if !def.Consolidator {
			if k := s.consolidator(def); k != nil {
				policyStep = s.flow.Step(k.ID)
			}
		}
		if s.usesAuthor(policyStep) {
			if identity := attemptFolder(s.active().Dir); identity != "" {
				if err := os.WriteFile(filepath.Join(dir, attemptFolderFile), []byte(identity), 0o600); err != nil {
					return nil, err
				}
			}
		}
	}
	in.Notes = filepath.Join(dir, notesFile)
	if err := os.Remove(in.Notes); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	old := []string{workflow.ResultFile}
	if in.Session == "" { // otherwise the agent knows what it already wrote
		old = append(old, def.Produces...)
	}
	if err := s.clearProduced(old, filepath.Join(dir, "previous")); err != nil {
		return nil, err
	}
	id := s.exec.ID
	if started == nil {
		st.Status, st.Reason, st.Attempt, st.Feedback = running, "", a.Number, ""
		detail := s.runAccounts.startDetail(c, a.Number)
		if hasOwnFolder(def) {
			if a.Warning != "" {
				detail["warning"] = a.Warning
			}
			// The copy is prepared by now; its marker is the commit it is on.
			if before == nil {
				if commit, marked := s.copyCommit(st.ID); marked {
					detail["commit"] = commit
				}
			}
		}
		if err := s.st.Update(ctx, func(tx *store.Tx) {
			tx.SaveStep(id, st)
			tx.CreateAttempt(id, a)
			tx.Event(id, st.ID, "attempt_started", detail)
		}); err != nil {
			return nil, err
		}
		s.tellStarted(a.Number)
	}
	if hasOwnLock(def) && started == nil {
		s.close()
	}

	refused, missing := s.execute(ctx, def, c, in, prompt, dir, a)
	var newSessionWarning string
	if author != nil && before != nil && a.SessionID != "" && a.SessionID != before.SessionID {
		newSessionWarning = author.choose(def.ID, c, nil, true).warning
		a.Warning = newSessionWarning
	}
	if def.Type == workflow.Agent {
		s.judge(def, a, refused, missing, dir)
	}
	if writer := s.conflictWriter(def); writer != nil {
		s.settleConsolidationFolder(record, writer, a)
	}

	a.Message, a.Output = redact.Visible(a.Message), redact.Visible(a.Output)
	for i := range a.Denials {
		a.Denials[i] = redact.Text(a.Denials[i])
	}
	if hasOwnLock(def) {
		if err := s.lockState(ctx); err != nil {
			return nil, err
		}
		fresh, _, err := s.step(st.ID)
		if err != nil {
			return nil, err
		}
		st = fresh
	}
	*rest = s.nextAccounts(record, a, before != nil, *rest)
	a.AccountWarnings = slices.Clone(s.runAccounts.accountWarnings)
	alternative := len(*rest) > 0
	var uses bool
	if def.Consolidator {
		uses = usesConsolidationAttempt(a, alternative)
		budget, err := s.consolidationBudget(record, def)
		if err != nil {
			return a, err
		}
		if uses && budget.Used+1 >= budget.Allowed {
			alternative = false
		}
	}
	if !alternative {
		*rest = nil
	}
	a.GaveWay = alternative
	switch {
	case a.Status == succeeded:
		st.Status = awaitingClose
	case alternative:
		// Stays running: the next agent starts right away.
	default:
		st.Status, st.Reason = failed, a.Reason
	}
	return a, s.st.Update(ctx, func(tx *store.Tx) {
		tx.FinishAttempt(id, a)
		tx.SaveStep(id, st)
		detail := map[string]any{"attempt": a.Number, "reason": a.Reason, "denied_permissions": a.Denials}
		if def.Consolidator {
			detail["uses_attempt"] = uses
		}
		if newSessionWarning != "" {
			detail["warning"] = newSessionWarning
		}
		if a.CLIVersion != "" {
			detail["cli_version"] = a.CLIVersion
		}
		if a.QuotaUsedUp != nil {
			detail["quota_used_up"] = a.QuotaUsedUp
		}
		if a.AccountOffer != nil {
			detail["account_offer"] = a.AccountOffer
		}
		if len(a.AccountWarnings) > 0 {
			detail["account_warnings"] = a.AccountWarnings
		}
		if a.GaveWay {
			detail["gave_way"] = true
		}
		if a.Status == failed && a.AgentExited {
			detail["agent_exited"] = true
		}
		tx.Event(id, st.ID, "attempt_"+a.Status, detail)
	})
}

// execute runs the program of an attempt and fills in its outcome. It returns
// the actions the agent was refused that the user cannot approve.
func (s *session) execute(parent context.Context, def *workflow.Step, c workflow.Candidate, in agent.Invocation, prompt, dir string, a *store.Attempt) (refused, missingFolders []string) {
	a.Status = failed
	limit := timeLimit(def)
	ctx, cancel := context.WithTimeoutCause(parent, limit, errTimeout)
	defer cancel()
	ctx, stopBlocked := context.WithCancelCause(ctx)
	defer stopBlocked(nil)

	stdoutLog, err := createLog(filepath.Join(dir, "stdout.log"))
	if err != nil {
		a.Reason, a.Message = "start_failed", err.Error()
		return nil, nil
	}
	defer stdoutLog.Close()
	stderrLog, err := createLog(filepath.Join(dir, "stderr.log"))
	if err != nil {
		a.Reason, a.Message = "start_failed", err.Error()
		return nil, nil
	}
	defer stderrLog.Close()

	var cmd *exec.Cmd
	var parser agent.Parser
	var reader, diagnostics *lines
	var finish func()
	var lastDiagnostic string // for silence stops, even if the stderr capture fills
	var watch func(time.Time, func())
	stopAfter := time.Duration(s.cfg.StopSilentAfterSeconds) * time.Second
	silence := silenceWatch{path: filepath.Join(dir, silenceNoticeFile)}
	env := append(gitrepo.CleanEnv(), "HARO_EXECUTION="+s.exec.ID, "HARO_STEP="+def.ID, s.tag(def.ID, a.Number))
	if s.flow.Compare != nil {
		env = append(env, "HARO_COMPARE=1")
	}
	if def.Item != nil {
		env = append(env, "HARO_ITEM="+def.Item.ID)
	}
	stdout, stderr := newCapture(), newCapture()
	if def.Type == workflow.Command {
		cmd = process.Shell(def.Run)
		env = append(env, "HARO_ARTIFACTS="+filepath.Join(s.active().Dir, filepath.FromSlash(path.Join(artifactsDir, def.ArtifactDir()))))
		for k, v := range def.Env {
			env = append(env, k+"="+v)
		}
		cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, stdoutLog), io.MultiWriter(stderr, stderrLog)
	} else {
		adapter := s.agents[c.Harness]
		for k, v := range in.Env {
			env = append(env, k+"="+v)
		}
		if c.Account != "" {
			s.runAccounts.refresh(ctx)
		}
		folder, err := s.runAccounts.usable(ctx, c)
		if err != nil {
			if stoppedBefore(ctx, a, limit) {
				return nil, nil
			}
			s.runAccounts.warn(c, err)
			a.Reason, a.Message = "agent_failed", fmt.Sprintf("Cannot use %q. See haro account.", c.Account)
			return nil, nil
		}
		env = s.accountEnv(c.Harness, folder, env)
		in.Environ = slices.Clone(env)
		if in.Scratch != "" {
			env = append(env, ceiling(in))
		}
		binary, workDir, tag := s.binary(c.Harness), s.active().Dir, s.tag(def.ID, a.Number)
		in.Rules, err = s.inspect(ctx, c.Harness, in, env, tag)
		// The environment and arguments can both depend on the inspected rules.
		env = append(env, adapter.Env(in)...)
		// Record the version even if preflight refused to start the agent.
		finishVersion := probeVersion(ctx, binary, workDir, tag, slices.Clone(env))
		defer func() { a.CLIVersion = finishVersion() }()
		if err != nil {
			if !stoppedBefore(ctx, a, limit) {
				a.Reason, a.Message = "agent_failed", err.Error()
			}
			return nil, nil
		}
		cmd = exec.Command(binary, adapter.Args(in)...)
		parser = adapter.NewParser()
		follow := func() {}
		if noter, ok := parser.(agent.Noter); ok {
			follow = (&notes{path: in.Notes, to: noter}).read
		}
		stopIfBlocked := func() {
			if why := parser.Blocked(); why != "" {
				stopBlocked(blockedError(why))
			}
		}
		// The two streams are read at the same time.
		var mu sync.Mutex
		var pending atomic.Int32
		activity, _ := parser.(agent.ActivityParser)
		observe := func(at time.Time) {
			if activity != nil {
				alive, tool := activity.Activity()
				silence.observe(at, alive, tool)
			}
		}
		if activity != nil {
			deadline, _ := ctx.Deadline()
			watch = func(started time.Time, stop func()) {
				mu.Lock()
				defer mu.Unlock()
				if pending.Load() != 0 {
					return
				}
				since := started
				if silence.last.After(since) {
					since = silence.last
				}
				v, due := silenceAt(time.Now(), since, deadline, stopAfter, silence.tool)
				if due {
					stop()
				} else if v != nil {
					silence.publish(v)
				}
			}
		}
		reader, diagnostics = &lines{each: func(line []byte) {
			at := time.Now()
			pending.Add(1)
			mu.Lock()
			defer mu.Unlock()
			defer pending.Add(-1)
			follow()
			parser.Line(line)
			observe(at)
			stopIfBlocked()
		}}, &lines{each: func(line []byte) {
			at := time.Now()
			pending.Add(1)
			mu.Lock()
			defer mu.Unlock()
			defer pending.Add(-1)
			lastDiagnostic = lastLine(string(line))
			parser.Diagnostic(line)
			observe(at)
			stopIfBlocked()
		}}
		finish = follow
		cmd.Stdin = strings.NewReader(prompt)
		cmd.Stdout, cmd.Stderr = io.MultiWriter(stdoutLog, reader), io.MultiWriter(stderr, stderrLog, diagnostics)
	}
	// Some CLIs trust PWD over the directory they run in; an inherited value
	// would send their work to the user's checkout.
	workDir := s.active().Dir
	cmd.Dir, cmd.Env = workDir, append(env, "PWD="+workDir)
	_, ask := s.agents[c.Harness].(agent.Stopper)
	runErr := process.RunWatched(ctx, cmd, s.tag(def.ID, a.Number), ask, watch)
	ended := time.Now()
	silence.clear()
	stoppedSilent := errors.Is(runErr, process.ErrStopped)

	var res agent.Result
	if parser != nil {
		reader.flush() // the last line may not end in a newline
		diagnostics.flush()
		finish()
		res = parser.Result()
		a.Output, a.SessionID, a.Denials, a.ModelsUsed = res.Text, res.SessionID, res.Denials, res.Models
	} else {
		a.Output = strings.TrimSpace(stdout.String() + "\n" + stderr.String())
	}
	cause := context.Cause(ctx)
	a.AgentExited = parser != nil && cause == nil && !stoppedSilent && cmd.ProcessState != nil && cmd.ProcessState.Exited() && res.QuotaUsedUp == nil
	if parser != nil {
		// A CLI stopped before it finished was probably using more.
		s.used(context.WithoutCancel(ctx), a, res, (cause != nil || stoppedSilent) && !res.Finished)
	}
	actions, places, missing, stopped := s.denied(c.Harness, res, in.Granted(), in.Scratch)
	var exit *exec.ExitError
	var blocked blockedError
	switch {
	// The timeout context may have expired while the agent was stopping.
	case errors.Is(cause, errCancelled) || stoppedSilent && errors.Is(context.Cause(parent), errCancelled):
		a.Status, a.Reason = cancelled, cancelled
	case stoppedSilent:
		a.Reason, a.Message = noActivity, strings.TrimSpace(fmt.Sprintf("stopped after %s without a sign of life\n%s", stopAfter, lastDiagnostic))
	case errors.As(cause, &blocked):
		a.Reason, a.Message = "agent_failed", string(blocked)
	case errors.Is(cause, errTimeout):
		a.Reason, a.Message = "timeout", strings.TrimSpace(fmt.Sprintf("stopped after %s\n%s", limit, lastLine(stderr.String())))
	case cause != nil:
		a.Status, a.Reason = interrupted, interrupted
	case runErr != nil && (parser == nil && !errors.As(runErr, &exit) || def.Consolidator && cmd.Process == nil):
		a.Reason, a.Message = "start_failed", runErr.Error()
	case parser == nil && runErr != nil:
		a.Reason, a.Message = "command_failed", runErr.Error()
	case parser == nil:
		a.Status = succeeded
	case len(actions) > 0 && (!res.Finished || res.Failure != ""):
		a.Reason, a.Message, a.Access = permissionDenied, deniedMessage(actions), places
	case res.Failure != "":
		a.Reason, a.Message = "agent_failed", res.Failure
	case stopped:
		a.Reason, a.Access = accessNeeded, places
	case len(missing) > 0 && !res.Finished && runErr == nil:
		a.Reason, a.Message = folderMissing, missingFoldersMessage(missing)
	case runErr != nil:
		a.Reason, a.Message = "agent_failed", strings.TrimSpace(runErr.Error()+"\n"+stderr.String())
	case !res.Finished:
		a.Reason, a.Message = "agent_failed", strings.TrimSpace("the agent ended without reporting a result\n"+stderr.String())
	default:
		a.Status, a.Access = succeeded, places
	}
	if a.Reason == "agent_failed" && res.QuotaUsedUp != nil && (blocked != "" || res.Failure != "") {
		a.QuotaUsedUp = res.QuotaUsedUp
		s.resolveQuotaReset(ctx, c, a, ended)
	}
	return actions, missing
}

// stoppedBefore records why an attempt ended before its agent started, if it was
// stopped: by a cancellation, by its time limit or with this process.
func stoppedBefore(ctx context.Context, a *store.Attempt, limit time.Duration) bool {
	switch cause := context.Cause(ctx); {
	case cause == nil:
		return false
	case errors.Is(cause, errCancelled):
		a.Status, a.Reason = cancelled, cancelled
	case errors.Is(cause, errTimeout):
		a.Reason, a.Message = "timeout", fmt.Sprintf("stopped after %s", limit)
	default:
		a.Status, a.Reason = interrupted, interrupted
	}
	return true
}

// probeVersion runs beside the agent and gives it at most one extra second.
func probeVersion(ctx context.Context, binary, dir, tag string, env []string) func() string {
	// The agent's runner handles cancellation first. Stopping the probe earlier
	// could kill the tagged agent before it finishes reporting usage.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan string, 1)
	go func() {
		out := newCapture()
		cmd := exec.Command(binary, "--version")
		cmd.Dir, cmd.Env, cmd.Stdout = dir, append(env, "PWD="+dir), out
		version := ""
		if process.Run(ctx, cmd, tag, false) == nil && ctx.Err() == nil {
			version = agent.FindVersion(out.String())
		}
		done <- version
	}()
	return func() string {
		defer cancel()
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		select {
		case version := <-done:
			return version
		case <-timer.C:
			cancel()
			<-done
			return ""
		}
	}
}

// inspect returns the rules of a CLI, if its adapter needs them.
func (s *session) inspect(ctx context.Context, harness string, in agent.Invocation, env []string, tag string) ([]byte, error) {
	adapter, ok := s.agents[harness].(agent.Inspector)
	if !ok {
		return nil, nil
	}
	args := adapter.Inspect(in)
	if args == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()
	var out, diagnostics bytes.Buffer
	cmd := exec.Command(s.binary(harness), args...)
	dir := s.active().Dir
	cmd.Dir, cmd.Env, cmd.Stderr = dir, append(env, "PWD="+dir), &diagnostics
	conversation, talks := s.agents[harness].(agent.Conversation)
	var err error
	if talks {
		in.Rules, err = talk(ctx, cmd, tag, func(r io.Reader, w io.Writer) ([]byte, error) {
			return conversation.Talk(in, r, w)
		})
	} else {
		cmd.Stdout = &out
		err = process.Run(ctx, cmd, tag, false)
		in.Rules = out.Bytes()
	}
	if err != nil {
		err = errors.New(strings.TrimSpace(err.Error() + " " + lastLine(diagnostics.String())))
	}
	if err == nil {
		err = adapter.CheckRules(in)
	}
	if err != nil {
		if talks {
			return nil, fmt.Errorf("%s was not started: %w", harness, err)
		}
		return nil, fmt.Errorf("commands.allow needs the rules of %s: %w", harness, err)
	}
	return in.Rules, nil
}

// talk runs cmd and asks it through its standard input, then stops it.
func talk(ctx context.Context, cmd *exec.Cmd, tag string, conversation func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// A file, so that waiting for the program does not wait for the reader.
	answers, stdout, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(err, stdin.Close())
	}
	defer func() { _ = answers.Close() }()
	cmd.Stdout = stdout
	running, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		err := process.Run(running, cmd, tag, false)
		_ = stdout.Close()
		ended <- err
	}()
	// Something that left the process group could keep the output open.
	defer context.AfterFunc(ctx, func() { _ = answers.Close() })()
	out, err := conversation(answers, stdin)
	stop()
	_ = stdin.Close()
	runErr := <-ended
	if err != nil && ctx.Err() == nil && runErr != nil && !errors.Is(runErr, context.Canceled) {
		err = fmt.Errorf("%w: %w", err, runErr)
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("it did not answer in time: %w", ctx.Err())
	}
	return out, err
}

const inspectTimeout = time.Minute

const permissionDenied = "permission_denied"

func deniedMessage(actions []string) string {
	return "the agent was denied: " + strings.Join(actions, ", ") +
		". Allow it in the settings, or tell the agent how to go on without it, and run the step again."
}

// optional reports whether the project does not mind a denial.
func (s *session) optional(harness, denial string) bool {
	tool, _, _ := strings.Cut(denial, "(")
	return slices.ContainsFunc(s.cfg.Harnesses[harness].Optional, func(pattern string) bool {
		ok, _ := path.Match(pattern, tool)
		return ok
	})
}

// StepOutput returns every attempt of a step.
func (e *Engine) StepOutput(ctx context.Context, id, step string) ([]AttemptView, error) {
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if _, _, err := s.step(step); err != nil {
		return nil, err
	}
	attempts, err := e.st.Attempts(ctx, id, step)
	if err != nil {
		return nil, err
	}
	events, err := e.st.AttemptEvents(ctx, id, step)
	if err != nil {
		return nil, err
	}
	applyAttemptDetails(attempts, readAttemptDetails(events))
	list := []AttemptView{}
	for _, a := range attempts {
		list = append(list, newAttemptView(a, s.evidenceDir(step, a.Number)))
	}
	return list, nil
}

// WaitView is the state of a step after waiting for it.
type WaitView struct {
	Step        string           `json:"step"`
	Status      string           `json:"status"`
	Finished    bool             `json:"finished"`
	Attempt     *AttemptView     `json:"last_attempt,omitempty"`
	State       *StatusView      `json:"execution"`
	Usage       *UsageSummary    `json:"usage,omitempty"`
	Warning     string           `json:"warning,omitempty"`
	Unavailable []string         `json:"unavailable,omitempty"`
	QuotaUsedUp *QuotaUsedUpView `json:"quota_used_up,omitempty"`
	NoActivity  []NoActivityView `json:"no_activity,omitempty"`
}

// WaitStep waits until one of the steps stops running, or until the timeout.
// It returns the first one, in the order given, that is not running.
func (e *Engine) WaitStep(ctx context.Context, id string, steps []string, timeout time.Duration) (*WaitView, error) {
	if len(steps) == 0 {
		return nil, fail("invalid_argument", "step wait needs at least one step")
	}
	for deadline := time.Now().Add(timeout); ; {
		state, err := e.Status(ctx, id)
		if err != nil {
			return nil, err
		}
		var chosen *StepView
		for _, name := range steps {
			i := slices.IndexFunc(state.Steps, func(v StepView) bool { return v.ID == name })
			if i < 0 {
				return nil, missingStep(id, name, state.Steps, func(st StepView) (string, string) { return st.ID, st.Reason })
			}
			if chosen == nil && state.Steps[i].Status != running {
				v := state.Steps[i]
				chosen = &v
			}
		}
		if chosen != nil || time.Now().After(deadline) {
			if chosen == nil {
				i := slices.IndexFunc(state.Steps, func(v StepView) bool { return v.ID == steps[0] })
				v := state.Steps[i]
				chosen = &v
			}
			finished := chosen.Status != running
			v := &WaitView{Step: chosen.ID, Status: chosen.Status, Finished: finished, State: state}
			attempts, err := e.StepOutput(ctx, id, chosen.ID)
			var recorded []store.Attempt
			for i := range attempts {
				if attempts[i].Number > chosen.Attempts {
					break
				}
				v.Attempt = &attempts[i]
				recorded = append(recorded, attempts[i].Attempt)
			}
			v.QuotaUsedUp = quotaUsedUp(recorded, v.Status, chosen.Reason)
			for _, a := range latestRun(recorded) {
				for _, accountWarning := range a.AccountWarnings {
					warning := e.accountWarning(accountWarning)
					if !slices.Contains(v.Unavailable, warning) {
						v.Unavailable = append(v.Unavailable, warning)
					}
				}
			}
			v.NoActivity = stoppedForSilence(recorded)
			if err == nil {
				v.Warning, err = e.waitDiscardWarnings(ctx, state, steps)
			}
			if err == nil && finished {
				v.Usage, err = e.stepUsage(ctx, state, chosen.ID)
				if err == nil {
					e.addQuota(ctx, v.Usage)
				}
			}
			if err == nil {
				err = e.addFinishTime(ctx, state)
			}
			return v, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// waitDiscardWarnings joins the warnings of every named command that has ended:
// they close by themselves, and nothing offers to wait for them again.
func (e *Engine) waitDiscardWarnings(ctx context.Context, state *StatusView, names []string) (string, error) {
	var warnings []string
	for i := range state.Steps {
		step := &state.Steps[i]
		if !slices.Contains(names, step.ID) || step.Status != completed || step.Type != workflow.Command || !step.ReadOnly || state.Branch == "" {
			continue
		}
		warning, err := e.discardWarning(ctx, state, step)
		if err != nil {
			return "", err
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}
	return strings.Join(warnings, "\n"), nil
}

func (e *Engine) discardWarning(ctx context.Context, state *StatusView, step *StepView) (string, error) {
	events, err := e.st.Events(ctx, state.ID)
	if err != nil {
		return "", err
	}
	for _, event := range slices.Backward(events) {
		if event.Step != step.ID || event.Type != "step_completed" {
			continue
		}
		var detail struct {
			Attempt int      `json:"attempt"`
			Changes []string `json:"discarded_changes"`
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return "", err
		}
		if detail.Attempt == step.Attempts && len(detail.Changes) > 0 {
			return discardedChangesWarning(step.ID, state.Branch, e.attemptDir(state.ID, step.ID, detail.Attempt), detail.Changes), nil
		}
		break
	}
	return "", nil
}

// LogPath returns where a detached run of a step writes its output.
func (e *Engine) LogPath(id string) string { return e.runDir(id, "detached.log") }
