package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	maxArtifact    = 1024 * 1024
	maxNotInBranch = 50
)

// CompleteStep closes a step because the orchestrator accepted its work.
// message is the commit message, or "" for a generic one. acceptChanges commits
// files that seem to come from another tool.
func (e *Engine) CompleteStep(ctx context.Context, id, step, message string, acceptChanges bool) (*StepResult, error) {
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	st, def, err := s.work(step)
	if err != nil {
		return nil, err
	}
	if err := s.transitionBlocker(ctx, st, def, closeStep, nil); err != nil {
		return nil, err
	}
	if writer := s.conflictWriter(def); writer != nil {
		return s.closeConsolidation(ctx, st, writer, message, acceptChanges)
	}
	var conflict *partConflictRecord
	if hasOwnFolder(def) {
		repo, err := s.stepRepo(step)
		if err != nil {
			return nil, fail("worktree_missing", "the copy with the work of %s is gone; run the step again", step)
		}
		s.stepWT = repo
		if !exists(repo.Dir) {
			return nil, fail("worktree_missing", "the copy with the work of %s is gone; run the step again", step)
		}
		if isPart(def) {
			if err := checkPartIndex(ctx, repo, s.partGitlinkScope(def), s.uncommitted()); err != nil {
				return nil, err
			}
			conflict, err = s.checkPartResolution(ctx, st, acceptChanges)
			if err != nil {
				return nil, err
			}
		}
	} else {
		if !exists(s.wt.Dir) {
			return nil, fail("worktree_missing", "the worktree with the work of %s is gone; run the step again", step)
		}
	}
	if !discardsChanges(def) && !acceptChanges {
		if strays := s.strays(ctx, s.active()); len(strays) > 0 {
			return nil, fail("unexpected_files", "%s left new files that are also uncommitted in the user's checkout, so another tool may have created them: %s. If they are not part of the task, add their path to worktree.ignore in .haro/config.yaml and close the step again; if they are, repeat with --accept-changes", step, brief(strays)).with("files", strays)
		}
	}
	res := &StepResult{Step: step, Attempts: []AttemptView{}}
	if err := s.closeStep(ctx, st, def, message, res, conflict); err != nil {
		return nil, err
	}
	return s.result(ctx, st, res)
}

// closeStep validates and keeps the artifacts, commits the work and records
// the step as completed, with the steps that its lists ask for. If it is cut
// short, closing again continues safely.
func (s *session) closeStep(ctx context.Context, st *store.Step, def *workflow.Step, message string, res *StepResult, conflict *partConflictRecord) error {
	if discardsChanges(def) {
		return s.closeCopy(ctx, st, def, res)
	}
	if !isPart(def) {
		if _, err := s.checkBranch(ctx); err != nil {
			return err
		}
	}
	repo := s.active()
	if conflicts, err := repo.HasConflicts(ctx); err != nil {
		return err
	} else if conflicts {
		return fail("unresolved_conflicts", "the worktree has unresolved merge conflicts")
	}
	if err := repo.Reveal(ctx); err != nil {
		return err
	}
	var artifacts []store.Artifact
	var lists map[string][]workflow.Item
	var err error
	if conflict != nil && (conflict.ConsolidatedBy != "" || conflict.Seen != "" || conflict.SavedArtifacts || conflict.Retry) {
		artifacts, lists, err = s.savedPartArtifacts(st, def)
	} else {
		artifacts, lists, err = s.keepArtifacts(st, def)
	}
	if err != nil {
		return err
	}
	if message = strings.TrimSpace(message); message == "" {
		message = fmt.Sprintf("haro(%s): %s", s.exec.Workflow, st.ID)
	}
	message += fmt.Sprintf("\n\nHaro-Execution: %s\nHaro-Step: %s\nHaro-Attempt: %d", s.exec.ID, st.ID, st.Attempt)
	if conflict != nil && conflict.ConsolidatedBy != "" {
		message += "\nHaro-Consolidated-By: " + conflict.ConsolidatedBy
	}
	var head string
	previousHead := s.exec.HeadCommit
	if isPart(def) {
		head, err = s.joinPart(ctx, st, message, conflict)
		if err == nil {
			join, readErr := s.readJoin(st.ID)
			previousHead, err = join.Tip, readErr
			res.joinEvidence(join)
		}
	} else {
		if err := repo.CommitAll(ctx, message, s.exec.HeadCommit, s.uncommitted()); err != nil {
			return fail("commit_failed", "%v", err)
		}
		if left, err := repo.Changes(ctx, s.uncommitted()); err != nil {
			return err
		} else if len(left) > 0 {
			return fail("commit_incomplete", "some changes are still uncommitted: %s", brief(left))
		}
		head, err = s.checkBranch(ctx)
	}
	if err != nil {
		return err
	}
	if !isPart(def) {
		res.NotInBranch = s.notInBranch(ctx)
	}
	if err := s.recordClose(ctx, st, head, previousHead, artifacts, lists, res); err != nil {
		return err
	}
	if isPart(def) {
		if err := s.clearClosedPartJoin(context.WithoutCancel(ctx), st.ID); err != nil {
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("could not clear the recorded join of %s: %v", st.ID, err))
		}
	}
	return nil
}

