// Package engine runs workflows. It validates, runs, records and protects
// work; it never judges the work or chooses the path.
package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/config"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/process"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// Step states.
const (
	pending       = "pending"
	running       = "running"
	awaitingClose = "awaiting_close"
	completed     = "completed"
	failed        = "failed"
	skipped       = "skipped"
)

// Attempt states.
const (
	succeeded   = "succeeded"
	cancelled   = "cancelled"
	interrupted = "interrupted"
)

// reportedFailure is the reason of a step whose agent said that it failed.
const reportedFailure = "reported_failure"

// artifactsDir is where agents leave artifacts, inside the worktree. It is
// never committed.
const artifactsDir = ".haro/artifacts"

// Error is a failure with a stable code for the orchestrator.
type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
	cause   error
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Unwrap() error { return e.cause }

func fail(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *Error) with(key string, value any) *Error {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = value
	return e
}

// Engine works on one project.
type Engine struct {
	root   string
	cfg    *config.Config
	st     *store.Store
	repo   gitrepo.Repo
	agents map[string]agent.Adapter
}

// Open prepares the engine for the project that contains dir.
func Open(ctx context.Context, dir string, agents map[string]agent.Adapter) (*Engine, error) {
	return OpenWaiting(ctx, dir, agents, openWait)
}

// OpenWaiting prepares the engine, giving older state up to wait for live locks.
func OpenWaiting(ctx context.Context, dir string, agents map[string]agent.Adapter, wait time.Duration) (*Engine, error) {
	root, err := gitrepo.Root(ctx, dir)
	if err != nil {
		return nil, fail("not_a_repository", "Haro needs a git repository: %v", err)
	}
	// Inside an execution's worktree the project is the one that owns it.
	if root, err = checkoutOf(root); err != nil {
		return nil, err
	}
	cfg, err := loadConfig(root, agents)
	if err != nil {
		return nil, err
	}
	e := &Engine{root: root, cfg: cfg, repo: gitrepo.Repo{Dir: root}, agents: agents}
	if err := os.MkdirAll(e.state("runs"), 0o700); err != nil {
		return nil, err
	}
	// State is private to this checkout, whatever the project ignores.
	if err := os.WriteFile(e.state(".gitignore"), []byte("*\n"), 0o600); err != nil {
		return nil, err
	}
	if err := e.openState(ctx, wait); err != nil {
		return nil, err
	}
	return e, nil
}

func loadConfig(root string, agents map[string]agent.Adapter) (*config.Config, error) {
	cfg, err := config.Load(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fail("not_initialized", "this project has no .haro/config.yaml; run 'haro init'")
	}
	if err != nil {
		return nil, fail("invalid_config", "%v", err)
	}
	for name, h := range cfg.Harnesses {
		a := agents[name]
		if a == nil {
			return nil, fail("invalid_config", ".haro/config.yaml: unsupported harness %q", name)
		}
		if _, supported := a.(agent.PersonalSetup); h.NoPersonalSetup() && !supported {
			return nil, fail("invalid_config", ".haro/config.yaml: harnesses.%s: personal_setup: false is not supported for %s", name, name)
		}
		if err := a.Check(agent.Invocation{Agent: h.Agent, Allow: h.Allow, Git: h.Git}); err != nil {
			return nil, fail("invalid_config", ".haro/config.yaml: harnesses.%s: %v", name, err)
		}
	}
	return cfg, nil
}

// Close releases the engine's resources.
func (e *Engine) Close() { e.st.Close() }

// Root returns the owning project's checkout.
func (e *Engine) Root() string { return e.root }

func (e *Engine) state(elem ...string) string {
	return filepath.Join(append([]string{e.root, ".haro", "state"}, elem...)...)
}

func (e *Engine) runDir(id string, elem ...string) string {
	return e.state(append([]string{"runs", id}, elem...)...)
}

func (e *Engine) known(name string) bool { return e.agents[name] != nil }

// uncommitted lists the paths Haro never commits.
func (e *Engine) uncommitted() []string {
	return append([]string{artifactsDir}, e.cfg.Worktree.Ignore...)
}

// Workflow loads the current definition of a workflow.
func (e *Engine) Workflow(name string) (*workflow.Workflow, error) {
	w, err := workflow.Load(e.root, name, e.known)
	if errors.Is(err, workflow.ErrNotFound) {
		return nil, fail("workflow_not_found", "%v", err)
	}
	if err != nil {
		failure := fail("invalid_workflow", "workflow %s: %v", name, err)
		failure.cause = err
		return nil, failure
	}
	return w, nil
}

// WorkflowDescription is the definition and its scheduling information for describe.
type WorkflowDescription struct {
	*workflow.Workflow
	AtTheSameTime *WorkflowConcurrency `json:"at_the_same_time,omitempty"`
	Warnings      []string             `json:"warnings,omitempty"`
}

type WorkflowConcurrency struct {
	MaxParallel  int                        `json:"max_parallel"`
	Steps        []workflow.ConcurrentStep  `json:"steps,omitempty"`
	Items        []workflow.ConcurrentItems `json:"items,omitempty"`
	Alone        []string                   `json:"alone,omitempty"`
	AloneBecause string                     `json:"alone_because,omitempty"`
}

func (e *Engine) DescribeWorkflow(ctx context.Context, name string) (*WorkflowDescription, error) {
	w, err := e.Workflow(name)
	if err != nil {
		return nil, err
	}
	for _, s := range w.All() {
		s.InstructionsText, s.Skills = "", nil
	}
	description := &WorkflowDescription{Workflow: w}
	description.Warnings = append(description.Warnings, w.ParallelWarnings()...)
	if scope := parallelWritingScope(w); scope.active() {
		if links, err := e.repo.Gitlinks(ctx, "HEAD"); err == nil && len(links) > 0 {
			description.Warnings = append(description.Warnings, parallelSubmodules(scope).Message)
		}
	}
	steps, alone, items := w.Concurrency()
	if len(steps) > 0 || len(alone) > 0 || len(items) > 0 {
		view := &WorkflowConcurrency{MaxParallel: e.cfg.MaxParallel, Steps: steps, Alone: alone, Items: items}
		if len(alone) > 0 {
			view.AloneBecause = "they do not have read_only: true. Add it only to a step that does not have to change code: its changes are discarded"
		}
		description.AtTheSameTime = view
	}
	return description, nil
}

// WorkflowSummary is one entry of the workflow list.
type WorkflowSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Valid       bool   `json:"valid"`
	Needs       string `json:"needs,omitempty"`
	Error       string `json:"error,omitempty"`
}

// Workflows lists every workflow, including the invalid ones.
func (e *Engine) Workflows() ([]WorkflowSummary, error) {
	names, err := workflow.List(e.root)
	list := []WorkflowSummary{}
	for _, name := range names {
		if w, err := e.Workflow(name); err != nil {
			list = append(list, WorkflowSummary{Name: name, Error: err.Error()})
		} else {
			need, _, _ := w.MandatoryInput()
			list = append(list, WorkflowSummary{Name: name, Description: w.Description, Valid: true, Needs: need})
		}
	}
	return list, err
}

// session is an execution loaded for work, with its lock held.
type session struct {
	*Engine
	exec     *store.Execution
	flow     *workflow.Workflow
	steps    []store.Step
	lock     *lock.Lock
	stepLock *lock.Lock
	wt       gitrepo.Repo
	// stepWT is the copy of a read-only step while it is active. freshCopy
	// says that this attempt starts in a new copy, and reusedCopy whether an
	// existing copy was found. copyWarning is what the copy of the read-only
	// step being run leaves out; it reaches every attempt of the run.
	stepWT       gitrepo.Repo
	freshCopy    bool
	reusedCopy   bool
	copyWarning  string
	copyOutcomes map[string]copyOutcome
	partWarnings []string
	partExcluded []string
	joinErrors   map[string]error
	replacedPart *retiredPart
	started      func(attempt int) // RunOptions.Started, until it is called
	runAccounts  *runAccounts
}

