package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	maxArtifact    = 1024 * 1024
	maxNotInBranch = 50
)

// CompleteStep closes a step because the orchestrator accepted its work.
func (e *Engine) CompleteStep(ctx context.Context, id, step string) (*StepResult, error) {
	s, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.close()
	st, def, err := s.step(step)
	if err != nil {
		return nil, err
	}
	if s.exec.Cancelled {
		return nil, s.cancelledError()
	}
	if st.Status != awaitingClose {
		return nil, fail("invalid_state", "%s is %s; only a step that ran successfully can be completed", step, st.Status)
	}
	if !exists(s.wt.Dir) {
		return nil, fail("worktree_missing", "the worktree with the work of %s is gone; run the step again", step)
	}
	res := &StepResult{Step: step, Attempts: []AttemptView{}}
	if err := s.closeStep(ctx, st, def, res); err != nil {
		return nil, err
	}
	return s.result(ctx, st, res)
}

// closeStep validates and keeps the artifacts, commits the work and records
// the step as completed. If it is cut short, closing again continues safely.
func (s *session) closeStep(ctx context.Context, st *store.Step, def *workflow.Step, res *StepResult) error {
	if _, err := s.checkBranch(ctx); err != nil {
		return err
	}
	if conflicts, err := s.wt.HasConflicts(ctx); err != nil {
		return err
	} else if conflicts {
		return fail("unresolved_conflicts", "the worktree has unresolved merge conflicts")
	}
	artifacts, err := s.keepArtifacts(st, def)
	if err != nil {
		return err
	}
	message := fmt.Sprintf("haro(%s): %s\n\nHaro-Execution: %s\nHaro-Step: %s\nHaro-Attempt: %d", s.exec.Workflow, st.ID, s.exec.ID, st.ID, st.Attempt)
	if err := s.wt.CommitAll(ctx, message, s.uncommitted()); err != nil {
		return fail("commit_failed", "%v", err)
	}
	if left, err := s.wt.Changes(ctx, s.uncommitted()); err != nil {
		return err
	} else if len(left) > 0 {
		return fail("commit_incomplete", "some changes are still uncommitted: %s", strings.Join(left, ", "))
	}
	head, err := s.checkBranch(ctx)
	if err != nil {
		return err
	}
	st.Status, st.Reason, st.Commit = completed, "", ""
	if head != s.exec.HeadCommit {
		st.Commit = head
	}
	s.exec.HeadCommit = head
	res.Artifacts, res.NotInBranch = artifacts, s.notInBranch(ctx)
	id := s.exec.ID
	return s.st.Update(ctx, func(tx *store.Tx) {
		for _, a := range artifacts {
			tx.SaveArtifact(id, st.ID, st.Attempt, a)
		}
		tx.SaveStep(id, st)
		tx.SaveExecution(s.exec)
		tx.Event(id, st.ID, "step_completed", map[string]any{"attempt": st.Attempt, "commit": st.Commit, "not_in_branch": res.NotInBranch})
	})
}

// notInBranch lists files present in the worktree that git or the project
// configuration ignore, so nobody assumes they were kept.
func (s *session) notInBranch(ctx context.Context) []string {
	ignored, _ := s.wt.Ignored(ctx, append([]string{artifactsDir}, s.cfg.Worktree.Copy...))
	for _, p := range s.cfg.Worktree.Ignore {
		if exists(filepath.Join(s.wt.Dir, filepath.FromSlash(p))) {
			ignored = append(ignored, p)
		}
	}
	if extra := len(ignored) - maxNotInBranch; extra > 0 {
		ignored = append(ignored[:maxNotInBranch], fmt.Sprintf("and %d more", extra))
	}
	return ignored
}

func (s *session) artifactStore(step string, attempt int) string {
	return s.runDir(s.exec.ID, "artifacts", step, strconv.Itoa(attempt))
}

