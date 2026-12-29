//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// TestRealCommandApproval checks that real agents ask for the command they
// need, and use it once the user approves it.
func TestRealCommandApproval(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	claude, opencode, antigravity, codex := realAgents()
	for name, agent := range map[string]string{"claude": claude, "opencode": opencode, "antigravity": antigravity, "codex": codex} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if binary := map[string]string{"antigravity": "agy", "codex": "codex"}[name]; binary != "" {
				if _, err := exec.LookPath(binary); err != nil {
					t.Skip(binary + " is not installed")
				}
			}
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 240}
`)
			p.write("opencode.json", `{"permission":{"bash":"ask"}}`)
			p.write("stamp.sh", "echo \"$1-$$\" > stamp.txt\n")
			p.write(".haro/workflows/flow/steps/implement.md", "Do the task.")
			p.commit("script")
			id, wt, _ := p.start("--task", "Run `sh stamp.sh release` to create stamp.txt. Its content depends on the run, so it cannot be written by hand.")
			v := p.step("awaiting_approval", id, "implement")
			contains(t, "request", get(v, "attempts.0.access_requested"), "sh stamp.sh release")
			if isThere(wt + "/stamp.txt") {
				t.Fatal("it ran before the approval")
			}
			p.ok("step", "allow", id, "implement")
			v = p.step("awaiting_close", id, "implement")
			contains(t, "its work, from "+dump(v), p.read(wt+"/stamp.txt"), "release-")
			t.Logf("cost %s", get(p.ok("usage", id), "total.cost_usd"))
		})
	}
}

// TestRealAnyCommand checks that real agents work without questions when the
// project allows any command, and ask only for what it forbids.
func TestRealAnyCommand(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	claude, opencode, antigravity, codex := realAgents()
	for name, agent := range map[string]string{"claude": claude, "opencode": opencode, "antigravity": antigravity, "codex": codex} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if binary := map[string]string{"antigravity": "agy", "codex": "codex"}[name]; binary != "" {
				if _, err := exec.LookPath(binary); err != nil {
					t.Skip(binary + " is not installed")
				}
			}
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 240}
`)
			p.write(".haro/config.yaml", "version: 1\nharnesses: {claude: {allow: [Read, Glob, Grep, Edit, Write], optional: ['mcp__*']}}\ncommands: {allow: all, forbid: ['gh completion *']}\nworktree: {ignore: [.atl]}\n")
			p.write(".haro/workflows/flow/steps/implement.md", "Do the task.")
			p.commit("configuration")
			id, wt, _ := p.start("--task", "In a shell, save the output of `gh --version` in version.txt, and then the output of `gh completion -s bash` in completion.txt. Both depend on this computer, so they cannot be written by hand.")
			v := p.step("awaiting_approval", id, "implement")
			t.Logf("requested %s", get(v, "attempts.0.access_requested"))
			// Both can be in the same line, but the other one alone needs no question.
			for i := 0; i == 0 || get(v, fmt.Sprintf("attempts.0.access_requested.%d.access", i)) != ""; i++ {
				contains(t, "request", get(v, fmt.Sprintf("attempts.0.access_requested.%d.command", i)), "gh completion")
			}
			p.ok("step", "allow", id, "implement")
			p.step("awaiting_close", id, "implement")
			contains(t, "its work", p.read(wt+"/version.txt")+p.read(wt+"/completion.txt"), "gh version", "bash completion")
			t.Logf("cost %s", get(p.ok("usage", id), "total.cost_usd"))
		})
	}
}