func (s *session) recordClose(ctx context.Context, st *store.Step, head, previousHead string, artifacts []store.Artifact, lists map[string][]workflow.Item, res *StepResult) error {
	closed, execution := *st, *s.exec
	closed.Status, closed.Reason, closed.Commit = completed, "", ""
	if isPart(s.flow.Step(st.ID)) {
		if err := s.retirePart(&closed); err != nil {
			return err
		}
	}
	if head != previousHead {
		closed.Commit = head
	}
	// Recovery can finish recording an earlier join after the branch advanced.
	if !s.repo.IsAncestor(ctx, head, execution.HeadCommit) {
		execution.HeadCommit = head
	}
	res.Artifacts = artifacts
	steps, items, err := s.relist(ctx, lists)
	if err != nil {
		return err
	}
	res.Items = items
	if len(lists) > 0 {
		if err := s.retireRelistedParts(steps); err != nil {
			return err
		}
	}
	id := s.exec.ID
	k := s.consolidator(s.flow.Step(st.ID))
	var closedK store.Step
	if k != nil {
		events, err := s.st.Events(ctx, id)
		if err != nil {
			return err
		}
		def := s.flow.Step(k.ID)
		repair := repairRequested(events, k.ID)
		before, err := s.consolidationFacts(events, def, nil, "", nil, repair)
		if err != nil {
			return err
		}
		after, err := s.consolidationFacts(events, def, nil, st.ID, res, repair)
		if err != nil {
			return err
		}
		closedK = decideConsolidation(*k, after, before.repair.Writer != "" && before.conflict == "" && after.conflict == "" && before.repair == after.repair)
	} else if def := s.flow.Step(st.ID); def.Consolidator {
		events, err := s.st.Events(ctx, id)
		if err != nil {
			return err
		}
		facts, err := s.consolidationFacts(events, def, nil, "", nil, consolidationRepair{})
		if err != nil {
			return err
		}
		decided := decideConsolidation(closed, facts, false)
		closed.Status, closed.Reason, closed.Feedback = decided.Status, decided.Reason, decided.Feedback
	}
	err = s.st.Update(ctx, func(tx *store.Tx) {
		for _, a := range artifacts {
			tx.SaveArtifact(id, st.ID, st.Attempt, a)
		}
		if len(lists) > 0 {
			s.placeRelistedSteps(tx, steps)
		}
		tx.SaveStep(id, &closed)
		if k != nil {
			tx.SaveStep(id, &closedK)
			if res.consolidatedBy == k.ID {
				tx.Event(id, k.ID, "step_completed", map[string]any{"attempt": k.Attempt, "writer": st.ID, "changes": res.consolidationChanges})
			} else if closedK.Status == skipped && closedK.Status != k.Status {
				tx.Event(id, k.ID, "step_skipped", map[string]any{"reason": closedK.Reason})
			}
		}
		tx.SaveExecution(&execution)
		detail := map[string]any{"attempt": st.Attempt, "commit": closed.Commit, "not_in_branch": res.NotInBranch}
		if res.joinedByHand {
			detail["joined"] = "by_hand"
		}
		if res.consolidatedBy != "" {
			detail["joined_by"] = res.consolidatedBy
			if !res.joinedByHand {
				detail["joined"] = "consolidated"
			}
		}
		tx.Event(id, st.ID, "step_completed", detail)
		if len(lists) > 0 {
			tx.Event(id, st.ID, "items_updated", map[string]any{"items": res.Items})
		}
	})
	if err != nil {
		return err
	}
	*st, *s.exec = closed, execution
	if k != nil {
		*k = closedK
	}
	if len(lists) > 0 {
		return s.read(context.WithoutCancel(ctx))
	}
	return nil
}

