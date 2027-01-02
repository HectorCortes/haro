package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// copyOutcome is what was kept from a copy when its step ended.
type copyOutcome struct {
	changes []string
	keep    string
}

func (s *session) rememberCopy(step string, changes []string, keep string) {
	if s.copyOutcomes == nil {
		s.copyOutcomes = map[string]copyOutcome{}
	}
	s.copyOutcomes[step] = copyOutcome{changes: changes, keep: keep}
}

func (s *session) stepRepo(step string) (gitrepo.Repo, error) {
	return s.stepRepoWithHome(step, s.projectHome)
}

func (s *session) existingStepRepo(step string) (gitrepo.Repo, error) {
	return s.stepRepoWithHome(step, func() (string, error) {
		dir, err := s.projectHomePath()
		if err != nil {
			return "", err
		}
		return filepath.EvalSymlinks(dir)
	})
}

func (s *session) stepRepoWithHome(step string, projectHome func() (string, error)) (gitrepo.Repo, error) {
	project := filepath.Dir(s.wt.Dir)
	if within(s.wt.Dir, s.state()) {
		var err error
		if project, err = projectHome(); err != nil {
			return gitrepo.Repo{}, err
		}
	}
	return gitrepo.Repo{Dir: filepath.Join(project, s.exec.ID+"."+step)}, nil
}

func (s *session) copyMarker(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".commit")
}

func (s *session) copyCommit(step string) (string, bool) {
	data, err := statefile.Read(s.copyMarker(step))
	if err != nil {
		return "", false
	}
	commit := strings.TrimSpace(string(data))
	return commit, commit != ""
}

// copyStart decides where the copy of a read-only step starts, and what to
// warn about because the copy does not have it. The start is the tip of the
// branch, so a commit made by hand is included, and not only the last closed
// commit. The uncommitted changes of the main worktree are read before the
// tip, so a commit made in between is in the copy. A comparison always starts
// at its own commit and is never warned about.
func (s *session) copyStart(ctx context.Context, def *workflow.Step) (string, string) {
	if s.flow.Compare != nil {
		return s.exec.HeadCommit, ""
	}
	var warnings []string
	if exists(s.wt.Dir) {
		changes, err := s.wt.Changes(ctx, s.uncommitted())
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("the uncommitted changes in %s could not be checked, so the copy of %s may not have them: %v", s.wt.Dir, def.ID, err))
		case len(changes) > 0:
			warnings = append(warnings, fmt.Sprintf("these uncommitted changes in %s are not in the copy of %s: %s. If %s must see them, commit them on %s or close the step that made them, and then repeat %s",
				s.wt.Dir, def.ID, brief(changes), def.ID, s.exec.Branch, def.ID))
		}
	}
	commit := s.exec.HeadCommit
	switch tip := s.repo.BranchCommit(ctx, s.exec.Branch); {
	case tip == "":
		// The branch is gone: the copy starts at the last closed commit, as today.
	case s.repo.IsAncestor(ctx, s.exec.HeadCommit, tip):
		commit = tip
	default:
		warnings = append(warnings, fmt.Sprintf("commit %s is no longer in the history of %s, so %s works on that commit and not on the branch; return it to the history of the branch and repeat %s",
			s.exec.HeadCommit, s.exec.Branch, def.ID, def.ID))
	}
	return commit, strings.Join(warnings, " ")
}

