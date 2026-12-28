//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const agyFlow = `version: 1
description: Antigravity flow
steps:
  - {id: design, type: agent, agents: [{harness: antigravity, model: gemini-helium-low, effort: low}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: antigravity}], instructions: steps/implement.md, requires: [design.md]}
  - {id: check, type: command, depends_on: [implement], run: "test -f feature.txt"}
  - {id: verify, type: agent, depends_on: [check], agents: [{harness: antigravity}], instructions: steps/verify.md, requires: [design.md], produces: [verification.md]}
`

func newAgy(t *testing.T) *proj {
	p := newProject(t, agyFlow)
	p.agent("design", design)
	p.agent("implement", `echo feature > feature.txt`)
	p.agent("verify", `echo V > .haro/artifacts/verification.md`)
	return p
}

func TestFullFlowWithAntigravity(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	id, wt, branch := p.start("--task", "Add the feature")
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("00-agy-design")
	contains(t, "arguments", args,
		"--output-format\nstream-json\n--no-server\n--mode\naccept-edits\n",
		"--model\ngemini-helium-low\n--effort\nlow\n",
		"--settings\n{\"permissions\":")
	lacks(t, "arguments", args, "\n-p\n", "--dangerously-skip-permissions")
	contains(t, "settings", args, `"read_file(`+wt+`)"`, `"write_file(`+wt+`)"`)
	contains(t, "prompt", p.prompt("design"), "INSTRUCTIONS-design", "Add the feature", wt, "read_file")
	scratch := p.scratch("design")
	contains(t, "scratch rules", args, `"read_file(`+scratch+`)"`, `"write_file(`+scratch+`)"`)
	contains(t, "scratch note", p.prompt("design"), "read_file, write_file and edit_file")
	p.ok("step", "complete", id, "design")

	p.step("awaiting_close", id, "implement")
	contains(t, "second agent", "\n"+p.args("01-agy-implement"), "--settings")
	if !isThere(wt + "/feature.txt") {
		t.Fatal("the fake did not run in the worktree")
	}
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	end := p.ok("step", "complete", id, "verify")
	want(t, "status", get(end, "execution.status"), "completed")
	want(t, "git", p.git("diff", "--name-only", "main", branch), "feature.txt")
	r := p.ok("report", id)
	want(t, "completed", get(r, "status"), "completed")
	want(t, "model that answered", get(r, "steps.0.history.0.models_used"), "[gemini-helium-low]")
	want(t, "no cost", get(r, "cost_usd"), "0")
	u := p.ok("usage", id)
	want(t, "tokens", get(u, "steps.0.tokens"), "map[cache_read:30 cache_write:0 input:10 output:20]")
	want(t, "models", get(u, "steps.0.models.0.model")+" "+get(u, "steps.0.models.0.harness"), "gemini-helium-low antigravity")
	want(t, "cost", get(u, "steps.0.cost_usd"), "")
}

func TestAntigravityWithClaudeMixed(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: antigravity}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/implement.md, requires: [design.md]}
`)
	p.agent("design", design)
	p.agent("implement", `echo feature > feature.txt`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	want(t, "calls", p.calls(), "agy-design claude-implement")
}

func TestAntigravityReviewsRunAtTheSameTime(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: antigravity}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: antigravity}], instructions: steps/review.md, produces: [b.md]}
`, "")
	for s, other := range map[string]string{"a": "b", "b": "a"} {
		p.agent(s, `touch "$SYNC/`+s+`"
