package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func isPart(def *workflow.Step) bool {
	return def.Parallel && def.Type == workflow.Agent && !discardsChanges(def)
}

func hasOwnFolder(def *workflow.Step) bool { return discardsChanges(def) || isPart(def) }
func hasOwnLock(def *workflow.Step) bool {
	return hasOwnFolder(def) || def.Parallel && def.Type == workflow.Command
}
func discardsChanges(def *workflow.Step) bool { return def.ReadOnly }

func usesParallelSlot(def *workflow.Step) bool {
	return hasOwnFolder(def) && !(def.Parallel && def.Type == workflow.Command)
}

func (s *session) itemLeftOut(group, item string) bool {
	return slices.ContainsFunc(s.steps, func(st store.Step) bool {
		def := s.flow.Step(st.ID)
		return def.Group == group && def.Item.ID == item && st.Status == skipped && isPart(def)
	})
}

func (s *session) runningExclusive() []string {
	return slices.DeleteFunc(s.runningWriting(), func(id string) bool {
		return hasOwnLock(s.flow.Step(id))
	})
}

func (s *session) partCloseBlocker(def *workflow.Step) error {
	var earlier []string
	for _, id := range s.flow.Step(def.Group).Repeated {
		st, other, err := s.step(id)
		if err != nil || other.Item.ID == def.Item.ID {
			break
		}
		if !done(st.Status) {
			earlier = append(earlier, id)
		}
	}
	if len(earlier) > 0 {
		return fail("not_its_turn", "%s must wait for earlier steps: %s", def.ID, strings.Join(earlier, ", ")).with("steps", earlier)
	}
	if open := s.openWriting(); open != nil {
		if open.Status == running {
			return fail("steps_running", "%s is running in the execution's worktree", open.ID).with("steps", []string{open.ID})
		}
		return fail("step_open", "%s must be closed or reopened first: all steps share one worktree", open.ID)
	}
	return nil
}

func (s *session) itemWriter(def *workflow.Step) *store.Step {
	if !def.Parallel || def.Item == nil || discardsChanges(def) {
		return nil
	}
	for i := range s.steps {
		st := &s.steps[i]
		other := s.flow.Step(st.ID)
		if other.ID != def.ID && other.Group == def.Group && !discardsChanges(other) && other.Item.ID == def.Item.ID &&
			(st.Status == running || st.Status == awaitingClose) {
			return st
		}
	}
	return nil
}

func partConflict(step, dir string, files []string, canSkip bool) error {
	action := "Ask the user: write it again on the joined code with 'haro step reopen'"
	if canSkip {
		action += ", or leave it out with 'haro step skip'"
	}
	return fail("join_conflict", "the work of %s cannot be joined with the branch: both changed %s. Nothing was joined. %s",
		step, brief(files), action).with("files", files).with("worktree", dir)
}

// partJoined uses the audit log because reopening retains earlier commits and
// a later no-op close clears Step.Commit.
func (s *session) partJoined(ctx context.Context, step string, attempt int, requireCommit bool) (bool, error) {
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return false, err
	}
	for _, event := range slices.Backward(events) {
		if event.Step != step || event.Type != "step_completed" {
			continue
		}
		var detail struct {
			Attempt int    `json:"attempt"`
			Commit  string `json:"commit"`
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return false, err
		}
		if (attempt == 0 || detail.Attempt == attempt) && (!requireCommit || detail.Commit != "" && s.repo.IsAncestor(ctx, detail.Commit, s.repo.BranchCommit(ctx, s.exec.Branch))) {
			return true, nil
		}
	}
	return false, nil
}

func (s *session) itemHasJoinedCommit(ctx context.Context, def *workflow.Step) (bool, error) {
	for _, st := range s.steps {
		other := s.flow.Step(st.ID)
		if other.Group == def.Group && other.Item.ID == def.Item.ID && isPart(other) {
			joined, err := s.partJoined(ctx, st.ID, 0, true)
			if joined || err != nil {
				return joined, err
			}
		}
	}
	return false, nil
}

