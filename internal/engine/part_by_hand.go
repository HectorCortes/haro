package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/store"
)

type partConflictRecord struct {
	Files, Unmarked             []string
	Marks                       map[string][]string
	Base, Original, Tip, Marked string
	Attempt                     int
	ByHand                      bool
	AgentPatch                  string `json:",omitempty"`
}

func (r *partConflictRecord) agentPatch(evidence string) string {
	if r.AgentPatch == "" {
		return filepath.Join(evidence, "changes.patch")
	}
	return filepath.Join(evidence, filepath.Base(r.AgentPatch))
}

func (s *session) partConflictPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".conflict")
}

func (s *session) readPartConflict(step string) (*partConflictRecord, error) {
	data, err := os.ReadFile(s.partConflictPath(step))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record partConflictRecord
	if err := json.Unmarshal(data, &record); err != nil {
		var legacy []string
		if json.Unmarshal(data, &legacy) == nil && legacy != nil {
			return nil, nil
		}
		return nil, err
	}
	if record.Base == "" || record.Original == "" || record.Tip == "" || record.Marked == "" || len(record.Files) == 0 || record.Attempt < 1 {
		return nil, fmt.Errorf("the conflict record of %s is incomplete", step)
	}
	return &record, nil
}

func (s *session) partConflictEvents(ctx context.Context, st *store.Step) (int, error) {
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, event := range events {
		if event.Step != st.ID || event.Type != joinConflict {
			continue
		}
		var detail struct {
			Attempt int
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return 0, err
		}
		if detail.Attempt == st.Attempt {
			count++
		}
	}
	return count, nil
}

func (s *session) saveConflictState(ctx context.Context, st *store.Step, record *partConflictRecord, priorEvents *int) error {
	var logEvent bool
	if priorEvents != nil {
		count, err := s.partConflictEvents(ctx, st)
		if err != nil {
			return err
		}
		logEvent = count == *priorEvents
	}
	if !logEvent && st.Reason == joinConflict {
		return nil
	}
	st.Reason = joinConflict
	return s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(s.exec.ID, st)
		if logEvent {
			tx.Event(s.exec.ID, st.ID, joinConflict, map[string]any{"attempt": st.Attempt, "files": record.Files})
		}
	})
}

func (s *session) conflictAnswer(ctx context.Context, st *store.Step, dir string, record *partConflictRecord) error {
	joined, err := s.itemHasJoinedCommit(ctx, s.flow.Step(st.ID))
	if err != nil {
		return err
	}
	action := "Ask the user: write it again on the joined code with 'haro step reopen'"
	if !joined {
		action += ", leave it out with 'haro step skip'"
	}
	action += ", or let the user solve it in " + dir + " and then close it with 'haro step complete --accept-changes'. The files there show both versions between git's marks; HEAD is the branch."
	if len(record.Unmarked) > 0 {
		action += " These have no marks: " + brief(record.Unmarked) + ". The user keeps, changes or deletes each one."
	}
	patch := record.agentPatch(s.evidenceDir(st.ID, record.Attempt))
	action += " The agent's version is saved in " + patch + "."
	return fail(joinConflict, "the work of %s cannot be joined with the branch: both changed %s. Nothing was joined. %s",
		st.ID, brief(record.Files), action).with("files", record.Files).with("worktree", dir).
		with("without_marks", record.Unmarked).with("agent_changes", patch)
}

