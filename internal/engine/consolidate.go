package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	cleanJoin             = "joined without a conflict"
	manualJoin            = "solved by hand"
	reopenedConsolidation = "reopened"
)

func (s *session) consolidator(writer *workflow.Step) *store.Step {
	if !isPart(writer) || writer.Consolidator {
		return nil
	}
	for i := range s.steps {
		st := &s.steps[i]
		def := s.flow.Step(st.ID)
		if def.Consolidator && unitOf(def) == unitOf(writer) && slices.Contains(def.DependsOn, writer.ID) {
			return st
		}
	}
	return nil
}

func (s *session) conflictWriter(def *workflow.Step) *store.Step {
	if def == nil || !def.Consolidator {
		return nil
	}
	for _, id := range def.DependsOn {
		st, writer, err := s.step(id)
		if err == nil && isPart(writer) && unitOf(writer) == unitOf(def) && st.Status == awaitingClose && exists(s.partConflictPath(id)) {
			return st
		}
	}
	return nil
}

func (s *session) waitingConsolidation(st *store.Step, def *workflow.Step) bool {
	return def.Consolidator && st.Status == pending && st.Reason != reopenedConsolidation && st.Reason != accessDecided && st.Reason != folderMissing && s.conflictWriter(def) == nil
}

func activeConsolidation(st *store.Step) bool {
	return st != nil && (st.Status == running || st.Status == awaitingClose)
}

func (s *session) consolidationDefinition(ctx context.Context, def *workflow.Step, events []store.Event) (*workflow.Step, *consolidationSession, error) {
	if !def.Consolidator {
		return def, nil, nil
	}
	copy := *def
	writer := s.conflictWriter(def)
	conflict := writer != nil
	var repair consolidationRepair
	if !conflict {
		if events == nil {
			var err error
			events, err = s.st.Events(ctx, s.exec.ID)
			if err != nil {
				return nil, nil, err
			}
		}
		repair = repairRequested(events, def.ID)
		writer, _, _ = s.step(repair.Writer)
	}
	var author *consolidationSession
	if writer != nil {
		original := s.flow.Step(writer.ID)
		if len(copy.Agents) == 0 {
			copy.Agents = original.Agents
		}
		copy.TimeoutSeconds = original.TimeoutSeconds
		if s.usesAuthor(def) {
			var err error
			author, err = s.authorSession(ctx, writer.ID, repair.Attempt, conflict)
			if err != nil {
				return nil, nil, err
			}
			copy.Agents = author.candidates(copy.Agents)
		}
		if conflict && copy.InstructionsText == "" {
			copy.InstructionsText = fmt.Sprintf("Git could not join the work of %s with the branch. Solve it in this folder. The marks show the branch's version, the original one and the part's version; HEAD is the branch. Keep what both parts wanted, and change only what that needs, also in other files if necessary. Leave no marks. If the parts contradict each other, do not choose: report \"fail\" and say where. Run the tests that you can.", writer.ID)
		}
	}
	if copy.InstructionsText == "" {
		copy.InstructionsText = "Use the test output and feedback to repair the joined work. Keep what both parts wanted. Run the tests that you can."
	}
	return &copy, author, nil
}

func (s *session) checkConsolidationStart(ctx context.Context, writer *store.Step, accept bool) error {
	if err := s.joinErrors[writer.ID]; err != nil {
		return err
	}
	repo, err := s.stepRepo(writer.ID)
	if err != nil {
		return err
	}
	if !exists(repo.Dir) {
		return fail("worktree_missing", "the folder of %s is gone; reopen the writing step", writer.ID)
	}
	record, err := s.readPartConflict(writer.ID)
	if err != nil {
		return err
	}
	if record == nil {
		return fail("join_recovery_failed", "the conflict record of %s is missing", writer.ID)
	}
	snapshot, err := s.checkConsolidationEdits(ctx, repo, writer.ID, record, accept)
	if err != nil {
		return err
	}
	if record.Tip != s.repo.BranchCommit(ctx, s.exec.Branch) {
		files, err := repo.PartChangedPaths(ctx, record.Marked, snapshot)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return fail("branch_moved", "the branch moved after the conflict of %s. Join it again first: haro step complete %s %s", writer.ID, s.exec.ID, writer.ID)
		}
	}
	if accept {
		if err := record.seeSolution(ctx, repo, snapshot, solutionUser); err != nil {
			return err
		}
		return s.writePartConflict(ctx, writer.ID, record)
	}
	return nil
}