func (s *session) leavePart(ctx context.Context, st *store.Step, replacing bool) error {
	repo, err := s.stepRepo(st.ID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(repo.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	files, warning, err := s.savePartEvidence(ctx, st, repo)
	s.partExcluded = append(s.partExcluded, files...)
	if warning != "" {
		s.partWarnings = append(s.partWarnings, warning)
	}
	if err != nil {
		return err
	}
	keep, err := s.partKeepReason(ctx, st.ID, repo)
	if err != nil {
		return err
	}
	if st.Status != completed {
		previous := s.stepWT
		s.stepWT = repo
		producedDir := filepath.Join(s.evidenceDir(st.ID, st.Attempt), "produced")
		err = s.clearProduced(s.flow.Step(st.ID).Produces, producedDir)
		s.stepWT = previous
		if err != nil {
			return err
		}
		if exists(producedDir) {
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("the files produced by %s are saved in %s", st.ID, producedDir))
		}
		changes, reason := s.saveCopyPatch(ctx, st.ID, st.Attempt, repo)
		if reason != "" {
			if keep == "" {
				return fmt.Errorf("the part's folder was kept at %s because %s", repo.Dir, reason)
			}
			// The retained folder preserves work a patch could not capture.
			keep += "; " + reason
		} else if len(changes) > 0 {
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("the unjoined changes of %s are saved in %s", st.ID, filepath.Join(s.evidenceDir(st.ID, st.Attempt), "changes.patch")))
		}
	}
	if keep != "" {
		dir := repo.Dir
		if replacing {
			dir, err = s.moveKeptPart(ctx, st, repo)
			if err != nil {
				return fmt.Errorf("the part's folder was kept at %s because %s. Move it before writing the part again: %w", repo.Dir, keep, err)
			}
		}
		s.partWarnings = append(s.partWarnings, fmt.Sprintf("the folder of %s was kept at %s because %s", st.ID, dir, keep))
		return nil
	}
	return s.removeCopy(ctx, repo.Dir)
}

func (s *session) moveKeptPart(ctx context.Context, st *store.Step, repo gitrepo.Repo) (string, error) {
	base := fmt.Sprintf("%s.kept-%d", repo.Dir, st.Attempt)
	for n := 1; ; n++ {
		dest := fmt.Sprintf("%s-%d", base, n)
		if _, err := os.Lstat(dest); errors.Is(err, fs.ErrNotExist) {
			return dest, s.repo.MoveWorktree(ctx, repo.Dir, dest)
		} else if err != nil {
			return "", err
		}
	}
}

const joinConflict = "join_conflict"

func (s *session) partConflictPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".conflict")
}

func (s *session) partConflicts(step string) []string {
	data, _ := os.ReadFile(s.partConflictPath(step))
	var files []string
	_ = json.Unmarshal(data, &files)
	return files
}

type partJoin struct {
	Base, Saved, Tip, Joined string
	Attempt                  int
	NotInBranch              []string `json:",omitempty"`
	Warning                  string   `json:",omitempty"`
}

func (s *session) joinPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".join")
}

func (s *session) hasJoin(step string) bool {
	_, err := os.Lstat(s.joinPath(step))
	return !errors.Is(err, fs.ErrNotExist)
}

func (s *session) readJoin(step string) (partJoin, error) {
	var join partJoin
	data, err := os.ReadFile(s.joinPath(step))
	if err != nil {
		return join, err
	}
	err = json.Unmarshal(data, &join)
	return join, err
}

func (s *session) recoverPart(ctx context.Context, step string) (string, error) {
	path := s.joinPath(step)
	join, err := s.readJoin(step)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if join.Joined != "" && s.repo.IsAncestor(ctx, join.Joined, s.repo.BranchCommit(ctx, s.exec.Branch)) {
		return join.Joined, nil
	}
	repo, err := s.stepRepo(step)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(repo.Dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Remove(path); err != nil {
			return "", err
		}
		s.partWarnings = append(s.partWarnings, fmt.Sprintf("the folder of %s is missing at %s, so its interrupted join cannot restore the unjoined work. Run the part again or skip it if the item has no commit on the branch", step, repo.Dir))
		return "", nil
	} else if err != nil {
		return "", err
	}
	if err := repo.RestorePart(ctx, join.Base, join.Saved); err != nil {
		return "", err
	}
	return "", os.Remove(path)
}

// settleJoins restores an interrupted join or records one whose ref advanced.
func (s *session) settleJoins(ctx context.Context) {
	s.joinErrors = nil
	var pending []string
	for _, st := range s.steps {
		if isPart(s.flow.Step(st.ID)) && s.hasJoin(st.ID) {
			pending = append(pending, st.ID)
		}
	}
	for _, id := range pending {
		st, _, err := s.step(id)
		if err != nil {
			continue
		}
		if err := s.settlePart(ctx, st); err != nil {
			if s.joinErrors == nil {
				s.joinErrors = map[string]error{}
			}
			repo, _ := s.stepRepo(st.ID)
			s.joinErrors[st.ID] = fail("join_recovery_failed", "could not recover the join of %s at %s: %v. Resolve the reported problem and retry; keep the part's files and join journal", st.ID, repo.Dir, err).with("worktree", repo.Dir)
		}
	}
}

