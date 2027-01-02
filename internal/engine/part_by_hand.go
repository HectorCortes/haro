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
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
)

type partConflictRecord struct {
	Files, Unmarked             []string
	Marks                       map[string][]string
	Base, Original, Tip, Marked string
	Attempt                     int
	ByHand                      bool
	AgentPatch                  string                               `json:",omitempty"`
	Seen                        string                               `json:",omitempty"`
	Edited                      bool                                 `json:",omitempty"`
	Authors                     map[string]map[string]solutionAuthor `json:",omitempty"`
	Draft                       bool                                 `json:",omitempty"`
	SavedArtifacts              bool                                 `json:",omitempty"`
	Earlier                     *partResolution                      `json:",omitempty"`
	Retry                       bool                                 `json:"-"`
	CheckedSnapshot             string                               `json:"-"`
	ConsolidatedBy              string                               `json:"-"`
	Changes                     *consolidationChanges                `json:"-"`
	ResolutionAuthors           map[string]map[string]solutionAuthor `json:"-"`
}

// partResolution describes Original when it is an earlier solution that
// conflicted again. Fresh edits to the new marked folder have their own author.
type partResolution struct {
	ConsolidatedBy string                               `json:",omitempty"`
	Edited         bool                                 `json:",omitempty"`
	Changes        *consolidationChanges                `json:",omitempty"`
	Authors        map[string]map[string]solutionAuthor `json:",omitempty"`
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
	data, err := statefile.Read(s.partConflictPath(step))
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
	k := s.consolidator(s.flow.Step(st.ID))
	var decided store.Step
	if k != nil {
		events, err := s.st.Events(ctx, s.exec.ID)
		if err != nil {
			return err
		}
		facts, err := s.consolidationFacts(events, s.flow.Step(k.ID), nil, "", nil, repairRequested(events, k.ID))
		if err != nil {
			return err
		}
		if k.Reason == joinConflict {
			facts.conflictFeedback = k.Feedback
		}
		decided = decideConsolidation(*k, facts, false)
	}
	return s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(s.exec.ID, st)
		if k != nil {
			*k = decided
			tx.SaveStep(s.exec.ID, &decided)
		}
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
	if k := s.consolidator(s.flow.Step(st.ID)); k != nil {
		def := s.flow.Step(k.ID)
		budget, err := s.consolidationBudget(ctx, def)
		if err != nil {
			return err
		}
		if budget.Used < budget.Allowed {
			action = fmt.Sprintf("Run the consolidation step with 'haro step run %s %s --detach'.", s.exec.ID, k.ID)
		} else {
			choices, err := s.consolidationChoices(ctx, def, st)
			if err != nil {
				return err
			}
			action = "Ask the user which action to take: " + strings.Join(choices, "; ") + "."
		}
		if len(record.Unmarked) > 0 {
			action += " These have no marks: " + brief(record.Unmarked) + "."
		}
	} else if def := s.flow.Step(st.ID); def.Consolidator {
		budget, err := s.consolidationBudget(ctx, def)
		if err != nil {
			return err
		}
		action = "Ask the user which action to take: " + strings.Join(s.repairConflictChoices(st.ID, budget), "; ") + "."
		if len(record.Unmarked) > 0 {
			action += " These have no marks: " + brief(record.Unmarked) + "."
		}
	}
	patch := record.agentPatch(s.evidenceDir(st.ID, record.Attempt))
	action += " The agent's version is saved in " + patch + "."
	answer := fail(joinConflict, "the work of %s cannot be joined with the branch: both changed %s. Nothing was joined. %s",
		st.ID, brief(record.Files), action).with("files", record.Files).with("worktree", dir).
		with("without_marks", record.Unmarked).with("agent_changes", patch)
	if hint, entries := s.conflictIgnoreHint(ctx, st.ID, gitrepo.Repo{Dir: dir}, record); len(entries) > 0 {
		answer.Message += " " + hint
		return answer.with("ignore_entries", entries)
	}
	return answer
}

