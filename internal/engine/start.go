package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/process"
	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const setupTimeout = 15 * time.Minute

// StartOptions describes a new execution.
type StartOptions struct {
	Workflow, Task string
	// Branch, Base and Since are optional.
	Branch, Base, Since string
}

// StartView is the result of starting an execution.
type StartView struct {
	*StatusView
	Instructions string `json:"instructions,omitempty"`
}

// Start creates an execution with its own branch and worktree.
func (e *Engine) Start(ctx context.Context, o StartOptions) (*StartView, error) {
	flow, err := e.Workflow(o.Workflow)
	if err != nil {
		return nil, err
	}
	if name, reason, field := flow.MandatoryInput(); name != "" {
		advice := "Run a workflow that includes it"
		if field == "requires" {
			advice += ", or move the file to uses there so that it is optional"
		}
		return nil, fail("workflow_needs_inputs", "workflow %s cannot run on its own: %s needs %q, because %s. %s", flow.Name, flow.Name, name, reason, advice)
	}
	id := strings.ToLower(rand.Text()[:8])
	exec := store.Execution{ID: id, Workflow: flow.Name, Task: o.Task, Branch: o.Branch}
	if exec.Branch == "" {
		exec.Branch = "haro/" + flow.Name + "-" + id
	}
	// One start at a time: git checks that a branch is free before taking it,
	// but not atomically.
	starting, err := lock.Wait(ctx, e.state("worktrees.lock"))
	if err != nil {
		return nil, err
	}
	defer starting.Release()
	isNew, err := e.resolveBranch(ctx, &exec, o.Base)
	if err != nil {
		return nil, err
	}
	if scope := parallelWritingScope(flow); scope.active() {
		if err := checkPartGitlinks(ctx, e.repo, exec.BaseCommit, scope); err != nil {
			return nil, err
		}
	}
	if o.Since != "" {
		flow.Since, err = e.resolveSince(ctx, o.Since, exec, isNew)
		if err != nil {
			return nil, err
		}
	}
	definition, err := json.Marshal(flow)
	if err != nil {
		return nil, err
	}
	exec.Definition = string(definition)
	steps := make([]string, len(flow.Steps))
	for i, s := range flow.Steps {
		steps[i] = s.ID
	}
	if err := os.MkdirAll(e.runDir(id), 0o700); err != nil {
		return nil, err
	}
	if err := e.placeWorktree(id); err != nil {
		return nil, fail("worktree_failed", "%v", err)
	}
	dir, err := e.worktree(id)
	if err != nil {
		return nil, err
	}
	if err := e.st.Update(ctx, func(tx *store.Tx) {
		tx.CreateExecution(exec, steps)
		tx.Event(id, "", "execution_started", map[string]any{"branch": exec.Branch, "base_commit": exec.BaseCommit, "new_branch": isNew})
	}); err != nil {
		return nil, err
	}
	if isNew {
		err = e.repo.AddWorktreeNewBranch(ctx, dir, exec.Branch, exec.BaseCommit)
	} else {
		err = e.repo.AddWorktree(ctx, dir, exec.Branch)
	}
	if err != nil {
		_ = e.st.Update(ctx, func(tx *store.Tx) { tx.DeleteExecution(id) })
		return nil, e.worktreeError(exec.Branch, err)
	}
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	view, err := s.view(ctx)
	if err != nil {
		return nil, err
	}
	if head, err := e.repo.Commit(ctx, "HEAD"); err == nil && isNew && o.Base == "" && head != exec.BaseCommit {
		view.Warnings = append(view.Warnings, "branch "+exec.Branch+" starts from the remote branch with the same name, not from your current commit")
	}
	if dirty, err := e.repo.Changes(ctx, []string{".haro"}); err == nil && len(dirty) > 0 {
		view.Warnings = append(view.Warnings, "your checkout has uncommitted changes; this execution starts from a commit and does not include them")
	}
	return &StartView{view, flow.Guide}, nil
}