// ensureCopy leaves the read-only step with a usable copy on the given commit.
// It records in freshCopy whether this attempt starts in a new copy and in
// reusedCopy whether an existing copy was found. continuing says that the
// session goes on after an approval, which keeps its copy even if the branch
// advanced.
func (s *session) ensureCopy(ctx context.Context, st *store.Step, def *workflow.Step, forceNewFeedback, continuing bool, commit string) error {
	repo, err := s.stepRepo(def.ID)
	if err != nil {
		return fail("setup_failed", "preparing the copy of %s: %v", def.ID, err)
	}
	s.stepWT = repo
	s.freshCopy, s.reusedCopy = false, false
	s.replacedPart = nil
	if err := s.claim(repo.Dir); err != nil {
		return fail("setup_failed", "preparing the copy of %s: %v", def.ID, err)
	}
	ready, marked := s.copyCommit(def.ID)
	forceNew := forceNewFeedback || st.Feedback != ""
	if isPart(def) {
		forceNew = forceNewFeedback
	}
	if s.flow.Compare != nil && !continuing {
		forceNew = true // a repeated comparison step starts again in a clean copy
	}
	var retired *retiredPart
	if isPart(def) {
		retired, err = s.retiredPart(def.ID)
		if err != nil {
			return fail("setup_failed", "reading the folder record of %s: %v", def.ID, err)
		}
		forceNew = forceNew || retired != nil
		s.replacedPart = retired
	}
	if exists(repo.Dir) {
		if !marked {
			if err := s.removeCopy(ctx, repo.Dir); err != nil {
				return fail("setup_failed", "the unfinished copy of %s could not be removed: %v", def.ID, err)
			}
		} else if forceNew || !isPart(def) && ready != commit && !continuing {
			older := st.Attempt - 1
			if older < 1 {
				older = 1
			}
			if isPart(def) {
				prior := *st
				prior.Attempt = older
				if !exists(s.partConflictPath(def.ID)) {
					prior.Status = completed
				}
				if retired != nil {
					prior.Attempt, prior.Status = retired.Attempt, pending
					if retired.Joined {
						prior.Status = completed
					}
				}
				if err := s.leavePart(ctx, &prior, true); err != nil {
					return fail("setup_failed", "%v", err)
				}
			} else {
				_, keep := s.saveCopyChanges(ctx, st.ID, older, repo)
				if keep != "" {
					return fail("setup_failed", "the previous copy of %s at %s was kept because %s; move or delete that folder and repeat the step", def.ID, repo.Dir, keep)
				}
				if err := s.removeCopy(ctx, repo.Dir); err != nil {
					return fail("setup_failed", "the previous copy of %s could not be removed: %v", def.ID, err)
				}
			}
		} else {
			s.reusedCopy = true
			return nil
		}
	}
	if isPart(def) {
		if err := s.clearPartConflict(ctx, def.ID); err != nil {
			return fail("setup_failed", "clearing the old conflict record of %s: %v", def.ID, err)
		}
	}
	_ = os.Remove(s.copyMarker(def.ID))
	starting, err := lock.Wait(ctx, s.state("worktrees.lock"))
	if err != nil {
		return s.stopped(ctx, fail("setup_failed", "preparing the copy of %s: %v", def.ID, err))
	}
	if s.flow.Compare != nil {
		err = repo.InitFromCommit(ctx, s.root, commit)
	} else {
		err = s.repo.AddDetachedWorktree(ctx, repo.Dir, commit)
	}
	starting.Release()
	if err != nil {
		return s.stopped(ctx, fail("setup_failed", "preparing the copy of %s failed: %v", def.ID, err))
	}
	s.freshCopy = true
	if isCompareCheck(def) {
		if err := s.applyCandidatePatch(ctx, def); err != nil {
			_ = s.removeCopy(context.WithoutCancel(ctx), repo.Dir)
			return err
		}
	}
	if err := s.prepareCopy(ctx, st, def); err != nil {
		_ = s.removeCopy(context.WithoutCancel(ctx), repo.Dir)
		return err
	}
	marker := s.copyMarker(def.ID)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		_ = s.removeCopy(context.WithoutCancel(ctx), repo.Dir)
		return fail("setup_failed", "the copy of %s could not be recorded: %v", def.ID, err)
	}
	if isPart(def) {
		if err := os.Remove(s.partRetiredPath(def.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail("setup_failed", "clearing the old folder record of %s: %v", def.ID, err)
		}
	}
	if err := writeOnce(marker, commit); err != nil {
		if retired != nil {
			err = errors.Join(err, s.saveRetiredPart(def.ID, *retired))
		}
		_ = s.removeCopy(context.WithoutCancel(ctx), repo.Dir)
		return fail("setup_failed", "the copy of %s could not be recorded: %v", def.ID, err)
	}
	return nil
}