i=0; while [ ! -f "$SYNC/`+other+`" ] && [ $i -lt 200 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/`+other+`" || exit 3
echo change > only-in-the-copy.txt
echo `+s+` > .haro/artifacts/`+s+`.md`)
	}
	id, wt, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	for _, s := range []string{"a", "b"} {
		p.ok("step", "wait", id, s, "--timeout", "30")
		want(t, s, p.status(id, s), "awaiting_close")
		p.ok("step", "complete", id, s)
	}
	if isThere(wt + "/only-in-the-copy.txt") {
		t.Fatal("a read-only step changed the execution's worktree")
	}
	settings := func(step string) string {
		for _, call := range []string{"00-agy-", "01-agy-"} {
			if isThere(p.fake + "/calls/" + call + step + ".args") {
				return p.args(call + step)
			}
		}
		t.Fatalf("no call for %s", step)
		return ""
	}
	contains(t, "rules of a", settings("a"), `"write_file(`+wt+`.a)"`)
	lacks(t, "rules of a", settings("a"), wt+".b")
	contains(t, "rules of b", settings("b"), `"write_file(`+wt+`.b)"`)
	lacks(t, "rules of b", settings("b"), wt+".a")
}

func TestInitTemplateIncludesAntigravity(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	config := p.read(p.dir + "/.haro/config.yaml")
	contains(t, "config", config, "antigravity:", "read_file", "write_file")
	workflow := p.read(p.dir + "/.haro/workflows/feature/workflow.yaml")
	contains(t, "commented alternatives", workflow, "# - harness: antigravity", "another provider")
	v := p.ok("workflows", "describe", "feature")
	lacks(t, "not selected by default", dump(v), `"harness": "antigravity"`)
	if err := os.Remove(p.dir + "/.haro/config.yaml"); err != nil {
		t.Fatal(err)
	}
	p.fails("not_initialized", "status")
	p.ok("init")
	contains(t, "recreated", p.read(p.dir+"/.haro/config.yaml"), "antigravity:")
}

func TestAntigravityScratchAndDeclaredFolder(t *testing.T) {
	t.Parallel()
	docs := filepath.Join(filepath.Dir(t.TempDir()), "docs")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	p := newProject(t, strings.Replace(agyFlow, "produces: [design.md]", "produces: [design.md], folders: [{path: "+docs+", access: write}]", 1))
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  antigravity:\n    allow: [read_file, write_file]\n    git: read\n")
	p.agent("design", inScratch+`echo x > "$S/a.txt"; `+design)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("00-agy-design")
	s := p.scratch("design")
	contains(t, "settings", args,
		`"read_file(`+wt+`)"`, `"write_file(`+wt+`)"`,
		`"read_file(`+s+`)"`, `"write_file(`+s+`)"`,
		`"read_file(`+docs+`)"`, `"write_file(`+docs+`)"`,
		`"read_file(`+p.dir+`)"`, `"write_file(`+p.dir+`)"`)
	contains(t, "prompt", p.prompt("design"), "read and write "+docs, "sample projects in "+s)
	contains(t, "scratch note", p.prompt("design"), "read_file, write_file and edit_file", "In a shell, the same limits apply")
}

func TestAntigravityCommandApproval(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	id, _, _ := p.start()
	p.agent("design", `DENY="npm test -- *"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:run command:npm test -- * parts:[npm test -- *]]]")
	contains(t, "message", get(v, "attempts.0.message"), "run `npm test -- *`")
	p.ok("step", "allow", id, "design")
	p.agent("design", `DENY="npm test -- *"; `+design)
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("01-agy-design")
	contains(t, "continued", args, "--conversation\nag-1\n")
	contains(t, "approved rule", args, `"command(regex:npm test -- \\*)"`)
	contains(t, "prompt", p.prompt("design"), "```\nnpm test -- *\n```")
	want(t, "tokens of both attempts", get(p.ok("usage", id), "steps.0.tokens"), "map[cache_read:60 cache_write:0 input:20 output:40]")
}

func TestAntigravityFileApproval(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/note.txt"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:read path:"+ext+"]]")
	p.ok("step", "allow", id, "design")
	p.agent("design", `DENY_READ="`+ext+`/note.txt"; `+design)
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("01-agy-design")
	contains(t, "read rules", args, `"read_file(`+ext+`)"`)
	lacks(t, "no write", args, `"write_file(`+ext+`)"`)

	p2 := newAgy(t)
	ext2 := p2.folder("ext2")
	id2, _, _ := p2.start()
	p2.agent("design", `DENY_WRITE="`+ext2+`/a.txt"`+needsAccess)
	v = p2.step("awaiting_approval", id2, "design")
	want(t, "request write", get(v, "attempts.0.access_requested"), "[map[access:write path:"+ext2+"]]")
	p2.ok("step", "allow", id2, "design")
	p2.agent("design", `DENY_WRITE="`+ext2+`/a.txt"; `+design)
	p2.step("awaiting_close", id2, "design")
	contains(t, "write rules", "\n"+p2.args("01-agy-design"), `"read_file(`+ext2+`)"`, `"write_file(`+ext2+`)"`)
}