func (s *session) conflictActions(ctx context.Context, repo gitrepo.Repo, r *partConflictRecord) (retry, edited bool) {
	snapshot, err := repo.PartSnapshot(ctx, r.Marked, s.uncommitted())
	if err != nil {
		return false, false
	}
	seen, err := repo.PartChangedPaths(ctx, cmp.Or(r.Seen, r.Marked), snapshot)
	if err != nil || len(seen) != 0 || r.Tip == s.repo.BranchCommit(ctx, s.exec.Branch) {
		return false, err == nil && len(seen) != 0
	}
	marked, err := repo.PartChangedPaths(ctx, r.Marked, snapshot)
	return err == nil && len(marked) == 0, false
}

func (s *session) checkConsolidationEdits(ctx context.Context, repo gitrepo.Repo, writer string, record *partConflictRecord, accept bool) (string, error) {
	snapshot, err := repo.PartSnapshot(ctx, record.Marked, s.uncommitted())
	if err != nil {
		return "", err
	}
	files, err := repo.PartChangedPaths(ctx, cmp.Or(record.Seen, record.Marked), snapshot)
	if err != nil {
		return "", err
	}
	if len(files) > 0 && !accept {
		return "", changedConsolidationFiles(repo, writer, files)
	}
	return snapshot, nil
}

type solutionAuthor uint8

const (
	solutionAgent solutionAuthor = 1 << iota
	solutionUser
)

// seeSolution records which side changed each file since the last observed
// tree. Returning to a known version also restores its attribution.
func (r *partConflictRecord) seeSolution(ctx context.Context, repo gitrepo.Repo, snapshot string, author solutionAuthor) error {
	before := cmp.Or(r.Seen, r.Marked)
	paths, err := repo.PartChangedPaths(ctx, before, snapshot)
	if err != nil {
		return err
	}
	for _, file := range paths {
		original, err := repo.PartPathVersion(ctx, r.Marked, file)
		if err != nil {
			return err
		}
		old, err := repo.PartPathVersion(ctx, before, file)
		if err != nil {
			return err
		}
		next, err := repo.PartPathVersion(ctx, snapshot, file)
		if err != nil {
			return err
		}
		if r.Authors == nil {
			r.Authors = make(map[string]map[string]solutionAuthor)
		}
		versions := r.Authors[file]
		if versions == nil {
			versions = make(map[string]solutionAuthor)
			r.Authors[file] = versions
		}
		if _, known := versions[original]; !known {
			versions[original] = 0
		}
		if _, known := versions[next]; !known {
			versions[next] = versions[old] | author
		}
	}
	if len(paths) > 0 {
		r.Draft = author&solutionAgent != 0
	}
	r.Seen = snapshot
	return nil
}

func (s *session) attributeResolution(ctx context.Context, repo gitrepo.Repo, writer string, r *partConflictRecord, snapshot string, accept bool) error {
	if r.Authors == nil && r.Seen != "" { // conflicts stored before attribution was tracked
		seen := r.Seen
		r.Seen = ""
		author := solutionAgent
		if r.Edited {
			author |= solutionUser
		}
		if err := r.seeSolution(ctx, repo, seen, author); err != nil {
			return err
		}
	}
	files, err := repo.PartChangedPaths(ctx, cmp.Or(r.Seen, r.Marked), snapshot)
	if err != nil {
		return err
	}
	if len(files) > 0 && !accept {
		return changedConsolidationFiles(repo, writer, files)
	}
	if err := r.seeSolution(ctx, repo, snapshot, solutionUser); err != nil {
		return err
	}
	r.Edited = false
	for file, versions := range r.Authors {
		version, err := repo.PartPathVersion(ctx, snapshot, file)
		if err != nil {
			return err
		}
		author := versions[version]
		if author != 0 {
			if r.ResolutionAuthors == nil {
				r.ResolutionAuthors = make(map[string]map[string]solutionAuthor)
			}
			r.ResolutionAuthors[file] = map[string]solutionAuthor{version: author}
		}
		r.Edited = r.Edited || author&solutionUser != 0
		if author&solutionAgent != 0 {
			r.ConsolidatedBy = s.consolidator(s.flow.Step(writer)).ID
		}
	}
	return nil
}

func changedConsolidationFiles(repo gitrepo.Repo, writer string, files []string) error {
	return fail("changed_by_hand", "files in the folder of %s changed while no agent was running: %s. If these are the user's edits, repeat with --accept-changes.", writer, brief(files)).with("files", files).with("worktree", repo.Dir)
}

