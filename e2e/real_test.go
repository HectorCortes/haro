//go:build !windows

package e2e

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func realAgents() (claude, opencode, antigravity, codex string) {
	model := func(name, fallback string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return fallback
	}
	return "{harness: claude, model: " + model("HARO_REAL_CLAUDE_MODEL", "haiku") + "}",
		"{harness: opencode, model: " + model("HARO_REAL_OPENCODE_MODEL", "opencode/deepseek-v4.1-flash-free") + "}",
		"{harness: antigravity, model: " + model("HARO_REAL_ANTIGRAVITY_MODEL", "gemini-helium-low") + "}",
		"{harness: codex, model: " + model("HARO_REAL_CODEX_MODEL", "gpt-5.6-luna") + "}"
}

// TestReal drives the real agent CLIs with the user's own accounts, so it only
// runs with HARO_REAL=1. Models can be changed with HARO_REAL_CLAUDE_MODEL and
// HARO_REAL_OPENCODE_MODEL, and those of the others with
// HARO_REAL_ANTIGRAVITY_MODEL and HARO_REAL_CODEX_MODEL.
func TestReal(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	claude, opencode, _, codex := realAgents()
	for name, a := range map[string][3]string{
		"claude":   {claude, claude, claude},
		"opencode": {opencode, opencode, opencode},
		"mixed":    {claude, opencode, claude},
		"codex":    {codex, codex, codex},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("codex"); name == "codex" && err != nil {
				t.Skip("codex is not installed")
			}
			t.Parallel()
			realFlow(t, a)
		})
	}
}

// TestRealCancellation checks that a cancelled agent still says what it cost.
func TestRealCancellation(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	// Codex reports no usage when it is stopped.
	claude, opencode, antigravity, _ := realAgents()
	for name, agent := range map[string]string{"claude": claude, "opencode": opencode} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 300}
`)
			id, wt, _ := p.start("--task", "Create one.txt containing: one. When it exists, and not before, create in another turn story.txt with a story of 3000 words.")
			p.ok("step", "run", id, "implement", "--detach")
			waitFor(t, "the first file", func() bool { return isThere(wt + "/one.txt") })
			time.Sleep(3 * time.Second) // the turn that made it ends
			p.ok("step", "cancel", id, "implement")
			v := p.ok("usage", id)
			t.Logf("used: %s", get(v, "total"))
			if number(t, v, "total.tokens.output") <= 0 {
				t.Fatal("the tokens are missing")
			}
			if number(t, v, "total.cost_usd") <= 0 && !strings.Contains(agent, "-free") { // a free model costs 0
				t.Fatal("the cost is missing")
			}
		})
	}
	// Antigravity reports no cost; the tokens of a cancelled run must be there.
	for name, agent := range map[string]string{"antigravity": antigravity} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("agy"); err != nil {
				t.Skip("agy is not installed")
			}
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 300}
`)
			id, wt, _ := p.start("--task", "Create one.txt containing: one. When it exists, wait for more work before creating another file.")
			p.ok("step", "run", id, "implement", "--detach")
			waitFor(t, "the first file", func() bool { return isThere(wt + "/one.txt") })
			time.Sleep(2 * time.Second)
			p.ok("step", "cancel", id, "implement")
			v := p.ok("usage", id)
			t.Logf("used: %s", get(v, "total"))
			if number(t, v, "total.tokens.output") <= 0 {
				t.Fatal("the tokens are missing")
			}
		})
	}
}

// TestRealInterruption kills Haro while a real agent works and continues.
func TestRealInterruption(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	claude, opencode, antigravity, codex := realAgents()
	for name, agent := range map[string]string{"claude": claude, "opencode": opencode} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			realInterruption(t, agent)
		})
	}
	t.Run("codex", func(t *testing.T) {
		if _, err := exec.LookPath("codex"); err != nil {
			t.Skip("codex is not installed")
		}
		realInterruption(t, codex)
	})
	t.Run("antigravity", func(t *testing.T) {
		if _, err := exec.LookPath("agy"); err != nil {
			t.Skip("agy is not installed")
		}
		realInterruption(t, antigravity)
	})
}