// active returns the folder a step is working in.
func (s *session) active() gitrepo.Repo {
	if s.stepWT.Dir != "" {
		return s.stepWT
	}
	return s.wt
}

// load reads an execution without locking it.
func (e *Engine) load(ctx context.Context, id string) (*session, error) {
	exec, err := e.st.Execution(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fail("execution_not_found", "there is no execution %q", id)
	}
	if err != nil {
		return nil, err
	}
	dir, err := e.worktree(id)
	if err != nil {
		return nil, err
	}
	s := &session{Engine: e, exec: exec, wt: gitrepo.Repo{Dir: dir}}
	return s, s.read(ctx)
}

// openWait covers another command that holds the lock only for a moment.
// With read-only steps the holder may be closing or cleaning a copy, which
// takes longer, unless a writing step is running.
const (
	openWait     = 2 * time.Second
	openManyWait = 30 * time.Second
)

// open is tryOpen with some patience.
func (e *Engine) open(ctx context.Context, id string) (*session, error) {
	var deadline time.Time
	for {
		s, err := e.tryOpen(ctx, id)
		if !isCode(err, "execution_busy") {
			return s, err
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(e.busyWait(ctx, id))
		}
		if time.Now().After(deadline) {
			return s, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// busyWait says how long a command may wait for a busy execution.
func (e *Engine) busyWait(ctx context.Context, id string) time.Duration {
	s, err := e.load(ctx, id)
	if err != nil || !slices.ContainsFunc(s.flow.All(), hasOwnLock) {
		return openWait
	}
	if slices.ContainsFunc(s.steps, func(st store.Step) bool {
		def := s.flow.Step(st.ID)
		return st.Status == running && def != nil && !hasOwnLock(def)
	}) {
		return openWait
	}
	return openManyWait
}

// tryOpen loads an execution for changing it. It takes the execution's lock
// and settles any attempt whose process died.
func (e *Engine) tryOpen(ctx context.Context, id string) (*session, error) {
	if _, err := e.st.Execution(ctx, id); err != nil {
		return e.load(ctx, id)
	}
	l, ok, err := lock.Try(e.runDir(id, "lock"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fail("execution_busy", "execution %s has a step running", id)
	}
	s, err := e.load(ctx, id)
	if err != nil {
		l.Release()
		return nil, err
	}
	s.lock = l
	if err := s.settleInterrupted(ctx); err != nil {
		l.Release()
		return nil, err
	}
	s.settleJoins(ctx)
	return s, nil
}

func (s *session) close() {
	if s.lock != nil {
		s.lock.Release()
		s.lock = nil
	}
}

func (s *session) releaseStepLock() {
	if s.stepLock != nil {
		s.stepLock.Release()
		s.stepLock = nil
	}
}

// lockState takes the execution's lock, waiting as long as needed even when
// ctx was cancelled, and reads the execution and its steps again.
func (s *session) lockState(ctx context.Context) error {
	if s.lock != nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	l, err := lock.Wait(ctx, s.runDir(s.exec.ID, "lock"))
	if err != nil {
		return err
	}
	s.lock = l
	exec, err := s.st.Execution(ctx, s.exec.ID)
	if err != nil {
		s.close()
		return err
	}
	s.exec = exec
	if err := s.read(ctx); err != nil {
		s.close()
		return err
	}
	if err := s.settleInterrupted(ctx); err != nil {
		s.close()
		return err
	}
	s.settleJoins(ctx)
	return nil
}

// processDied is the message of an attempt whose end nobody recorded.
const processDied = "the process running this attempt ended unexpectedly"

// settleInterrupted records as interrupted the attempts left running whose
// process no longer exists. The execution's lock is held. A read-only step is
// alive while its step's lock is held, so it is left alone.
func (s *session) settleInterrupted(ctx context.Context) error {
	for i := range s.steps {
		st := &s.steps[i]
		if st.Status != running {
			continue
		}
		var held *lock.Lock
		if def := s.flow.Step(st.ID); def != nil && hasOwnLock(def) {
			if err := os.MkdirAll(filepath.Dir(s.stepLockPath(st.ID)), 0o700); err != nil {
				return err
			}
			l, ok, err := lock.Try(s.stepLockPath(st.ID))
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			held = l
		}
		err := s.settleStep(ctx, st)
		if held != nil {
			held.Release()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *session) settleStep(ctx context.Context, st *store.Step) error {
	process.KillTagged(s.tag(st.ID, st.Attempt)) // what the agent left behind
	attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
	if err != nil {
		return err
	}
	def := s.flow.Step(st.ID)
	var active bool
	for i := range attempts {
		if attempts[i].Status == running {
			active = true
			s.recoverUsage(ctx, &attempts[i])
		}
	}
	if writer := s.conflictWriter(def); active && writer != nil {
		repo, err := s.stepRepo(writer.ID)
		if err == nil && exists(repo.Dir) {
			if err := s.seeConsolidationFolder(ctx, writer, repo, false); err != nil {
				s.partWarnings = append(s.partWarnings, fmt.Sprintf("could not record the files of interrupted %s: %v", st.ID, err))
			}
		}
	}
	err = s.st.Update(ctx, func(tx *store.Tx) {
		for _, a := range attempts {
			if a.Status == running {
				a.Status, a.Reason = interrupted, interrupted
				a.Message = processDied
				tx.FinishAttempt(s.exec.ID, &a)
			}
		}
		st.Status, st.Reason = failed, interrupted
		tx.SaveStep(s.exec.ID, st)
		detail := map[string]any{"attempt": st.Attempt}
		if def.Consolidator {
			// A runner can die between giving way and recording its next agent.
			// In that case the last agent did not actually have an alternative.
			detail["uses_attempt"] = active || len(attempts) > 0 && attempts[len(attempts)-1].Reason == "agent_failed"
		}
		tx.Event(s.exec.ID, st.ID, "attempt_interrupted", detail)
	})
	return err
}

func (s *session) stepLockPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".lock")
}

func (s *session) stepCancelPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".cancel")
}

// runningSteps lists the steps that have a running process.
func (s *session) runningSteps() []string {
	var list []string
	for _, st := range s.steps {
		if st.Status == running {
			list = append(list, st.ID)
		}
	}
	return list
}

// runningOf lists the running steps that change the project, or the read-only ones.
func (s *session) runningOf(readOnly bool) []string {
	var list []string
	for _, st := range s.steps {
		if st.Status != running {
			continue
		}
		def := s.flow.Step(st.ID)
		if (def != nil && hasOwnFolder(def)) == readOnly {
			list = append(list, st.ID)
		}
	}
	return list
}

func (s *session) runningInSlots() []string {
	return slices.DeleteFunc(s.runningOf(true), func(id string) bool {
		return !usesParallelSlot(s.flow.Step(id))
	})
}

// runningWriting lists the steps that change the project and are running.
func (s *session) runningWriting() []string { return s.runningOf(false) }

// tag marks the processes of one attempt through their environment.
func (s *session) tag(step string, attempt int) string {
	return fmt.Sprintf("HARO_ATTEMPT=%s/%s/%d", s.exec.ID, step, attempt)
}

func (s *session) step(id string) (*store.Step, *workflow.Step, error) {
	for i := range s.steps {
		if s.steps[i].ID == id {
			return &s.steps[i], s.flow.Step(id), nil
		}
	}
	return nil, nil, missingStep(s.exec.ID, id, s.steps, func(st store.Step) (string, string) { return st.ID, st.Reason })
}

// missingStep names the steps of an included workflow, without the ones of
// items that are no longer in a list.
func missingStep[S any](execution, name string, steps []S, of func(S) (id, reason string)) *Error {
	var included []string
	for _, step := range steps {
		if id, reason := of(step); reason != removedFromList && strings.HasPrefix(id, name+".") {
			included = append(included, id)
		}
	}
	if len(included) > 0 {
		return fail("step_not_found", "%s is an included workflow; name one of its steps: %s", name, brief(included)).with("steps", included)
	}
	return fail("step_not_found", "execution %s has no step %q", execution, name)
}

func done(status string) bool { return status == completed || status == skipped }

// blockers returns the steps that must be done before this one and are not: its
// dependencies and, unless it is awaiting close, the steps ordered before it.
func (s *session) blockers(def *workflow.Step) []string {
	deps := def.DependsOn
	if def.Consolidator && len(def.Parts) > 0 {
		deps = slices.DeleteFunc(slices.Clone(deps), func(id string) bool {
			other := s.flow.Step(id)
			return unitOf(other) == unitOf(def) && isPart(other)
		})
	} else if s.conflictWriter(def) != nil {
		// The conflicted writer cannot close until this step runs. Later
		// writers of the same item also wait for that close.
		deps = s.flow.Step(def.Group).DependsOn
	}
	if st, _, err := s.step(def.ID); err != nil || st.Status != awaitingClose || def.Parallel {
		deps = slices.Concat(deps, def.After)
	}
	var list []string
	for _, d := range deps {
		if st, _, err := s.step(d); err != nil || !done(s.stateOf(*st)) {
			list = append(list, d)
		}
	}
	return list
}

// openWriting returns the unfinished step that changes the project, if any.
func (s *session) openWriting() *store.Step {
	i := slices.IndexFunc(s.steps, func(st store.Step) bool {
		if st.Status != running && st.Status != awaitingClose {
			return false
		}
		def := s.flow.Step(st.ID)
		return def != nil && !hasOwnFolder(def)
	})
	if i < 0 {
		return nil
	}
	return &s.steps[i]
}

// closesItself reports whether a step waits to be closed by the process that ran it.
func (s *session) closesItself(st *store.Step) bool {
	def := s.flow.Step(st.ID)
	return st.Status == awaitingClose && def != nil && def.Type == workflow.Command
}

func (s *session) status() string {
	if s.exec.Cancelled {
		return cancelled
	}
	all, worst := true, ""
	for _, st := range s.steps {
		if st.Status == failed {
			worst = shown(st)
			if worst == failed {
				return failed
			}
		}
		all = all && done(s.stateOf(st))
	}
	if worst != "" {
		return worst
	}
	if all {
		return completed
	}
	return running
}

// StepView is the public state of a step.
type StepView struct {
	writingPart   bool
	ID            string             `json:"id"`
	Type          string             `json:"type"`
	Status        string             `json:"status"`
	Reason        string             `json:"reason,omitempty"`
	DependsOn     []string           `json:"depends_on,omitempty"`
	Attempts      int                `json:"attempts"`
	Commit        string             `json:"commit,omitempty"`
	ReadOnly      bool               `json:"read_only,omitempty"`
	Worktree      string             `json:"worktree,omitempty"`
	Uncommitted   []string           `json:"uncommitted_changes,omitempty"`
	Conflicts     []string           `json:"conflicts,omitempty"`
	Consolidation *ConsolidationView `json:"consolidation,omitempty"`
	// Item is the one that a repeated step works on. Items are the ones of a group.
	Item  string     `json:"item,omitempty"`
	Items []ItemView `json:"items,omitempty"`
	// Result is what the agent reported in the latest attempt. It is absent once
	// the step of an item is done: every answer has the status, and there can be
	// many. The report has it.
	Result *store.Result `json:"result,omitempty"`
	Silent *SilenceView  `json:"silent,omitempty"`
}

// StatusView is the public state of an execution.
type StatusView struct {
	startedAt             string
	Time                  *finishTime     `json:"time,omitempty"`
	ID                    string          `json:"execution_id"`
	Workflow              string          `json:"workflow"`
	Status                string          `json:"status"`
	Task                  string          `json:"task,omitempty"`
	Branch                string          `json:"branch"`
	BaseCommit            string          `json:"base_commit"`
	HeadCommit            string          `json:"head_commit"`
	Since                 *workflow.Since `json:"since,omitempty"`
	Worktree              string          `json:"worktree,omitempty"`
	Uncommitted           []string        `json:"uncommitted_changes,omitempty"`
	OutsideCommits        []OutsideCommit `json:"outside_commits,omitempty"`
	EarlierOutsideCommits int             `json:"earlier_outside_commits,omitempty"`
	Steps                 []StepView      `json:"steps"`
	Ready                 []string        `json:"ready"`
	Next                  []string        `json:"next"`
	StillWithoutQuota     []QuotaWarning  `json:"still_without_quota,omitempty"`
	NextNote              string          `json:"-"`
	Warnings              []string        `json:"warnings,omitempty"`
	NotInBranch           []string        `json:"not_in_branch,omitempty"`
}

// strays lists new files that are also new in the user's checkout. Some tools
// write in every folder where an agent starts. If git fails, closing the step
// reports it.
func (s *session) strays(ctx context.Context, repo gitrepo.Repo) []string {
	mine, err := s.repo.Untracked(ctx, nil)
	if err != nil || len(mine) == 0 {
		return nil
	}
	theirs, _ := repo.Untracked(ctx, s.uncommitted())
	return slices.DeleteFunc(theirs, func(p string) bool { return !slices.Contains(mine, p) })
}

// readyEntry is a step that could start now.
type readyEntry struct {
	st  store.Step
	def *workflow.Step
}

// readyEntries returns the steps that could start, and the groups that wait
// for a list that nobody will make. A writing step waits while anything runs or
// while another writing step waits to be closed. A read-only step waits only
// while a writing step runs.
func (s *session) readyEntries(ctx context.Context) (ready []readyEntry, noList []string) {
	for _, st := range s.steps {
		def := s.flow.Step(st.ID)
		if (st.Status != pending && st.Status != failed) || s.transitionBlocker(ctx, &st, def, offerStart, nil) != nil {
			continue
		}
		if def.Type == workflow.Group {
			if len(def.Repeated) == 0 {
				noList = append(noList, st.ID)
			}
			continue
		}
		ready = append(ready, readyEntry{st, def})
	}
	return ready, noList
}

type stepTransition int

const (
	startStep stepTransition = iota
	offerStart
	closeStep
	skipStep
	reopenStep
)

// transitionBlocker is shared by mutations and the commands offered in status.
// The caller handles request-specific options such as feedback and accepted edits.
func (s *session) transitionBlocker(ctx context.Context, st *store.Step, def *workflow.Step, action stepTransition, affected func(string) bool) error {
	if s.exec.Cancelled {
		return s.cancelledError()
	}
	if err := s.joinErrors[st.ID]; err != nil && (action != skipStep || isPart(def)) {
		return err
	}
	switch action {
	case closeStep:
		if st.Status != awaitingClose {
			return fail("invalid_state", "%s is %s; only a step that ran successfully can be completed", st.ID, st.Status)
		}
		if k := s.consolidator(def); activeConsolidation(k) {
			return fail("step_open", "%s must be closed or reopened first", k.ID)
		}
		if writer := s.conflictWriter(def); writer != nil {
			if err := s.joinErrors[writer.ID]; err != nil {
				return err
			}
			return s.partCloseBlocker(s.flow.Step(writer.ID))
		}
		if isPart(def) {
			return s.partCloseBlocker(def)
		}
		return nil
	case reopenStep:
		var blocked []string
		for _, r := range s.steps {
			if r.Status == running && (r.ID == st.ID || affected(r.ID)) {
				blocked = append(blocked, r.ID)
			}
		}
		if len(blocked) > 0 {
			return fail("steps_running", "cannot reopen %s while these steps are running: %s", st.ID, strings.Join(blocked, ", ")).with("steps", blocked)
		}
		if st.Status != completed && st.Status != failed && st.Status != awaitingClose {
			return fail("invalid_state", "%s is %s; only finished steps can be reopened", st.ID, st.Status)
		}
		return nil
	case skipStep:
		if isPart(def) && (st.Status == running || done(st.Status)) {
			return fail("invalid_state", "cannot skip %s while it is %s", st.ID, st.Status)
		}
		return nil
	}
	if s.waitingConsolidation(st, def) {
		return fail("invalid_state", "%s has no conflict to solve", st.ID)
	}
	deps := s.blockers(def)
	if len(def.Parts) > 0 && (def.Type == workflow.Command || def.ReadOnly) {
		k, err := s.pendingRepairForCheck(ctx, def)
		if err != nil {
			return err
		}
		if k != "" && !slices.Contains(deps, k) {
			deps = append(deps, k)
		}
	}
	if len(deps) > 0 {
		return fail("dependencies_pending", "%s depends on unfinished steps: %s", st.ID, strings.Join(deps, ", ")).with("steps", deps)
	}
	if hasOwnLock(def) {
		if st.Status == running {
			names := s.runningSteps()
			return fail("steps_running", "%s is already running: %s", st.ID, strings.Join(names, ", ")).with("steps", names)
		}
		if names := s.runningExclusive(); len(names) > 0 {
			return fail("steps_running", "%s cannot run while another step is running: %s", st.ID, strings.Join(names, ", ")).with("steps", names)
		}
		if other := s.itemWriter(def); other != nil {
			return fail("step_open", "%s must be closed or reopened first", other.ID)
		}
		if action == offerStart && len(def.Parts) == 0 && !hasOwnFolder(def) && len(s.runningWriting()) > 0 {
			return fail("steps_running", "%s must wait for other writers", st.ID)
		}
		if hasOwnFolder(def) {
			return nil
		}
	} else if running := s.runningSteps(); len(running) > 0 {
		return fail("steps_running", "%s cannot run while other steps are running: %s", st.ID, strings.Join(running, ", ")).with("steps", running)
	}
	if open := s.openWriting(); open != nil && open.ID != st.ID {
		return fail("step_open", "%s must be closed or reopened first: all steps share one worktree", open.ID)
	}
	return nil
}

func (s *session) view(ctx context.Context) (*StatusView, error) {
	v := &StatusView{ID: s.exec.ID, startedAt: s.exec.CreatedAt, Workflow: s.exec.Workflow, Status: s.status(), Task: s.exec.Task, Branch: s.exec.Branch,
		BaseCommit: s.exec.BaseCommit, HeadCommit: s.exec.HeadCommit, Since: s.flow.Since, Steps: []StepView{}, Ready: []string{}, Next: []string{}}
	v.Warnings = append(v.Warnings, s.partWarnings...)
	v.NotInBranch = s.partExcluded
	markedConflicts := map[string]bool{}
	retryJoins := map[string]bool{}
	acceptEdits := map[string]string{}
	consolidations := map[string]*ConsolidationView{}
	var events []store.Event
	if slices.ContainsFunc(s.flow.Steps, func(def workflow.Step) bool { return def.Consolidator }) {
		var err error
		events, err = s.st.Events(ctx, s.exec.ID)
		if err != nil {
			return nil, err
		}
	}
	for _, st := range s.steps {
		if err := s.joinErrors[st.ID]; err != nil {
			v.Warnings = append(v.Warnings, err.Error())
		}
		def := s.flow.Step(st.ID)
		step := StepView{ID: st.ID, Type: def.Type, Status: s.stateOf(st), Reason: st.Reason, DependsOn: def.DependsOn, Attempts: st.Attempt, Commit: st.Commit, ReadOnly: def.ReadOnly}
		if step.Status == running && def.Type == workflow.Agent {
			step.Silent = readSilence(s.evidenceDir(st.ID, st.Attempt), time.Now())
		}
		if def.Item != nil {
			step.Item = def.Item.ID
		}
		if isPart(def) {
			step.writingPart = true
			if repo, err := s.stepRepo(st.ID); err == nil && exists(repo.Dir) {
				step.Worktree = repo.Dir
				step.Uncommitted, _ = repo.Changes(ctx, s.uncommitted())
				record, err := s.readPartConflict(st.ID)
				if err != nil {
					return nil, err
				}
				if record != nil {
					markedConflicts[st.ID] = true
					step.Conflicts = record.Files
					if k := s.consolidator(def); k != nil && st.Status == awaitingClose && k.Status != running {
						retry, edited := s.conflictActions(ctx, repo, record)
						retryJoins[k.ID] = retry && !activeConsolidation(k)
						if edited {
							acceptEdits[k.ID] = " --accept-changes"
						}
					}
				}
			}
		}
		if def.Consolidator {
			view, repo, err := s.consolidationStatus(ctx, def, events, &v.Warnings)
			if err != nil {
				return nil, err
			}
			step.Consolidation, consolidations[def.ID] = view, view
			if repo.Dir != "" && exists(repo.Dir) {
				step.Worktree = repo.Dir
				step.Uncommitted, _ = repo.Changes(ctx, s.uncommitted())
			}
		}
		step.Items = s.items(def)
		if st.Status != pending && st.Status != running && st.Attempt > 0 && (def.Item == nil || !done(st.Status)) {
			attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
			if err != nil {
				return nil, err
			}
			step.Result = attempts[len(attempts)-1].Result
		}
		v.Steps = append(v.Steps, step)
	}
	if exists(s.wt.Dir) {
		v.Worktree = s.wt.Dir
		changes, err := s.wt.Changes(ctx, s.uncommitted())
		if err != nil {
			v.Warnings = append(v.Warnings, err.Error())
		}
		v.Uncommitted = changes
		if len(changes) > 0 {
			for _, st := range s.steps {
				if st.Status != awaitingClose {
					continue
				}
				if def := s.flow.Step(st.ID); def != nil && !hasOwnFolder(def) {
					if strays := s.strays(ctx, s.wt); len(strays) > 0 {
						v.Warnings = append(v.Warnings, fmt.Sprintf("%s left new files that are also uncommitted in the user's checkout, so another tool may have created them: %s. If they are not part of the task, add their path to worktree.ignore in .haro/config.yaml before closing", st.ID, brief(strays)))
					}
				}
			}
		}
	}
	outside, earlier, err := s.branchOutsideCommits(ctx)
	if err != nil {
		v.Warnings = append(v.Warnings, fmt.Sprintf("could not list commits made outside Haro: %v", err))
	}
	v.OutsideCommits, v.EarlierOutsideCommits = outside, earlier
	ready, noList := s.readyEntries(ctx)
	free := max(0, s.cfg.MaxParallel-len(s.runningInSlots()))
	for _, r := range ready {
		if c := consolidations[r.st.ID]; c != nil && (c.Used >= c.Allowed || retryJoins[r.st.ID]) {
			continue
		}
		if len(r.def.Parts) > 0 && usesParallelSlot(r.def) && free == 0 {
			continue
		}
		v.Ready = append(v.Ready, r.st.ID)
	}
	id := s.exec.ID
	var quotaSteps []*workflow.Step
	recordRunOffer := func(def *workflow.Step) {
		if def.Consolidator || len(def.Agents) > 0 {
			quotaSteps = append(quotaSteps, def)
		}
	}
	offerRun := func(def *workflow.Step, flags string) {
		v.Next = append(v.Next, fmt.Sprintf("haro step run %s %s%s", id, def.ID, flags))
		recordRunOffer(def)
	}
	switch v.Status {
	case cancelled:
		v.Next = append(v.Next, "haro resume "+id)
	case completed:
		v.Next = append(v.Next, "haro report "+id)
	default:
		var closing, readOnlyStarts []string
		for _, st := range s.steps {
			if st.Status == awaitingClose && s.joinErrors[st.ID] == nil {
				if def := s.flow.Step(st.ID); isPart(def) {
					k := s.consolidator(def)
					if activeConsolidation(k) || len(def.Parts) > 0 && s.transitionBlocker(ctx, &st, def, closeStep, nil) != nil {
						continue
					}
					if st.Reason == joinConflict || markedConflicts[st.ID] {
						if def.Consolidator && markedConflicts[st.ID] && s.partCloseBlocker(def) == nil {
							budget := consolidations[st.ID].consolidationBudget
							v.Next = append(v.Next, s.repairConflictChoices(st.ID, budget)...)
							if budget.canRetry() {
								recordRunOffer(def)
							}
							continue
						}
						if k != nil {
							if retryJoins[k.ID] && s.partCloseBlocker(def) == nil {
								v.Next = append(v.Next, fmt.Sprintf("haro step complete %s %s", id, st.ID))
							} else if c := consolidations[k.ID]; c != nil && c.Used >= c.Allowed {
								choices, err := s.consolidationChoices(ctx, s.flow.Step(k.ID), &st)
								if err != nil {
									return nil, err
								}
								v.Next = append(v.Next, choices...)
							}
							continue
						}
						v.Next = append(v.Next, fmt.Sprintf("haro step reopen %s %s", id, st.ID))
						if joined, err := s.itemHasJoinedCommit(ctx, def); err == nil && !joined {
							v.Next = append(v.Next, fmt.Sprintf("haro step skip %s %s --reason <text>", id, st.ID))
						}
						if markedConflicts[st.ID] && s.partCloseBlocker(def) == nil {
							v.Next = append(v.Next, fmt.Sprintf("haro step complete %s %s --accept-changes", id, st.ID))
						}
						continue
					}
					if s.transitionBlocker(ctx, &st, def, closeStep, nil) != nil {
						continue
					}
				}
				closing = append(closing, st.ID)
				v.Next = append(v.Next, fmt.Sprintf("haro step complete %s %s%s", id, st.ID, acceptEdits[st.ID]))
			}
		}
		var starts []*workflow.Step
		for _, r := range ready {
			if retryJoins[r.st.ID] {
				continue
			}
			if c := consolidations[r.st.ID]; c != nil && c.Used >= c.Allowed {
				if c.Step == "" || s.conflictWriter(r.def) == nil {
					v.Next = append(v.Next, fmt.Sprintf("haro step allow %s %s", id, r.st.ID))
				}
				continue
			}
			detach := ""
			if hasOwnLock(r.def) && r.def.Parallel {
				detach = " --detach"
			}
			detach += acceptEdits[r.st.ID]
			if k := s.consolidationForFailedCheck(r.def, events); k != nil && r.st.Status == failed {
				kd := s.flow.Step(k.ID)
				affected, err := s.reopenAffected(ctx, kd)
				if err != nil {
					return nil, err
				}
				if c := consolidations[k.ID]; c != nil && c.Used < c.Allowed {
					if len(kd.Parts) == 0 || s.transitionBlocker(ctx, k, kd, reopenStep, affected) == nil {
						v.Next = append(v.Next, fmt.Sprintf("haro step reopen %s %s --cascade --feedback <text>", id, k.ID))
					}
				} else {
					v.Next = append(v.Next, fmt.Sprintf("haro step allow %s %s", id, k.ID))
				}
			}
			switch {
			case shown(r.st) == awaitingApproval:
				v.Next = append(v.Next, fmt.Sprintf("haro step allow %s %s", id, r.st.ID))
				if len(r.def.Parts) > 0 && usesParallelSlot(r.def) {
					if free == 0 {
						continue
					}
					free--
				}
				if s.flow.Compare == nil {
					offerRun(r.def, " --feedback <text>"+detach)
				} else {
					offerRun(r.def, "")
				}
			case r.st.Reason == reportedFailure && s.flow.Compare == nil:
				if r.def.Consolidator {
					if free > 0 {
						offerRun(r.def, " --feedback <text>"+detach)
						free--
					}
					continue
				}
				v.Next = append(v.Next, fmt.Sprintf("haro step reopen %s <step to fix> --cascade --feedback <text>", id))
				if len(r.def.Parts) > 0 && usesParallelSlot(r.def) {
					if free == 0 {
						continue
					}
					free--
				}
				offerRun(r.def, " --feedback <text>"+detach)
			case hasOwnLock(r.def):
				if free == 0 && usesParallelSlot(r.def) {
					continue
				}
				if !r.def.ReadOnly && slices.ContainsFunc(starts, func(other *workflow.Step) bool {
					return !other.ReadOnly && (len(r.def.Parts) > 0 || len(other.Parts) > 0) && !workflow.WritersMayOverlap(*r.def, *other)
				}) {
					continue
				}
				offerRun(r.def, " --detach"+acceptEdits[r.st.ID])
				starts = append(starts, r.def)
				if r.st.Reason != reportedFailure { // that one needs a decision first
					readOnlyStarts = append(readOnlyStarts, r.st.ID)
				}
				if usesParallelSlot(r.def) {
					free--
				}
				if s.flow.Compare != nil && r.st.Status == failed {
					v.Next = append(v.Next, fmt.Sprintf("haro step skip %s %s --reason <text>", id, r.st.ID))
				}
			default:
				offerRun(r.def, "")
			}
		}
		if len(readOnlyStarts) > 1 {
			v.NextNote = fmt.Sprintf("start these read-only steps together, each with --detach, and then wait for them: haro step wait %s %s", id, strings.Join(readOnlyStarts, " "))
			if slices.ContainsFunc(readOnlyStarts, func(id string) bool { return !discardsChanges(s.flow.Step(id)) }) {
				v.NextNote = strings.Replace(v.NextNote, "read-only steps", "steps", 1)
			}
		}
		for _, name := range closing {
			if s.flow.Compare == nil {
				st, def, _ := s.step(name)
				if len(def.Parts) > 0 && s.transitionBlocker(ctx, st, def, startStep, nil) != nil {
					continue
				}
				offerRun(def, " --feedback <text>")
			} else {
				v.Next = append(v.Next, fmt.Sprintf("haro step skip %s %s --reason <text>", id, name))
			}
		}
		for _, g := range noList {
			v.Next = append(v.Next, fmt.Sprintf("haro step skip %s %s --reason <text>", id, g))
		}
		running := s.runningSteps()
		if len(running) > 0 {
			v.Next = append(v.Next, fmt.Sprintf("haro step wait %s %s", id, strings.Join(running, " ")))
			for _, r := range running {
				v.Next = append(v.Next, fmt.Sprintf("haro step cancel %s %s", id, r))
			}
		}
	}
	v.StillWithoutQuota, err = s.quotaWarnings(ctx, quotaSteps, events)
	return v, err
}

// Status returns the state of an execution.
func (e *Engine) Status(ctx context.Context, id string) (*StatusView, error) {
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	needsSettle := slices.ContainsFunc(s.steps, func(st store.Step) bool {
		if st.Status == running {
			return true
		}
		return st.Status == awaitingClose && s.closesItself(&st) || isPart(s.flow.Step(st.ID)) && s.hasJoin(st.ID)
	})
	if needsSettle {
		// If the lock is free a process died: settle it before reporting. The
		// lock is not held while composing the answer.
		if locked, err := e.tryOpen(ctx, id); err == nil {
			locked.close()
			s = locked
		} else if !isCode(err, "execution_busy") {
			return nil, err
		} else {
			for i := range s.steps {
				if s.steps[i].Status == awaitingClose && s.closesItself(&s.steps[i]) {
					s.steps[i].Status = running // a command is being closed
				}
			}
		}
	}
	return s.view(ctx)
}

func isCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// ExecutionSummary is one entry of the execution list.
type ExecutionSummary struct {
	ID        string `json:"execution_id"`
	Workflow  string `json:"workflow"`
	Status    string `json:"status"`
	Branch    string `json:"branch"`
	CreatedAt string `json:"created_at"`
}

// Executions lists every execution, newest first.
func (e *Engine) Executions(ctx context.Context) ([]ExecutionSummary, error) {
	all, err := e.st.Executions(ctx)
	if err != nil {
		return nil, err
	}
	list := []ExecutionSummary{}
	for _, x := range all {
		s, err := e.load(ctx, x.ID)
		if err != nil {
			return nil, err
		}
		list = append(list, ExecutionSummary{x.ID, x.Workflow, s.status(), x.Branch, x.CreatedAt})
	}
	return list, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Skip marks pending work as not needed.
func (e *Engine) Skip(ctx context.Context, id, step, reason string) (*StatusView, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, fail("reason_required", "skipping a step needs a reason")
	}
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	st, def, err := s.step(step)
	if err != nil {
		return nil, err
	}
	if len(def.Repeated) > 0 {
		return nil, groupError(def)
	}
	if s.waitingConsolidation(st, def) {
		return nil, fail("invalid_state", "%s has no conflict to solve", step)
	}
	skippedConsolidator := ""
	if writer := s.conflictWriter(def); writer != nil && st.Status != running {
		skippedConsolidator = st.ID
		st, def, err = s.work(writer.ID)
		if err != nil {
			return nil, err
		}
	}
	if err := s.transitionBlocker(ctx, st, def, skipStep, nil); err != nil {
		return nil, err
	}
	if s.flow.Compare != nil && (isCompareCandidate(def) || isCompareCheck(def)) && judgesActive(s.flow, s.steps) {
		return nil, fail("invalid_state", "cannot skip %s while a judge step is running, awaiting close or completed; skip the judge steps first", step)
	}
	reported := st.Status == failed && (st.Reason == reportedFailure || st.Reason == accessNeeded || st.Reason == folderMissing) || st.Reason == accessDecided
	if !isPart(def) && discardsChanges(def) {
		if s.flow.Compare != nil {
			if st.Status == running || st.Status == skipped {
				return nil, fail("invalid_state", "%s is %s; only a pending or finished step can be skipped", step, st.Status)
			}
		} else if st.Status != pending && st.Status != failed {
			return nil, fail("invalid_state", "only a pending read-only step, or one that failed or was cancelled, can be skipped; %s is %s", step, st.Status)
		}
	} else if !isPart(def) && !reported && (st.Status != pending || st.Attempt > 0) {
		return nil, fail("invalid_state", "only a step that never ran, or whose agent reported a failure or needs access, can be skipped; %s is %s with %d attempts", step, st.Status, st.Attempt)
	}
	var checkSteps []*store.Step
	var optionalConsolidation *store.Step
	var optionalDecision store.Step
	if isPart(def) && !def.Consolidator {
		if skippedConsolidator == "" && !exists(s.partConflictPath(st.ID)) && s.childHasClosedWriter(def) {
			optionalConsolidation = s.consolidator(def)
			if k := optionalConsolidation; k != nil {
				events, err := s.st.Events(ctx, id)
				if err != nil {
					return nil, err
				}
				next := *st
				next.Status = skipped
				facts, err := s.consolidationFacts(events, s.flow.Step(k.ID), map[string]store.Step{st.ID: next}, "", nil, repairRequested(events, k.ID))
				if err != nil {
					return nil, err
				}
				// Skipping this writer cannot remove another writer's conflict or repair.
				optionalDecision = decideConsolidation(*k, facts, facts.conflict != "" || facts.repair.Writer != "")
			}
		} else {
			joined, err := s.itemHasJoinedCommit(ctx, def)
			if err != nil {
				return nil, err
			}
			if joined {
				unit := unitOf(def)
				if len(def.Parts) == 0 || unit.item != "" {
					return nil, fail("invalid_state", "item %s already has a commit on the branch; run %s so its work is checked", unit.item, step)
				}
				return nil, fail("invalid_state", "included workflow %s already has a commit on the branch; run %s so its work is checked", unit.name, step)
			}
			checkSteps, err = s.unitOmission(st, def, skippedConsolidator)
			if err != nil {
				return nil, err
			}
		}
	}
	if s.flow.Compare != nil {
		for i := range s.steps {
			chk := &s.steps[i]
			chkDef := s.flow.Step(chk.ID)
			if chkDef != nil && isCompareCheck(chkDef) && chkDef.Compare.Candidate == step {
				if chk.Status == running {
					return nil, fail("steps_running", "cannot skip %s while its check %s is running", step, chk.ID).with("steps", []string{chk.ID})
				}
				checkSteps = append(checkSteps, chk)
			}
		}
	}
	if discardsChanges(def) {
		repo, err := s.stepRepo(step)
		if err != nil {
			return nil, err
		}
		if exists(repo.Dir) {
			s.stepWT = repo
			if st.Attempt > 0 {
				if err := s.clearProduced(def.Produces, filepath.Join(s.evidenceDir(step, st.Attempt), "produced")); err != nil {
					return nil, err
				}
			}
			discarded, keep := s.saveCopyChanges(ctx, step, st.Attempt, repo)
			s.rememberCopy(step, discarded, keep)
			s.stepWT = gitrepo.Repo{}
		}
	} else if !isPart(def) && reported && exists(s.wt.Dir) {
		changes, err := s.wt.Changes(ctx, s.uncommitted())
		if err != nil {
			return nil, err
		}
		if len(changes) > 0 {
			return nil, fail("unclosed_changes", "%s cannot be skipped because there are uncommitted changes: %s. Discard them in the worktree first",
				step, brief(changes)).with("changes", changes).with("worktree", s.wt.Dir)
		}
		// Its files are not artifacts, but they explain the failure.
		if err := s.clearProduced(def.Produces, filepath.Join(s.evidenceDir(step, st.Attempt), "produced")); err != nil {
			return nil, err
		}
	}
	wasStatus, wasReason := st.Status, st.Reason
	var autoJudges []*store.Step
	if s.flow.Compare != nil && compareHasJudge(s.flow) && (isCompareCandidate(def) || isCompareCheck(def)) {
		overrides := map[string]string{step: skipped}
		for _, chk := range checkSteps {
			overrides[chk.ID] = skipped
		}
		if s.compareViableCount(overrides) < 2 {
			for i := range s.steps {
				jd := s.flow.Step(s.steps[i].ID)
				if isCompareJudge(jd) && !done(s.steps[i].Status) {
					autoJudges = append(autoJudges, &s.steps[i])
				}
			}
		}
	}
	if def.Consolidator {
		*st = decideConsolidation(*st, consolidationFacts{omitted: reason}, false)
	} else {
		st.Status, st.Reason = skipped, reason
	}
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(id, st)
		detail := map[string]any{"reason": reason}
		if s.flow.Compare != nil {
			detail["was_status"], detail["was_reason"] = wasStatus, wasReason
		}
		tx.Event(id, st.ID, "step_skipped", detail)
		if optionalConsolidation != nil {
			if optionalDecision.Status == skipped && optionalConsolidation.Status != skipped {
				tx.Event(id, optionalDecision.ID, "step_skipped", map[string]any{"reason": optionalDecision.Reason})
			}
			tx.SaveStep(id, &optionalDecision)
		}
		for _, chk := range checkSteps {
			if chk.Status == skipped {
				continue
			}
			prevStatus, prevReason := chk.Status, chk.Reason
			chk.Status, chk.Reason = skipped, "the candidate "+step+" was skipped"
			if isPart(def) {
				unit := unitOf(def)
				chk.Reason = "the part " + unit.item + " was left out"
				if unit.item == "" {
					chk.Reason = "the included workflow " + unit.name + " was left out"
				}
			}
			if chk.ID == skippedConsolidator {
				chk.Reason = reason
			}
			if s.flow.Step(chk.ID).Consolidator {
				*chk = decideConsolidation(*chk, consolidationFacts{omitted: chk.Reason}, false)
			}
			tx.SaveStep(id, chk)
			detail := map[string]any{"reason": chk.Reason, "candidate": step}
			if s.flow.Compare != nil {
				detail["was_status"], detail["was_reason"] = prevStatus, prevReason
			}
			tx.Event(id, chk.ID, "step_skipped", detail)
		}
		for i := range s.steps { // the last list it made is still the good one
			if d := &s.steps[i]; d.Status == pending && d.Reason == wasClosed && s.listMaker(d.ID) == step {
				d.Status, d.Reason = completed, ""
				tx.SaveStep(id, d)
			}
		}
		for _, jd := range autoJudges {
			prevStatus, prevReason := jd.Status, jd.Reason
			jd.Status, jd.Reason = skipped, "fewer than two results left"
			tx.SaveStep(id, jd)
			tx.Event(id, jd.ID, "step_skipped", map[string]any{"reason": jd.Reason, "was_status": prevStatus, "was_reason": prevReason})
		}
	}); err != nil {
		return nil, err
	}
	if optionalConsolidation != nil {
		*optionalConsolidation = optionalDecision
	}
	return s.finish(ctx)
}