func (s *session) settleConsolidationFolder(ctx context.Context, writer *store.Step, a *store.Attempt) {
	err := s.seeConsolidationFolder(ctx, writer, s.active(), a.Status == succeeded)
	if err != nil && a.Status == succeeded {
		a.Status, a.Reason, a.Message = failed, "snapshot_failed", err.Error()
		if isCode(err, "unresolved_conflicts") {
			a.Reason = "unresolved_conflicts"
		}
	}
}

func (s *session) seeConsolidationFolder(ctx context.Context, writer *store.Step, repo gitrepo.Repo, check bool) error {
	record, err := s.readPartConflict(writer.ID)
	if err != nil || record == nil {
		return err
	}
	snapshot, err := repo.PartSnapshot(ctx, record.Marked, s.uncommitted())
	if err != nil {
		return err
	}
	if err := record.seeSolution(ctx, repo, snapshot, solutionAgent); err != nil {
		return err
	}
	if err := s.writePartConflict(ctx, writer.ID, record); err != nil {
		return err
	}
	if check {
		return checkConsolidationMarks(ctx, repo, record, record.Seen)
	}
	return nil
}

func checkConsolidationMarks(ctx context.Context, repo gitrepo.Repo, record *partConflictRecord, snapshot string) error {
	paths, err := repo.PartChangedPaths(ctx, record.Marked, snapshot)
	if err != nil {
		return err
	}
	return checkPartMarks(ctx, repo, record, paths)
}

type consolidationChanges struct {
	OtherFiles []string          `json:"other_files"`
	OneSide    map[string]string `json:"one_side"`
}

type consolidationBudget struct {
	Used    int `json:"attempts_used"`
	Allowed int `json:"attempts_allowed"`
}

func (b consolidationBudget) canRetry() bool { return b.Used < b.Allowed }

// ConsolidationView reports the current policy and the files to review.
type ConsolidationView struct {
	Step string `json:"step"`
	consolidationBudget
	consolidationChanges
}

func (s *session) consolidationPolicy(def *workflow.Step) *workflow.Consolidation {
	policy := def.Consolidate
	if policy == nil && def.Group != "" {
		policy = s.flow.Step(def.Group).Consolidate
	}
	return policy
}

func (s *session) asksBeforeConsolidation(def *workflow.Step) bool {
	policy := s.consolidationPolicy(def)
	return policy != nil && policy.Ask
}

func (s *session) usesAuthor(def *workflow.Step) bool {
	policy := s.consolidationPolicy(def)
	return policy != nil && policy.Author
}

func (s *session) consolidationBudget(ctx context.Context, def *workflow.Step) (consolidationBudget, error) {
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return consolidationBudget{}, err
	}
	return s.budgetFromEvents(def, events)
}

func (s *session) budgetFromEvents(def *workflow.Step, events []store.Event) (consolidationBudget, error) {
	var budget consolidationBudget
	if !s.asksBeforeConsolidation(def) {
		budget.Allowed = 2
	}
	for _, event := range events {
		if event.Step != def.ID {
			continue
		}
		if event.Type == "consolidation_allowed" {
			budget.Allowed++
		} else if strings.HasPrefix(event.Type, "attempt_") && event.Type != "attempt_started" {
			var detail struct {
				UsesAttempt bool `json:"uses_attempt"`
			}
			if err := json.Unmarshal(event.Detail, &detail); err != nil {
				return budget, err
			}
			if detail.UsesAttempt {
				budget.Used++
			}
		}
	}
	return budget, nil
}

