package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func isPart(def *workflow.Step) bool {
	return def.Parallel && def.Type == workflow.Agent && !discardsChanges(def)
}

type partUnit struct{ name, item string }

func unitOf(def *workflow.Step) partUnit {
	if def.Item != nil {
		return partUnit{def.Group, def.Item.ID}
	}
	if len(def.Parts) > 0 {
		return partUnit{name: def.Parts[len(def.Parts)-1]}
	}
	return partUnit{}
}

func (unit partUnit) contains(def *workflow.Step) bool {
	return unitOf(def) == unit || unit.item == "" && slices.Contains(def.Parts, unit.name)
}

type parallelScope struct {
	group string
	nodes []string
}

func (scope parallelScope) active() bool { return scope.group != "" || len(scope.nodes) > 0 }

func parallelWritingScope(flow *workflow.Workflow) parallelScope {
	var scope parallelScope
	for _, def := range flow.Steps {
		for _, node := range def.Parts {
			if !slices.Contains(scope.nodes, node) {
				scope.nodes = append(scope.nodes, node)
			}
		}
		if scope.group == "" && def.Type == workflow.Group && def.Parallel {
			scope.group = def.ID
		}
	}
	return scope
}

func parallelSubmodules(scope parallelScope) *Error {
	if len(scope.nodes) > 0 {
		return fail("invalid_state", "this project has git submodules, and included workflows cannot be written at the same time with them yet: remove \"parallel: true\" from %s", strings.Join(scope.nodes, ", "))
	}
	return fail("invalid_state", "this project has git submodules, and items cannot be written at the same time with them yet: remove \"parallel: true\" from %s", scope.group)
}

func checkPartGitlinks(ctx context.Context, repo gitrepo.Repo, tree string, scope parallelScope, exclude ...string) error {
	paths, err := repo.Gitlinks(ctx, tree)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(paths, func(name string) bool { return !partPathExcluded(name, exclude) }) {
		return parallelSubmodules(scope)
	}
	return nil
}

func checkPartIndex(ctx context.Context, repo gitrepo.Repo, scope parallelScope, exclude []string) error {
	links, err := repo.Gitlinks(ctx, "")
	if err != nil {
		return err
	}
	links = slices.DeleteFunc(links, func(name string) bool { return partPathExcluded(name, exclude) })
	nested, err := repo.PartNestedRepositories(ctx, links, exclude)
	if err != nil {
		return err
	}
	if len(nested) > 0 {
		return partNestedError(repo, nested)
	}
	if len(links) > 0 {
		return parallelSubmodules(scope)
	}
	return nil
}

func partNestedError(repo gitrepo.Repo, paths []string) *Error {
	return fail("commit_failed", "%s: another git repository; its content cannot be committed", brief(paths)).
		with("files", paths).with("worktree", repo.Dir)
}

func partPathExcluded(name string, exclude []string) bool {
	return slices.ContainsFunc(exclude, func(excluded string) bool {
		return within(name, excluded)
	})
}

func hasOwnFolder(def *workflow.Step) bool { return discardsChanges(def) || isPart(def) }
func hasOwnLock(def *workflow.Step) bool {
	return hasOwnFolder(def) || def.Parallel && def.Type == workflow.Command
}
func discardsChanges(def *workflow.Step) bool { return def.ReadOnly }

func usesParallelSlot(def *workflow.Step) bool {
	return hasOwnFolder(def) && (!def.Parallel || def.Type != workflow.Command)
}

func (s *session) itemLeftOut(group, item string) bool {
	return slices.ContainsFunc(s.steps, func(st store.Step) bool {
		def := s.flow.Step(st.ID)
		return unitOf(def) == (partUnit{group, item}) && st.Status == skipped && isPart(def) && !def.Consolidator
	})
}

func (s *session) runningExclusive() []string {
	return slices.DeleteFunc(s.runningWriting(), func(id string) bool {
		return hasOwnLock(s.flow.Step(id))
	})
}