func (s *session) prepareCopy(ctx context.Context, st *store.Step, def *workflow.Step) error {
	for _, p := range s.cfg.Worktree.Copy {
		if err := s.copyIn(ctx, p); err != nil {
			return err
		}
	}
	for _, line := range s.cfg.Worktree.Setup {
		out, err := s.shellTagged(ctx, s.tag(def.ID, st.Attempt), line, setupTimeout)
		if err != nil {
			return s.stopped(ctx, fail("setup_failed", "preparing the copy of %s failed at %q: %v", def.ID, line, err).with("output", redact.Visible(out)))
		}
	}
	if isPart(def) {
		copied, err := s.copiedFiles(s.active().Dir)
		if err != nil {
			return err
		}
		data, err := json.Marshal(copied)
		if err != nil {
			return err
		}
		return writeFile(s.partCopiedPath(def.ID), data)
	}
	return nil
}

func (s *session) removeCopy(ctx context.Context, dir string) error {
	if !exists(dir) {
		return nil
	}
	if s.flow != nil && s.flow.Compare != nil {
		return os.RemoveAll(dir)
	}
	return s.repo.RemoveWorktree(ctx, dir)
}

// saveCopyChanges keeps the undeclared artifacts and a patch of everything the
// copy changed in the evidence of the attempt that made them. It returns the
// changed paths and why the copy must be kept, or "" when it can be removed.
func (s *session) saveCopyChanges(ctx context.Context, step string, attempt int, repo gitrepo.Repo) ([]string, string) {
	evidence := s.evidenceDir(step, attempt)
	_ = os.MkdirAll(evidence, 0o700)
	judge := isCompareJudge(s.flow.Step(step))
	s.saveUndeclaredArtifacts(repo.Dir, filepath.Join(evidence, "artifacts"), judge)
	base, keep := s.copyPatchBase(ctx, step, repo)
	if keep != "" {
		return nil, keep
	}
	changes, err := repo.PatchToFile(ctx, base, s.uncommitted(), filepath.Join(evidence, "changes.patch"))
	if err != nil {
		return nil, "its changes could not be saved as a patch: " + err.Error()
	}
	return changes, ""
}

func (s *session) copyPatchBase(ctx context.Context, step string, repo gitrepo.Repo) (base, keep string) {
	nested, err := repo.NestedWithLocalWork(ctx)
	if err != nil {
		return "", "its changes could not be saved as a patch: " + err.Error()
	}
	if len(nested) > 0 {
		return "", "these repositories inside it have work that exists nowhere else: " + brief(nested)
	}
	base, marked := s.copyCommit(step)
	if !marked {
		// The copy was left while it was prepared: it starts at its own HEAD,
		// which can be past the last closed commit, so no manual commit is
		// saved as a change of the step.
		head, err := repo.Commit(ctx, "HEAD")
		if err != nil {
			return "", "its changes could not be saved as a patch: " + err.Error()
		}
		base = head
	}
	return base, ""
}

func (s *session) saveUndeclaredArtifacts(dir, evidence string, skipComparison bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	base := filepath.Join(dir, filepath.FromSlash(artifactsDir))
	_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return nil
		}
		name := filepath.ToSlash(rel)
		if name == workflow.ChangesFile || s.flow.Producer(name) != nil {
			return nil
		}
		if skipComparison && (name == compareResultsDir || strings.HasPrefix(name, compareResultsDir+"/")) {
			return nil
		}
		data, err := root.ReadFile(path.Join(artifactsDir, name))
		if err != nil {
			return nil
		}
		_ = writeFile(filepath.Join(evidence, filepath.FromSlash(name)), data)
		return nil
	})
}