func (s *session) consolidationStatus(ctx context.Context, def *workflow.Step, events []store.Event, warnings *[]string) (*ConsolidationView, gitrepo.Repo, error) {
	budget, err := s.budgetFromEvents(def, events)
	if err != nil {
		return nil, gitrepo.Repo{}, err
	}
	v := &ConsolidationView{consolidationBudget: budget, consolidationChanges: consolidationChanges{OtherFiles: []string{}, OneSide: map[string]string{}}}
	if writer := s.conflictWriter(def); writer != nil {
		v.Step = writer.ID
		repo, err := s.stepRepo(writer.ID)
		if err != nil || !exists(repo.Dir) {
			return v, repo, err
		}
		record, err := s.readPartConflict(writer.ID)
		if err != nil {
			return nil, repo, err
		}
		if record != nil {
			if record.Seen == "" {
				_, err = repo.PartChangedPaths(ctx, record.Original, record.Marked)
			} else {
				var changes *consolidationChanges
				changes, err = compareConsolidation(ctx, repo, record, record.Seen)
				if err == nil {
					v.consolidationChanges = *changes
				}
			}
			if err != nil {
				*warnings = append(*warnings, fmt.Sprintf("could not read consolidation snapshots for %s: %v", writer.ID, err))
			}
		}
		return v, repo, nil
	}
	solvers, err := s.solversOfItem(events, def, nil, "", nil)
	if err != nil {
		return nil, gitrepo.Repo{}, err
	}
	repair := repairRequested(events, def.ID)
	target := ""
	if solver := solvers[repair.Writer]; solver.closed && solver.by == def.ID && solver.attempt == repair.Attempt {
		target = repair.Writer
	}
	for _, event := range slices.Backward(events) {
		if event.Step != def.ID || event.Type != "step_completed" {
			continue
		}
		var detail struct {
			Writer  string
			Changes *consolidationChanges
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return nil, gitrepo.Repo{}, err
		}
		if solver := solvers[detail.Writer]; solver.closed && solver.by == def.ID && (target == "" || target == detail.Writer) {
			v.Step = detail.Writer
			if detail.Changes != nil {
				v.consolidationChanges = *detail.Changes
			}
			break
		}
	}
	return v, gitrepo.Repo{}, nil
}

func (s *session) consolidationForFailedCheck(def *workflow.Step, events []store.Event) *store.Step {
	if !def.Parallel || unitOf(def).name == "" || def.Type != workflow.Command && !discardsChanges(def) {
		return nil
	}
	ancestors := s.flow.Ancestors(def.ID)
	for i := range s.steps {
		st := &s.steps[i]
		d := s.flow.Step(st.ID)
		if !d.Consolidator || unitOf(d) != unitOf(def) || st.Status != completed {
			continue
		}
		if ancestors[d.ID] {
			return st
		}
		if len(def.Parts) > 0 {
			repair, err := s.lastConsolidatedWriter(events, d)
			if err == nil && s.includedRepairChecks(d, repair.Writer)[def.ID] {
				return st
			}
		}
	}
	return nil
}

func (s *session) includedRepairChecks(def *workflow.Step, writer string) map[string]bool {
	checks := map[string]bool{}
	if writer == "" {
		return checks
	}
	for _, st := range s.steps {
		step := s.flow.Step(st.ID)
		if unitOf(step) != unitOf(def) || step.Type != workflow.Command && !step.ReadOnly || !s.flow.Ancestors(step.ID)[writer] {
			continue
		}
		used := slices.ContainsFunc(s.steps, func(other store.Step) bool {
			later := s.flow.Step(other.ID)
			return other.Status == completed && unitOf(later) == unitOf(def) && !later.Consolidator && isPart(later) && s.flow.Ancestors(other.ID)[step.ID]
		})
		if !used {
			checks[step.ID] = true
		}
	}
	return checks
}

func (s *session) pendingRepairForCheck(ctx context.Context, check *workflow.Step) (string, error) {
	for i := range s.steps {
		st := &s.steps[i]
		step := s.flow.Step(st.ID)
		if !step.Consolidator || unitOf(step) != unitOf(check) || done(st.Status) || s.waitingConsolidation(st, step) || s.conflictWriter(step) != nil {
			continue
		}
		events, err := s.st.Events(ctx, s.exec.ID)
		if err != nil {
			return "", err
		}
		if repair := repairRequested(events, step.ID); s.includedRepairChecks(step, repair.Writer)[check.ID] {
			return step.ID, nil
		}
	}
	return "", nil
}

func (s *session) consolidationChoices(ctx context.Context, def *workflow.Step, writer *store.Step) ([]string, error) {
	choices := []string{fmt.Sprintf("haro step allow %s %s", s.exec.ID, def.ID)}
	if writer == nil {
		if exists(s.partConflictPath(def.ID)) {
			return s.repairConflictChoices(def.ID, consolidationBudget{}), nil
		}
		return append(choices, "haro cancel "+s.exec.ID), nil
	}
	choices = append(choices, fmt.Sprintf("haro step complete %s %s --accept-changes", s.exec.ID, writer.ID),
		fmt.Sprintf("haro step reopen %s %s", s.exec.ID, writer.ID))
	joined, err := s.itemHasJoinedCommit(ctx, def)
	if err != nil {
		return nil, err
	}
	if !joined && s.canOmitConflict(writer, def) {
		choices = append(choices, fmt.Sprintf("haro step skip %s %s --reason <text>", s.exec.ID, def.ID))
	}
	return choices, nil
}

