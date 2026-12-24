package engine

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	maxPrompt     = 4 * 1024 * 1024
	maxPriorText  = 64 * 1024
	operatingText = `You are running one step of a workflow managed by Haro. Work only on this step.

- Work inside the current directory. It is a dedicated git worktree on branch %q.
- Do not switch branches, commit, push, or rewrite history. Haro commits your changes when the step is closed.
- Do not run the haro command.
- If you lack a permission, do not work around it: stop and say which one you need.
- Finish with a short summary of what you did and anything left unresolved.`
)

// prompt builds the complete context of an attempt, always in the same order.
func (s *session) prompt(ctx context.Context, def *workflow.Step, feedback string, previous map[string][]byte) (string, error) {
	var b strings.Builder
	section := func(title, body string) { fmt.Fprintf(&b, "# %s\n\n%s\n\n", title, strings.TrimSpace(body)) }

	operating := fmt.Sprintf(operatingText, s.exec.Branch)
	if len(def.Produces) > 0 {
		operating += "\n- This step must leave these files, which are kept outside the commit:"
		for _, a := range def.Produces {
			operating += "\n  - " + artifactsDir + "/" + a
		}
	}
	section("How to work", operating)
	if s.exec.Task != "" {
		section("Task", s.exec.Task)
	}
	section("Step: "+def.ID, def.InstructionsText)
	for _, k := range def.Skills {
		section("Skill: "+k.Path, k.Text)
	}
	for _, name := range def.Requires {
		data, err := s.closedArtifact(ctx, name)
		if err != nil {
			return "", err
		}
		text := string(data)
		if !utf8.Valid(data) {
			text = fmt.Sprintf("(binary file of %d bytes, available at %s/%s)", len(data), artifactsDir, name)
		}
		section("Artifact: "+name, text)
	}
	attempts, err := s.st.Attempts(ctx, s.exec.ID, def.ID)
	if err != nil {
		return "", err
	}
	if len(attempts) > 0 {
		last := attempts[len(attempts)-1]
		prior := fmt.Sprintf("This step was attempted before. Its changes are still in the worktree: review them and continue from there.\n\nResult of attempt %d: %s", last.Number, last.Status)
		if last.Message != "" {
			prior += "\n" + last.Message
		}
		if last.Output != "" {
			prior += "\n\nIts final message:\n\n" + redact.Bound(last.Output, maxPriorText)
		}
		section("Previous attempt", prior)
		for _, name := range def.Produces {
			if data := previous[name]; len(data) > 0 && utf8.Valid(data) {
				section("Previous version of "+name, "Write the file again, complete, even if it does not change.\n\n"+string(data))
			}
		}
	}
	n := 0
	for _, a := range attempts {
		if a.Feedback != "" && a.Feedback != feedback {
			n++
			section(fmt.Sprintf("Earlier feedback %d", n), a.Feedback)
		}
	}
	if feedback != "" {
		section("Feedback to address now", feedback)
	}
	if b.Len() > maxPrompt {
		return "", fail("context_too_large", "the context of %s is %d bytes; the limit is %d", def.ID, b.Len(), maxPrompt)
	}
	return b.String(), nil
}

// joinFeedback merges the feedback given on reopening with the one given now.
func joinFeedback(st *store.Step, now string) string {
	parts := []string{}
	for _, f := range []string{st.Feedback, now} {
		if f = strings.TrimSpace(f); f != "" {
			parts = append(parts, f)
		}
	}
	return strings.Join(parts, "\n\n")
}