// resolveBranch decides where the execution starts and whether its branch
// must be created.
func (e *Engine) resolveBranch(ctx context.Context, exec *store.Execution, base string) (isNew bool, err error) {
	if !e.repo.ValidBranchName(ctx, exec.Branch) {
		return false, fail("invalid_branch", "%q is not a valid branch name", exec.Branch)
	}
	if tip := e.repo.BranchCommit(ctx, exec.Branch); tip != "" {
		if base != "" {
			return false, fail("branch_exists", "branch %s already exists, so it cannot start from another base; to show agents the work it has since %s, use --since %s", exec.Branch, base, base)
		}
		if err := e.branchFree(ctx, exec.Branch); err != nil {
			return false, err
		}
		exec.BaseCommit, exec.HeadCommit = tip, tip
		return false, nil
	}
	if base == "" {
		remotes, err := e.repo.RemoteBranches(ctx, exec.Branch)
		if err != nil {
			return false, err
		}
		if len(remotes) > 1 {
			return false, fail("ambiguous_branch", "branch %s exists in several remotes; choose one as base", exec.Branch).with("remotes", remotes)
		}
		base = "HEAD"
		if len(remotes) == 1 {
			base = remotes[0]
		}
	}
	commit, err := e.repo.Commit(ctx, base)
	if err != nil {
		return false, fail("invalid_base", "%q is not a commit in this repository", base)
	}
	exec.BaseCommit, exec.HeadCommit = commit, commit
	return true, nil
}

func (e *Engine) resolveSince(ctx context.Context, ref string, exec store.Execution, isNew bool) (*workflow.Since, error) {
	start := exec.BaseCommit
	commit, err := e.repo.Commit(ctx, ref)
	if err == nil {
		commit, err = e.repo.MergeBase(ctx, start, commit)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fail("invalid_since", "%q is not a commit with history in common with where this execution starts", ref)
	}
	if commit == start {
		if !isNew {
			return nil, fail("nothing_since", "branch %s, at commit %.7s, has nothing that %s does not have", exec.Branch, start, ref)
		}
		return nil, fail("nothing_since", "the execution would start at commit %.7s, which has nothing that %s does not have; name the branch with the work with --base <branch>", start, ref)
	}
	return &workflow.Since{Ref: ref, Commit: commit}, nil
}

func (e *Engine) branchFree(ctx context.Context, branch string) error {
	path, err := e.repo.CheckedOutAt(ctx, branch)
	if err != nil {
		return err
	}
	if path != "" {
		return fail("branch_in_use", "branch %s is checked out at %s; git does not allow using it twice", branch, path).with("path", path)
	}
	return nil
}

func (e *Engine) worktreeError(branch string, err error) *Error {
	if gitrepo.InUse(err) {
		return fail("branch_in_use", "branch %s is in use: %v", branch, err)
	}
	return fail("worktree_failed", "%v", err)
}

// ensureWorktree leaves the worktree on its branch and prepared. step and
// attempt tag its setup processes, so cancelling one step cannot kill another.
func (s *session) ensureWorktree(ctx context.Context, step string, attempt int) error {
	if err := s.claim(s.wt.Dir); err != nil {
		return fail("worktree_failed", "%v", err)
	}
	if !exists(s.wt.Dir) {
		missing := s.repo.BranchCommit(ctx, s.exec.Branch) == ""
		ran := slices.ContainsFunc(s.steps, func(st store.Step) bool {
			def := s.flow.Step(st.ID)
			return st.Attempt > 0 && (def == nil || !discardsChanges(def))
		})
		if missing && ran {
			return fail("branch_missing", "branch %s no longer exists; its last recorded commit is %s", s.exec.Branch, s.exec.HeadCommit)
		}
		starting, err := lock.Wait(ctx, s.state("worktrees.lock"))
		if err != nil {
			return s.stopped(ctx, err)
		}
		if missing { // the start was cut short before creating it
			err = s.repo.AddWorktreeNewBranch(ctx, s.wt.Dir, s.exec.Branch, s.exec.BaseCommit)
		} else {
			err = s.repo.AddWorktree(ctx, s.wt.Dir, s.exec.Branch)
		}
		starting.Release()
		if err != nil {
			return s.stopped(ctx, s.worktreeError(s.exec.Branch, err))
		}
		s.exec.Prepared = false
	}
	if _, err := s.checkBranch(ctx); err != nil {
		return err
	}
	if s.exec.Prepared {
		return nil
	}
	for _, p := range s.cfg.Worktree.Copy {
		if err := s.copyIn(ctx, p); err != nil {
			return err
		}
	}
	for _, line := range s.cfg.Worktree.Setup {
		out, err := s.shellTagged(ctx, s.tag(step, attempt), line, setupTimeout)
		if err != nil {
			if context.Cause(ctx) != nil {
				return s.stopped(ctx, err)
			}
			return fail("setup_failed", "preparing the worktree failed at %q: %v", line, err).with("output", redact.Visible(out))
		}
	}
	copied, err := s.copiedFiles(s.wt.Dir)
	if err != nil {
		return err
	}
	data, err := json.Marshal(copied)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.runDir(s.exec.ID, "copied.json"), data, 0o600); err != nil {
		return err
	}
	s.exec.Prepared = true
	return s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveExecution(s.exec)
		tx.Event(s.exec.ID, "", "worktree_prepared", nil)
	})
}