func (s *session) partCloseBlocker(def *workflow.Step) error {
	var earlier []string
	for _, id := range def.ClosesAfter {
		st, _, err := s.step(id)
		if err != nil || !done(s.stateOf(*st)) {
			earlier = append(earlier, id)
		}
	}
	unit := unitOf(def)
	if unit.item != "" && !def.InOrder {
		for _, id := range s.flow.Step(unit.name).Repeated {
			st, other, err := s.step(id)
			if err != nil || unitOf(other) == unit {
				break
			}
			if !done(st.Status) {
				earlier = append(earlier, id)
			}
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
	unit := unitOf(def)
	if !def.Parallel || unit.name == "" || discardsChanges(def) {
		return nil
	}
	conflict := s.conflictWriter(def)
	for i := range s.steps {
		st := &s.steps[i]
		if conflict != nil && st.ID == conflict.ID {
			continue
		}
		other := s.flow.Step(st.ID)
		if other.ID == def.ID || discardsChanges(other) || st.Status != running && st.Status != awaitingClose {
			continue
		}
		if unitOf(other) == unit || len(def.Parts) > 0 && len(other.Parts) > 0 && !workflow.WritersMayOverlap(*def, *other) {
			return st
		}
	}
	return nil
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
	unit := unitOf(def)
	for _, st := range s.steps {
		other := s.flow.Step(st.ID)
		if unit.contains(other) && isPart(other) {
			joined, err := s.partJoined(ctx, st.ID, 0, true)
			if joined || err != nil {
				return joined, err
			}
		}
	}
	return false, nil
}

func (s *session) childHasClosedWriter(def *workflow.Step) bool {
	unit := unitOf(def)
	return len(def.Parts) > 0 && unit.item == "" && slices.ContainsFunc(s.steps, func(st store.Step) bool {
		other := s.flow.Step(st.ID)
		return st.ID != def.ID && st.Status == completed && !other.Consolidator && isPart(other) && unit.contains(other)
	})
}

type retiredPart struct {
	Attempt int
	Joined  bool
}

func (s *session) partRetiredPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".retired")
}

func (s *session) retirePart(st *store.Step) error {
	marker := s.partRetiredPath(st.ID)
	if st.Attempt == 0 || exists(marker) {
		return nil
	}
	return s.saveRetiredPart(st.ID, retiredPart{Attempt: st.Attempt, Joined: st.Status == completed})
}

func (s *session) saveRetiredPart(step string, retired retiredPart) error {
	data, err := json.Marshal(retired)
	if err != nil {
		return err
	}
	return writeOnce(s.partRetiredPath(step), string(data))
}

func (s *session) retiredPart(step string) (*retiredPart, error) {
	data, err := statefile.Read(s.partRetiredPath(step))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var retired retiredPart
	if err := json.Unmarshal(data, &retired); err != nil {
		return nil, err
	}
	return &retired, nil
}