func TestAntigravityDenyRuleContinues(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	id, _, _ := p.start()
	p.agent("design", `DENY_RULE="git push origin main"; `+design)
	v := p.step("awaiting_close", id, "design")
	contains(t, "recorded", get(v, "attempts.0.denied_permissions"), "run_command(git push origin main)")
}

func TestAntigravityCommandsAllowAndForbid(t *testing.T) {
	t.Parallel()
	p := newProject(t, agyFlow)
	p.write(".haro/config.yaml", "version: 1\ncommands: {allow: all, forbid: ['git push *', 'npm publish *']}\n")
	id, _, _ := p.start()
	p.agent("design", `DENY="npm test"; `+design)
	p.step("awaiting_close", id, "design")
	contains(t, "any command", "\n"+p.args("00-agy-design"), `"command(*)"`, `"command(regex:git push)"`)
	p.ok("step", "complete", id, "design")

	p.agent("implement", `DENY="git push origin main"`+needsAccess)
	v := p.step("awaiting_approval", id, "implement")
	contains(t, "request", get(v, "attempts.0.access_requested"), "command:git push origin main")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", `DENY="git push origin main"; echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
	args := "\n" + p.args("02-agy-implement")
	contains(t, "approved", args, `"command(git push origin main)"`, "--conversation\nag-1")
}

func TestAntigravityGitModes(t *testing.T) {
	t.Parallel()
	p := newProject(t, agyFlow)
	for name, c := range map[string]struct {
		config, command, status string
	}{
		"read log":    {"read", "git log", "awaiting_close"},
		"read status": {"read", "git status --short", "awaiting_close"},
		"read push":   {"read", "git push origin main", "awaiting_approval"},
		"read C":      {"read", "git -C . log", "awaiting_approval"},
		"read output": {"read", "git log --output=x", "awaiting_approval"},
		"list show":   {"[show]", "git show HEAD", "awaiting_close"},
		"list log":    {"[show]", "git log", "awaiting_approval"},
		"none":        {"none", "git log", "awaiting_approval"},
		"all push":    {"all", "git push origin main", "awaiting_close"},
	} {
		p.write(".haro/config.yaml", "version: 1\nharnesses:\n  antigravity:\n    git: "+c.config+"\n")
		p.agent("design", `DENY="`+c.command+`"; `+design)
		id, _, _ := p.start()
		v := p.ok("step", "run", id, "design")
		if get(v, "status") != c.status {
			t.Errorf("%s: want %s, got %s (message %s)", name, c.status, get(v, "status"), get(v, "attempts.0.message"))
		}
	}
}

