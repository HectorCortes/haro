package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const maxResult = 256 * 1024

const resultText = `
- When you finish, write the result of this step to %s, as JSON with exactly these fields:
  {"outcome": "pass", "summary": "one or two sentences", "findings": [{"file": "path/in/the/repository", "line": 1, "message": "what is wrong"}]}
  - outcome: "pass" if you did everything the step asks and, when the step checks something, the check is satisfactory. Otherwise "fail".
    "needs_access" only if you stopped because you were denied a command, or a file or folder outside your worktree, that the step needs. Say in summary what for and, for a file or folder, whether you must change it or only read it.
  - findings: problems or notes that matter, or []. Leave out file or line when they do not apply.
  Haro reads this file. Without it, or if it is not valid JSON, the step fails.`

// collectResult takes the result an agent wrote out of the worktree, so that
// it can only count for this attempt. The original is kept in evidence.
func (s *session) collectResult(evidence string) (*store.Result, error) {
	root, err := os.OpenRoot(s.active().Dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err := checkArtifactsDir(root); err != nil {
		return nil, err
	}
	file := path.Join(artifactsDir, workflow.ResultFile)
	info, err := root.Lstat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("the agent did not write %s", file)
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", file)
	case info.Size() > maxResult:
		return nil, fmt.Errorf("%s is larger than %d bytes", file, maxResult)
	}
	data, err := root.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(evidence, workflow.ResultFile), data, 0o600); err != nil {
		return nil, err
	}
	if err := root.Remove(file); err != nil {
		return nil, err
	}
	r, err := parseResult(data)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid: %w", file, err)
	}
	return r, nil
}

func parseResult(data []byte) (*store.Result, error) {
	r := &store.Result{}
	if err := json.Unmarshal(data, r); err != nil {
		return nil, err
	}
	if r.Outcome != store.Pass && r.Outcome != store.Fail && r.Outcome != store.NeedsAccess {
		return nil, fmt.Errorf("outcome must be %q, %q or %q, found %q", store.Pass, store.Fail, store.NeedsAccess, r.Outcome)
	}
	if strings.TrimSpace(r.Summary) == "" {
		return nil, errors.New("summary is required")
	}
	r.Summary = redact.Visible(r.Summary)
	if r.Findings == nil {
		r.Findings = []store.Finding{}
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		if strings.TrimSpace(f.Message) == "" {
			return nil, fmt.Errorf("findings[%d].message is required", i)
		}
		f.File, f.Message = redact.Visible(f.File), redact.Visible(f.Message)
	}
	return r, nil
}

// judge records what the agent reported and fails an attempt that ended well
// but whose result is missing, invalid or negative, or that left a list that
// cannot be used. An agent that could not go on without some access is not a
// failure: the user decides. What it was refused does not matter if it did the
// work without it.
func (s *session) judge(def *workflow.Step, a *store.Attempt, refused, missing []string, evidence string) {
	r, err := s.collectResult(evidence)
	a.Result = r
	if a.Reason == folderMissing && err == nil && r.Outcome != store.NeedsAccess {
		a.Status, a.Reason, a.Message = succeeded, "", ""
	}
	asks := err == nil && r.Outcome == store.NeedsAccess
	if len(a.Access) > 0 && (asks || len(refused) == 0) {
		// Denied commands are then other ways it tried to reach the place.
		if asks && a.Reason == permissionDenied || a.Status == succeeded && (asks || err != nil) {
			a.Status, a.Reason = failed, accessNeeded
		}
	}
	if len(refused) > 0 && a.Status == succeeded && (asks || err != nil) {
		a.Status, a.Reason, a.Message = failed, permissionDenied, deniedMessage(refused)
		if asks { // what it was denied may not be what it needs
			a.Message = "the agent could not go on: " + strings.TrimSpace(r.Summary) + "\n" + a.Message
		}
	}
	if len(missing) > 0 && a.Status == succeeded && (asks || err != nil) {
		a.Status, a.Reason, a.Message = failed, folderMissing, missingFoldersMessage(missing)
	}
	if a.Reason == accessNeeded {
		a.Message = "the agent needs the user's approval to " + describeAccess(a.Access)
	} else {
		a.Access = nil // it did not need it, or something else must be solved first
	}
	if a.Status != succeeded {
		return
	}
	if isCompareJudge(def) && s.flow.Compare != nil {
		switch {
		case err != nil:
			a.Status, a.Reason, a.Message = failed, "invalid_result", err.Error()
		case r.Outcome == store.NeedsAccess:
			a.Status, a.Reason, a.Message = failed, reportedFailure, "the agent reported a failure: "+r.Summary
		case r.Outcome == store.Fail:
			if verr := s.checkVerdict(); verr != nil {
				a.Status, a.Reason, a.Message = failed, reportedFailure, "the agent reported a failure: "+r.Summary
			}
		default:
			if verr := s.checkVerdict(); verr != nil {
				a.Status, a.Reason, a.Message = failed, "invalid_verdict", verr.Error()
			}
		}
		return
	}
	reviewFail := err == nil && r.Outcome == store.Fail && s.flow.Compare != nil && s.flow.Compare.Review && compareHasJudge(s.flow)
	switch {
	case err != nil:
		a.Status, a.Reason, a.Message = failed, "invalid_result", err.Error()
	case r.Outcome != store.Pass && !reviewFail:
		a.Status, a.Reason, a.Message = failed, reportedFailure, "the agent reported a failure: "+r.Summary
	case slices.ContainsFunc(def.Produces, s.repeats):
		files, err := s.readProduced(def)
		if err == nil {
			_, err = s.lists(def, files)
		}
		if err != nil {
			a.Status, a.Reason, a.Message = failed, "invalid_items", err.Error()
		}
	}
}

const missingFolderRetry = " Check the path in the task, or create the folder, and run the step again."

func missingFoldersMessage(dirs []string) string {
	paths := strings.Join(dirs, ", ")
	if len(dirs) == 1 {
		return "the agent asked to read " + paths + ", which does not exist, so the user was not asked." + missingFolderRetry
	}
	return "the agent asked to read " + paths + ", which do not exist, so the user was not asked." + missingFolderRetry
}