func (s *session) leavePart(ctx context.Context, st *store.Step, replacing bool) error {
	record, err := s.readPartConflict(st.ID)
	if err != nil {
		return err
	}
	repo, err := s.stepRepo(st.ID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(repo.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var evidence partEvidence
	evidenceErr := s.savePartEvidence(ctx, st, repo, &evidence, false)
	s.partExcluded = append(s.partExcluded, evidence.files...)
	warning := evidence.warning(st.ID, s.evidenceDir(st.ID, st.Attempt))
	if warning != "" {
		s.partWarnings = append(s.partWarnings, warning)
	}
	keep, keepErr := s.partKeepReason(ctx, st.ID, repo)
	var reasons []string
	if keep != "" {
		reasons = append(reasons, keep)
	}
	if err := errors.Join(evidenceErr, keepErr); err != nil {
		reasons = append(reasons, err.Error())
	}
	evidenceSaved := evidenceErr == nil
	if st.Status != completed {
		previous := s.stepWT
		s.stepWT = repo
		producedDir := filepath.Join(s.evidenceDir(st.ID, st.Attempt), "produced")
		err = s.clearProduced(s.flow.Step(st.ID).Produces, producedDir)
		s.stepWT = previous
		if err != nil {
			evidenceSaved = false
			reasons = append(reasons, fmt.Sprintf("could not save produced files: %v", err))
		} else if exists(producedDir) {
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("the files produced by %s are saved in %s", st.ID, producedDir))
		}
		var patches []string
		var reason string
		if record != nil {
			evidence := s.evidenceDir(st.ID, record.Attempt)
			var err error
			patches, err = s.savePartHandEdits(ctx, repo, evidence, record)
			if err != nil {
				reason = "its changes could not be saved as a patch: " + err.Error()
			}
		} else {
			var patch string
			patch, reason = s.saveUnjoinedPartPatch(ctx, st, repo)
			if patch != "" {
				patches = []string{patch}
			}
		}
		if reason != "" {
			evidenceSaved = false
			reasons = append(reasons, reason)
		} else if len(patches) > 0 {
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("the unjoined changes of %s are saved in %s", st.ID, strings.Join(patches, " and ")))
		}
	}
	if len(reasons) > 0 {
		keep := strings.Join(reasons, ". ")
		dir := repo.Dir
		if replacing {
			dir, err = s.moveKeptPart(ctx, st, repo)
			if err != nil {
				return fmt.Errorf("the part's folder was kept at %s because %s. Move it before writing the part again: %w", repo.Dir, keep, err)
			}
			_ = os.Remove(s.partEvidenceErrorPath(st.ID))
		}
		s.partWarnings = append(s.partWarnings, fmt.Sprintf("the folder of %s was kept at %s because %s", st.ID, dir, keep))
		if st.Status == skipped && !replacing && evidenceSaved && record != nil {
			return s.clearPartConflict(ctx, st.ID)
		}
		return nil
	}
	return s.removeCopy(ctx, repo.Dir)
}

func (s *session) saveUnjoinedPartPatch(ctx context.Context, st *store.Step, repo gitrepo.Repo) (file, keep string) {
	base, keep := s.copyPatchBase(ctx, st.ID, repo)
	if keep != "" {
		return "", keep
	}
	exclude := s.uncommitted()
	snapshot, err := repo.PartSnapshot(ctx, base, exclude)
	if err != nil {
		return "", "its changes could not be saved as a patch: " + err.Error()
	}
	patch, err := repo.PartPatch(ctx, base, snapshot, exclude)
	if err != nil {
		return "", "its changes could not be saved as a patch: " + err.Error()
	}
	if patch != "" {
		file, err = s.writeAttemptPatch(ctx, s.evidenceDir(st.ID, st.Attempt), "changes", patch)
		if err != nil {
			return "", "its changes could not be saved as a patch: " + err.Error()
		}
	}
	return file, ""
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

type partJoin struct {
	Base, Tip, Joined                          string
	Original, BeforeHook, AfterHook, HookPatch string
	Attempt                                    int
	ByHand                                     bool                                 `json:",omitempty"`
	ConflictEvents                             int                                  `json:",omitempty"`
	NotInBranch                                []string                             `json:",omitempty"`
	Warning                                    string                               `json:",omitempty"`
	ConsolidatedBy                             string                               `json:",omitempty"`
	Edited                                     bool                                 `json:",omitempty"`
	ConsolidationChanges                       *consolidationChanges                `json:",omitempty"`
	Authors                                    map[string]map[string]solutionAuthor `json:",omitempty"`
	RetryBase, RetryOriginal                   string                               `json:",omitempty"`
}

func (j partJoin) appliedPart() (base, original string) {
	return cmp.Or(j.RetryBase, j.Base), cmp.Or(j.RetryOriginal, j.Original)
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
	data, err := statefile.Read(s.joinPath(step))
	if err != nil {
		return join, err
	}
	err = json.Unmarshal(data, &join)
	return join, err
}

func (j partJoin) objects() map[string]string {
	return map[string]string{
		"join-base": j.Base, "join-tip": j.Tip, "join-original": j.Original,
		"retry-base": j.RetryBase, "retry-original": j.RetryOriginal,
		"before-hook": j.BeforeHook, "after-hook": j.AfterHook, "joined": j.Joined,
	}
}

func (s *session) writeJoin(ctx context.Context, step string, join partJoin) error {
	return s.writePartState(ctx, step, s.joinPath(step), join, join.objects())
}

func (s *session) partObjects(step string) (map[string]string, error) {
	join, err := s.readJoin(step)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	objects := join.objects()
	record, err := s.readPartConflict(step)
	if err != nil {
		return nil, err
	}
	if record != nil {
		maps.Copy(objects, record.objects())
	}
	return objects, nil
}

func (s *session) syncPartObjects(ctx context.Context, step string) error {
	objects, err := s.partObjects(step)
	if err != nil {
		return err
	}
	return s.repo.SyncPartObjects(ctx, s.repo.PartRefPrefix(ctx, s.exec.ID, step), objects)
}

func (s *session) cleanExecutionPartObjects(ctx context.Context) error {
	prefix := "refs/haro/" + s.exec.ID + "/"
	keep := map[string]string{}
	for _, st := range s.steps {
		if !isPart(s.flow.Step(st.ID)) || !s.hasJoin(st.ID) && !exists(s.partConflictPath(st.ID)) {
			continue
		}
		objects, err := s.partObjects(st.ID)
		if err != nil {
			return err
		}
		stepPrefix := strings.TrimPrefix(s.repo.PartRefPrefix(ctx, s.exec.ID, st.ID), prefix)
		for role, object := range objects {
			keep[stepPrefix+role] = object
		}
	}
	return s.repo.SyncPartObjects(ctx, prefix, keep)
}

func (s *session) writePartState(ctx context.Context, step, file string, state any, next map[string]string) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	objects, err := s.partObjects(step)
	if err != nil {
		return err
	}
	prefix := s.repo.PartRefPrefix(ctx, s.exec.ID, step)
	// Preserve the old record across interruption until its replacement is published.
	var previous []string
	for role, object := range next {
		if old := objects[role]; old != "" && old != object {
			objects[role+"-previous"] = old
			previous = append(previous, role+"-previous")
		}
		objects[role] = object
	}
	if err := s.repo.SyncPartObjects(ctx, prefix, objects); err != nil {
		return err
	}
	if err := writeOnce(file, string(data)); err != nil {
		return err
	}
	if len(previous) == 0 {
		return nil
	}
	for _, role := range previous {
		delete(objects, role)
	}
	return s.repo.SyncPartObjects(ctx, prefix, objects)
}

