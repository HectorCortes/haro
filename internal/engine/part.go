package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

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

func partConflict(step, dir string, files []string) error {
	return fail("join_conflict", "the work of %s cannot be joined with the branch: both changed %s. Nothing was joined. Ask the user: write it again on the joined code with 'haro step reopen', or leave it out with 'haro step skip'",
		step, brief(files)).with("files", files).with("worktree", dir)
}

func (s *session) leavePart(ctx context.Context, st *store.Step) error {
	repo, err := s.stepRepo(st.ID)
	if err != nil || !exists(repo.Dir) {
		return err
	}
	if _, keep := s.saveCopyChanges(ctx, st.ID, st.Attempt, repo); keep != "" {
		return fmt.Errorf("the part's folder was kept at %s because %s", repo.Dir, keep)
	}
	return s.removeCopy(ctx, repo.Dir)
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
}

func (s *session) joinPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".join")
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
	if err := repo.RestorePart(ctx, join.Base, join.Saved); err != nil {
		return "", err
	}
	return "", os.Remove(path)
}

// settleJoins restores an interrupted join or records one whose ref advanced.
func (s *session) settleJoins(ctx context.Context) error {
	for i := range s.steps {
		st := &s.steps[i]
		if !isPart(s.flow.Step(st.ID)) || !exists(s.joinPath(st.ID)) {
			continue
		}
		if st.Status == completed {
			s.cleanCopies(ctx)
			continue
		}
		head, err := s.recoverPart(ctx, st.ID)
		if err != nil {
			return err
		}
		if head != "" {
			previous := s.stepWT
			s.stepWT, err = s.stepRepo(st.ID)
			if err != nil {
				return err
			}
			err = s.closeStep(ctx, st, s.flow.Step(st.ID), "", &StepResult{})
			s.stepWT = previous
			if err != nil {
				return err
			}
			s.cleanCopies(ctx)
		}
	}
	return nil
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
	join := partJoin{Base: base, Tip: tip}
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
			return "", partConflict(st.ID, repo.Dir, files)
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