func (s *session) unitOmission(st *store.Step, def *workflow.Step, consolidator string) ([]*store.Step, error) {
	unit := unitOf(def)
	var steps []*store.Step
	for i := range s.steps {
		other := &s.steps[i]
		otherDef := s.flow.Step(other.ID)
		if other.ID == st.ID || !unit.contains(otherDef) {
			continue
		}
		if other.ID != consolidator && (other.Status == running || other.Status == awaitingClose) {
			return nil, fail("step_open", "%s must be closed or reopened first", other.ID)
		}
		if !done(other.Status) {
			steps = append(steps, other)
		}
	}
	return steps, nil
}

// ReopenView is the result of reopening a step.
type ReopenView struct {
	Reopened string      `json:"reopened"`
	Reset    []string    `json:"reset"`
	State    *StatusView `json:"execution"`
}

func (s *session) reopenAffected(ctx context.Context, def *workflow.Step) (func(string) bool, error) {
	var checks map[string]bool
	if def.Consolidator && len(def.Parts) > 0 && s.conflictWriter(def) == nil {
		events, err := s.st.Events(ctx, s.exec.ID)
		if err != nil {
			return nil, err
		}
		repair := repairRequested(events, def.ID)
		if repair.Writer == "" {
			repair, err = s.lastConsolidatedWriter(events, def)
			if err != nil {
				return nil, err
			}
		}
		checks = s.includedRepairChecks(def, repair.Writer)
	}
	return func(other string) bool { return s.flow.Ancestors(other)[def.ID] || checks[other] }, nil
}