func (res *StepResult) joinEvidence(join partJoin) {
	res.NotInBranch, res.Warning = join.NotInBranch, join.Warning
	res.joinedByHand = join.Edited || join.ByHand && join.RetryOriginal == "" && join.ConsolidatedBy == ""
	res.consolidatedBy, res.consolidationChanges = join.ConsolidatedBy, join.ConsolidationChanges
}

func (s *session) closeCopy(ctx context.Context, st *store.Step, def *workflow.Step, res *StepResult) error {
	artifacts, lists, err := s.keepArtifacts(st, def)
	if err != nil {
		return err
	}
	repo, err := s.stepRepo(st.ID)
	if err != nil {
		return err
	}
	discarded, keep := s.saveCopyChanges(ctx, st.ID, st.Attempt, repo)
	if isCompareCandidate(def) && keep != "" {
		return fail("patch_failed", "the changes of %s could not be saved as a patch: %s", st.ID, keep)
	}
	s.rememberCopy(st.ID, discarded, keep)
	st.Status, st.Reason, st.Commit = completed, "", ""
	res.Artifacts, res.DiscardedChanges = artifacts, discarded
	if len(discarded) > 0 && keep == "" && s.flow.Compare == nil {
		res.Warning = discardedChangesWarning(st.ID, s.exec.Branch, s.evidenceDir(st.ID, st.Attempt), discarded)
	}
	steps, items, err := s.relist(ctx, lists)
	if err != nil {
		return err
	}
	res.Items = items
	if len(lists) > 0 {
		if err := s.retireRelistedParts(steps); err != nil {
			return err
		}
	}
	id := s.exec.ID
	err = s.st.Update(ctx, func(tx *store.Tx) {
		for _, a := range artifacts {
			tx.SaveArtifact(id, st.ID, st.Attempt, a)
		}
		tx.SaveStep(id, st)
		tx.Event(id, st.ID, "step_completed", map[string]any{"attempt": st.Attempt, "discarded_changes": discarded})
		if len(lists) > 0 {
			s.placeRelistedSteps(tx, steps)
			tx.Event(id, st.ID, "items_updated", map[string]any{"items": res.Items})
		}
	})
	if err != nil || len(lists) == 0 {
		return err
	}
	return s.read(context.WithoutCancel(ctx))
}

func discardedChangesWarning(step, branch, evidence string, changes []string) string {
	return fmt.Sprintf("%s changed files, and they are not in the branch because the step has read_only: %s. They are saved in %s. If they belong in the result, apply that patch on branch %s and commit it. To let the step change code, remove read_only from it in the workflow and start a new execution; this one keeps the workflow it started with. If they are only files left by tests or a build, there is nothing to do",
		step, brief(changes), filepath.Join(evidence, "changes.patch"), branch)
}

// notInBranch lists files present in the worktree that git or the project
// configuration ignore, so nobody assumes they were kept.
func (s *session) notInBranch(ctx context.Context) []string {
	ignored, _ := s.ignoredPaths(ctx, s.wt)
	return limitNotInBranch(append(ignored, s.undeclaredArtifacts()...))
}

func (s *session) ignoredPaths(ctx context.Context, repo gitrepo.Repo) ([]string, error) {
	ignored, err := repo.Ignored(ctx, append([]string{artifactsDir}, s.cfg.Worktree.Copy...))
	for _, p := range s.cfg.Worktree.Ignore {
		// Git may ignore the same path, a folder above it or files inside it.
		name := filepath.Join(repo.Dir, filepath.FromSlash(p))
		present := exists(name)
		if repo.Dir != s.wt.Dir {
			_, statErr := os.Lstat(name)
			present = !errors.Is(statErr, fs.ErrNotExist)
		}
		if !present || slices.ContainsFunc(ignored, func(i string) bool { return within(p, i) }) {
			continue
		}
		ignored = append(slices.DeleteFunc(ignored, func(i string) bool { return within(i, p) }), p)
	}
	return ignored, err
}

