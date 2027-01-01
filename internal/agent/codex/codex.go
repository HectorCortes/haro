// Package codex adapts Codex CLI (codex), by OpenAI.
//
// Codex has no rules that Haro could write for one run, so Haro decides on each
// command and patch with two hooks, PreToolUse and PermissionRequest. Haro never
// passes --dangerously-bypass-approvals-and-sandbox,
// --dangerously-bypass-hook-trust nor danger-full-access, and never reads
// ~/.codex.
package codex

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/policy"
)

// Adapter runs codex exec.
type Adapter struct{}

func (Adapter) Binary() string { return "codex" }

// patchTool in allow lets the agent edit the files of the worktree.
const patchTool = "apply_patch"

var allowForms = regexp.MustCompile(`^(Bash\(.+\)|apply_patch|mcp__[\w*?.-]+)$`)

// Check implements agent.Adapter.
func (Adapter) Check(in agent.Invocation) error {
	if in.Agent != "" {
		return errors.New("the agent setting is not supported for codex")
	}
	for _, rule := range in.Allow {
		if !allowForms.MatchString(rule) {
			return fmt.Errorf("codex cannot use the allow entry %q: write %s, Bash(<command>) where * is any text, or the name of an MCP tool such as mcp__server__*", rule, patchTool)
		}
	}
	return nil
}

// Args builds the command line, with the prompt on standard input. After
// Inspect, Invocation.Rules has what Codex needs to run the hooks.
func (Adapter) Args(in agent.Invocation) []string {
	args := []string{"exec"}
	if in.Session != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json")
	if in.Model != "" {
		args = append(args, "-m", in.Model)
	}
	config := func(key, value string) { args = append(args, "-c", key+"="+value) }
	if in.Effort != "" {
		config("model_reasoning_effort", tomlString(in.Effort))
	}
	config("sandbox_mode", tomlString("workspace-write"))
	config("approval_policy", tomlString("on-request"))
	// Otherwise a reviewer of Codex can approve what no hook answered.
	config("approvals_reviewer", tomlString("user"))
	// The user's own configuration does not widen the sandbox.
	config("sandbox_workspace_write.network_access", "false")
	var roots []string
	for _, a := range in.Places() {
		if a.Mode == agent.Write {
			for _, path := range a.Paths() {
				roots = append(roots, tomlString(path))
			}
		}
	}
	// Also when empty, for the same reason.
	config("sandbox_workspace_write.writable_roots", "["+strings.Join(roots, ",")+"]")
	args = append(args, hookArgs(in)...)
	if state := hookState(in); state != "" {
		config("hooks.state", state)
	}
	if in.Session != "" {
		args = append(args, in.Session)
	}
	return append(args, "-")
}

// Git returns the git commands the project allows. The default is reading the
// history.
func (Adapter) Git(in agent.Invocation) []string {
	if agent.DefaultGit(in.Git) {
		return agent.GitConsult
	}
	return in.Git
}

// Env implements agent.Adapter. A configuration of rg could name programs to
// run in a command that only reads.
func (Adapter) Env(agent.Invocation) []string { return []string{"RIPGREP_CONFIG_PATH="} }

// Usable drops the folders whose names cannot be written in the settings.
func (Adapter) Usable(list []agent.Access) []agent.Access {
	return slices.DeleteFunc(slices.Clone(list), func(a agent.Access) bool {
		return a.Command == "" && slices.ContainsFunc(a.Paths(), func(p string) bool {
			return !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl)
		})
	})
}

// Scratch implements agent.Adapter.
func (a Adapter) Scratch(in agent.Invocation) (usable bool, note string) {
	note = "\n- Edit files with apply_patch. In your scratch folder it works"
	if len(in.Allow) > 0 {
		note += " even if it is not in that list"
	}
	note += "."
	note += "\n- Write commands plainly, with full paths, without variables, wildcards or redirections."
	if !in.AnyCommand {
		note += " To read the files of your worktree, your scratch folder and the step's folders you can use ls, cat, head, tail, wc, nl, pwd, grep, rg, find and sed -n with line numbers."
	} else if !slices.Equal(a.Git(in), []string{agent.GitAll}) {
		note += agent.ScratchGitNote
	}
	note += "\n- Commands run in a sandbox that writes only in your worktree, your scratch folder, /tmp and the folders you can change, and has no network. If it stops a command that you are allowed to run, for example one that needs the network or writes in ~/.cache, as go build does, run the same text again asking to leave the sandbox. These errors usually come from it: Could not resolve host, Read-only file system, Operation not permitted, Permission denied."
	return len(a.Usable([]agent.Access{{Path: in.Scratch, Mode: agent.Write}})) == 1, note
}

// NewParser implements agent.Adapter.
func (Adapter) NewParser() agent.Parser { return &parser{} }

// hookPolicy is what a hook needs to know. It travels in its command.
type hookPolicy struct {
	policy.Policy
	// Notes is the file where the hook writes what it decides.
	Notes string
	// Tools has the MCP tools that the project allows.
	Tools []string
}

// policyFor returns the policy of the hooks of an invocation.
func policyFor(in agent.Invocation) hookPolicy {
	git := (Adapter{}).Git(in)
	all := slices.Equal(git, []string{agent.GitAll})
	// Where any command can run, one could write the same files.
	edit := in.AnyCommand || slices.Contains(in.Allow, patchTool)
	p := hookPolicy{Policy: policy.New(in, git, edit, len(git) > 0 && !all), Notes: in.Notes}
	// Codex has no tool to read files.
	p.Reads = true
	for _, rule := range in.Allow {
		if pattern, ok := strings.CutPrefix(rule, "Bash("); ok {
			p.Allow = append(p.Allow, strings.TrimSuffix(pattern, ")"))
		} else if strings.HasPrefix(rule, "mcp__") {
			p.Tools = append(p.Tools, rule)
		}
	}
	if all {
		p.Allow = append(p.Allow, "git *")
	} else {
		for _, c := range git {
			if !slices.Contains(agent.GitRead, c) && !agent.DefaultGit(in.Git) {
				p.Allow = append(p.Allow, "git "+c+" *")
			}
		}
	}
	return p
}
