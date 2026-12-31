//go:build !windows

package e2e

import (
	"strings"
	"testing"
)

const usesFlow = `version: 1
steps:
  - {id: risk, type: agent, agents: [{harness: claude}], instructions: steps/risk.md, produces: [risk.md]}
  - {id: style, type: agent, agents: [{harness: claude}], instructions: steps/style.md, produces: [style.md]}
  - {id: fix, type: agent, depends_on: [risk, style], agents: [{harness: claude}], instructions: steps/fix.md, uses: [risk.md, style.md]}
  - {id: check, type: command, depends_on: [fix], uses: [risk.md, style.md], run: "cat .haro/artifacts/risk.md; test ! -e .haro/artifacts/style.md"}
  - {id: strict, type: command, depends_on: [style], requires: [style.md], run: "true"}
`

func newUses(t *testing.T) (*proj, string) {
	p := newProject(t, usesFlow)
	p.agent("risk", `echo RISK-REPORT > .haro/artifacts/risk.md`)
	p.agent("style", `echo STYLE-REPORT > .haro/artifacts/style.md`)
	p.write(".haro/workflows/flow/steps/risk.md", "RISK")
	p.write(".haro/workflows/flow/steps/style.md", "STYLE")
	p.write(".haro/workflows/flow/steps/fix.md", "FIX")
	id, _, _ := p.start()
	return p, id
}

func TestAStepUsesWhatWasNotSkipped(t *testing.T) {
	t.Parallel()
	p, id := newUses(t)
	p.closed(id, "risk")
	p.agent("style", `echo STYLE-REPORT > .haro/artifacts/style.md; RESULT='{"outcome":"fail","summary":"no","findings":[]}'`)
	p.step("failed", id, "style") // leaves its file
	p.ok("step", "skip", id, "style", "--reason", "WHY-SKIPPED")
	p.closed(id, "fix")
	prompt := p.prompt("fix")
	contains(t, "prompt", prompt, "RISK-REPORT", "# Artifact: style.md", "not available", "WHY-SKIPPED")
	if strings.Contains(prompt, "STYLE-REPORT") {
		t.Error("the prompt has the file of a skipped step")
	}
	p.step("completed", id, "check") // the file is not in the worktree either
	p.fails("missing_artifact", "step", "run", id, "strict")
}

func TestAStepUsesEverythingThatWasClosed(t *testing.T) {
	t.Parallel()
	p, id := newUses(t)
	p.closed(id, "risk")
	p.fails("dependencies_pending", "step", "run", id, "fix") // it still waits for the other
	p.closed(id, "style")
	p.closed(id, "fix")
	contains(t, "prompt", p.prompt("fix"), "RISK-REPORT", "STYLE-REPORT")
}