// Reopen returns closed work to pending, with feedback for the next attempt.
// Commits already made stay in the branch.
func (e *Engine) Reopen(ctx context.Context, id, step, feedback string, cascade bool) (*ReopenView, error) {
	if strings.TrimSpace(feedback) == "" {
		// A join conflict already explains why the part must be written again.
		s, err := e.load(ctx, id)
		if err != nil {
			return nil, fail("feedback_required", "reopening a step needs feedback for the next attempt")
		}
		st, def, err := s.step(step)
		if err != nil || !isPart(def) || st.Reason != joinConflict && !s.hasJoin(step) && !exists(s.partConflictPath(step)) {
			return nil, fail("feedback_required", "reopening a step needs feedback for the next attempt")
		}
	}
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if s.flow.Compare != nil {
		return nil, fail("invalid_state", "a comparison cannot be reopened; repeat a failed step or skip it")
	}
	st, def, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	if strings.TrimSpace(feedback) == "" && st.Reason != joinConflict && (!isPart(def) || !exists(s.partConflictPath(step))) {
		return nil, fail("feedback_required", "reopening a step needs feedback for the next attempt")
	}
	affected, err := s.reopenAffected(ctx, def)
	if err != nil {
		return nil, err
	}
	if err := s.transitionBlocker(ctx, st, def, reopenStep, affected); err != nil {
		return nil, err
	}
	if err := s.checkConsolidationBudget(ctx, def); err != nil {
		return nil, err
	}
	view := &ReopenView{Reopened: step, Reset: []string{}}
	// Stale ones have a session that knows the old work, or were closed before
	// something else than their list changed.
	var reset, stale []*store.Step
	projected := map[string]store.Step{}
	next := *st
	next.Status, next.Reason, next.Feedback = pending, "", feedback
	projected[step] = next
	for i := range s.steps {
		d := &s.steps[i]
		if s.flow.Step(d.ID).Consolidator {
			continue
		}
		if affected(d.ID) && d.Status != pending && d.Status != skipped {
			reset = append(reset, d)
			view.Reset = append(view.Reset, d.ID)
			next := *d
			next.Status, next.Reason = pending, ""
			if d.Status == completed && s.remakesList(step, d.ID) {
				next.Reason = wasClosed
			}
			projected[d.ID] = next
		} else if affected(d.ID) && d.Status == pending && (d.Reason == accessDecided || d.Reason == wasClosed && !s.remakesList(step, d.ID)) {
			stale = append(stale, d)
		}
	}
	var consolidations []store.Step
	var request consolidationRepair
	var reopenReason string
	var events []store.Event
	for _, k := range s.steps {
		kd := s.flow.Step(k.ID)
		if !kd.Consolidator || k.ID != step && !s.flow.Ancestors(k.ID)[step] || k.Reason == removedFromList {
			continue
		}
		if events == nil {
			events, err = s.st.Events(ctx, id)
			if err != nil {
				return nil, err
			}
		}
		repair := repairRequested(events, k.ID)
		before, err := s.consolidationFacts(events, kd, nil, "", nil, repair)
		if err != nil {
			return nil, err
		}
		if k.ID == step && before.conflict == "" {
			repair = before.repair
			if repair.Writer == "" {
				repair, err = s.lastConsolidatedWriter(events, kd)
				if err != nil {
					return nil, err
				}
			}
			repair.Feedback = feedback
			request = repair
		}
		after, err := s.consolidationFacts(events, kd, projected, "", nil, repair)
		if err != nil {
			return nil, err
		}
		if k.ID == step && after.conflict != "" {
			after.conflictFeedback = feedback
		}
		if k.ID != step && before.conflict == after.conflict && before.repair == after.repair &&
			(before.repair.Writer != "" || before == after || s.remakesList(step, k.ID) && before.conflict == "") {
			continue
		}
		decided := decideConsolidation(k, after, false)
		if k.ID != step && before.conflict == after.conflict && before.repair == after.repair &&
			decided.Status == k.Status && decided.Reason == k.Reason && decided.Feedback == k.Feedback {
			continue
		}
		if k.ID == step {
			reopenReason = decided.Reason
			projected[step] = decided
		} else if k.Status == completed || k.Status == failed || k.Status == awaitingClose {
			view.Reset = append(view.Reset, k.ID)
		}
		consolidations = append(consolidations, decided)
	}
	if len(view.Reset) > 0 && !cascade {
		return nil, fail("cascade_required", "reopening %s also resets %s; repeat with --cascade to accept",
			step, strings.Join(view.Reset, ", ")).with("affected", view.Reset)
	}
	if isPart(def) && (st.Status == completed || st.Reason == joinConflict || exists(s.partConflictPath(step))) {
		if err := s.leavePart(ctx, st, true); err != nil {
			return nil, fail("patch_failed", "%v", err)
		}
		if err := s.retirePart(st); err != nil {
			return nil, err
		}
		if err := s.clearPartConflict(ctx, step); err != nil {
			return nil, err
		}
		_ = os.Remove(s.copyMarker(step))
		_ = os.Remove(s.partCopiedPath(step))
	}
	for _, d := range reset {
		if isPart(s.flow.Step(d.ID)) {
			if err := s.retirePart(d); err != nil {
				return nil, err
			}
		}
	}
	for _, k := range consolidations {
		old, _, _ := s.step(k.ID)
		if err := s.retirePart(old); err != nil {
			return nil, err
		}
	}
	err = s.st.Update(ctx, func(tx *store.Tx) {
		*st = projected[step]
		tx.SaveStep(id, st)
		detail := map[string]any{"feedback": feedback, "reset": view.Reset}
		if def.Consolidator {
			detail["reason"] = reopenReason
			detail["writer"], detail["writer_attempt"] = request.Writer, request.Attempt
		}
		tx.Event(id, step, "step_reopened", detail)
		for _, k := range consolidations {
			if k.ID != step {
				old, _, _ := s.step(k.ID)
				*old = k
				tx.SaveStep(id, old)
				tx.Event(id, k.ID, "step_reset", map[string]any{"because_of": step})
			}
		}
		for _, d := range stale {
			d.Reason = ""
			tx.SaveStep(id, d)
		}
		for _, d := range reset {
			*d = projected[d.ID]
			tx.SaveStep(id, d)
			tx.Event(id, d.ID, "step_reset", map[string]any{"because_of": step})
		}
	})
	if err != nil {
		return nil, err
	}
	view.State, err = s.view(ctx)
	return view, err
}