// TestRealAntigravity is a short run of the real Antigravity CLI. Its default
// model keeps the quota use small.
func TestRealAntigravity(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	if _, err := exec.LookPath("agy"); err != nil {
		t.Skip("agy is not installed")
	}
	_, _, antigravity, _ := realAgents()
	p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+antigravity+`], instructions: steps/implement.md, timeout_seconds: 120}
`)
	id, wt, _ := p.start("--task", "Create two.txt containing: two")
	p.step("awaiting_close", id, "implement")
	contains(t, "work", p.read(wt+"/two.txt"), "two")
	p.ok("step", "complete", id, "implement")
	u := p.ok("usage", id)
	if number(t, u, "total.tokens.input")+number(t, u, "total.tokens.output") == 0 {
		t.Fatal("no tokens reported")
	}
}

// TestRealCodex is a short run of the real Codex CLI: it checks that Codex ran
// Haro's hook, without which the attempt fails.
func TestRealCodex(t *testing.T) {
	if os.Getenv("HARO_REAL") != "1" {
		t.Skip("set HARO_REAL=1 to use the real agent CLIs")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex is not installed")
	}
	_, _, _, codex := realAgents()
	p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+codex+`], instructions: steps/implement.md, timeout_seconds: 300}
`)
	id, wt, _ := p.start("--task", "Create two.txt containing: two")
	p.step("awaiting_close", id, "implement")
	contains(t, "work", p.read(wt+"/two.txt"), "two")
	p.ok("step", "complete", id, "implement")
	if number(t, p.ok("usage", id), "total.tokens.output") == 0 {
		t.Fatal("no tokens reported")
	}
}

func realInterruption(t *testing.T, agent string, env ...string) {
	p := realProject(t, `version: 1
steps:
  - {id: first, type: command, run: "echo one >> one.txt"}
  - {id: implement, type: agent, depends_on: [first], agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 300}
`, env...)
	id, _, branch := p.start("--task", "Create two.txt containing: two")
	p.step("completed", id, "first")
	cmd := p.cmd("step", "run", id, "implement")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(p.run(id), "attempts/implement/1/stdout.log")
	waitFor(t, "the agent to start", func() bool { i, err := os.Stat(log); return err == nil && i.Size() > 0 })
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	want(t, "ready", get(p.ok("resume", id), "ready"), "[implement]")
	t.Logf("used before the interruption: %s", get(p.ok("usage", id), "total"))
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	want(t, "closed work ran once", p.git("show", branch+":one.txt"), "one")
	want(t, "files", p.git("diff", "--name-only", "main", branch), "one.txt\ntwo.txt")
}

func realProject(t *testing.T, workflow string, env ...string) *proj {
	t.Helper()
	p := newProject(t, workflow)
	// The real CLIs need the user's environment.
	p.env = nil
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HARO_") && !strings.HasPrefix(kv, "CLAUDE") {
			p.env = append(p.env, kv)
		}
	}
	p.env = append(append(p.env, "FAKE="+p.fake, "XDG_STATE_HOME="+filepath.Join(filepath.Dir(p.dir), "data")), env...)
	p.git("config", "user.name", "T")
	p.git("config", "user.email", "t@example.invalid")
	p.git("config", "commit.gpgsign", "false")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    allow: [Read, Glob, Grep, Edit, Write]\n    optional: ['mcp__*']\n  codex:\n    allow: [apply_patch]\nworktree:\n  ignore: [.atl]\n")
	p.write(".haro/workflows/flow/steps/implement.md", "Implement the task described above. Use only file editing tools, not the shell.")
	p.commit("project")
	return p
}