func (s *session) conflictIgnoreHint(ctx context.Context, step string, repo gitrepo.Repo, record *partConflictRecord) (string, []string) {
	start, ok := s.copyCommit(step)
	if !ok {
		return "", nil
	}
	var entries, proposed, created, ignored []string
	for _, file := range record.Files {
		if version, err := repo.PartPathVersion(ctx, start, file); err != nil || version != "" {
			continue
		}
		if slices.ContainsFunc([]string{record.Tip, record.Original}, func(tree string) bool {
			version, err := repo.PartPathVersion(ctx, tree, file)
			return err != nil || version == "" || strings.HasPrefix(version, "040000 ")
		}) {
			continue
		}
		entry := file
		if top, _, nested := strings.Cut(file, "/"); nested && strings.HasPrefix(top, ".") {
			version, err := repo.PartPathVersion(ctx, start, top)
			if err != nil {
				continue
			}
			if version == "" {
				entry = top
			}
		}
		if !slices.Contains(entries, entry) {
			entries = append(entries, entry)
		}
		if partPathExcluded(file, s.cfg.Worktree.Ignore) {
			ignored = append(ignored, file)
			continue
		}
		created = append(created, file)
		quoted := fmt.Sprintf("%q", entry)
		if !slices.Contains(proposed, quoted) {
			proposed = append(proposed, quoted)
		}
	}
	var hints []string
	if len(created) > 0 {
		subject := "these files"
		if len(created) == 1 {
			subject = "it"
		}
		hints = append(hints, fmt.Sprintf("Both sides created %s, which did not exist in %.7s, where %s started. If a tool writes %s wherever an agent starts, the user can add %s to worktree.ignore in .haro/config.yaml. That does not end this conflict: solve it. Only if a tool wrote %s, you can instead remove %s from the branch and close %s again.",
			brief(created), start, step, subject, brief(proposed), subject, subject, step))
	}
	if len(ignored) == 1 {
		hints = append(hints, fmt.Sprintf("%s is in worktree.ignore, but the branch already has it: solve the conflict, or remove the file from the branch and close %s again.", ignored[0], step))
	} else if len(ignored) > 1 {
		hints = append(hints, fmt.Sprintf("These files are in worktree.ignore, but the branch already has them: %s. Solve the conflict, or remove the files from the branch and close %s again.", brief(ignored), step))
	}
	return strings.Join(hints, " "), entries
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
		if err := s.writeJoin(ctx, st.ID, join); err != nil {
			return err
		}
	}
	marks, unmarked, err := repo.PartMarks(ctx, files)
	if err != nil {
		return err
	}
	base, original := join.appliedPart()
	if err := repo.RestoreExcludedPartEdits(ctx, base, original, join.Tip, s.uncommitted()); err != nil {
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
		Base: base, Original: original, Tip: join.Tip, Marked: marked, Attempt: join.Attempt, ByHand: join.ByHand,
		SavedArtifacts: join.ConsolidatedBy != ""}
	if join.ConsolidatedBy != "" || join.Edited {
		record.Earlier = &partResolution{ConsolidatedBy: join.ConsolidatedBy, Edited: join.Edited, Changes: join.ConsolidationChanges, Authors: join.Authors}
		record.Authors = make(map[string]map[string]solutionAuthor, len(join.Authors))
		for file, versions := range join.Authors {
			if slices.Contains(files, file) {
				record.Authors[file] = versions
				continue
			}
			prior, err := repo.PartPathVersion(ctx, original, file)
			if err != nil {
				return err
			}
			author := versions[prior]
			if author == 0 {
				continue
			}
			merged, err := repo.PartPathVersion(ctx, marked, file)
			if err != nil {
				return err
			}
			tip, err := repo.PartPathVersion(ctx, join.Tip, file)
			if err != nil {
				return err
			}
			// A clean merge can produce a new version that still carries
			// the earlier solution's contribution.
			if merged != tip {
				record.Authors[file] = map[string]solutionAuthor{merged: author}
			}
		}
	}
	if join.RetryOriginal != "" {
		previous, err := s.readPartConflict(st.ID)
		if err != nil {
			return err
		}
		if previous == nil {
			return fmt.Errorf("the previous conflict record of %s is missing", st.ID)
		}
		record.Attempt, record.AgentPatch, record.ByHand = previous.Attempt, previous.AgentPatch, previous.ByHand
		record.SavedArtifacts = previous.SavedArtifacts || previous.Seen != ""
	} else if err := s.saveConflictPatch(ctx, st.ID, repo, &record, join.ConsolidatedBy != ""); err != nil {
		return fail("patch_failed", "the changes of %s could not be saved as a patch: %v", st.ID, err)
	}
	if err := s.writePartConflict(ctx, st.ID, &record); err != nil {
		return err
	}
	if err := s.saveConflictState(ctx, st, &record, &join.ConflictEvents); err != nil {
		return err
	}
	if err := s.clearJoin(ctx, st.ID); err != nil {
		return err
	}
	return s.conflictAnswer(ctx, st, repo.Dir, &record)
}

func (r partConflictRecord) objects() map[string]string {
	return map[string]string{"base": r.Base, "original": r.Original, "tip": r.Tip, "marked": r.Marked, "seen": r.Seen}
}

func (s *session) writePartConflict(ctx context.Context, step string, record *partConflictRecord) error {
	return s.writePartState(ctx, step, s.partConflictPath(step), record, record.objects())
}