func limitNotInBranch(ignored []string) []string {
	if extra := len(ignored) - maxNotInBranch; extra > 0 {
		ignored = append(ignored[:maxNotInBranch], fmt.Sprintf("and %d more", extra))
	}
	return ignored
}

// within reports whether a path is dir or is inside it.
func within(p, dir string) bool {
	return strings.HasPrefix(path.Clean(filepath.ToSlash(p))+"/", path.Clean(filepath.ToSlash(dir))+"/")
}

// undeclaredArtifacts lists files in the artifacts folder that neither a step
// declares nor Haro writes.
func (s *session) undeclaredArtifacts() []string {
	return s.undeclaredArtifactsIn(s.wt.Dir)
}

func (s *session) undeclaredArtifactsIn(dir string) []string {
	list, _ := s.listUndeclaredArtifacts(dir)
	return list
}

func (s *session) listUndeclaredArtifacts(dir string) ([]string, error) {
	var list []string
	base := filepath.Join(dir, filepath.FromSlash(artifactsDir))
	var failures []error
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				failures = append(failures, err)
			}
			return nil
		}
		if d.IsDir() {
			for _, step := range s.flow.Steps {
				if step.Consolidator && len(step.Parts) > 0 && filepath.Join(dir, filepath.FromSlash(consolidationDir(unitOf(&step).name))) == p {
					return filepath.SkipDir
				}
				if step.Type == workflow.Group && filepath.Join(dir, filepath.FromSlash(consolidationDir(step.ID))) == p && slices.ContainsFunc(step.Steps, func(member workflow.Step) bool { return member.Consolidator }) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if name, err := filepath.Rel(base, p); err == nil && name != workflow.ChangesFile && s.flow.Producer(filepath.ToSlash(name)) == nil {
			list = append(list, artifactsDir+"/"+filepath.ToSlash(name))
		}
		return nil
	})
	return list, errors.Join(append(failures, err)...)
}