// restorePreviousProduced puts back the produced files that were saved when
// this step last closed, so a new copy starts with its previous report.
func (s *session) restorePreviousProduced(ctx context.Context, st *store.Step, def *workflow.Step) error {
	if len(def.Produces) == 0 {
		return nil
	}
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := checkArtifactsDir(root); err != nil {
		return err
	}
	if err := root.MkdirAll(artifactsDir, 0o755); err != nil {
		return fail("worktree_failed", "%v", err)
	}
	restored := map[string]bool{}
	for n := st.Attempt; n > 0; n-- {
		records, err := s.st.Artifacts(ctx, s.exec.ID, st.ID, n)
		if err != nil {
			return err
		}
		for _, rec := range records {
			if !slices.Contains(def.Produces, rec.Name) || restored[rec.Name] {
				continue
			}
			data, err := statefile.Read(filepath.Join(s.artifactStore(st.ID, n), filepath.FromSlash(rec.Name)))
			if err != nil {
				continue
			}
			file := path.Join(artifactsDir, rec.Name)
			_ = root.Remove(file)
			if err := root.MkdirAll(path.Dir(file), 0o755); err != nil {
				return fail("worktree_failed", "%v", err)
			}
			if err := root.WriteFile(file, data, 0o644); err != nil {
				return fail("worktree_failed", "%v", err)
			}
			restored[rec.Name] = true
		}
		if len(restored) == len(def.Produces) {
			break
		}
	}
	return nil
}

// cleanCopies finishes discarding the copies of completed or skipped
// read-only steps, and returns warnings about the ones that had to be kept.
func (s *session) cleanCopies(ctx context.Context) (warnings []string) {
	for _, st := range s.steps {
		def := s.flow.Step(st.ID)
		if def == nil || !hasOwnFolder(def) || !done(st.Status) {
			continue
		}
		if isPart(def) && s.joinErrors[st.ID] != nil {
			continue
		}
		repo, err := s.stepRepo(st.ID)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("the copy of %s could not be found: %v", st.ID, err))
			continue
		}
		if !exists(repo.Dir) {
			_ = os.Remove(s.copyMarker(st.ID))
			if isPart(def) {
				_ = os.Remove(s.partCopiedPath(st.ID))
				if err := s.clearPartConflict(ctx, st.ID); err != nil {
					warnings = append(warnings, fmt.Sprintf("could not clear the conflict of %s: %v", st.ID, err))
				}
				_ = os.Remove(s.partEvidenceErrorPath(st.ID))
				_ = os.Remove(s.partRetiredPath(st.ID))
			}
			continue
		}
		if isPart(def) {
			if st.Status == completed {
				var keep string
				keep, err = s.partKeepReason(ctx, st.ID, repo)
				if err == nil && keep != "" {
					err = fmt.Errorf("%s", keep)
				}
				if err == nil {
					err = s.removeCopy(ctx, repo.Dir)
				}
			} else {
				err = s.leavePart(ctx, &st, false)
			}
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("the folder of %s was kept at %s: %v", st.ID, repo.Dir, err))
			} else if !exists(repo.Dir) {
				_ = os.Remove(s.copyMarker(st.ID))
				_ = os.Remove(s.partCopiedPath(st.ID))
				if err := s.clearPartConflict(ctx, st.ID); err != nil {
					warnings = append(warnings, fmt.Sprintf("could not clear the conflict of %s: %v", st.ID, err))
				}
				_ = os.Remove(s.partEvidenceErrorPath(st.ID))
				_ = os.Remove(s.partRetiredPath(st.ID))
			}
			continue
		}
		outcome, ok := s.copyOutcomes[st.ID]
		if !ok {
			changes, keep := s.saveCopyChanges(ctx, st.ID, st.Attempt, repo)
			outcome = copyOutcome{changes: changes, keep: keep}
			s.rememberCopy(st.ID, changes, keep)
		}
		if outcome.keep != "" {
			warnings = append(warnings, fmt.Sprintf("the copy of %s was kept because %s", st.ID, outcome.keep))
			continue
		}
		if err := s.removeCopy(ctx, repo.Dir); err != nil {
			warnings = append(warnings, fmt.Sprintf("the copy of %s could not be removed: %v", st.ID, err))
			continue
		}
		_ = os.Remove(s.copyMarker(st.ID))
	}
	return warnings
}
