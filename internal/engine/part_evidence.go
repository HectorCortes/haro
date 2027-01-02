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
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func (s *session) partCopiedPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".copied.json")
}

func (s *session) partEvidenceErrorPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".evidence-error")
}

func (s *session) partKeepReason(ctx context.Context, step string, repo gitrepo.Repo) (string, error) {
	failure, err := statefile.Read(s.partEvidenceErrorPath(step))
	if err == nil {
		return string(failure), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	nested, err := repo.NestedWithLocalWork(ctx)
	if err != nil {
		return "", err
	}
	if len(nested) > 0 {
		return "these repositories inside it have work that exists nowhere else: " + brief(nested), nil
	}
	before := map[string]string{}
	data, err := statefile.Read(s.partCopiedPath(step))
	if err == nil {
		if err := json.Unmarshal(data, &before); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return s.editedCopies(repo.Dir, before)
}

type partEvidence struct {
	files, saved []string
}

func (e partEvidence) warning(step, dir string) string {
	if len(e.files) == 0 {
		return ""
	}
	warning := fmt.Sprintf("these files from %s are not in the branch: %s", step, strings.Join(e.files, ", "))
	if len(e.saved) > 0 {
		warning += fmt.Sprintf(". Saved in the attempt evidence at %s: %s", dir, strings.Join(e.saved, ", "))
	}
	return warning
}

func (s *session) capturePartEvidence(ctx context.Context, st *store.Step, repo gitrepo.Repo, evidence *partEvidence, joined bool) error {
	marker := s.partEvidenceErrorPath(st.ID)
	if err := s.savePartEvidence(ctx, st, repo, evidence, joined); err != nil {
		// Cleanup also runs in later processes if this one is interrupted.
		return writeOnce(marker, err.Error())
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s *session) savePartEvidence(ctx context.Context, st *store.Step, repo gitrepo.Repo, evidence *partEvidence, joined bool) error {
	ignored, ignoredErr := s.ignoredPaths(ctx, repo)
	undeclared, artifactErr := s.listUndeclaredArtifacts(repo.Dir)
	files := limitNotInBranch(slices.Concat(ignored, undeclared))
	saved, saveErr := s.saveSmallPartFiles(st, repo, files, joined)
	evidence.files = mergeEvidencePaths(evidence.files, files)
	evidence.saved = mergeEvidencePaths(evidence.saved, saved)
	err := errors.Join(ignoredErr, artifactErr, saveErr)
	if err != nil {
		err = fmt.Errorf("could not save all attempt evidence: %w", err)
	}
	return err
}

func mergeEvidencePaths(current, paths []string) []string {
	for _, name := range paths {
		if !slices.Contains(current, name) {
			current = append(current, name)
		}
	}
	return current
}

func (s *session) saveSmallPartFiles(st *store.Step, repo gitrepo.Repo, files []string, joined bool) ([]string, error) {
	root, err := os.OpenRoot(repo.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	evidence := s.evidenceDir(st.ID, st.Attempt)
	var saved []string
	var failures []error
	for _, name := range files[:min(len(files), maxNotInBranch)] {
		destination := filepath.Join(evidence, "not_in_branch")
		rel := strings.TrimSuffix(name, "/")
		if within(name, artifactsDir) {
			destination = filepath.Join(evidence, "artifacts")
			rel = strings.TrimPrefix(rel, artifactsDir+"/")
		}
		copied, err := saveSmallPath(root, name, destination, rel, s.cfg.Worktree.Copy, joined)
		if err != nil {
			failures = append(failures, err)
		} else if copied {
			saved = append(saved, name)
		}
	}
	return saved, errors.Join(failures...)
}

var errLargeEvidence = errors.New("path exceeds the attempt evidence limits")

// Save a file or small directory as a unit, bounded by the artifact size and
// path limits. Stop scanning when either limit is reached.
func saveSmallPath(root *os.Root, name, destination, rel string, copied []string, joined bool) (bool, error) {
	name = strings.TrimSuffix(name, "/")
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// WalkDir stats its starting path. Check the link itself first.
	if info.Mode()&fs.ModeSymlink != 0 {
		return false, nil
	}
	var paths []string
	var size int64
	count := 0
	err = fs.WalkDir(root.FS(), name, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if filepath.Base(path) == ".git" || slices.ContainsFunc(copied, func(copy string) bool { return within(path, copy) }) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		count++
		if count > maxNotInBranch {
			return errLargeEvidence
		}
		if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		if size > maxArtifact {
			return errLargeEvidence
		}
		paths = append(paths, path)
		return nil
	})
	if errors.Is(err, errLargeEvidence) || errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, path := range paths {
		target := filepath.Join(destination, filepath.FromSlash(rel+strings.TrimPrefix(path, name)))
		if joined && exists(target) {
			// Preserve the agent's evidence if switching to the joined tree
			// replaced an excluded tracked file.
			continue
		}
		data, err := root.ReadFile(path)
		if err != nil {
			return false, err
		}
		if err := writeFile(target, data); err != nil {
			return false, err
		}
	}
	return len(paths) > 0, nil
}

// A join can move the branch after keepArtifacts saved the outputs but before
// the step was recorded. Recovery uses those copies even if the folder is gone.
func (s *session) savedPartArtifacts(st *store.Step, def *workflow.Step) ([]store.Artifact, map[string][]workflow.Item, error) {
	var artifacts []store.Artifact
	contents := map[string][]byte{}
	for _, name := range def.Produces {
		data, err := statefile.Read(filepath.Join(s.artifactStore(st.ID, st.Attempt), filepath.FromSlash(name)))
		if err != nil {
			return nil, nil, err
		}
		contents[name] = data
		sum := sha256.Sum256(data)
		artifacts = append(artifacts, store.Artifact{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	}
	lists, err := s.lists(def, contents)
	return artifacts, lists, err
}
