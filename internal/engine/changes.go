package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/workflow"
)

const maxUncommitted = 200

func (s *session) diffBase() string {
	if s.flow.Since != nil {
		return s.flow.Since.Commit
	}
	return s.exec.BaseCommit
}

// changesSoFar prepares a diff and describes the changes visible to the agent.
// For a read-only step the diff ends at the commit of its copy. A continuing
// writing session receives this section only when there are outside commits.
func (s *session) changesSoFar(ctx context.Context, def *workflow.Step, continuing bool) (string, error) {
	var diff string
	var outside []OutsideCommit
	var earlier int
	if s.flow != nil && s.flow.Compare != nil {
		data, err := statefile.Read(s.runDir(s.exec.ID, "changes.diff"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fail("worktree_failed", "the diff for the agent could not be prepared: %v", err)
		}
		diff = string(data)
	} else {
		end := s.exec.HeadCommit
		var err error
		if writer := s.conflictWriter(def); writer != nil {
			record, err := s.readPartConflict(writer.ID)
			if err != nil {
				return "", err
			}
			end = record.Tip
		} else if hasOwnFolder(def) {
			if commit, marked := s.copyCommit(def.ID); marked {
				end = commit
			}
		} else if end, err = s.wt.Commit(ctx, "HEAD"); err != nil {
			return "", fail("worktree_failed", "the diff for the agent could not be prepared: %v", err)
		}
		outside, earlier, err = s.outsideCommits(ctx, end)
		if err != nil {
			return "", fail("worktree_failed", "the branch commits for the agent could not be read: %v", err)
		}
		if continuing && len(outside) == 0 {
			return "", nil
		}
		if diff, err = s.active().Patch(ctx, s.diffBase(), end); err != nil {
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
		included := "everything earlier steps changed"
		if since := s.flow.Since; since != nil {
			included = "the work done since " + since.Ref + ", from before this execution, and of " + included
		}
		if len(outside) > 0 {
			included += ", and of the commits below,"
		}
		parts = append(parts, fmt.Sprintf("The diff of %s is in %s. Read that file instead of running git.", included, file))
	}
	if len(outside) > 0 {
		parts = append(parts, outsideCommitText(outside, earlier))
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
