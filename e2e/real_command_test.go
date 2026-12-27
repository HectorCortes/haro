//go:build !windows

package e2e

import (
	"os"
	"testing"
)

// TestRealCommandApproval checks that real agents ask for the command they
// need, and use it once the user approves it.
func TestRealCommandApproval(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	claude, opencode := realAgents()
	for name, agent := range map[string]string{"claude": claude, "opencode": opencode} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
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