func (s *session) settlePart(ctx context.Context, st *store.Step) error {
	if st.Status == completed {
		if err := s.clearJoin(st.ID); err != nil {
			return err
		}
		s.partWarnings = append(s.partWarnings, s.cleanCopies(ctx)...)
		return nil
	}
	join, err := s.readJoin(st.ID)
	if err != nil {
		return err
	}
	attempt := join.Attempt
	if attempt == 0 {
		attempt = st.Attempt
	}
	if attempt > 0 {
		recorded, err := s.partJoined(ctx, st.ID, attempt, false)
		if err != nil {
			return err
		}
		if recorded {
			return s.clearJoin(st.ID)
		}
	}
	head, err := s.recoverPart(ctx, st.ID)
	if err != nil || head == "" {
		return err
	}
	repo, err := s.stepRepo(st.ID)
	if err != nil {
		return err
	}
	def := s.flow.Step(st.ID)
	artifacts, lists, err := s.savedPartArtifacts(st, def)
	if err != nil {
		return err
	}
	res := &StepResult{NotInBranch: join.NotInBranch, Warning: join.Warning}
	if join.Attempt == 0 && exists(repo.Dir) {
		res.NotInBranch, res.Warning, err = s.savePartEvidence(ctx, st, repo)
		if err != nil {
			return err
		}
	}
	if err := s.recordClose(ctx, st, head, join.Tip, artifacts, lists, res); err != nil {
		return err
	}
	if res.Warning != "" {
		s.partWarnings = append(s.partWarnings, res.Warning)
		s.partExcluded = append(s.partExcluded, res.NotInBranch...)
	}
	if err := s.clearJoin(st.ID); err != nil {
		return err
	}
	_ = os.Remove(s.partConflictPath(st.ID))
	s.partWarnings = append(s.partWarnings, s.cleanCopies(ctx)...)
	return nil
}

func (s *session) clearJoin(step string) error {
	err := os.Remove(s.joinPath(step))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// joinPart advances the branch only after the saved work applies and hooks pass.
func (s *session) joinPart(ctx context.Context, st *store.Step, message string) (head string, err error) {
	if head, err := s.recoverPart(ctx, st.ID); head != "" || err != nil {
		return head, err
	}
	tip := s.repo.BranchCommit(ctx, s.exec.Branch)
	if exists(s.wt.Dir) {
		tip, err = s.checkBranch(ctx)
		if err != nil {
			return "", err
		}
	}
	if tip == "" || !s.repo.IsAncestor(ctx, s.exec.HeadCommit, tip) {
		return "", fail("history_rewritten", "the execution branch no longer contains %s", s.exec.HeadCommit)
	}
	repo := s.active()
	base, marked := s.copyCommit(st.ID)
	if !marked || repo.CurrentBranch(ctx) != "" {
		return "", fail("worktree_failed", "the folder of %s must be on its recorded detached commit", st.ID)
	}
	join := partJoin{Base: base, Tip: tip, Attempt: st.Attempt}
	journal := func() error {
		data, err := json.Marshal(join)
		if err != nil {
			return err
		}
		return writeOnce(s.joinPath(st.ID), string(data))
	}
	if err := journal(); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			if _, restoreErr := s.recoverPart(context.WithoutCancel(ctx), st.ID); restoreErr != nil {
				err = errors.Join(err, restoreErr)
			}
		}
	}()
	if err := repo.RestorePart(ctx, base, ""); err != nil {
		return "", err
	}
	if err := repo.SavePart(ctx, base, s.uncommitted()); err != nil {
		return "", fail("commit_failed", "%v", err)
	}
	join.Saved, err = repo.Commit(ctx, "HEAD")
	if err != nil {
		return "", err
	}
	if err := journal(); err != nil {
		return "", err
	}
	if join.Saved != base {
		if files, err := repo.ApplyPart(ctx, tip, join.Saved); err != nil {
			if len(files) == 0 {
				return "", fail("commit_failed", "%v", err)
			}
			data, _ := json.Marshal(files)
			if err := writeOnce(s.partConflictPath(st.ID), string(data)); err != nil {
				return "", err
			}
			st.Reason = joinConflict
			if err := s.st.Update(ctx, func(tx *store.Tx) { tx.SaveStep(s.exec.ID, st) }); err != nil {
				return "", err
			}
			joined, lookupErr := s.itemHasJoinedCommit(ctx, s.flow.Step(st.ID))
			return "", partConflict(st.ID, repo.Dir, files, lookupErr == nil && !joined)
		}
		if err := repo.CommitAll(ctx, message, tip, s.uncommitted()); err != nil {
			return "", fail("commit_failed", "%v", err)
		}
		if left, err := repo.Changes(ctx, s.uncommitted()); err != nil {
			return "", err
		} else if len(left) > 0 {
			return "", fail("commit_incomplete", "some changes are still uncommitted: %s", brief(left))
		}
	}
	join.Joined = tip
	if join.Saved != base {
		join.Joined, err = repo.Commit(ctx, "HEAD")
		if err != nil {
			return "", err
		}
	}
	join.NotInBranch, join.Warning, err = s.savePartEvidence(ctx, st, repo)
	if err != nil {
		return "", err
	}
	if err := journal(); err != nil {
		return "", err
	}
	if err := s.repo.AdvancePart(ctx, s.wt, s.exec.Branch, tip, join.Joined); err != nil {
		if changes, _ := s.wt.Changes(ctx, s.uncommitted()); len(changes) > 0 {
			return "", fail("unclosed_changes", "the worktree has uncommitted changes: %s", brief(changes)).with("files", changes).with("worktree", s.wt.Dir)
		}
		return "", fail("commit_failed", "%v", err)
	}
	return join.Joined, nil
}
