package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	maxPrompt     = 4 * 1024 * 1024
	maxPriorText  = 64 * 1024
	operatingText = `You are running one step of a workflow managed by Haro. Work only on this step.

- Work only inside %s. It is a dedicated git worktree on branch %q.
- Write your work there, using absolute paths. Never leave results in a temporary or scratch folder: they would be lost.
- Do not switch branches, commit, push, or rewrite history. Haro commits your changes when the step is closed.
- Do not run the haro command.
- If you lack a permission, do not work around it.
` + turnText + `
- Finish with a short summary of what you did and anything left unresolved.`
	turnText = `- Ending your turn ends the step: nobody calls you again, and what is still running is stopped. Run commands in the foreground, with a long enough time limit, and wait for them. Write the result only when you have finished.`
	// scratchText has the scratch folder of the step.
	scratchText = `- You can create files, folders and sample projects in %s without asking, to try things out. It is outside your worktree and only for this step; it may have files of an earlier attempt. Use it instead of any other temporary folder, even one that your tools suggest. Use a new folder in it for each trial and leave it there: Haro deletes everything later, and commands such as rm -rf can be refused. Nothing in it reaches the branch: results do not go there.`
)

// continuation is what an agent that stopped to ask for access receives.
func (s *session) continuation(before *store.Attempt, in agent.Invocation, feedback string) string {
	var approved, refused []agent.Access
	for _, a := range before.Access {
		if covered(in.Granted(), a) {
			approved = append(approved, a)
		} else {
			refused = append(refused, a)
		}
	}
	text := "You stopped because you needed something that was denied."
	if len(approved) > 0 {
		text += "\n\nThe user approved it: you can " + describeAccess(approved) + "."
	}
	if len(refused) > 0 {
		text += "\n\nThis was not approved: " + describeAccess(refused) + ". Do the step without it, or report a failure if that is not possible."
	}
	if len(in.Access) > 0 {
		text += "\n\nIn total, outside your worktree you can " + describeAccess(in.Access) + "."
	}
	text += commandsText(in, "\n\n")
	if feedback != "" {
		text += "\n\nThe user also says:\n\n" + feedback
	}
	text += "\n\nContinue the step from where you stopped, with the same rules. Your earlier files are still in the worktree.\n\n" + turnText
	if in.Scratch != "" {
		text += "\n" + fmt.Sprintf(scratchText, in.Scratch) + " What you left there may be gone if a long time has passed."
	}
	return text + fmt.Sprintf(resultText, filepath.Join(s.wt.Dir, filepath.FromSlash(artifactsDir), workflow.ResultFile))
}

// commandsText lists the approved commands, each in a block of its own so that
// nothing in it is taken for something else.
func commandsText(in agent.Invocation, before string) string {
	list := in.Commands
	if len(list) == 0 {
		return ""
	}
	text := before + "The user approved these commands. Run them only with exactly this text, from your worktree:"
	if in.AnyCommand {
		text = before + "The user approved these commands. Do not change their arguments; they can be part of a longer line:"
	}
	for _, a := range list {
		fence := "```"
		for strings.Contains(a.Command, fence) {
			fence += "`"
		}
		text += "\n\n" + fence + "\n" + a.Command + "\n" + fence
	}
	return text + "\n"
}