func (s *session) recordPartConflict(ctx context.Context, st *store.Step, repo gitrepo.Repo, join partJoin, files []string, applyErr error) error {
	if len(files) == 0 {
		return fail("commit_failed", "%v", applyErr)
	}
	count, err := s.partConflictEvents(ctx, st)
	if err != nil {
		return err
	}
	if count != join.ConflictEvents {
		join.ConflictEvents = count
		if err := s.writeJoin(st.ID, join); err != nil {
			return err
		}
	}
	marks, unmarked, err := repo.PartMarks(ctx, files)
	if err != nil {
		return err
	}
	if err := repo.RestoreExcludedPartEdits(ctx, join.Base, join.Original, join.Tip, s.uncommitted()); err != nil {
		return err
	}
	marked, err := repo.PartSnapshot(ctx, join.Tip, s.uncommitted())
	if err != nil {
		return err
	}
	if err := repo.ResetPart(ctx, "--mixed", marked); err != nil {
		return err
	}
	if err := repo.ResetPart(ctx, "--soft", join.Tip); err != nil {
		return err
	}
	record := partConflictRecord{Files: files, Unmarked: unmarked, Marks: marks,
		Base: join.Base, Original: join.Original, Tip: join.Tip, Marked: marked, Attempt: join.Attempt, ByHand: join.ByHand}
	if err := s.saveConflictPatch(ctx, st.ID, repo, &record); err != nil {
		return fail("patch_failed", "the changes of %s could not be saved as a patch: %v", st.ID, err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := writeOnce(s.partConflictPath(st.ID), string(data)); err != nil {
		return err
	}
	if err := s.saveConflictState(ctx, st, &record, &join.ConflictEvents); err != nil {
		return err
	}
	if err := s.clearJoin(st.ID); err != nil {
		return err
	}
	return s.conflictAnswer(ctx, st, repo.Dir, &record)
}

func (s *session) saveConflictPatch(ctx context.Context, step string, repo gitrepo.Repo, record *partConflictRecord) error {
	patch, err := repo.PartPatch(ctx, record.Base, record.Original, nil)
	if err != nil {
		return err
	}
	evidence := s.evidenceDir(step, record.Attempt)
	if record.ByHand {
		previous, err := s.readPartConflict(step)
		if err != nil {
			return err
		}
		if previous == nil {
			return fmt.Errorf("the previous conflict record of %s is missing", step)
		}
		record.Attempt, record.AgentPatch = previous.Attempt, previous.AgentPatch
		_, err = writeAttemptPatch(evidence, "earlier-by-hand", patch)
		return err
	}
	file, err := writeAttemptPatch(evidence, "changes", patch)
	if err == nil {
		record.AgentPatch = filepath.Base(file)
	}
	return err
}

// checkPartResolution reads the folder before close performs any writes.
func (s *session) checkPartResolution(ctx context.Context, st *store.Step, accept bool) (*partConflictRecord, error) {
	record, err := s.readPartConflict(st.ID)
	if err != nil || record == nil {
		return nil, err
	}
	repo := s.active()
	snapshot, err := repo.PartSnapshot(ctx, record.Marked, s.uncommitted())
	if err != nil {
		return nil, err
	}
	if !accept {
		if snapshot != record.Marked {
			files, err := repo.PartChangedPaths(ctx, record.Marked, snapshot)
			if err != nil {
				return nil, err
			}
			return nil, fail("changed_by_hand", "files in the folder of %s changed after the conflict, while no agent was running: %s. If the user solved the conflict there, repeat with --accept-changes. It is only for the user's own edits.",
				st.ID, brief(files)).with("files", files).with("worktree", repo.Dir)
		}
		if record.ByHand || record.Tip == s.repo.BranchCommit(ctx, s.exec.Branch) {
			if err := s.saveConflictState(ctx, st, record, nil); err != nil {
				return nil, err
			}
			return nil, s.conflictAnswer(ctx, st, repo.Dir, record)
		}
		// Journal this restoration too. An empty Tip distinguishes it from the
		// completed conflict transition and lets recovery finish the reset.
		if err := s.writeJoin(st.ID, partJoin{Base: record.Base, Original: record.Original, Attempt: st.Attempt}); err != nil {
			return nil, err
		}
		_, err := s.recoverPart(ctx, st.ID)
		return nil, err
	}
	root, err := os.OpenRoot(repo.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var unresolved []string
	for _, name := range record.Files {
		if len(record.Marks[name]) == 0 {
			continue
		}
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err != nil {
			return nil, err
		}
		body, err := root.ReadFile(name)
		if err != nil {
			return nil, err
		}
		for line := range strings.SplitSeq(string(body), "\n") {
			if slices.Contains(record.Marks[name], strings.TrimSuffix(line, "\r")) {
				unresolved = append(unresolved, name)
				break
			}
		}
	}
	if len(unresolved) > 0 {
		return nil, fail("unresolved_conflicts", "conflict marks are left in: %s. The user must finish them in %s; then repeat with --accept-changes.",
			brief(unresolved), repo.Dir).with("files", unresolved).with("worktree", repo.Dir)
	}
	return record, nil
}

func unmarkedWarning(repo gitrepo.Repo, paths []string) (string, error) {
	var kept, deleted []string
	for _, name := range paths {
		_, err := os.Lstat(filepath.Join(repo.Dir, name))
		switch {
		case err == nil:
			kept = append(kept, name)
		case errors.Is(err, os.ErrNotExist):
			deleted = append(deleted, name)
		default:
			return "", err
		}
	}
	var choices []string
	if len(kept) > 0 {
		choices = append(choices, "kept "+strings.Join(kept, ", "))
	}
	if len(deleted) > 0 {
		choices = append(choices, "deleted "+strings.Join(deleted, ", "))
	}
	if len(choices) == 0 {
		return "", nil
	}
	return "these files had no marks and were closed as they were in the folder: " + strings.Join(choices, "; "), nil
}

func (s *session) savePartHandEdits(ctx context.Context, repo gitrepo.Repo, evidence string, record *partConflictRecord) ([]string, error) {
	agent := record.agentPatch(evidence)
	if _, err := os.Stat(agent); err != nil {
		return nil, err
	}
	snapshot, err := repo.PartSnapshot(ctx, record.Marked, s.uncommitted())
	if err != nil || snapshot == record.Marked {
		return []string{agent}, err
	}
	patch, err := repo.PartPatch(ctx, record.Tip, snapshot, nil)
	if err != nil {
		return nil, err
	}
	manual, err := writeAttemptPatch(evidence, "by-hand", patch)
	return []string{agent, manual}, err
}