// keepArtifacts checks the declared artifacts and saves a copy of each.
func (s *session) keepArtifacts(st *store.Step, def *workflow.Step) ([]store.Artifact, error) {
	if len(def.Produces) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(s.wt.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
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
		return nil, fail("invalid_artifacts", "%s did not leave the expected files in %s: %s", st.ID, artifactsDir, strings.Join(problems, "; ")).with("artifacts", problems)
	}
	var list []store.Artifact
	for _, name := range def.Produces {
		data := contents[name]
		if err := writeFile(filepath.Join(s.artifactStore(st.ID, st.Attempt), filepath.FromSlash(name)), data); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		list = append(list, store.Artifact{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	}
	return list, nil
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
	st, _, err := s.step(producer.ID)
	if err != nil {
		return nil, err
	}
	if st.Status != completed {
		return nil, fail("missing_artifact", "%s is not available: %s is %s", name, st.ID, st.Status)
	}
	records, err := s.st.Artifacts(ctx, s.exec.ID, st.ID, st.Attempt)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.Name != name {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.artifactStore(st.ID, st.Attempt), filepath.FromSlash(name)))
		if err != nil {
			return nil, fail("missing_artifact", "the saved copy of %s cannot be read: %v", name, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != r.SHA256 {
			return nil, fail("artifact_changed", "the saved copy of %s was modified", name)
		}
		return data, nil
	}
	return nil, fail("missing_artifact", "%s has no record of %s", st.ID, name)
}

// restoreArtifacts puts the required artifacts in the worktree exactly as
// they were closed, whatever later steps did to them.
func (s *session) restoreArtifacts(ctx context.Context, def *workflow.Step) error {
	root, err := os.OpenRoot(s.wt.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(artifactsDir, 0o755); err != nil {
		return fail("worktree_failed", "%v", err)
	}
	for _, name := range def.Requires {
		data, err := s.closedArtifact(ctx, name)
		if err != nil {
			return err
		}
		file := path.Join(artifactsDir, name)
		if err := root.MkdirAll(path.Dir(file), 0o755); err != nil {
			return fail("worktree_failed", "%v", err)
		}
		_ = root.Remove(file) // never write through a link left by an agent
		if err := root.WriteFile(file, data, 0o644); err != nil {
			return fail("worktree_failed", "%v", err)
		}
	}
	return nil
}

// finish removes the worktree once everything is closed and committed.
func (s *session) finish(ctx context.Context) (*StatusView, error) {
	var warning string
	if s.status() == completed && exists(s.wt.Dir) {
		if changes, err := s.wt.Changes(ctx, s.uncommitted()); err != nil {
			warning = "the worktree was kept: " + err.Error()
		} else if len(changes) > 0 {
			warning = "the worktree was kept because it has uncommitted changes"
		} else if _, err := s.checkBranch(ctx); err != nil {
			warning = "the worktree was kept: " + err.Error()
		} else if err := s.repo.RemoveWorktree(ctx, s.wt.Dir); err != nil {
			warning = "the worktree could not be removed: " + err.Error()
		}
	}
	v, err := s.view(ctx)
	if err == nil && warning != "" {
		v.Warnings = append(v.Warnings, warning)
	}
	return v, err
}

// ReportStep summarizes one step in the report.
type ReportStep struct {
	StepView
	History   []AttemptView    `json:"history"`
	Artifacts []store.Artifact `json:"artifacts,omitempty"`
}

// ReportView lists what an execution changed and how.
type ReportView struct {
	ID          string             `json:"execution_id"`
	Workflow    string             `json:"workflow"`
	Status      string             `json:"status"`
	Branch      string             `json:"branch"`
	BaseCommit  string             `json:"base_commit"`
	HeadCommit  string             `json:"head_commit"`
	Changes     []gitrepo.Change   `json:"changes"`
	Commits     []gitrepo.LogEntry `json:"commits"`
	Uncommitted []string           `json:"uncommitted_changes,omitempty"`
	Steps       []ReportStep       `json:"steps"`
	CostUSD     float64            `json:"cost_usd"`
	Events      []store.Event      `json:"events"`
	Warnings    []string           `json:"warnings,omitempty"`
}

// Report describes the result of an execution, from its first commit to the
// last one Haro recorded.
func (e *Engine) Report(ctx context.Context, id string) (*ReportView, error) {
	state, err := e.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	r := &ReportView{ID: id, Workflow: state.Workflow, Status: state.Status, Branch: state.Branch, BaseCommit: state.BaseCommit,
		HeadCommit: state.HeadCommit, Uncommitted: state.Uncommitted, Steps: []ReportStep{}, Warnings: state.Warnings}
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
	for _, v := range state.Steps {
		step := ReportStep{StepView: v}
		if step.History, err = e.StepOutput(ctx, id, v.ID); err != nil {
			return nil, err
		}
		for i := range step.History {
			r.CostUSD += step.History[i].CostUSD
			step.History[i].Output = "" // available with 'haro step output'
		}
		if v.Status == completed {
			if step.Artifacts, err = e.st.Artifacts(ctx, id, v.ID, v.Attempts); err != nil {
				return nil, err
			}
		}
		r.Steps = append(r.Steps, step)
	}
	r.Events, err = e.st.Events(ctx, id)
	return r, err
}