func (s *session) canOmitConflict(writer *store.Step, def *workflow.Step) bool {
	if len(def.Parts) == 0 {
		return true
	}
	_, err := s.unitOmission(writer, s.flow.Step(writer.ID), def.ID)
	return err == nil
}

func (s *session) repairConflictChoices(step string, budget consolidationBudget) []string {
	retry := fmt.Sprintf("haro step run %s %s --detach", s.exec.ID, step)
	if !budget.canRetry() {
		retry = fmt.Sprintf("haro step allow %s %s", s.exec.ID, step)
	}
	return []string{retry, fmt.Sprintf("haro step complete %s %s --accept-changes", s.exec.ID, step)}
}

func (s *session) checkConsolidationBudget(ctx context.Context, def *workflow.Step) error {
	if !def.Consolidator {
		return nil
	}
	budget, err := s.consolidationBudget(ctx, def)
	if err != nil || budget.Used < budget.Allowed {
		return err
	}
	writer := s.conflictWriter(def)
	choices, err := s.consolidationChoices(ctx, def, writer)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("%s has used its %d attempts, and Haro starts no agent for it until the user decides.", def.ID, budget.Allowed)
	if s.asksBeforeConsolidation(def) {
		text = fmt.Sprintf("%s starts no agent until the user decides: the workflow says consolidate: ask.", def.ID)
	}
	step := def.ID
	if writer != nil {
		step = writer.ID
	}
	repo, err := s.stepRepo(step)
	if err != nil {
		return err
	}
	return fail("attempts_used", "%s %s", text, strings.Join(choices, "; ")).with("used", budget.Used).
		with("allowed", budget.Allowed).with("worktree", repo.Dir)
}

func usesConsolidationAttempt(a *store.Attempt, alternative bool) bool {
	if a.Status == cancelled || a.Reason == accessNeeded || a.Reason == folderMissing {
		return false
	}
	switch a.Reason {
	case "setup_failed", "scratch_failed", "start_failed":
		return false
	case "agent_failed":
		return !alternative
	default:
		return true
	}
}

func (s *session) allowConsolidation(ctx context.Context, st *store.Step, def *workflow.Step, folder, command, mode string) (*StatusView, error) {
	if folder != "" || command != "" || mode != "" {
		return nil, fail("invalid_argument", "giving a consolidation attempt does not take --path, --command or --access")
	}
	if s.waitingConsolidation(st, def) || st.Status == skipped || st.Status == running {
		return nil, fail("invalid_state", "%s has no consolidation attempt to allow while it is %s", st.ID, st.Status)
	}
	budget, err := s.consolidationBudget(ctx, def)
	if err != nil {
		return nil, err
	}
	if left := budget.Allowed - budget.Used; left > 0 {
		attempts := "attempt"
		if left != 1 {
			attempts += "s"
		}
		return nil, fail("invalid_state", "%s still has %d %s; run it", st.ID, left, attempts)
	}
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return nil, err
	}
	facts, err := s.consolidationFacts(events, def, nil, "", nil, repairRequested(events, st.ID))
	if err != nil {
		return nil, err
	}
	decided := decideConsolidation(*st, facts, facts.conflict != "" || facts.repair.Writer != "" || st.Status == completed)
	if err := s.st.Update(ctx, func(tx *store.Tx) {
		tx.SaveStep(s.exec.ID, &decided)
		tx.Event(s.exec.ID, st.ID, "consolidation_allowed", map[string]any{"allowed": budget.Allowed + 1})
	}); err != nil {
		return nil, err
	}
	*st = decided
	return s.view(ctx)
}

func compareConsolidation(ctx context.Context, repo gitrepo.Repo, r *partConflictRecord, snapshot string) (*consolidationChanges, error) {
	changes := &consolidationChanges{OtherFiles: []string{}, OneSide: map[string]string{}}
	branch, err := repo.PartChangedPaths(ctx, r.Base, r.Tip)
	if err != nil {
		return nil, err
	}
	part, err := repo.PartChangedPaths(ctx, r.Base, r.Original)
	if err != nil {
		return nil, err
	}
	resolved, err := repo.PartChangedPaths(ctx, r.Marked, snapshot)
	if err != nil {
		return nil, err
	}
	for _, file := range resolved {
		if !slices.Contains(branch, file) && !slices.Contains(part, file) && !slices.Contains(r.Files, file) {
			changes.OtherFiles = append(changes.OtherFiles, file)
		}
	}
	for _, file := range r.Files {
		branch, err := repo.PartPathVersion(ctx, r.Tip, file)
		if err != nil {
			return nil, err
		}
		part, err := repo.PartPathVersion(ctx, r.Original, file)
		if err != nil {
			return nil, err
		}
		if branch == part {
			continue
		}
		version, err := repo.PartPathVersion(ctx, snapshot, file)
		if err != nil {
			return nil, err
		}
		switch version {
		case branch:
			changes.OneSide[file] = "branch"
		case part:
			changes.OneSide[file] = "part"
		}
	}
	return changes, nil
}