// prompt builds the complete context of an attempt, always in the same order.
func (s *session) prompt(ctx context.Context, def *workflow.Step, harness string, in agent.Invocation, feedback string, previous map[string][]byte) (string, error) {
	var b strings.Builder
	section := func(title, body string) { fmt.Fprintf(&b, "# %s\n\n%s\n\n", title, strings.TrimSpace(body)) }

	operating := fmt.Sprintf(operatingText, s.wt.Dir, s.exec.Branch)
	operating += fmt.Sprintf(resultText, filepath.Join(s.wt.Dir, filepath.FromSlash(artifactsDir), workflow.ResultFile))
	if dir := s.offLimits(); dir != "" {
		operating += fmt.Sprintf("\n- %s is the user's own copy of the project. If the task names a file in it, use the same file in your worktree, unless the step is about that copy.", dir)
	}
	if in.Scratch != "" {
		operating += "\n" + fmt.Sprintf(scratchText, in.Scratch)
	}
	if len(in.Access) > 0 {
		operating += "\n- Outside your worktree you can " + describeAccess(in.Access) + "."
	}
	operating += "\n- Any other file or folder outside your worktree needs the user's approval. Only if the step cannot be done without it, try to use it once with your file tools; when it is denied, stop and report needs_access. Haro asks the user, and you continue from there. Do not look for another way."
	operating += "\n- If a command is denied, do not try variants of it: go on without it if you can. Only if the step cannot be done without it, stop and report needs_access. Haro asks the user about that exact command, and you continue from there. Write it as you really need it."
	operating += commandsText(in, "\n- ")
	if len(def.Produces) > 0 {
		operating += "\n- This step must leave these files, at exactly these paths. They are kept outside the commit:"
		for _, a := range def.Produces {
			operating += "\n  - " + filepath.Join(s.wt.Dir, filepath.FromSlash(artifactsDir), filepath.FromSlash(a))
		}
		for _, a := range def.Produces {
			if s.repeats(a) {
				operating += fmt.Sprintf(itemsText, a)
				var ids []string
				for _, it := range s.lastList(a) {
					ids = append(ids, it.ID)
				}
				if len(ids) > 0 {
					operating += fmt.Sprintf(lastListText, strings.Join(ids, ", "), ids[0])
				}
			}
		}
	}
	git := s.agents[harness].Git(in)
	if len(in.Allow) > 0 {
		tools := slices.Clone(in.Allow)
		if in.AnyCommand {
			tools = append(tools, "any command in a shell, with the exceptions below")
		} else if slices.Equal(git, []string{agent.GitAll}) {
			tools = append(tools, "any git command in a shell")
		} else if len(git) > 0 {
			tools = append(tools, "these git commands in a shell: "+strings.Join(git, ", "))
		}
		operating += "\n- These are the only tools you may use: " + strings.Join(tools, ", ") +
			". Any other is denied: do not try one only to look around, such as listing files in a shell."
	}
	if len(in.Forbid) > 0 {
		operating += "\n- These commands need the user's approval, where * is any text: `" + strings.Join(in.Forbid, "`, `") + "`. Do not use another way to get the same effect."
	}
	switch {
	case in.AnyCommand && git != nil && !slices.Equal(git, []string{agent.GitAll}):
		operating += "\n- Git commands other than these also need the user's approval: " + cmp.Or(strings.Join(git, ", "), "none") + "."
	case slices.Equal(git, []string{agent.GitAll}):
		operating += "\n- Do not change the user's other branches, remotes or git configuration."
	case len(git) > 0:
		operating += "\n- With git you may only use " + strings.Join(git, ", ") + ". Write each command plainly, with your worktree as its folder; you may join several with && and pipe them to head, tail, wc or grep." +
			" Variables, redirections other than 2>&1, --output and paths outside your worktree are denied."
	case git != nil:
		operating += "\n- Do not use git: it is denied."
	}
	if in.Scratch != "" {
		_, note := s.agents[harness].Scratch(in)
		operating += note
	}
	section("How to work", operating)
	if s.exec.Task != "" {
		section("Task", s.exec.Task)
	}
	// Without it, a later step would judge the work by requirements that changed.
	ancestors := s.flow.Ancestors(def.ID)
	for _, st := range s.steps {
		if !ancestors[st.ID] {
			continue
		}
		attempts, err := s.st.Attempts(ctx, s.exec.ID, st.ID)
		if err != nil {
			return "", err
		}
		var given []string
		for _, a := range attempts {
			if a.Feedback != "" && !slices.Contains(given, a.Feedback) {
				given = append(given, a.Feedback)
			}
		}
		if len(given) > 0 {
			section("Feedback given to "+st.ID, "Already sent to that step, oldest first. Where it changes what the task or an artifact asks, it prevails.\n\n"+strings.Join(given, "\n\n"))
		}
	}
	section("Step: "+def.ID, def.InstructionsText)
	if def.Item != nil {
		section(s.itemContext(def))
	}
	for _, k := range def.Skills {
		section("Skill: "+k.Path, k.Text)
	}
	inputs, err := s.inputs(ctx, def)
	if err != nil {
		return "", err
	}
	for _, in := range inputs {
		text := string(in.data)
		switch {
		case in.skipped != nil:
			text = fmt.Sprintf("(not available: the step %s, which produces it, was skipped: %s)", in.skipped.ID, in.skipped.Reason)
		case !utf8.Valid(in.data):
			text = fmt.Sprintf("(binary file of %d bytes, available at %s/%s)", len(in.data), artifactsDir, in.name)
		}
		section("Artifact: "+in.name, text)
	}
	if changes, err := s.changesSoFar(ctx); err != nil {
		return "", err
	} else if changes != "" {
		section("Changes so far", changes)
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
		if last.Result != nil {
			result, err := json.Marshal(last.Result)
			if err != nil {
				return "", err
			}
			prior += "\n\nThe result it reported:\n\n" + string(result)
		}
		if last.Output != "" {
			prior += "\n\nIts final message:\n\n" + redact.Bound(last.Output, maxPriorText)
		}
		section("Previous attempt", prior)
		for _, name := range def.Produces {
			if data := previous[name]; len(data) > 0 && utf8.Valid(data) {
				how := "complete"
				if len(s.lastList(name)) > 0 {
					how = "with all its items" // some can have only their id
				}
				section("Previous version of "+name, "Write the file again, "+how+", even if it does not change.\n\n"+string(data))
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
