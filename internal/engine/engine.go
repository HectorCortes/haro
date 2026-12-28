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
}

func (e *Error) Error() string { return e.Message }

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
	root, err := gitrepo.Root(ctx, dir)
	if err != nil {
		return nil, fail("not_a_repository", "Haro needs a git repository: %v", err)
	}
	// Inside an execution's worktree the project is the one that owns it.
	if root, err = checkoutOf(root); err != nil {
		return nil, err
	}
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
		if err := a.Check(agent.Invocation{Agent: h.Agent, Allow: h.Allow, Git: h.Git}); err != nil {
			return nil, fail("invalid_config", ".haro/config.yaml: harnesses.%s: %v", name, err)
		}
	}
	e := &Engine{root: root, cfg: cfg, repo: gitrepo.Repo{Dir: root}, agents: agents}
	if err := os.MkdirAll(e.state("runs"), 0o700); err != nil {
		return nil, err
	}
	// State is private to this checkout, whatever the project ignores.
	if err := os.WriteFile(e.state(".gitignore"), []byte("*\n"), 0o600); err != nil {
		return nil, err
	}
	// Creating the database is not safe from several processes at once.
	l, err := lock.Wait(ctx, e.state("open.lock"))
	if err != nil {
		return nil, err
	}
	defer l.Release()
	if e.st, err = store.Open(ctx, e.state("haro.db")); err != nil {
		return nil, err
	}
	return e, nil
}

// Close releases the engine's resources.
func (e *Engine) Close() { e.st.Close() }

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
		return nil, fail("invalid_workflow", "workflow %s: %v", name, err)
	}
	return w, nil
}

// WorkflowSummary is one entry of the workflow list.
type WorkflowSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Valid       bool   `json:"valid"`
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
			list = append(list, WorkflowSummary{Name: name, Description: w.Description, Valid: true})
		}
	}
	return list, err
}

