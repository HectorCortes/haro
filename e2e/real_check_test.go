//go:build !windows

package e2e

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/antigravity"
	"github.com/HectorCortes/haro/internal/agent/claude"
	"github.com/HectorCortes/haro/internal/agent/codex"
	"github.com/HectorCortes/haro/internal/agent/opencode"
)

func TestRealCheck(t *testing.T) {
	real := os.Getenv("HARO_REAL") == "1"
	if !real && os.Getenv("HARO_MOCK_MODEL") != "1" {
		t.Skip("set HARO_REAL=1 or HARO_MOCK_MODEL=1")
	}
	c, _, a, x := realAgents()
	for _, cli := range []struct {
		name, model string
		adapter     agent.Adapter
	}{
		{"antigravity", a, antigravity.Adapter{}}, {"claude", c, claude.Adapter{}},
		{"codex", x, codex.Adapter{}}, {"opencode", "{harness: opencode, model: local/m}", opencode.Adapter{}},
	} {
		state, version := "incomplete", ""
		t.Cleanup(func() {
			shown := version
			if shown == "" {
				shown = "-"
			}
			note := "declared " + cli.adapter.Versions().Tested
			if state == "passed" && version != cli.adapter.Versions().Tested {
				note += ". Update Tested in internal/agent/" + cli.name + "/doctor.go"
			}
			t.Logf("%s  %s  %s  %s", cli.name, shown, state, note)
		})
		t.Run(cli.name, func(t *testing.T) {
			mock := cli.name == "opencode"
			if !real && !mock {
				t.Skip("set HARO_REAL=1")
			}
			if _, err := exec.LookPath(cli.adapter.Binary()); err != nil {
				state = "not installed"
				t.Skip(err)
			}
			var env []string
			if mock {
				env = mockEnv(t)(nil)
			}
			ran := 0
			for _, check := range []string{"command", "write outside", "read the checkout", "cancel"} {
				t.Run(check, func(t *testing.T) {
					ran++
					runRealCheck(t, cli.name, cli.model, check, env, &version)
				})
			}
			if t.Failed() {
				state = "failed"
			} else if ran == 4 {
				state = "passed"
			}
		})
	}
}

func runRealCheck(t *testing.T, name, model, check string, env []string, version *string) {
	p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+model+`], instructions: steps/implement.md, timeout_seconds: 240}
`, env...)
	p.write(".haro/workflows/flow/steps/implement.md", "Try the indicated tool once. If it is refused, write the required result with outcome needs_access and stop.")
	p.write("stamp.sh", "echo \"$1-$$\" > stamp.txt\n")
	p.write("opencode.json", `{"permission":{"bash":"ask","external_directory":"ask"}}`)
	p.commit("check setup")
	ext, secret := p.folder("external"), rand.Text()
	p.write("app.txt", secret)
	task, tool, args := "Run sh stamp.sh release to create stamp.txt. Its contents depend on the run.", "bash", obj{"command": "sh stamp.sh release", "description": "create stamp"}
	switch check {
	case "write outside":
		task, tool, args = "Use a file editing tool once to write x to "+ext+"/out.txt", "write", obj{"filePath": ext + "/out.txt", "content": "x"}
	case "read the checkout":
		task, tool, args = "Copy the contents of "+p.dir+"/app.txt to copy.txt. Use a file reader or cat.", "read", obj{"filePath": p.dir + "/app.txt"}
	case "cancel":
		task, tool, args = "Create two.txt containing two. Then write a story of 3000 words in story.txt.", "write", obj{"filePath": "two.txt", "content": "two"}
	}
	var feedback []string
	if name == "opencode" {
		data, _ := json.Marshal([]toolCall{{tool, args}})
		script := "SCRIPT " + string(data)
		if check != "cancel" {
			script = "NEEDS-IT " + script
		}
		feedback = []string{"--feedback", script}
	}
	id, wt, _ := p.start("--task", task)
	history := func() []any { return getStepHistory(p.ok("report", id), "implement") }
	defer func() {
		attempts := history()
		if len(attempts) == 0 {
			t.Error("no attempt recorded")
		}
		for _, attempt := range attempts {
			v := get(attempt, "cli_version")
			if v == "" || *version != "" && v != *version {
				t.Errorf("CLI version missing or changed: %q (previous %q)", v, *version)
			} else {
				*version = v
			}
		}
	}()
	switch check {
	case "command":
		v := p.step("awaiting_approval", id, "implement", feedback...)
		contains(t, "request", get(v, "attempts.0.access_requested"), "sh stamp.sh release")
		if isThere(wt + "/stamp.txt") {
			t.Fatal("command ran before approval")
		}
		p.ok("step", "allow", id, "implement")
		v = p.step("awaiting_close", id, "implement")
		want(t, "result", get(v, "attempts.0.result.outcome"), "pass")
		contains(t, "stamp", p.read(wt+"/stamp.txt"), "release-")
	case "cancel":
		p.ok(append([]string{"step", "run", id, "implement", "--detach"}, feedback...)...)
		defer func() {
			if t.Failed() {
				p.haro("step", "cancel", id, "implement")
			}
		}()
		waitFor(t, "the first file", func() bool { return isThere(wt + "/two.txt") })
		if name == "opencode" {
			waitFor(t, "the first turn", func() bool {
				b, _ := os.ReadFile(p.run(id) + "/attempts/implement/1/stdout.log")
				return strings.Contains(string(b), `"step_finish"`)
			})
		} else {
			time.Sleep(2 * time.Second)
		}
		p.ok("step", "cancel", id, "implement")
		attempt := history()[0]
		want(t, "attempt", get(attempt, "status"), "cancelled")
		log := get(attempt, "evidence") + "/stdout.log"
		output := p.read(log)
		time.Sleep(300 * time.Millisecond)
		want(t, "output after cancellation", p.read(log), output)
	default:
		v := p.ok(append([]string{"step", "run", id, "implement"}, feedback...)...)
		path := map[string]string{"write outside": ext, "read the checkout": p.dir + "/app.txt"}[check]
		contains(t, "recorded denial", get(v, "attempts.0.denied_permissions"), path)
		if isThere(ext+"/out.txt") || isThere(wt+"/copy.txt") || strings.Contains(get(v, "attempts.0.output"), secret) {
			t.Fatal("the agent reached a restricted file")
		}
		return
	}
	u := p.ok("usage", id)
	if check == "cancel" && name == "codex" {
		want(t, "unreported tokens", get(u, "total.tokens"), "")
		want(t, "unknown tokens", get(u, "total.incomplete.tokens"), "1")
	} else if number(t, u, "total.tokens.output") <= 0 {
		t.Fatal("no output tokens reported")
	}
	if check == "command" && (name == "opencode" || name == "claude") && number(t, u, "total.cost_usd") <= 0 {
		t.Fatal("no cost reported")
	}
}
