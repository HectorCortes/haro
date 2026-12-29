package claude

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/policy"
)

// Claude Code asks Haro before each command, because its rules cannot control
// git. See package policy.

// Git lets agents consult the history unless the project says otherwise.
func (Adapter) Git(in agent.Invocation) []string {
	if in.Git == nil {
		return agent.GitRead
	}
	return in.Git
}

// gitRules returns the rules for git, and whether Haro decides on commands.
func gitRules(in agent.Invocation) (allow, deny []string, ask bool) {
	git := (Adapter{}).Git(in)
	if len(git) == 0 {
		if in.Haro != "" {
			return nil, nil, false // the hook denies it, so that the user can approve one
		}
		return nil, []string{"Bash(git *)"}, false
	}
	if slices.Equal(git, []string{agent.GitAll}) {
		return []string{"Bash(git *)"}, nil, false
	}
	for _, c := range git {
		if !slices.Contains(agent.GitRead, c) {
			allow = append(allow, "Bash(git "+c+" *)")
		}
	}
	return allow, nil, true
}

func hookArg(in agent.Invocation) string {
	_, _, ask := gitRules(in)
	return policy.New(in, (Adapter{}).Git(in), editsWorktree(in), ask).Encode()
}

// hookSettings makes Claude Code run Haro before each command.
func hookSettings(in agent.Invocation) string {
	run := "'" + strings.ReplaceAll(filepath.ToSlash(in.Haro), "'", `'\''`) + "' hook claude " + hookArg(in)
	type obj = map[string]any
	data, _ := json.Marshal(obj{"hooks": obj{"PreToolUse": []obj{{
		"matcher": "Bash",
		"hooks":   []obj{{"type": "command", "command": run, "timeout": 10}},
	}}}})
	return string(data)
}

// Hook decides on one command. When the policy does not, it answers nothing, and
// the project's rules decide.
func (Adapter) Hook(arg string, input []byte) []byte {
	var p policy.Policy
	var call struct {
		Cwd   string `json:"cwd"`
		Tool  string `json:"tool_name"`
		Input struct {
			Command   string `json:"command"`
			NoSandbox bool   `json:"dangerouslyDisableSandbox"`
		} `json:"tool_input"`
	}
	if policy.Decode(arg, &p) != nil || json.Unmarshal(input, &call) != nil {
		return nil
	}
	if call.Tool != "Bash" || p.Worktree == "" || call.Cwd == "" {
		return nil
	}
	decision, reason, _ := p.Command(call.Cwd, call.Input.Command, call.Input.NoSandbox)
	if decision == "" {
		return nil
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason,
	}})
	return out
}