func (s *session) cancelledError() *Error {
	return fail("execution_cancelled", "execution %s is cancelled; run 'haro resume %s' to continue it", s.exec.ID, s.exec.ID)
}

// cancelWait bounds how long a cancellation waits for the process to stop.
const cancelWait = 20 * time.Second

// askCancel writes the request to stop that the named step reads: its own file
// for a read-only step, the execution's file for a writing step.
func (e *Engine) askCancel(id, step string, readOnly bool) error {
	if readOnly {
		dir := e.runDir(id, "steps")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, step+".cancel"), nil, 0o600)
	}
	return os.WriteFile(e.runDir(id, "cancel"), nil, 0o600)
}

func (e *Engine) askCancelSteps(flow *workflow.Workflow, id string, steps []string) error {
	asked := false
	for _, step := range steps {
		def := flow.Step(step)
		readOnly := def != nil && hasOwnLock(def)
		if !readOnly && asked {
			continue
		}
		if err := e.askCancel(id, step, readOnly); err != nil {
			return err
		}
		if !readOnly {
			asked = true
		}
	}
	return nil
}

// stopStep asks one step to stop and returns the session with the lock held
// once it is no longer running. A read-only step holds no execution lock while
// it works, so its own cancel file reaches only it.
func (e *Engine) stopStep(ctx context.Context, id, step string, readOnly bool) (*session, error) {
	for deadline := time.Now().Add(cancelWait); ; {
		s, err := e.tryOpen(ctx, id)
		if err == nil {
			fresh, _, stepErr := s.work(step)
			if stepErr != nil {
				s.close()
				return nil, stepErr
			}
			if fresh.Status != running {
				return s, nil
			}
			s.close()
			if err := e.askCancel(id, step, readOnly); err != nil {
				return nil, err
			}
		} else if isCode(err, "execution_busy") {
			if err := e.askCancel(id, step, readOnly); err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fail("still_running", "the running step %s did not stop in %s", step, cancelWait).with("steps", []string{step})
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stopAll asks every running step to stop. It returns the session with the lock
// held only when none is running, so an execution cannot start a step between
// this check and being marked cancelled.
func (e *Engine) stopAll(ctx context.Context, id string) (*session, error) {
	var running []string
	for deadline := time.Now().Add(cancelWait); ; {
		s, err := e.tryOpen(ctx, id)
		if err == nil {
			steps := s.runningSteps()
			if len(steps) == 0 {
				return s, nil
			}
			running = steps
			flow := s.flow
			s.close()
			if err := e.askCancelSteps(flow, id, steps); err != nil {
				return nil, err
			}
		} else if isCode(err, "execution_busy") {
			if loaded, loadErr := e.load(ctx, id); loadErr == nil {
				steps := loaded.runningSteps()
				if len(steps) > 0 {
					running = steps
					if err := e.askCancelSteps(loaded.flow, id, steps); err != nil {
						return nil, err
					}
				} else if err := e.askCancel(id, "setup", false); err != nil {
					return nil, err
				}
			} else if err := e.askCancel(id, "setup", false); err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
		if time.Now().After(deadline) {
			if len(running) == 0 {
				running = []string{"?"}
			}
			return nil, fail("still_running", "the running steps did not stop in %s: %s", cancelWait, strings.Join(running, ", ")).with("steps", running)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// CancelView is the state of an execution after a cancellation.
type CancelView struct {
	*StatusView
	Usage *UsageSummary `json:"usage,omitempty"`
}

// ran returns the steps that were running in an earlier state, or that started
// an attempt since then.
func (s *session) ran(before []store.Step) []string {
	var list []string
	for _, st := range before {
		// A list closed since then may have moved the others.
		if now, _, err := s.step(st.ID); st.Status == running || err == nil && now.Attempt > st.Attempt {
			list = append(list, st.ID)
		}
	}
	return list
}

// CancelStep stops a running step. Its work stays in the worktree.
func (e *Engine) CancelStep(ctx context.Context, id, step string) (*CancelView, error) {
	v, err := e.cancelStep(ctx, id, step)
	if err == nil {
		e.addQuota(ctx, v.Usage)
	}
	return v, err
}

func (e *Engine) cancelStep(ctx context.Context, id, step string) (*CancelView, error) {
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	before := s.steps
	st, def, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if st.Status != running {
		// A step being prepared is not running yet, but holds the lock.
		notRunning := fail("invalid_state", "%s is %s, not running", step, st.Status)
		if slices.ContainsFunc(s.steps, func(st store.Step) bool { return st.Status == running || st.Status == awaitingClose }) {
			return nil, notRunning
		}
		idle, err := e.tryOpen(ctx, id)
		if err == nil {
			idle.close()
			return nil, notRunning
		}
		if !isCode(err, "execution_busy") {
			return nil, err
		}
		if preparing, _ := statefile.Read(e.runDir(id, "preparing")); string(preparing) != step {
			return nil, notRunning
		}
	}
	if s, err = e.stopStep(ctx, id, step, hasOwnLock(def)); err != nil {
		return nil, err
	}
	defer s.close()
	v := &CancelView{}
	if v.StatusView, err = s.view(ctx); err == nil && slices.Contains(s.ran(before), step) {
		v.Usage, err = s.stepUsage(ctx, v.StatusView, step)
	}
	return v, err
}

// Cancel stops an execution. Nothing is discarded and it can be resumed.
func (e *Engine) Cancel(ctx context.Context, id string) (*CancelView, error) {
	v, err := e.cancel(ctx, id)
	if err == nil {
		e.addQuota(ctx, v.Usage)
	}
	return v, err
}

func (e *Engine) cancel(ctx context.Context, id string) (*CancelView, error) {
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	before := s.steps
	if s, err = e.stopAll(ctx, id); err != nil {
		return nil, err
	}
	defer s.close()
	if status := s.status(); status == completed || status == cancelled {
		return nil, fail("invalid_state", "execution %s is already %s", id, status)
	}
	s.exec.Cancelled = true
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveExecution(s.exec)
		tx.Event(id, "", "execution_cancelled", nil)
	}); err != nil {
		return nil, err
	}
	v := &CancelView{}
	if v.StatusView, err = s.view(ctx); err == nil {
		v.Usage, err = s.stepsUsage(ctx, v.StatusView, s.ran(before)...)
	}
	return v, err
}

// Resume makes an execution ready to continue after an interruption or a
// cancellation, restoring its worktree if it is gone.
func (e *Engine) Resume(ctx context.Context, id string) (*StatusView, error) {
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if s.exec.Cancelled {
		s.exec.Cancelled = false
		if err := s.st.Update(ctx, func(tx *store.Tx) {
			tx.SaveExecution(s.exec)
			tx.Event(id, "", "execution_resumed", nil)
		}); err != nil {
			return nil, err
		}
	}
	if s.status() == completed {
		return s.finish(ctx) // retries a cleanup that was cut short
	}
	if len(s.runningSteps()) > 0 {
		return s.view(ctx) // prepare nothing while steps are running
	}
	if s.flow.Compare != nil {
		return s.view(ctx)
	}
	watched, stop := s.watchCancel(ctx)
	defer stop()
	if err := s.ensureWorktree(watched, "setup", 0); err != nil {
		return nil, err
	}
	return s.view(ctx)
}