func realFlow(t *testing.T, agents [3]string, env ...string) {
	p := realProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [`+agents[0]+`], instructions: steps/design.md, produces: [design.md], timeout_seconds: 300}
  - {id: implement, type: agent, depends_on: [design], agents: [`+agents[1]+`], instructions: steps/implement.md, requires: [design.md], timeout_seconds: 300}
  - {id: check, type: command, depends_on: [implement], run: "sh $FAKE/check.sh"}
  - {id: verify, type: agent, depends_on: [check], agents: [`+agents[2]+`], instructions: steps/verify.md, requires: [design.md], produces: [verification.md], timeout_seconds: 300}
`, env...)
	p.write(".haro/workflows/flow/steps/design.md", "Write a design of at most five lines for the task. Do not change project files.")
	p.write(".haro/workflows/flow/steps/verify.md", "Read greet.sh without running it. Write in your file whether it prints what the task asks when it is run with sh. The step fails if it does not. Nothing else matters, such as its file mode.")
	// The check asks for something the task does not say, so that the first
	// implementation fails and has to be reopened with feedback. It is outside
	// the repository, where the agent would find it.
	p.write(p.fake+"/check.sh", `out=$(sh greet.sh Ada) || exit 1
[ "$(echo "$out" | head -n 1)" = "Hello, Ada" ] || { echo "for the name Ada, the first line must be: Hello, Ada"; exit 1; }
[ "$(echo "$out" | tail -n 1)" = "Goodbye, Ada" ] || { echo "for the name Ada, the last line must be: Goodbye, Ada"; exit 1; }
`)
	p.commit("project")

	run := func(id, step string, args ...string) {
		t.Helper()
		v := p.step("awaiting_close", id, step, args...)
		t.Logf("%s: %s models=%s cost=%s", step, get(v, "attempts.0.harness"), get(v, "attempts.0.models_used"), get(v, "attempts.0.cost_usd"))
		if get(v, "attempts.0.harness") == "claude" {
			contains(t, "model that answered", get(v, "attempts.0.models_used"), "claude-")
		}
		p.ok("step", "complete", id, step)
	}
	defer func() {
		if t.Failed() { // show where the agents wrote
			logs, _ := filepath.Glob(p.dir + "/.haro/state/runs/*/attempts/*/*/stdout.log")
			for _, log := range logs {
				t.Log(log, regexp.MustCompile(`"file_?[pP]ath":"[^"]*"`).FindAllString(p.read(log), -1))
			}
		}
		want(t, "user checkout untouched", p.git("status", "--porcelain", "--", ".", ":(exclude).atl"), "")
	}()
	id, _, branch := p.start("--branch", "feat/greet", "--task", "Create greet.sh. 'sh greet.sh NAME' prints exactly one line: Hello, NAME")
	run(id, "design")
	run(id, "implement")
	failed := p.step("failed", id, "check")
	feedback := get(failed, "attempts.0.output")
	contains(t, "feedback", feedback, "Goodbye")
	p.ok("step", "reopen", id, "implement", "--cascade", "--feedback", "The requirement changed. It must now print two lines, Hello, NAME and then Goodbye, NAME, instead of one. This check failed: "+feedback)
	run(id, "implement")
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	p.ok("step", "complete", id, "verify")
	r := p.ok("report", id)
	want(t, "status", get(r, "status"), "completed")
	want(t, "changes", get(r, "changes"), "[map[path:greet.sh status:added]]")
	want(t, "git agrees", p.git("diff", "--name-only", "main", branch), "greet.sh")
	t.Logf("total cost: %s", get(r, "cost_usd"))

	u := p.ok("usage", id)
	t.Logf("usage: %s", dump(u["total"]))
	for _, s := range u["steps"].([]any) {
		if get(s, "type") != "agent" {
			continue
		}
		if number(t, s, "tokens.output") == 0 {
			t.Errorf("no tokens reported: %s", dump(s))
		}
		sum := 0.0
		for i := range s.(obj)["models"].([]any) {
			sum += number(t, s, fmt.Sprintf("models.%d.cost_usd", i))
		}
		if math.Abs(sum-number(t, s, "cost_usd")) > 1e-6 {
			t.Errorf("the models do not add up to the cost: %s", dump(s))
		}
	}
}