func (s *session) recoverPart(ctx context.Context, step string) (string, error) {
	join, err := s.readJoin(step)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	record, err := s.readPartConflict(step)
	if err != nil {
		return "", err
	}
	_, applied := join.appliedPart()
	if record != nil && record.Original == applied && record.Tip == join.Tip {
		if st, _, err := s.step(step); err == nil {
			if err := s.saveConflictState(ctx, st, record, &join.ConflictEvents); err != nil {
				return "", err
			}
		}
		return "", s.clearJoin(ctx, step)
	}
	if join.Joined != "" && s.repo.IsAncestor(ctx, join.Joined, s.repo.BranchCommit(ctx, s.exec.Branch)) {
		return join.Joined, nil
	}
	repo, err := s.stepRepo(step)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(repo.Dir); errors.Is(err, fs.ErrNotExist) {
		if err := s.clearJoin(ctx, step); err != nil {
			return "", err
		}
		s.partWarnings = append(s.partWarnings, fmt.Sprintf("the folder of %s is missing at %s, so its interrupted join cannot restore the unjoined work. Run the part again or skip it if the item has no commit on the branch", step, repo.Dir))
		return "", nil
	} else if err != nil {
		return "", err
	}
	if join.BeforeHook != "" {
		if join.AfterHook == "" {
			if err := s.saveHookPatch(ctx, step, repo, &join); err != nil {
				return "", err
			}
		}
		// Include hook-created files in the index so the hard reset removes
		// those saved in the patch, even when the hook left them untracked.
		if err := repo.ResetPart(ctx, "--mixed", join.AfterHook); err != nil {
			return "", err
		}
	}
	if join.ByHand || join.Tip == "" && join.Original != "" {
		// Preserve the staged paths Git discovered in the conflict, including
		// an ignored path absent from the base when retrying either version.
		if err := repo.ResetPart(ctx, "--hard", join.Original); err != nil {
			return "", err
		}
		if err := repo.ResetPart(ctx, "--soft", join.Base); err != nil {
			return "", err
		}
	} else if err := repo.RestorePart(ctx, join.Base, join.Original); err != nil {
		return "", err
	}
	if record != nil && record.Tip != join.Base {
		if err := os.Remove(s.partConflictPath(step)); err != nil {
			return "", err
		}
	}
	if join.HookPatch != "" {
		s.partWarnings = append(s.partWarnings, "hook changes were saved in "+join.HookPatch)
	}
	return "", s.clearJoin(ctx, step)
}

