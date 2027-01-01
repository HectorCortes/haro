package codex

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/policy"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

const (
	preToolUse        = "PreToolUse"
	permissionRequest = "PermissionRequest"
	// haroPrefix starts the reasons of Haro, to tell them from those of the
	// user's own hooks.
	haroPrefix = "Haro: "
)

// Decisions written in the notes.
const (
	passed  = "pass"  // PreToolUse let the tool run
	allowed = "allow" // PermissionRequest let it leave the sandbox
	denied  = "deny"
)

// note is one line of the notes: what a hook decided.
type note struct {
	Event    string `json:"event"`
	Tool     string `json:"tool"`
	Model    string `json:"model,omitempty"`
	Decision string `json:"decision"`
	Command  string `json:"command,omitempty"`
	// Access lists the files or folders that were refused. Without a mode, the
	// user cannot approve them.
	Access []agent.Access `json:"access,omitempty"`
}

// Hook implements agent.Hooker, for both hooks. Whatever it cannot read or
// record is refused.
func (Adapter) Hook(arg string, input []byte) []byte {
	var call struct {
		Event string `json:"hook_event_name"`
		Cwd   string `json:"cwd"`
		Tool  string `json:"tool_name"`
		Model string `json:"model"`
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	var p hookPolicy
	readErr := json.Unmarshal(input, &call)
	event := preToolUse
	if call.Event == permissionRequest {
		event = permissionRequest
	}
	if policy.Decode(arg, &p) != nil || readErr != nil || call.Event != event || call.Tool == "" || p.Worktree == "" || call.Cwd == "" {
		return refuse(event, "it could not read what it has to decide on")
	}
	reason, command, access := p.decide(event, call.Tool, call.Cwd, call.Input.Command)
	n := note{Event: event, Tool: call.Tool, Model: call.Model, Decision: passed, Command: command, Access: access}
	switch {
	case reason != "":
		n.Decision = denied
	case event == permissionRequest:
		n.Decision = allowed
	}
	if err := record(p.Notes, n); err != nil {
		return refuse(event, "it could not record what it decided: "+err.Error())
	}
	if reason != "" {
		return refuse(event, reason)
	}
	if event == permissionRequest {
		return answer(map[string]any{"hookEventName": event, "decision": map[string]string{"behavior": "allow"}})
	}
	return nil // only refusing was observed for PreToolUse
}

func refuse(event, reason string) []byte {
	reason = haroPrefix + reason
	if event == permissionRequest {
		return answer(map[string]any{"hookEventName": event, "decision": map[string]string{"behavior": "deny", "message": reason}})
	}
	return answer(map[string]any{"hookEventName": event, "permissionDecision": "deny", "permissionDecisionReason": reason})
}

func answer(out map[string]any) []byte {
	data, _ := json.Marshal(map[string]any{"hookSpecificOutput": out})
	return data
}

func record(file string, n note) error {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	data, _ := json.Marshal(n)
	_, err = f.Write(append(data, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// decide returns why a tool cannot run, or "", with the command to record and
// the access that would be needed.
func (p hookPolicy) decide(event, tool, cwd, input string) (reason, command string, access []agent.Access) {
	switch {
	case tool == "Bash":
		reason, access = p.command(cwd, input)
		return reason, input, access
	case tool == patchTool:
		reason, access = p.patch(cwd, input)
		return reason, "", access
	case strings.HasPrefix(tool, "mcp__"):
		if slices.ContainsFunc(p.Tools, func(pattern string) bool { ok, _ := path.Match(pattern, tool); return ok }) {
			return "", "", nil
		}
		return "the project does not allow the tool " + tool, "", nil
	case event == permissionRequest:
		return "it does not give " + tool + " more than it has", "", nil
	}
	return "", "", nil
}

func (p hookPolicy) command(cwd, command string) (reason string, access []agent.Access) {
	if command == "" {
		return "there is no command to decide on", nil
	}
	if p.ApprovedLine(cwd, command) {
		return "", nil
	}
	decision, why, outside := p.Command(cwd, command, false)
	switch {
	case decision == "deny":
		return why, nil
	case policy.BareShell(cwd, command):
		return "a shell on its own needs the user's approval: what is typed in it later is not checked", nil
	case decision == "allow":
		return "", nil
	case len(outside) > 0:
		var missing, existing []string
		for _, file := range outside {
			access = append(access, agent.Access{Path: file, Mode: agent.Read})
			if _, err := os.Stat(file); os.IsNotExist(err) && len(file) > 0 && os.IsPathSeparator(file[len(file)-1]) {
				missing = append(missing, filepath.Clean(file))
			} else {
				existing = append(existing, file)
			}
		}
		var reasons []string
		if len(missing) > 0 {
			reasons = append(reasons, "the user was not asked to approve reading missing folders. Check "+strings.Join(missing, ", ")+".")
		}
		if len(existing) > 0 {
			reasons = append(reasons, "reading "+strings.Join(existing, ", ")+" needs the user's approval")
		}
		return strings.Join(reasons, " "), access
	}
	return "the project does not allow this command", nil
}

// patch checks every file that a patch names.
func (p hookPolicy) patch(cwd, text string) (reason string, access []agent.Access) {
	files, ok := patchFiles(text)
	if !ok {
		return "it could not tell which files the patch changes", nil
	}
	cwd = agent.Real(cwd)
	for _, file := range files {
		// Codex can join the path as text, and the system follows links before
		// "..": both places must be allowed.
		joined := file
		if !filepath.IsAbs(joined) {
			joined = filepath.Join(cwd, joined)
		}
		for _, at := range []string{shell.Resolve(cwd, file), agent.Real(filepath.Clean(joined))} {
			why, mode := p.writable(at, file)
			if why == "" {
				continue
			}
			if refused := (agent.Access{Path: at, Mode: mode}); !slices.ContainsFunc(access, func(a agent.Access) bool { return a.Path == at }) {
				access = append(access, refused)
				reason = why
			}
		}
	}
	return reason, access
}

// writable says why a file, without links, cannot be changed, or "", and the
// mode of the approval that would allow it, or "" when none can.
func (p hookPolicy) writable(at, given string) (reason, mode string) {
	git := func(name string) bool { return strings.EqualFold(name, ".git") }
	if slices.ContainsFunc(shell.Parts(at), git) || slices.ContainsFunc(shell.Parts(given), git) {
		return "nothing can be changed inside .git", ""
	}
	inside := func(dir string) bool {
		rel, err := filepath.Rel(agent.Real(dir), at)
		return err == nil && filepath.IsLocal(rel)
	}
	if p.Scratch != "" && inside(p.Scratch) || slices.ContainsFunc(p.Access, func(a agent.Access) bool { return a.Mode == agent.Write && inside(a.Path) }) {
		return "", ""
	}
	if inside(p.Worktree) {
		if p.Edit {
			return "", ""
		}
		return "the project does not allow editing files: add " + patchTool + " to harnesses.codex.allow", ""
	}
	dir := filepath.Dir(at)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return "changing " + at + " needs the user's approval because the folder " + dir + " does not exist yet and would be created", agent.Write
	}
	return "changing " + at + " needs the user's approval", agent.Write
}

// patchFiles returns the files that a patch names. It is false when it has a
// header that Haro does not know, or no file at all.
func patchFiles(text string) (files []string, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		known := false
		for _, header := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
			if file, found := strings.CutPrefix(trimmed, header); found {
				files, known = append(files, strings.TrimSpace(file)), true
			}
		}
		if !known && strings.HasPrefix(line, "*** ") && !slices.Contains([]string{"*** Begin Patch", "*** End Patch", "*** End of File"}, trimmed) {
			return nil, false
		}
	}
	return files, len(files) > 0 && !slices.Contains(files, "")
}
