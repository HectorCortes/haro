package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

type consolidationSession struct {
	writer                                    string
	number                                    int
	attempt                                   *store.Attempt
	repair, installed, sameFolder, overridden bool
	accountOut                                bool
}

type consolidationInvocation struct {
	agent   workflow.Candidate
	before  *store.Attempt
	warning string
}

func attemptCandidate(a *store.Attempt) workflow.Candidate {
	return workflow.Candidate{Harness: a.Harness, Model: a.Model, Effort: a.Effort, Account: a.Account}
}

func (c *consolidationSession) candidates(declared []workflow.Candidate) []workflow.Candidate {
	if c.attempt == nil || c.attempt.Harness == "" {
		return declared
	}
	author := attemptCandidate(c.attempt)
	return append([]workflow.Candidate{author}, slices.DeleteFunc(slices.Clone(declared), func(other workflow.Candidate) bool {
		return sameAgent(author, other)
	})...)
}

// choose selects the session for the current candidate. It has no effect on
// the consolidation state or its attempt budget.
func (c *consolidationSession) choose(step string, chosen workflow.Candidate, pause *store.Attempt, failed bool) consolidationInvocation {
	if pause != nil && !failed {
		return consolidationInvocation{agent: attemptCandidate(pause), before: pause, warning: pause.Warning}
	}
	quotaSwitch := c.accountOut && chosen.Harness == c.attempt.Harness && chosen.Account != c.attempt.Account
	var reason string
	switch {
	case failed && !quotaSwitch:
		reason = "it could not continue"
	case c.repair:
		reason = "the repair works in a new folder"
	case c.attempt == nil || c.attempt.SessionID == "":
		reason = fmt.Sprintf("attempt %d recorded no session", c.number)
	case !c.installed:
		reason = c.attempt.Harness + " is not installed"
	case !quotaSwitch && (c.overridden || chosen != attemptCandidate(c.attempt)):
		reason = "another agent was chosen"
	case c.accountOut:
		reason = "the writer's account ran out of quota"
	case !c.sameFolder:
		reason = "the writer's folder was recreated"
	default:
		return consolidationInvocation{agent: attemptCandidate(c.attempt), before: c.attempt}
	}
	return consolidationInvocation{agent: chosen, warning: fmt.Sprintf("%s did not continue the session that wrote %s: %s. A new session was started.", step, c.writer, reason)}
}

func (s *session) authorSession(ctx context.Context, writer string, number int, conflict bool) (*consolidationSession, error) {
	c := &consolidationSession{writer: writer, number: number, repair: !conflict}
	if conflict {
		record, err := s.readPartConflict(writer)
		if err != nil {
			return nil, err
		}
		if record == nil {
			return nil, fail("join_recovery_failed", "the conflict record of %s is missing", writer)
		}
		c.number = record.Attempt
	}
	attempts, err := s.st.Attempts(ctx, s.exec.ID, writer)
	if err != nil {
		return nil, err
	}
	for i := range attempts {
		if attempts[i].Number == c.number {
			c.attempt = &attempts[i]
			break
		}
	}
	if c.attempt != nil && c.attempt.Harness != "" {
		_, err := exec.LookPath(s.binary(c.attempt.Harness))
		c.installed = err == nil
	}
	return c, nil
}

// Record the folder and Git link identities, which change when Git recreates
// a worktree at the same path. Older attempts without evidence start fresh.
func attemptFolder(folder string) string {
	dir, err := os.Open(folder)
	if err != nil {
		return ""
	}
	defer func() { _ = dir.Close() }()
	link, err := os.Open(filepath.Join(folder, ".git"))
	if err != nil {
		return ""
	}
	defer func() { _ = link.Close() }()
	info, err := link.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	directory, gitLink := worktreeFileID(dir), worktreeFileID(link)
	data, err := io.ReadAll(link)
	if err != nil || directory == "" || gitLink == "" {
		return ""
	}
	return fmt.Sprintf("%s\n%s\n%s\n%d\n%s", folder, directory, gitLink, info.ModTime().UnixNano(), data)
}

const attemptFolderFile = "worktree.identity"

func (s *session) sameAttemptFolder(a *store.Attempt, folder string) bool {
	saved, err := statefile.Read(filepath.Join(s.evidenceDir(a.Step, a.Number), attemptFolderFile))
	return err == nil && len(saved) > 0 && string(saved) == attemptFolder(folder)
}

func (s *session) consolidationPause(ctx context.Context, pause *store.Attempt, folder string) (*store.Attempt, error) {
	if pause == nil {
		return nil, nil
	}
	repo, err := s.existingStepRepo(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // The previous folder is gone, so the run starts fresh.
	}
	if err != nil || !s.sameAttemptFolder(pause, repo.Dir) {
		return nil, err
	}
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return nil, err
	}
	for _, event := range slices.Backward(events) {
		if event.Step != pause.Step || (event.Type != "attempt_started" && event.Type != "attempt_failed") {
			continue
		}
		var detail struct {
			Attempt int
			Warning string
		}
		if err := json.Unmarshal(event.Detail, &detail); err != nil {
			return nil, err
		}
		if detail.Attempt == pause.Number && detail.Warning != "" {
			pause.Warning = detail.Warning
			break
		}
	}
	return pause, nil
}