func (s *session) closeConsolidation(ctx context.Context, st, writer *store.Step, message string, accept bool) (*StepResult, error) {
	def := s.flow.Step(writer.ID)
	repo, err := s.stepRepo(writer.ID)
	if err != nil {
		return nil, err
	}
	if !exists(repo.Dir) {
		return nil, fail("worktree_missing", "the folder of %s is gone; reopen the writing step", writer.ID)
	}
	s.stepWT = repo
	if err := checkPartIndex(ctx, repo, s.partGitlinkScope(def), s.uncommitted()); err != nil {
		return nil, err
	}
	record, err := s.readPartConflict(writer.ID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, fail("join_recovery_failed", "the conflict record of %s is missing", writer.ID)
	}
	if accept {
		if err := checkPartMarks(ctx, repo, record, nil); err != nil {
			return nil, err
		}
	}
	snapshot, err := s.checkConsolidationEdits(ctx, repo, writer.ID, record, accept)
	if err != nil {
		return nil, err
	}
	if err := checkConsolidationMarks(ctx, repo, record, snapshot); err != nil {
		return nil, err
	}
	if !accept {
		if strays := s.strays(ctx, repo); len(strays) > 0 {
			return nil, fail("unexpected_files", "%s left new files that are also uncommitted in the user's checkout: %s; use --accept-changes if they belong to the task", st.ID, brief(strays)).with("files", strays)
		}
	}
	record.Changes, err = compareConsolidation(ctx, repo, record, snapshot)
	if err != nil {
		return nil, err
	}
	if err := s.attributeResolution(ctx, repo, writer.ID, record, snapshot, accept); err != nil {
		return nil, err
	}
	if record.ConsolidatedBy == "" {
		record.Edited = true
	}
	record.CheckedSnapshot = snapshot
	res := &StepResult{Step: st.ID, Attempts: []AttemptView{}}
	if err := s.closeStep(ctx, writer, def, message, res, record); err != nil {
		return nil, err
	}
	return s.result(ctx, st, res)
}

func consolidationDir(group string) string {
	return path.Join(artifactsDir, strings.ReplaceAll(group, ".", "/"), workflow.ConsolidationFolder)
}