func (s *session) saveHookPatch(ctx context.Context, step string, repo gitrepo.Repo, join *partJoin) error {
	after, err := repo.PartSnapshot(ctx, join.Tip, s.uncommitted())
	if err != nil {
		return err
	}
	patch, err := repo.PartPatch(ctx, join.BeforeHook, after, nil)
	if err != nil {
		return err
	}
	if patch != "" {
		file, saveErr := s.writeAttemptPatch(ctx, s.evidenceDir(step, join.Attempt), "hook-changes", patch)
		if saveErr != nil {
			// The journal directory remains available if only attempt
			// evidence cannot be written. Keep the folder in that case.
			file, err = s.writeAttemptPatch(ctx, filepath.Dir(s.joinPath(step)), fmt.Sprintf("%s-attempt-%d-hook-changes", step, join.Attempt), patch)
			if err != nil {
				return errors.Join(saveErr, err)
			}
			reason := fmt.Sprintf("could not save hook changes in the attempt evidence: %v", saveErr)
			if err := writeOnce(s.partEvidenceErrorPath(step), reason); err != nil {
				return err
			}
			s.partWarnings = append(s.partWarnings, fmt.Sprintf("the folder of %s was kept at %s because Haro %s", step, repo.Dir, reason))
		}
		join.HookPatch = file
	}
	join.AfterHook = after
	return s.writeJoin(ctx, step, *join)
}

func (s *session) writeAttemptPatch(ctx context.Context, dir, name, patch string) (string, error) {
	return writeAttemptPatchWithLink(ctx, s.state("patches.lock"), dir, name, patch, os.Link)
}

func writeAttemptPatchWithLink(ctx context.Context, lockPath, dir, name, patch string, link func(string, string) error) (string, error) {
	publish := func(tmp, file string) error {
		// Both publishers use the lock so a successful link cannot land
		// between the fallback's existence check and rename.
		held, err := lock.Wait(ctx, lockPath)
		if err != nil {
			return err
		}
		defer held.Release()
		if err := link(tmp, file); err == nil || errors.Is(err, fs.ErrExist) {
			return err
		}
		if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
			if err == nil {
				return fs.ErrExist
			}
			return err
		}
		return statefile.Rename(tmp, file)
	}
	read := func(file string) ([]byte, error) {
		// Windows refuses to open a file while it is being renamed.
		held, err := lock.Wait(ctx, lockPath)
		if err != nil {
			return nil, err
		}
		defer held.Release()
		return statefile.Read(file)
	}
	for n := 1; ; {
		file := filepath.Join(dir, name+".patch")
		if n > 1 {
			file = filepath.Join(dir, fmt.Sprintf("%s-%d.patch", name, n))
		}
		info, err := os.Lstat(file)
		if errors.Is(err, fs.ErrNotExist) {
			// Publish the complete patch without replacing an existing file.
			err := writeAtomic(file, patch, publish)
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return file, err
		}
		if err != nil {
			return "", err
		}
		if info.Mode().IsRegular() {
			data, err := read(file)
			if err != nil {
				return "", err
			}
			if string(data) == patch {
				return file, nil
			}
		}
		n++
	}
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
		if err := s.clearClosedPartJoin(ctx, st.ID); err != nil {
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
			return s.clearClosedPartJoin(ctx, st.ID)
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
	res := &StepResult{}
	res.joinEvidence(join)
	if join.Attempt == 0 && exists(repo.Dir) {
		var evidence partEvidence
		if err := s.capturePartEvidence(ctx, st, repo, &evidence, false); err != nil {
			return err
		}
		res.NotInBranch, res.Warning = evidence.files, evidence.warning(st.ID, s.evidenceDir(st.ID, st.Attempt))
	}
	if err := s.recordClose(ctx, st, head, join.Tip, artifacts, lists, res); err != nil {
		return err
	}
	if res.Warning != "" {
		s.partWarnings = append(s.partWarnings, res.Warning)
		s.partExcluded = append(s.partExcluded, res.NotInBranch...)
	}
	if err := s.clearClosedPartJoin(ctx, st.ID); err != nil {
		return err
	}
	s.partWarnings = append(s.partWarnings, s.cleanCopies(ctx)...)
	return nil
}

