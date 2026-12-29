package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/HectorCortes/haro/internal/workflow"
)

const maxUncommitted = 200

// changesSoFar leaves in the worktree a diff of what earlier steps changed and
// returns how to use it, or "" when nothing has changed. Agents can therefore
// review the work with any CLI and without permission to run git. For a
// read-only step the diff ends at the commit of its copy, also when the copy
// was kept on an older commit.
func (s *session) changesSoFar(ctx context.Context, def *workflow.Step) (string, error) {
	var diff string
	if s.flow != nil && s.flow.Compare != nil {
		data, err := os.ReadFile(s.runDir(s.exec.ID, "changes.diff"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fail("worktree_failed", "the diff for the agent could not be prepared: %v", err)
		}
		diff = string(data)
	} else {
		end := s.exec.HeadCommit
		if def.ReadOnly {
			if commit, marked := s.copyCommit(def.ID); marked {
				end = commit
			}
		}
		var err error
		if diff, err = s.active().Patch(ctx, s.exec.BaseCommit, end); err != nil {
			return "", fail("worktree_failed", "the diff for the agent could not be prepared: %v", err)
		}
	}
	pending, err := s.active().Changes(ctx, s.uncommitted())
	if err != nil {
		return "", err
	}
	if err := s.writeChanges(diff); err != nil {
		return "", fail("worktree_failed", "the diff for the agent could not be prepared: %v", err)
	}
	var parts []string
	if diff != "" {
		file := filepath.Join(s.active().Dir, filepath.FromSlash(artifactsDir), workflow.ChangesFile)
		parts = append(parts, fmt.Sprintf("The diff of everything earlier steps changed is in %s. Read that file instead of running git.", file))
	}
	if len(pending) > 0 {
		list := pending
		if extra := len(list) - maxUncommitted; extra > 0 {
			list = append(list[:maxUncommitted:maxUncommitted], fmt.Sprintf("and %d more", extra))
		}
		parts = append(parts, "These files have changes that are not committed yet, so they are not in any diff:\n\n- "+strings.Join(list, "\n- "))
	}
	return strings.Join(parts, "\n\n"), nil
}

// writeChanges replaces the file with the diff, or removes it if diff is empty.
func (s *session) writeChanges(diff string) error {
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := checkArtifactsDir(root); err != nil {
		return err
	}
	if err := root.MkdirAll(artifactsDir, 0o755); err != nil {
		return err
	}
	file := path.Join(artifactsDir, workflow.ChangesFile)
	_ = root.Remove(file) // never write through a link left by an agent
	if diff == "" {
		return nil
	}
	return root.WriteFile(file, []byte(diff), 0o644)
}