// readProduced returns the files of an earlier attempt that a step produces.
func (s *session) readProduced(def *workflow.Step) (map[string][]byte, error) {
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	files := map[string][]byte{}
	for _, name := range def.Produces {
		file := path.Join(artifactsDir, name)
		if info, err := root.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > maxArtifact {
			continue
		}
		if files[name], err = root.ReadFile(file); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// clearProduced moves files that an attempt left in the artifacts folder out
// of the worktree, so that an old result cannot pass for a new one.
func (s *session) clearProduced(names []string, to string) error {
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range names {
		// Opening the folder through root proves it is inside the worktree.
		dir, err := root.OpenRoot(path.Dir(path.Join(artifactsDir, name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fail("invalid_artifacts", "%s: %v", name, err)
		}
		_, statErr := dir.Lstat(path.Base(name))
		_ = dir.Close()
		if statErr != nil {
			continue
		}
		target := filepath.Join(to, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := move(filepath.Join(s.active().Dir, filepath.FromSlash(path.Join(artifactsDir, name))), target); err != nil {
			return err
		}
	}
	return nil
}

// checkArtifactsDir rejects an artifacts folder that leads somewhere else.
func checkArtifactsDir(root *os.Root) error {
	for _, dir := range []string{path.Dir(artifactsDir), artifactsDir} {
		if info, err := root.Lstat(dir); err == nil && !info.IsDir() {
			return fail("invalid_artifacts", "%s must be a folder, not a link or a file; fix it in the worktree", dir)
		}
	}
	return nil
}

func (s *session) artifactStore(step string, attempt int) string {
	return s.runDir(s.exec.ID, "artifacts", step, strconv.Itoa(attempt))
}

// keepArtifacts checks the declared artifacts and saves a copy of each. It also
// returns the lists among them, which it leaves complete in the worktree too.
func (s *session) keepArtifacts(st *store.Step, def *workflow.Step) ([]store.Artifact, map[string][]workflow.Item, error) {
	if len(def.Produces) == 0 {
		return nil, nil, nil
	}
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	if err := checkArtifactsDir(root); err != nil {
		return nil, nil, err
	}
	contents := map[string][]byte{}
	var problems []string
	for _, name := range def.Produces {
		file := path.Join(artifactsDir, name)
		info, err := root.Lstat(file)
		switch {
		case err != nil:
			problems = append(problems, name+": missing")
		case !info.Mode().IsRegular():
			problems = append(problems, name+": not a regular file")
		case info.Size() == 0:
			problems = append(problems, name+": empty")
		case info.Size() > maxArtifact:
			problems = append(problems, fmt.Sprintf("%s: larger than %d bytes", name, maxArtifact))
		default:
			if contents[name], err = root.ReadFile(file); err != nil {
				problems = append(problems, name+": "+err.Error())
			}
		}
	}
	if len(problems) > 0 {
		return nil, nil, fail("invalid_artifacts", "%s did not leave the expected files in %s: %s", st.ID, artifactsDir, strings.Join(problems, "; ")).with("artifacts", problems)
	}
	lists, err := s.lists(def, contents)
	if err != nil {
		return nil, nil, err
	}
	for name := range lists {
		// Reading it through root proved that its folder is inside the worktree.
		if err := writeOnce(filepath.Join(s.active().Dir, filepath.FromSlash(path.Join(artifactsDir, name))), string(contents[name])); err != nil {
			return nil, nil, err
		}
	}
	var list []store.Artifact
	for _, name := range def.Produces {
		data := contents[name]
		if err := writeFile(filepath.Join(s.artifactStore(st.ID, st.Attempt), filepath.FromSlash(name)), data); err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(data)
		list = append(list, store.Artifact{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	}
	return list, lists, nil
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// closedArtifact returns an artifact as it was when its step was closed.
func (s *session) closedArtifact(ctx context.Context, name string) ([]byte, error) {
	producer := s.flow.Producer(name)
	if producer == nil {
		return nil, fail("missing_artifact", "%s has no producer", name)
	}
	st, _, err := s.step(producer.ID)
	if err != nil {
		return nil, err
	}
	if st.Status != completed {
		return nil, fail("missing_artifact", "%s is not available: %s is %s", name, st.ID, st.Status)
	}
	return s.artifactAt(ctx, st.ID, st.Attempt, name)
}

// artifactAt returns an artifact of a closed attempt, read from its saved copy
// and checked against its recorded checksum.
func (s *session) artifactAt(ctx context.Context, step string, attempt int, name string) ([]byte, error) {
	records, err := s.st.Artifacts(ctx, s.exec.ID, step, attempt)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.Name != name {
			continue
		}
		data, err := statefile.Read(filepath.Join(s.artifactStore(step, attempt), filepath.FromSlash(name)))
		if err != nil {
			return nil, fail("missing_artifact", "the saved copy of %s cannot be read: %v", name, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != r.SHA256 {
			return nil, fail("artifact_changed", "the saved copy of %s was modified", name)
		}
		return data, nil
	}
	return nil, fail("missing_artifact", "%s has no record of %s", step, name)
}

// input is an artifact that a step works with.
type input struct {
	name     string
	data     []byte
	notGiven bool
	// skipped is the step that did not produce it, or nil.
	skipped *store.Step
}

// inputs returns the artifacts of requires and uses, as they were closed.
func (s *session) inputs(ctx context.Context, def *workflow.Step) ([]input, error) {
	if isCompareAgent(def) && s.flow.Compare != nil {
		return s.compareInputs()
	}
	var list []input
	for _, name := range slices.Concat(def.Requires, def.Uses) {
		in := input{name: name}
		producer := s.flow.Producer(name)
		if producer == nil {
			if slices.Contains(def.Uses, name) && (def.From != "" || slices.Contains(s.flow.Inputs, name)) {
				in.notGiven = true
				list = append(list, in)
				continue
			}
			return nil, fail("missing_artifact", "%s has no producer", name)
		}
		st, _, err := s.step(producer.ID)
		if err != nil {
			return nil, err
		}
		if st.Status == skipped && slices.Contains(def.Uses, name) {
			in.skipped = st
		} else if in.data, err = s.closedArtifact(ctx, s.flow.SourceArtifact(name)); err != nil {
			return nil, err
		}
		list = append(list, in)
	}
	return list, nil
}

func (s *session) compareInputs() ([]input, error) {
	var list []input
	for _, ci := range s.flow.Compare.Inputs {
		in := input{name: ci.Name}
		switch {
		case ci.Producer == "":
			in.notGiven = true
		case ci.Skipped != "":
			in.skipped = &store.Step{ID: ci.Producer, Reason: ci.Skipped}
		default:
			data, err := statefile.Read(filepath.Join(s.runDir(s.exec.ID, "inputs"), filepath.FromSlash(ci.Name)))
			if err != nil {
				return nil, fail("missing_artifact", "the saved input %s cannot be read: %v", ci.Name, err)
			}
			in.data = data
		}
		list = append(list, in)
	}
	return list, nil
}

// artifactFolder is where the step's instructions expect to find its files.
func (s *session) artifactFolder(def *workflow.Step) string {
	if isCompareJudge(def) && s.flow.Compare != nil {
		return (workflow.Step{ID: s.flow.Compare.Step}).ArtifactDir()
	}
	return def.ArtifactDir()
}

// restoreArtifacts puts the artifacts that a step works with in the worktree
// exactly as they were closed, whatever later steps did to them.
func (s *session) restoreArtifacts(ctx context.Context, def *workflow.Step) error {
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := checkArtifactsDir(root); err != nil {
		return err
	}
	if err := root.MkdirAll(path.Join(artifactsDir, s.artifactFolder(def)), 0o755); err != nil {
		return fail("worktree_failed", "%v", err)
	}
	inputs, err := s.inputs(ctx, def)
	if err != nil {
		return err
	}
	for _, in := range inputs {
		file := path.Join(artifactsDir, in.name)
		if in.notGiven {
			if err := removeStaleInput(root, in.name); err != nil {
				return fail("worktree_failed", "%v", err)
			}
			continue
		}
		if in.skipped != nil { // it could have left one before it was skipped
			if err := root.RemoveAll(file); err != nil {
				return fail("worktree_failed", "%v", err)
			}
			continue
		}
		if err := root.MkdirAll(path.Dir(file), 0o755); err != nil {
			return fail("worktree_failed", "%v", err)
		}
		_ = root.Remove(file) // never write through a link left by an agent
		if err := root.WriteFile(file, in.data, 0o644); err != nil {
			return fail("worktree_failed", "%v", err)
		}
	}
	if isCompareJudge(def) && s.flow.Compare != nil {
		if err := s.restoreJudgeResults(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

func removeStaleInput(root *os.Root, name string) error {
	artifacts, err := root.OpenRoot(artifactsDir)
	if err != nil {
		return err
	}
	defer func() { _ = artifacts.Close() }()
	// A stale input is one file. Keep files under a directory with the same name.
	if err := artifacts.Remove(name); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// unsaved explains what would be lost by removing the worktree, or returns "".
func (s *session) unsaved(ctx context.Context) (string, error) {
	if _, err := s.checkBranch(ctx); err != nil {
		return "", err
	}
	if err := s.wt.Reveal(ctx); err != nil {
		return "", err
	}
	// Files under worktree.ignore count when git tracks them.
	changes, err := s.wt.TrackedChanges(ctx, []string{artifactsDir})
	if err != nil {
		return "", err
	}
	others, err := s.wt.Changes(ctx, s.uncommitted())
	if err != nil {
		return "", err
	}
	if changes = append(changes, others...); len(changes) > 0 {
		return "it has uncommitted changes: " + brief(changes), nil
	}
	nested, err := s.wt.NestedWithLocalWork(ctx)
	if err != nil {
		return "", err
	}
	if len(nested) > 0 {
		return "these repositories inside it have work that exists nowhere else: " + brief(nested), nil
	}
	before := map[string]string{}
	data, err := statefile.Read(s.runDir(s.exec.ID, "copied.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil // it was never prepared, so nothing ran in it
	}
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &before); err != nil {
		return "", err
	}
	return s.editedCopies(s.wt.Dir, before)
}

func (s *session) editedCopies(dir string, before map[string]string) (string, error) {
	now, err := s.copiedFiles(dir)
	if err != nil {
		return "", err
	}
	var edited []string
	for name, sum := range now {
		if before[name] != sum {
			edited = append(edited, name)
		}
	}
	if len(edited) > 0 {
		slices.Sort(edited)
		return "files copied from your checkout were changed: " + brief(edited), nil
	}
	return "", nil
}

// finish removes the scratch folders of the closed steps, and the worktree once
// everything is closed and saved.
func (s *session) finish(ctx context.Context) (*StatusView, error) {
	ctx = context.WithoutCancel(ctx)
	warnings := s.cleanScratch(ctx)
	warnings = append(warnings, s.cleanCopies(ctx)...)
	finished := s.status() == completed
	if finished && parallelWritingScope(s.flow).active() {
		if err := s.cleanExecutionPartObjects(ctx); err != nil {
			warnings = append(warnings, "could not clean the execution's snapshot refs: "+err.Error())
		}
	}
	var warning string
	if finished && exists(s.wt.Dir) {
		reason, err := s.unsaved(ctx)
		if err == nil && reason == "" && len(s.undeclaredArtifacts()) > 0 {
			leftover := s.runDir(s.exec.ID, "leftover")
			if exists(leftover) {
				leftover += "-" + time.Now().UTC().Format("20060102T150405.000000000")
			}
			err = move(filepath.Join(s.wt.Dir, filepath.FromSlash(artifactsDir)), leftover)
		}
		switch {
		case err != nil:
			warning = "the worktree was kept: " + err.Error()
		case reason != "":
			warning = "the worktree was kept because " + reason
		default:
			if err := s.repo.RemoveWorktree(ctx, s.wt.Dir); err != nil {
				warning = "the worktree could not be removed: " + err.Error()
			}
		}
	}
	if warning != "" {
		warnings = append(warnings, warning)
	}
	v, err := s.view(ctx)
	if err == nil {
		v.Warnings = append(v.Warnings, warnings...)
		err = s.addFinishTime(ctx, v)
	}
	return v, err
}

// ReportStep summarizes one step in the report.
type ReportStep struct {
	StepView
	Joined    string           `json:"joined,omitempty"`
	JoinedBy  string           `json:"joined_by,omitempty"`
	History   []AttemptView    `json:"history"`
	Artifacts []store.Artifact `json:"artifacts,omitempty"`
	// Warning repeats what a read-only step changed, for whoever missed it.
	Warning string `json:"warning,omitempty"`
}

// ReportView lists what an execution changed and how.
type ReportView struct {
	ID          string             `json:"execution_id"`
	Workflow    string             `json:"workflow"`
	Status      string             `json:"status"`
	Branch      string             `json:"branch"`
	BaseCommit  string             `json:"base_commit"`
	HeadCommit  string             `json:"head_commit"`
	Since       *workflow.Since    `json:"since,omitempty"`
	Changes     []gitrepo.Change   `json:"changes"`
	Commits     []gitrepo.LogEntry `json:"commits"`
	Uncommitted []string           `json:"uncommitted_changes,omitempty"`
	Steps       []ReportStep       `json:"steps"`
	// CostUSD is the known total cost, with the estimated part beside it.
	CostUSD          *float64          `json:"cost_usd,omitempty"`
	EstimatedCostUSD *float64          `json:"estimated_cost_usd,omitempty"`
	Access           []store.Approval  `json:"approved_access,omitempty"`
	Events           []store.Event     `json:"events"`
	Comparison       *ComparisonReport `json:"comparison,omitempty"`
	Warnings         []string          `json:"warnings,omitempty"`
}

// Report describes the result of an execution, from its first commit to the
// last one Haro recorded.
func (e *Engine) Report(ctx context.Context, id string) (*ReportView, error) {
	state, err := e.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	r := &ReportView{ID: id, Workflow: state.Workflow, Status: state.Status, Branch: state.Branch, BaseCommit: state.BaseCommit,
		HeadCommit: state.HeadCommit, Since: state.Since, Uncommitted: state.Uncommitted, Steps: []ReportStep{}, Warnings: state.Warnings}
	comparison := isComparisonWorkflow(state.Workflow)
	if comparison {
		r.Changes, r.Commits = []gitrepo.Change{}, []gitrepo.LogEntry{}
	} else {
		if r.Changes, err = e.repo.Diff(ctx, r.BaseCommit, r.HeadCommit); err != nil {
			return nil, fail("report_failed", "%v", err)
		}
		if r.Commits, err = e.repo.Log(ctx, r.BaseCommit, r.HeadCommit); err != nil {
			return nil, fail("report_failed", "%v", err)
		}
		if tip := e.repo.BranchCommit(ctx, r.Branch); tip != r.HeadCommit {
			if tip == "" {
				r.Warnings = append(r.Warnings, "the branch no longer exists")
			} else {
				r.Warnings = append(r.Warnings, "the branch has moved since the last closed step; this report covers up to head_commit")
			}
		}
	}
	var total, estimated *float64
	usedAgent := false
	for _, v := range state.Steps {
		step := ReportStep{StepView: v}
		if !comparison && v.ReadOnly && v.Status == completed {
			if step.Warning, err = e.discardWarning(ctx, state, &v); err != nil {
				return nil, err
			}
		}
		if step.History, err = e.StepOutput(ctx, id, v.ID); err != nil {
			return nil, err
		}
		for i := range step.History {
			h := &step.History[i]
			usedAgent = usedAgent || h.Harness != ""
			total = plus(total, h.CostUSD)
			estimated = plus(estimated, h.EstimatedCostUSD)
			h.Output = "" // available with 'haro step output'
		}
		if v.Status == completed {
			if step.Artifacts, err = e.st.Artifacts(ctx, id, v.ID, v.Attempts); err != nil {
				return nil, err
			}
		}
		r.Steps = append(r.Steps, step)
	}
	if !usedAgent { // commands cost nothing; the unknown cost of an agent is absent
		zero := 0.0
		total = &zero
	}
	r.CostUSD, r.EstimatedCostUSD = total, estimated
	if r.Access, err = e.st.Approvals(ctx, id); err != nil {
		return nil, err
	}
	r.Events, err = e.st.Events(ctx, id)
	if err != nil {
		return nil, err
	}
	joins, err := reportJoins(r.Events)
	if err != nil {
		return nil, err
	}
	for i := range r.Events {
		event := &r.Events[i]
		if !strings.HasPrefix(event.Type, "attempt_") {
			continue
		}
		var detail map[string]json.RawMessage
		if json.Unmarshal(event.Detail, &detail) != nil || detail["agent_exited"] == nil && detail["gave_way"] == nil {
			continue
		}
		delete(detail, "agent_exited")
		delete(detail, "gave_way")
		event.Detail, err = json.Marshal(detail)
		if err != nil {
			return nil, err
		}
	}
	for i := range r.Steps {
		step := &r.Steps[i]
		if step.writingPart && step.Consolidation == nil {
			switch {
			case step.Status == completed:
				join := joins[step.ID]
				step.Joined, step.JoinedBy = join.kind, join.by
			case step.Status == skipped && step.Reason != removedFromList:
				step.Joined = "left_out"
			}
		}
	}
	if comparison {
		sess, err := e.load(ctx, id)
		if err != nil {
			return nil, err
		}
		if r.Comparison, err = sess.comparisonReport(ctx); err != nil {
			return nil, err
		}
	}
	return r, nil
}

type reportedJoin struct {
	kind string
	by   string
}

func reportJoins(events []store.Event) (map[string]reportedJoin, error) {
	result := make(map[string]reportedJoin)
	conflict := make(map[string]int)
	for _, event := range events {
		if event.Type != joinConflict && event.Type != "step_completed" {
			continue
		}
		var detail struct {
			Attempt  int
			Joined   string
			JoinedBy string `json:"joined_by"`
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return nil, err
		}
		switch {
		case event.Type == joinConflict:
			conflict[event.Step] = detail.Attempt
			continue
		case detail.Joined != "":
			result[event.Step] = reportedJoin{kind: detail.Joined, by: detail.JoinedBy}
		case conflict[event.Step] > 0 && conflict[event.Step] < detail.Attempt:
			result[event.Step] = reportedJoin{kind: "written_again"}
		default:
			result[event.Step] = reportedJoin{kind: "by_git"}
		}
		delete(conflict, event.Step)
	}
	return result, nil
}