// session is an execution loaded for work, with its lock held.
type session struct {
	*Engine
	exec  *store.Execution
	flow  *workflow.Workflow
	steps []store.Step
	lock  *lock.Lock
	wt    gitrepo.Repo
	// stepWT is the copy of a read-only step while it is active. freshCopy
	// says that this attempt starts in a new copy, and reusedCopy whether an
	// existing copy was found.
	stepWT       gitrepo.Repo
	freshCopy    bool
	reusedCopy   bool
	copyOutcomes map[string]copyOutcome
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
const openWait = 2 * time.Second

// open is tryOpen with some patience.
func (e *Engine) open(ctx context.Context, id string) (*session, error) {
	for deadline := time.Now().Add(openWait); ; {
		s, err := e.tryOpen(ctx, id)
		if !isCode(err, "execution_busy") || time.Now().After(deadline) {
			return s, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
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
	return s, nil
}

func (s *session) close() { s.lock.Release() }

// processDied is the message of an attempt whose end nobody recorded.
const processDied = "the process running this attempt ended unexpectedly"

// settleInterrupted records as interrupted the attempts left running. The
// lock is held, so their process no longer exists.
func (s *session) settleInterrupted(ctx context.Context) error {
	for i := range s.steps {
		st := &s.steps[i]
		if st.Status != running {
			continue
		}
		process.KillTagged(s.tag(st.ID, st.Attempt)) // what the agent left behind
		attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
		if err != nil {
			return err
		}
		for i := range attempts {
			if attempts[i].Status == running {
				s.recoverUsage(&attempts[i])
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
			tx.Event(s.exec.ID, st.ID, "attempt_interrupted", map[string]any{"attempt": st.Attempt})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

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
	return nil, nil, fail("step_not_found", "execution %s has no step %q", s.exec.ID, id)
}

func done(status string) bool { return status == completed || status == skipped }

// blockers returns the steps that must be done before this one and are not: its
// dependencies and, to start an item, the ones of earlier items.
func (s *session) blockers(def *workflow.Step) []string {
	var list []string
	for _, d := range slices.Concat(def.DependsOn, def.After) {
		if st, _, err := s.step(d); err != nil || !done(s.stateOf(*st)) {
			list = append(list, d)
		}
	}
	return list
}

// openStep returns the step whose work is not closed yet, if any. Only one
// can be open because all steps share the worktree.
func (s *session) openStep() *store.Step {
	i := slices.IndexFunc(s.steps, func(st store.Step) bool { return st.Status == running || st.Status == awaitingClose })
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
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Status    string   `json:"status"`
	Reason    string   `json:"reason,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
	Attempts  int      `json:"attempts"`
	Commit    string   `json:"commit,omitempty"`
	ReadOnly  bool     `json:"read_only,omitempty"`
	// Item is the one that a repeated step works on. Items are the ones of a group.
	Item  string     `json:"item,omitempty"`
	Items []ItemView `json:"items,omitempty"`
	// Result is what the agent reported in the latest attempt. It is absent once
	// the step of an item is done: every answer has the status, and there can be
	// many. The report has it.
	Result *store.Result `json:"result,omitempty"`
}

// StatusView is the public state of an execution.
type StatusView struct {
	ID          string     `json:"execution_id"`
	Workflow    string     `json:"workflow"`
	Status      string     `json:"status"`
	Task        string     `json:"task,omitempty"`
	Branch      string     `json:"branch"`
	BaseCommit  string     `json:"base_commit"`
	HeadCommit  string     `json:"head_commit"`
	Worktree    string     `json:"worktree,omitempty"`
	Uncommitted []string   `json:"uncommitted_changes,omitempty"`
	Steps       []StepView `json:"steps"`
	Ready       []string   `json:"ready"`
	Next        []string   `json:"next"`
	Warnings    []string   `json:"warnings,omitempty"`
}

// strays lists new files that are also new in the user's checkout. Some tools
// write in every folder where an agent starts. If git fails, closing the step
// reports it.
func (s *session) strays(ctx context.Context) []string {
	mine, err := s.repo.Untracked(ctx, nil)
	if err != nil || len(mine) == 0 {
		return nil
	}
	theirs, _ := s.wt.Untracked(ctx, s.uncommitted())
	return slices.DeleteFunc(theirs, func(p string) bool { return !slices.Contains(mine, p) })
}

func (s *session) view(ctx context.Context) (*StatusView, error) {
	v := &StatusView{ID: s.exec.ID, Workflow: s.exec.Workflow, Status: s.status(), Task: s.exec.Task, Branch: s.exec.Branch,
		BaseCommit: s.exec.BaseCommit, HeadCommit: s.exec.HeadCommit, Steps: []StepView{}, Ready: []string{}, Next: []string{}}
	open := s.openStep()
	var noList []string // groups that only wait for a list that nobody will make
	for _, st := range s.steps {
		def := s.flow.Step(st.ID)
		step := StepView{ID: st.ID, Type: def.Type, Status: s.stateOf(st), Reason: st.Reason, DependsOn: def.DependsOn, Attempts: st.Attempt, Commit: st.Commit, ReadOnly: def.ReadOnly}
		if def.Item != nil {
			step.Item = def.Item.ID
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
		if open == nil && !s.exec.Cancelled && (st.Status == pending || st.Status == failed) && len(s.blockers(def)) == 0 {
			if def.Type != workflow.Group {
				v.Ready = append(v.Ready, st.ID)
			} else if len(def.Repeated) == 0 {
				noList = append(noList, st.ID)
			}
		}
	}
	if exists(s.wt.Dir) {
		v.Worktree = s.wt.Dir
		changes, err := s.wt.Changes(ctx, s.uncommitted())
		if err != nil {
			v.Warnings = append(v.Warnings, err.Error())
		}
		v.Uncommitted = changes
		if open != nil && open.Status == awaitingClose && len(changes) > 0 {
			if strays := s.strays(ctx); len(strays) > 0 {
				v.Warnings = append(v.Warnings, fmt.Sprintf("%s left new files that are also uncommitted in the user's checkout, so another tool may have created them: %s. If they are not part of the task, add their path to worktree.ignore in .haro/config.yaml before closing", open.ID, brief(strays)))
			}
		}
	}
	id := s.exec.ID
	switch {
	case v.Status == cancelled:
		v.Next = append(v.Next, "haro resume "+id)
	case v.Status == completed:
		v.Next = append(v.Next, "haro report "+id)
	case open != nil && open.Status == running:
		v.Next = append(v.Next, fmt.Sprintf("haro step wait %s %s", id, open.ID), fmt.Sprintf("haro step cancel %s %s", id, open.ID))
	case open != nil:
		v.Next = append(v.Next, fmt.Sprintf("haro step complete %s %s", id, open.ID),
			fmt.Sprintf("haro step run %s %s --feedback <text>", id, open.ID))
	default:
		for _, r := range v.Ready {
			st, _, err := s.step(r)
			if err == nil && shown(*st) == awaitingApproval {
				v.Next = append(v.Next, fmt.Sprintf("haro step allow %s %s", id, r), fmt.Sprintf("haro step run %s %s --feedback <text>", id, r))
				continue
			}
			if err == nil && st.Reason == reportedFailure {
				v.Next = append(v.Next, fmt.Sprintf("haro step reopen %s <step to fix> --cascade --feedback <text>", id),
					fmt.Sprintf("haro step run %s %s --feedback <text>", id, r))
				continue
			}
			v.Next = append(v.Next, fmt.Sprintf("haro step run %s %s", id, r))
		}
		for _, g := range noList {
			v.Next = append(v.Next, fmt.Sprintf("haro step skip %s %s --reason <text>", id, g))
		}
	}
	return v, nil
}

// Status returns the state of an execution.
func (e *Engine) Status(ctx context.Context, id string) (*StatusView, error) {
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if open := s.openStep(); open != nil && (open.Status == running || s.closesItself(open)) {
		// If the lock is free the process died: settle it before reporting.
		if locked, err := e.tryOpen(ctx, id); err == nil {
			defer locked.close()
			s = locked
		} else if !isCode(err, "execution_busy") {
			return nil, err
		} else {
			open.Status = running // a command is being closed: nobody has to do it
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
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	reported := st.Status == failed && (st.Reason == reportedFailure || st.Reason == accessNeeded) || st.Reason == accessDecided
	if def.ReadOnly {
		if st.Status != pending && st.Status != failed {
			return nil, fail("invalid_state", "only a pending read-only step, or one that failed or was cancelled, can be skipped; %s is %s", step, st.Status)
		}
	} else if !reported && (st.Status != pending || st.Attempt > 0) {
		return nil, fail("invalid_state", "only a step that never ran, or whose agent reported a failure or needs access, can be skipped; %s is %s with %d attempts", step, st.Status, st.Attempt)
	}
	if def.ReadOnly {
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
	} else if reported && exists(s.wt.Dir) {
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
	st.Status, st.Reason = skipped, reason
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(id, st)
		tx.Event(id, step, "step_skipped", map[string]any{"reason": reason})
		for i := range s.steps { // the last list it made is still the good one
			if d := &s.steps[i]; d.Status == pending && d.Reason == wasClosed && s.listMaker(d.ID) == step {
				d.Status, d.Reason = completed, ""
				tx.SaveStep(id, d)
			}
		}
	}); err != nil {
		return nil, err
	}
	return s.finish(ctx)
}

// ReopenView is the result of reopening a step.
type ReopenView struct {
	Reopened string      `json:"reopened"`
	Reset    []string    `json:"reset"`
	State    *StatusView `json:"execution"`
}

// Reopen returns closed work to pending, with feedback for the next attempt.
// Commits already made stay in the branch.
func (e *Engine) Reopen(ctx context.Context, id, step, feedback string, cascade bool) (*ReopenView, error) {
	if strings.TrimSpace(feedback) == "" {
		return nil, fail("feedback_required", "reopening a step needs feedback for the next attempt")
	}
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	st, _, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	if st.Status != completed && st.Status != failed && st.Status != awaitingClose {
		return nil, fail("invalid_state", "%s is %s; only finished steps can be reopened", step, st.Status)
	}
	view := &ReopenView{Reopened: step, Reset: []string{}}
	// Stale ones have a session that knows the old work, or were closed before
	// something else than their list changed.
	var reset, stale []*store.Step
	for i := range s.steps {
		d := &s.steps[i]
		if s.flow.Ancestors(d.ID)[step] && d.Status != pending && d.Status != skipped {
			reset = append(reset, d)
			view.Reset = append(view.Reset, d.ID)
		} else if s.flow.Ancestors(d.ID)[step] && d.Status == pending && (d.Reason == accessDecided || d.Reason == wasClosed && !s.remakesList(step, d.ID)) {
			stale = append(stale, d)
		}
	}
	if len(reset) > 0 && !cascade {
		return nil, fail("cascade_required", "reopening %s also resets %s; repeat with --cascade to accept",
			step, strings.Join(view.Reset, ", ")).with("affected", view.Reset)
	}
	err = s.st.Update(ctx, func(tx *store.Tx) {
		st.Status, st.Reason, st.Feedback = pending, "", feedback
		tx.SaveStep(id, st)
		tx.Event(id, step, "step_reopened", map[string]any{"feedback": feedback, "reset": view.Reset})
		for _, d := range stale {
			d.Reason = ""
			tx.SaveStep(id, d)
		}
		for _, d := range reset {
			reason := ""
			if d.Status == completed && s.remakesList(step, d.ID) {
				reason = wasClosed
			}
			d.Status, d.Reason = pending, reason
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

// stop asks the process running a step to stop and waits until it has.
func (e *Engine) stop(ctx context.Context, id string) (*session, error) {
	for deadline := time.Now().Add(cancelWait); ; {
		s, err := e.tryOpen(ctx, id)
		if !isCode(err, "execution_busy") {
			return s, err
		}
		if time.Now().After(deadline) {
			return nil, fail("still_running", "the running step did not stop in %s", cancelWait)
		}
		if err := os.WriteFile(e.runDir(id, "cancel"), nil, 0o600); err != nil {
			return nil, err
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
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	before := s.steps
	st, _, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if st.Status != running {
		// A step being prepared is not running yet, but holds the lock.
		notRunning := fail("invalid_state", "%s is %s, not running", step, st.Status)
		if s.openStep() != nil {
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
		if preparing, _ := os.ReadFile(e.runDir(id, "preparing")); string(preparing) != step {
			return nil, notRunning
		}
	}
	if s, err = e.stop(ctx, id); err != nil {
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
	s, err := e.load(ctx, id)
	if err != nil {
		return nil, err
	}
	before := s.steps
	if s, err = e.stop(ctx, id); err != nil {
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
	watched, stop := s.watchCancel(ctx)
	defer stop()
	if err := s.ensureWorktree(watched); err != nil {
		return nil, err
	}
	return s.view(ctx)
}