// stopped replaces err when the cause was a cancellation.
func (s *session) stopped(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errCancelled) {
		return fail("cancelled", "cancelled while preparing")
	}
	return err
}

// copiedFiles returns the digest of every file under worktree.copy.
func (s *session) copiedFiles(dir string) (map[string]string, error) {
	files := map[string]string{}
	for _, name := range s.cfg.Worktree.Copy {
		err := filepath.WalkDir(filepath.Join(dir, filepath.FromSlash(name)), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			sum := sha256.New()
			if _, err := io.Copy(sum, f); err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			files[filepath.ToSlash(rel)] = hex.EncodeToString(sum.Sum(nil))
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (s *session) shellTagged(ctx context.Context, tag, line string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := newCapture()
	cmd := process.Shell(line)
	dir := s.active().Dir
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, append(gitrepo.CleanEnv(), "PWD="+dir, tag), out, out
	err := process.Run(ctx, cmd, tag, false)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return out.String(), err
}

// copyIn copies one file or folder from the main checkout. Only files git
// ignores are accepted: anything else belongs in a commit.
func (s *session) copyIn(ctx context.Context, name string) error {
	src := filepath.Join(s.root, filepath.FromSlash(name))
	info, err := os.Stat(src)
	if err != nil {
		return fail("setup_failed", "worktree.copy: %s does not exist in your checkout", name)
	}
	dir := s.active().Dir
	if info.IsDir() { // rules such as "dir/" only match folders that exist
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(name)), 0o755); err != nil {
			return err
		}
	}
	if !s.active().IsIgnored(ctx, name) {
		return fail("setup_failed", "worktree.copy: %s is not ignored by git, so it would end up in the branch", name)
	}
	from, err := os.OpenRoot(s.root)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	to, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	err = fs.WalkDir(from.FS(), filepath.ToSlash(filepath.Clean(name)), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return to.MkdirAll(p, 0o755)
		}
		if err := to.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return errors.New(p + " is not a regular file")
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := from.ReadFile(p)
		if err != nil {
			return err
		}
		return to.WriteFile(p, data, info.Mode().Perm())
	})
	if err != nil {
		return fail("setup_failed", "worktree.copy: %v", err)
	}
	return nil
}

// checkBranch verifies that the worktree is on the agreed branch and that
// recorded work is still in its history. It returns the current commit.
func (s *session) checkBranch(ctx context.Context) (string, error) {
	if current := s.wt.CurrentBranch(ctx); current != s.exec.Branch {
		if current == "" {
			current = "a detached commit"
		}
		return "", fail("branch_changed", "the worktree must be on %s but it is on %s; return it to %s to continue",
			s.exec.Branch, current, s.exec.Branch).with("worktree", s.wt.Dir)
	}
	head, err := s.wt.Commit(ctx, "HEAD")
	if err != nil {
		return "", err
	}
	if !s.wt.IsAncestor(ctx, s.exec.HeadCommit, head) {
		return "", fail("history_rewritten", "commit %s is no longer in the history of %s; closed work may have been lost",
			s.exec.HeadCommit, s.exec.Branch).with("worktree", s.wt.Dir)
	}
	return head, nil
}