func (s *session) clearClosedPartJoin(ctx context.Context, step string) error {
	// Keep the journal until settlement can also clear the conflict record.
	if err := os.Remove(s.partConflictPath(step)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.clearJoin(ctx, step)
}

func (s *session) clearJoin(ctx context.Context, step string) error {
	if err := os.Remove(s.joinPath(step)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.syncPartObjects(ctx, step)
}

// joinPart advances the branch only after the saved work applies and hooks pass.
func (s *session) joinPart(ctx context.Context, st *store.Step, message string, record *partConflictRecord) (head string, err error) {
	if head, err := s.recoverPart(ctx, st.ID); head != "" || err != nil {
		return head, err
	}
	if st.Reason == joinConflict {
		if err := s.st.Update(ctx, func(tx *store.Tx) {
			st.Reason = ""
			tx.SaveStep(s.exec.ID, st)
		}); err != nil {
			return "", err
		}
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
	group := s.partGitlinkScope(s.flow.Step(st.ID))
	if err := checkPartGitlinks(ctx, repo, tip, group); err != nil {
		return "", err
	}
	base, marked := s.copyCommit(st.ID)
	if !marked || repo.CurrentBranch(ctx) != "" {
		return "", fail("worktree_failed", "the folder of %s must be on its recorded detached commit", st.ID)
	}
	snapshotBase := base
	if record != nil {
		base, snapshotBase = record.Tip, record.Marked
	}
	join := partJoin{Base: base, Tip: tip, Attempt: st.Attempt, ByHand: record != nil}
	if record != nil {
		join.ConsolidatedBy, join.Edited, join.ConsolidationChanges = record.ConsolidatedBy, record.Edited, record.Changes
		join.Authors = record.ResolutionAuthors
		if record.Retry {
			if tip == record.Tip {
				return "", s.conflictAnswer(ctx, st, repo.Dir, record)
			}
			join.RetryBase, join.RetryOriginal = record.Base, record.Original
		}
	}
	join.Original, err = repo.PartSnapshot(ctx, snapshotBase, s.uncommitted())
	if err != nil {
		return "", fail("commit_failed", "%v", err)
	}
	if record != nil && record.CheckedSnapshot != "" && join.Original != record.CheckedSnapshot {
		files, err := repo.PartChangedPaths(ctx, record.CheckedSnapshot, join.Original)
		if err != nil {
			return "", err
		}
		if len(files) > 0 {
			return "", changedConsolidationFiles(repo, st.ID, files)
		}
	}
	appliedBase, appliedOriginal := join.appliedPart()
	saved, err := repo.PartForJoin(ctx, appliedBase, appliedOriginal, s.uncommitted())
	if err != nil {
		return "", fail("commit_failed", "%v", err)
	}
	if err := checkPartGitlinks(ctx, repo, saved, group); err != nil {
		return "", err
	}
	needsCommit := saved != appliedBase || join.ConsolidatedBy != ""
	if needsCommit {
		files, err := repo.PartObstructions(ctx, join.Original, tip)
		if err != nil {
			return "", fail("commit_failed", "%v", err)
		}
		if len(files) > 0 {
			return "", fail("unclosed_changes", "joining would overwrite untracked files in %s: %s", repo.Dir, brief(files)).with("files", files).with("worktree", repo.Dir)
		}
	}
	var warning string
	if record != nil && !record.Retry {
		warning, err = unmarkedWarning(repo, record.Unmarked)
		if err != nil {
			return "", err
		}
	}
	var evidence partEvidence
	if err := s.capturePartEvidence(ctx, st, repo, &evidence, record != nil); err != nil {
		return "", err
	}
	if err := s.writeJoin(ctx, st.ID, join); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			warnings := len(s.partWarnings)
			if _, restoreErr := s.recoverPart(context.WithoutCancel(ctx), st.ID); restoreErr != nil {
				err = errors.Join(err, restoreErr)
			}
			if len(s.partWarnings) > warnings {
				var stepErr *Error
				if errors.As(err, &stepErr) {
					stepErr.Message += ". " + strings.Join(s.partWarnings[warnings:], ". ")
				}
			}
		}
	}()
	head = tip
	if needsCommit {
		if err := repo.ResetPart(ctx, "--mixed", join.Original); err != nil {
			return "", err
		}
		def := s.flow.Step(st.ID)
		k := s.consolidator(def)
		diff3 := def.Consolidator && !s.asksBeforeConsolidation(def) ||
			k != nil && !s.asksBeforeConsolidation(s.flow.Step(k.ID))
		if saved == appliedBase {
			if err := repo.CheckoutPartTip(ctx, tip); err != nil {
				return "", fail("commit_failed", "%v", err)
			}
		} else if files, err := repo.ApplyPart(ctx, tip, saved, diff3); err != nil {
			return "", s.recordPartConflict(ctx, st, repo, join, files, err)
		}
		join.BeforeHook, err = repo.PartIndexTree(ctx)
		if err != nil {
			return "", err
		}
		if err := s.writeJoin(ctx, st.ID, join); err != nil {
			return "", err
		}
		if err := s.commitPart(ctx, repo, join, message, group); err != nil {
			return "", err
		}
		head, err = repo.Commit(ctx, "HEAD")
		if err != nil {
			return "", err
		}
		links, err := repo.Gitlinks(ctx, head)
		if err != nil {
			return "", err
		}
		if len(links) > 0 {
			exclude := s.uncommitted()
			ignored := slices.DeleteFunc(links, func(name string) bool { return !partPathExcluded(name, exclude) })
			if len(ignored) > 0 {
				return "", partNestedError(repo, ignored)
			}
			return "", parallelSubmodules(group)
		}
		if err := s.capturePartEvidence(ctx, st, repo, &evidence, true); err != nil {
			return "", err
		}
	}
	join.Joined = head
	join.NotInBranch, join.Warning = evidence.files, evidence.warning(st.ID, s.evidenceDir(st.ID, st.Attempt))
	if warning != "" {
		if join.Warning != "" {
			join.Warning += ". "
		}
		join.Warning += warning
	}
	if err := s.writeJoin(ctx, st.ID, join); err != nil {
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

func (s *session) partGitlinkScope(def *workflow.Step) parallelScope {
	if len(def.Parts) > 0 {
		return parallelWritingScope(s.flow)
	}
	return parallelScope{group: def.Group}
}

func (s *session) commitPart(ctx context.Context, repo gitrepo.Repo, join partJoin, message string, scope parallelScope) error {
	exclude := s.uncommitted()
	for attempt := 0; ; attempt++ {
		output, commitErr := repo.CommitJoined(ctx, message, join.Tip, exclude, join.ConsolidatedBy != "")
		if err := checkPartIndex(ctx, repo, scope, exclude); err != nil {
			return err
		}
		left, err := repo.Changes(ctx, exclude)
		if err != nil {
			return err
		}
		if commitErr == nil && len(left) == 0 {
			return nil
		}
		if attempt == 0 {
			after, err := repo.PartSnapshot(ctx, join.Tip, exclude)
			if err != nil {
				return err
			}
			if err := checkPartGitlinks(ctx, repo, after, scope, exclude...); err != nil {
				return err
			}
			changes, err := repo.PartPatch(ctx, join.BeforeHook, after, exclude)
			if err != nil {
				return err
			}
			if changes != "" {
				// If the first commit passed, fold its contents into the retry.
				if err := repo.ResetPart(ctx, "--soft", join.Tip); err != nil {
					return err
				}
				continue
			}
		}
		if commitErr != nil {
			return fail("commit_failed", "%v", commitErr)
		}
		message := "some changes are still uncommitted: " + brief(left)
		if output != "" {
			message += ". Hook output: " + output
		}
		return fail("commit_incomplete", "%s", message)
	}
}