func (s *session) consolidationContext(ctx context.Context, def *workflow.Step, writer *store.Step, section func(string, string)) error {
	r, err := s.readPartConflict(writer.ID)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("the conflict record of %s is missing", writer.ID)
	}
	repo := s.active()
	var conflict strings.Builder
	fmt.Fprintf(&conflict, "Conflicting files: %s. HEAD at the conflict was %s.", strings.Join(r.Files, ", "), r.Tip)
	if s.asksBeforeConsolidation(def) {
		conflict.WriteString(" This workflow uses the user's Git conflict style. If it omits the original version, read the writer's diff for that version.")
	}
	for _, file := range r.Unmarked {
		branch, err := repo.PartPathVersion(ctx, r.Tip, file)
		if err != nil {
			return err
		}
		part, err := repo.PartPathVersion(ctx, r.Original, file)
		if err != nil {
			return err
		}
		verb := func(version string) string {
			if version == "" {
				return "deleted"
			}
			return "changed"
		}
		fmt.Fprintf(&conflict, "\n- %s has no marks: the branch %s it and the part %s it.", file, verb(branch), verb(part))
	}
	section("Conflict", conflict.String())
	root, err := os.OpenRoot(repo.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir := consolidationDir(unitOf(def).name)
	if err := checkArtifactsDir(root); err != nil {
		return err
	}
	for p := dir; p != artifactsDir; p = path.Dir(p) {
		info, err := root.Lstat(p)
		if err == nil && !info.IsDir() {
			return fail("invalid_artifacts", "%s must be a directory in the worktree", p)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	writePatch := func(name, patch string) (string, error) {
		filename := path.Join(dir, name+".patch")
		if err := root.Remove(filename); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if err := root.WriteFile(filename, []byte(patch), 0o644); err != nil {
			return "", err
		}
		return filepath.Join(repo.Dir, filepath.FromSlash(filename)), nil
	}
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return err
	}
	part := func(step, name, patch string, attempt int) error {
		filename, err := writePatch(name, patch)
		if err != nil {
			return err
		}
		var body strings.Builder
		if source := s.flow.Step(step); source != nil {
			if source.Item != nil {
				fmt.Fprintf(&body, "Item %s: %s\n\n%s\n\n", source.Item.ID, source.Item.Title, source.Item.Details)
			}
			if len(def.Parts) > 0 && source.From != "" {
				fmt.Fprintf(&body, "Included workflow %s, as %s.\n\n%s\n\n", source.From, strings.ReplaceAll(source.ArtifactDir(), "/", "."), source.InstructionsText)
				_, completed, _ := attemptStart("", step, attempt, events)
				for i, input := range slices.Concat(source.Requires, source.Uses) {
					producer := s.flow.Producer(input)
					if producer == nil || completed[producer.ID] == 0 {
						continue
					}
					data, err := s.artifactAt(ctx, producer.ID, completed[producer.ID], s.flow.SourceArtifact(input))
					if err != nil {
						return err
					}
					file := path.Join(dir, fmt.Sprintf("%s-input-%d-%s", name, i+1, path.Base(input)))
					if err := root.Remove(file); err != nil && !os.IsNotExist(err) {
						return err
					}
					if err := root.WriteFile(file, data, 0o644); err != nil {
						return err
					}
					fmt.Fprintf(&body, "Input %s: %s\n", input, filepath.Join(repo.Dir, filepath.FromSlash(file)))
				}
			}
		}
		fmt.Fprintf(&body, "Diff: %s\n", filename)
		attempts, err := s.st.Attempts(ctx, s.exec.ID, step)
		if err != nil {
			return err
		}
		for _, a := range attempts {
			if a.Number > attempt {
				break
			}
			if a.Feedback != "" {
				fmt.Fprintf(&body, "\nFeedback: %s\n", a.Feedback)
			}
			if a.Number == attempt && a.Result != nil {
				result, err := json.Marshal(a.Result)
				if err != nil {
					return err
				}
				fmt.Fprintf(&body, "\nReported result: %s\n", result)
			}
		}
		section("Part: "+step, body.String())
		return nil
	}
	patch, err := statefile.Read(r.agentPatch(s.evidenceDir(writer.ID, r.Attempt)))
	if err != nil {
		return err
	}
	if err := part(writer.ID, writer.ID, string(patch), r.Attempt); err != nil {
		return err
	}
	if r.ByHand {
		patch, err := repo.PartPatch(ctx, r.Base, r.Original, nil)
		if err != nil {
			return err
		}
		file, err := writePatch(writer.ID+"-previous-solution", patch)
		if err != nil {
			return err
		}
		section("Previous solution", "Diff: "+file)
	}
	base, _ := s.copyCommit(writer.ID)
	for _, event := range events {
		if event.Type != "step_completed" || event.Step == writer.ID {
			continue
		}
		var close struct {
			Attempt int
			Commit  string
		}
		if err := json.Unmarshal(event.Detail, &close); err != nil {
			return err
		}
		if close.Commit == "" || repo.IsAncestor(ctx, close.Commit, cmp.Or(base, r.Base)) || !repo.IsAncestor(ctx, close.Commit, r.Tip) {
			continue
		}
		patch, err := repo.PartPatch(ctx, close.Commit+"^", close.Commit, nil)
		if err != nil {
			return err
		}
		if err := part(event.Step, fmt.Sprintf("%s-%d", event.Step, close.Attempt), patch, close.Attempt); err != nil {
			return err
		}
	}
	return nil
}

// partSolver says who closed a part the last time, from the close that Haro
// already recorded for it.
type partSolver struct {
	closed   bool
	conflict bool
	byHand   bool
	by       string
	attempt  int
}

// solversOfItem reports, for every writer of the item, how its present close
// was solved. The close that is being recorded comes from result; the others
// come from the close that Haro already recorded, so a second record cannot
// disagree with it.
func (s *session) solversOfItem(events []store.Event, def *workflow.Step, projected map[string]store.Step, closed string, result *StepResult) (map[string]partSolver, error) {
	latest := map[string]int{}
	for i, event := range events {
		if event.Type == "step_completed" && slices.Contains(def.DependsOn, event.Step) {
			latest[event.Step] = i
		}
	}
	solvers := make(map[string]partSolver, len(def.DependsOn))
	for _, id := range def.DependsOn {
		st, writer, err := s.step(id)
		if err != nil {
			return nil, err
		}
		if !isPart(writer) || writer.Consolidator || unitOf(writer) != unitOf(def) {
			continue
		}
		if next, ok := projected[id]; ok {
			st = &next
		}
		solver := partSolver{attempt: st.Attempt}
		if id == closed && result != nil {
			solver.closed, solver.by, solver.byHand = true, result.consolidatedBy, result.joinedByHand
		} else {
			solver.closed = done(st.Status)
			solver.conflict = st.Status == awaitingClose && exists(s.partConflictPath(id))
			if st.Status == completed || st.Reason == wasClosed {
				if i, ok := latest[id]; ok {
					var detail struct {
						Joined   string `json:"joined"`
						JoinedBy string `json:"joined_by"`
					}
					if err := json.Unmarshal(events[i].Detail, &detail); err != nil {
						return nil, err
					}
					solver.by, solver.byHand = detail.JoinedBy, detail.Joined == "by_hand"
				}
			}
		}
		solvers[id] = solver
	}
	return solvers, nil
}

type consolidationRepair struct {
	Writer   string `json:"writer"`
	Attempt  int    `json:"writer_attempt"`
	Feedback string `json:"feedback"`
}

// A join of another writer can interrupt a repair without satisfying it.
func repairRequested(events []store.Event, step string) consolidationRepair {
	for _, event := range slices.Backward(events) {
		if event.Step != step {
			continue
		}
		switch event.Type {
		case "step_reopened":
			var detail struct {
				consolidationRepair
				Reason string `json:"reason"`
			}
			if json.Unmarshal(event.Detail, &detail) == nil && detail.Reason == reopenedConsolidation {
				return detail.consolidationRepair
			}
		case "step_completed":
			var detail struct{ Writer string }
			if json.Unmarshal(event.Detail, &detail) == nil && detail.Writer == "" {
				return consolidationRepair{}
			}
		case "step_skipped":
			return consolidationRepair{}
		}
	}
	return consolidationRepair{}
}

type consolidationFacts struct {
	conflict               string
	conflictFeedback       string
	repair                 consolidationRepair
	solved, manual, closed bool
	omitted                string
}

func (s *session) consolidationFacts(events []store.Event, def *workflow.Step, projected map[string]store.Step, writer string, result *StepResult, repair consolidationRepair) (consolidationFacts, error) {
	solvers, err := s.solversOfItem(events, def, projected, writer, result)
	if err != nil {
		return consolidationFacts{}, err
	}
	facts := consolidationFacts{closed: true}
	for _, id := range def.DependsOn {
		solver, ok := solvers[id]
		if !ok {
			continue
		}
		if facts.conflict == "" && solver.conflict {
			facts.conflict = id
		}
		facts.solved = facts.solved || solver.by == def.ID && solver.closed
		facts.manual = facts.manual || solver.byHand && solver.closed
		facts.closed = facts.closed && solver.closed
	}
	if solver := solvers[repair.Writer]; solver.by == def.ID && solver.attempt == repair.Attempt {
		facts.repair = repair
	}
	return facts, nil
}

func decideConsolidation(st store.Step, facts consolidationFacts, keepAttempt bool) store.Step {
	if st.Status == running || keepAttempt {
		return st
	}
	previous := st.Status
	st.Status, st.Reason, st.Feedback = pending, "", ""
	switch {
	case facts.omitted != "":
		st.Status, st.Reason = skipped, facts.omitted
	case facts.conflict != "":
		st.Reason, st.Feedback = joinConflict, facts.conflictFeedback
	case facts.repair.Writer != "":
		st.Reason, st.Feedback = reopenedConsolidation, facts.repair.Feedback
	case facts.solved:
		st.Status = completed
	case facts.closed:
		st.Status, st.Reason = skipped, cleanJoin
		if facts.manual {
			st.Reason = manualJoin
		}
	}
	if previous != completed || st.Status != completed {
		st.Commit = ""
	}
	return st
}

func (s *session) lastConsolidatedWriter(events []store.Event, def *workflow.Step) (consolidationRepair, error) {
	solvers, err := s.solversOfItem(events, def, nil, "", nil)
	if err != nil {
		return consolidationRepair{}, err
	}
	for _, event := range slices.Backward(events) {
		if solver := solvers[event.Step]; event.Type == "step_completed" && solver.by == def.ID && solver.closed {
			return consolidationRepair{Writer: event.Step, Attempt: solver.attempt}, nil
		}
	}
	return consolidationRepair{}, nil
}