func TestAntigravityCancellationAndTimeout(t *testing.T) {
	t.Parallel()
	const single = `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: antigravity}], instructions: steps/implement.md, timeout_seconds: %s}
`
	// A time limit asks the process to stop and records the usage it printed.
	p := newProject(t, strings.Replace(single, "%s", "1", 1))
	p.agent("implement", `AGY_SLEEP=60`)
	id, _, _ := p.start()
	began := time.Now()
	v := p.step("failed", id, "implement")
	want(t, "reason", get(v, "reason"), "timeout")
	if time.Since(began) > 10*time.Second {
		t.Fatalf("timeout took %s", time.Since(began))
	}
	u := p.ok("usage", id)
	want(t, "tokens", get(u, "steps.0.tokens"), "map[cache_read:30 cache_write:0 input:10 output:20]")

	// Cancelling a step asks it to stop too.
	p2 := newProject(t, strings.Replace(single, "%s", "60", 1))
	p2.agent("implement", `AGY_SLEEP=60`)
	id2, _, _ := p2.start()
	p2.ok("step", "run", id2, "implement", "--detach")
	log := p2.run(id2) + "/attempts/implement/1/stdout.log"
	waitFor(t, "agent start", func() bool {
		data, err := os.ReadFile(log)
		return err == nil && strings.Contains(string(data), "agent_response")
	})
	began = time.Now()
	p2.ok("step", "cancel", id2, "implement")
	if time.Since(began) > 10*time.Second {
		t.Fatalf("cancel took %s", time.Since(began))
	}
	want(t, "attempt", get(p2.ok("step", "output", id2, "implement"), "attempts.0.reason"), "cancelled")
	u = p2.ok("usage", id2)
	want(t, "cancelled tokens", get(u, "steps.0.tokens"), "map[cache_read:30 cache_write:0 input:10 output:20]")

	// Interrupting Haro records the interrupt and the usage printed by agy.
	p3 := newProject(t, strings.Replace(single, "%s", "60", 1))
	p3.agent("implement", `AGY_SLEEP=60`)
	id3, _, _ := p3.start()
	cmd := p3.cmd("step", "run", id3, "implement")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	log = p3.run(id3) + "/attempts/implement/1/stdout.log"
	waitFor(t, "agent start", func() bool {
		data, err := os.ReadFile(log)
		return err == nil && strings.Contains(string(data), "agent_response")
	})
	began = time.Now()
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if time.Since(began) > 10*time.Second {
		t.Fatalf("interrupt took %s", time.Since(began))
	}
	want(t, "interrupted", get(p3.ok("step", "output", id3, "implement"), "attempts.0.reason"), "interrupted")
	u = p3.ok("usage", id3)
	want(t, "interrupted tokens", get(u, "steps.0.tokens"), "map[cache_read:30 cache_write:0 input:10 output:20]")
}

func TestAntigravityShowsNoCost(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	p.showUsage()
	id, _, _ := p.start()
	v := p.step("awaiting_close", id, "design")
	want(t, "usage step", get(v, "usage.step.id"), "design")
	want(t, "cost absent", get(v, "usage.step.cost_usd"), "")
	want(t, "tokens", get(v, "usage.step.tokens"), "map[cache_read:30 cache_write:0 input:10 output:20]")
	want(t, "incomplete cost", get(v, "usage.step.incomplete"), "map[cost:1]")
}

// The time limit of a session that continues is not a reason to start again
// with the same agent, only to try the next one.
func TestTimeoutAfterAnApproval(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		agents, readOnly, calls string
	}{
		"one agent": {"{harness: antigravity}", "", "agy-implement agy-implement"},
		"read-only": {"{harness: antigravity}", "read_only: true, ", "agy-implement agy-implement"},
		"another":   {"{harness: antigravity}, {harness: claude}", "", "agy-implement agy-implement claude-implement"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, `+c.readOnly+`agents: [`+c.agents+`], instructions: steps/implement.md, timeout_seconds: 2}
`)
			p.agent("implement", `DENY="git push origin main"`)
			id, _, _ := p.start()
			p.step("awaiting_approval", id, "implement")
			p.ok("step", "allow", id, "implement")
			p.agent("implement", `AGY_SLEEP=60`)
			v := p.ok("step", "run", id, "implement")
			want(t, "first", get(v, "attempts.0.reason"), "timeout")
			want(t, "calls", p.calls(), c.calls)
			if name != "another" {
				want(t, "status", get(v, "status")+" "+get(v, "reason"), "failed timeout")
			}
		})
	}
}

func TestAntigravityForbiddenInsideALine(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	p.write(".haro/config.yaml", "version: 1\ncommands: {allow: all}\n")
	const line = "npm test > out.txt && git push origin main"
	p.agent("design", `DENY="`+line+`"; `+design)
	id, _, _ := p.start()
	v := p.step("awaiting_approval", id, "design")
	contains(t, "request", get(v, "attempts.0.access_requested"), line)
	p.ok("step", "allow", id, "design")
	p.step("awaiting_close", id, "design")
}
