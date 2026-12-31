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
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func (s *session) partCopiedPath(step string) string {
	return s.runDir(s.exec.ID, "steps", step+".copied.json")
}

func (s *session) partKeepReason(ctx context.Context, step string, repo gitrepo.Repo) (string, error) {
	nested, err := repo.NestedWithLocalWork(ctx)
	if err != nil {
		return "", err
	}
	if len(nested) > 0 {
		return "these repositories inside it have work that exists nowhere else: " + brief(nested), nil
	}
	before := map[string]string{}
	data, err := os.ReadFile(s.partCopiedPath(step))
	if err == nil {
		if err := json.Unmarshal(data, &before); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return s.editedCopies(repo.Dir, before)
}

func (s *session) savePartEvidence(ctx context.Context, st *store.Step, repo gitrepo.Repo) ([]string, string, error) {
	ignored, err := s.ignoredPaths(ctx, repo)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(repo.Dir)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = root.Close() }()
	undeclared := s.undeclaredArtifactsIn(repo.Dir)
	files := limitNotInBranch(slices.Concat(ignored, undeclared))
	evidence := s.evidenceDir(st.ID, st.Attempt)
	var saved []string
	for _, name := range files[:min(len(files), maxNotInBranch)] {
		destination := filepath.Join(evidence, "not_in_branch")
		rel := strings.TrimSuffix(name, "/")
		if within(name, artifactsDir) {
			destination = filepath.Join(evidence, "artifacts")
			rel = strings.TrimPrefix(rel, artifactsDir+"/")
		}
		copied, err := saveSmallPath(root, name, destination, rel, s.cfg.Worktree.Copy)
		if err != nil {
			return files, "", err
		}
		if copied {
			saved = append(saved, name)
		}
	}
	if len(files) == 0 {
		return nil, "", nil
	}
	warning := fmt.Sprintf("these files from %s are not in the branch: %s", st.ID, strings.Join(files, ", "))
	if len(saved) > 0 {
		warning += fmt.Sprintf(". Saved in the attempt evidence at %s: %s", evidence, strings.Join(saved, ", "))
	}
	return files, warning, nil
}

var errLargeEvidence = errors.New("path exceeds the attempt evidence limits")

// Save a file or small directory as a unit, bounded by the artifact size and
// path limits. Stop scanning when either limit is reached.
func saveSmallPath(root *os.Root, name, destination, rel string, copied []string) (bool, error) {
	name = strings.TrimSuffix(name, "/")
	var paths []string
	var size int64
	count := 0
	err := fs.WalkDir(root.FS(), name, func(path string, entry fs.DirEntry, err error) error {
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
		if !entry.Type().IsRegular() {
			return nil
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
		data, err := root.ReadFile(path)
		if err != nil {
			return false, err
		}
		if err := writeFile(filepath.Join(destination, filepath.FromSlash(rel+strings.TrimPrefix(path, name))), data); err != nil {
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
		data, err := os.ReadFile(filepath.Join(s.artifactStore(st.ID, st.Attempt), filepath.FromSlash(name)))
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