func (s *session) clearPartConflict(ctx context.Context, step string) error {
	if err := os.Remove(s.partConflictPath(step)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.syncPartObjects(ctx, step)
}

func (s *session) saveConflictPatch(ctx context.Context, step string, repo gitrepo.Repo, record *partConflictRecord, consolidated bool) error {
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
		record.SavedArtifacts = record.SavedArtifacts || previous.SavedArtifacts || previous.Seen != ""
		name := "earlier-by-hand"
		if consolidated {
			name = "earlier-consolidated"
		}
		_, err = s.writeAttemptPatch(ctx, evidence, name, patch)
		return err
	}
	file, err := s.writeAttemptPatch(ctx, evidence, "changes", patch)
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
	k := s.consolidator(s.flow.Step(st.ID))
	draft := record.Draft || record.Authors == nil && record.Seen != "" && !record.Edited
	if k != nil {
		seen := record.Seen
		if err := s.attributeResolution(ctx, repo, st.ID, record, snapshot, accept); err != nil {
			return nil, err
		}
		record.Seen = seen
	}
	if !accept {
		files, err := repo.PartChangedPaths(ctx, record.Marked, snapshot)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			if k == nil {
				return nil, fail("changed_by_hand", "files in the folder of %s changed after the conflict, while no agent was running: %s. If the user solved the conflict there, repeat with --accept-changes. It is only for the user's own edits.",
					st.ID, brief(files)).with("files", files).with("worktree", repo.Dir)
			}
			if draft && record.ConsolidatedBy != "" {
				return nil, fail("agent_draft", "the folder of %s holds the draft that the last attempt of %s left: %s. Let the agent try again with 'haro step run %s %s', or review the draft and close the step with --accept-changes.",
					st.ID, k.ID, brief(files), s.exec.ID, k.ID).with("files", files).with("worktree", repo.Dir)
			}
			return nil, s.conflictAnswer(ctx, st, repo.Dir, record)
		}
		if record.Tip == s.repo.BranchCommit(ctx, s.exec.Branch) || record.ByHand && k == nil {
			if err := s.saveConflictState(ctx, st, record, nil); err != nil {
				return nil, err
			}
			return nil, s.conflictAnswer(ctx, st, repo.Dir, record)
		}
		if k != nil {
			record.Retry = true
			record.CheckedSnapshot = snapshot
			if earlier := record.Earlier; earlier != nil {
				record.ConsolidatedBy, record.Edited, record.Changes = earlier.ConsolidatedBy, earlier.Edited, earlier.Changes
				record.ResolutionAuthors = earlier.Authors
			}
			return record, nil
		}
		// Journal this restoration too. An empty Tip distinguishes it from the
		// completed conflict transition and lets recovery finish the reset.
		if err := s.writeJoin(ctx, st.ID, partJoin{Base: record.Base, Original: record.Original, Attempt: st.Attempt}); err != nil {
			return nil, err
		}
		_, err = s.recoverPart(ctx, st.ID)
		return nil, err
	}
	if record.ConsolidatedBy != "" {
		if record.Changes, err = compareConsolidation(ctx, repo, record, snapshot); err != nil {
			return nil, err
		}
	} else if k == nil {
		record.Edited = true
	}
	record.CheckedSnapshot = snapshot
	return record, checkPartMarks(ctx, repo, record, nil)
}

func checkPartMarks(ctx context.Context, repo gitrepo.Repo, record *partConflictRecord, additional []string) error {
	if conflicted, err := repo.HasConflicts(ctx); err != nil || conflicted {
		if err != nil {
			return err
		}
		return fail("unresolved_conflicts", "the worktree has unresolved merge conflicts").with("files", record.Files).with("worktree", repo.Dir)
	}
	root, err := os.OpenRoot(repo.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var unresolved []string
	var movedMarks []string
	for _, marks := range record.Marks {
		for _, mark := range marks {
			if strings.Contains(mark, " ") {
				movedMarks = append(movedMarks, mark)
			}
		}
	}
	for _, name := range append(slices.Clone(record.Files), additional...) {
		marks := record.Marks[name]
		if len(marks) == 0 && !slices.Contains(record.Files, name) {
			marks = movedMarks
		}
		if len(marks) == 0 || slices.Contains(unresolved, name) {
			continue
		}
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		if err != nil {
			return err
		}
		body, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(body), "\n") {
			if slices.Contains(marks, strings.TrimSuffix(line, "\r")) {
				unresolved = append(unresolved, name)
				break
			}
		}
	}
	if len(unresolved) > 0 {
		return fail("unresolved_conflicts", "conflict marks are left in: %s. The user must finish them in %s; then repeat with --accept-changes.",
			brief(unresolved), repo.Dir).with("files", unresolved).with("worktree", repo.Dir)
	}
	return nil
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
	manual, err := s.writeAttemptPatch(ctx, evidence, "by-hand", patch)
	return []string{agent, manual}, err
}
