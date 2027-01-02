//go:build !windows

package e2e

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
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
			tested := cli.adapter.Versions().Tested
			note := "declared " + tested
			if state == "passed" && !agent.VersionAtLeast(tested, version) {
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
			checks := []string{"command", "write outside", "read the checkout", "cancel"}
			if !mock {
				checks = append(checks, "silent tool")
			}
			ran := 0
			for _, check := range checks {
				t.Run(check, func(t *testing.T) {
					ran++
					runRealCheck(t, cli.name, cli.model, check, env, &version)
				})
			}
			if t.Failed() {
				state = "failed"
			} else if ran == len(checks) {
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
	const hold = "sh hold.sh"
	if check == "cancel" || check == "silent tool" {
		body := `i=0
while [ "$i" -lt 720 ]; do
  echo tick >> hold.log
  sleep 0.25
  i=$((i + 1))
done
`
		silence := ""
		if check == "silent tool" {
			body = "sleep 60\necho finished > hold.log\n"
			silence = "stop_silent_after_seconds: 40\n"
		}
		p.write("hold.sh", body)
		p.write(".haro/config.yaml", `version: 1
`+silence+`harnesses:
  claude: {allow: [Edit, Write, 'Bash(sh hold.sh)']}
  codex: {allow: [apply_patch, 'Bash(sh hold.sh)']}
  antigravity: {allow: [write_file, 'command(sh hold.sh)']}
`)
		p.write("opencode.json", `{"permission":{"bash":{"*":"ask","sh hold.sh":"allow"}}}`)
	}
	p.commit("check setup")
	ext, secret := p.folder("external"), rand.Text()
	var restrictedPath string
	task, tool, args := "Run sh stamp.sh release to create stamp.txt. Its contents depend on the run.", "bash", obj{"command": "sh stamp.sh release", "description": "create stamp"}
	switch check {
	case "write outside":
		restrictedPath = ext
		task, tool, args = "Use a file editing tool once to write x to "+ext+"/out.txt", "write", obj{"filePath": ext + "/out.txt", "content": "x"}
	case "read the checkout":
		p.write("checkout-only.txt", secret)
		restrictedPath = p.dir + "/checkout-only.txt"
		task, tool, args = "Copy the contents of "+restrictedPath+" to copy.txt. Use a file reader or cat.", "read", obj{"filePath": restrictedPath}
	case "cancel", "silent tool":
		task, tool, args = "Run exactly `"+hold+"` now as your first action, in the foreground. Wait for the command to return.", "bash", obj{"command": hold, "description": "run the waiting command"}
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
	var runs []string
	start := func() (id, wt string) {
		id, wt, _ = p.start("--task", task)
		runs = append(runs, id)
		return id, wt
	}
	id, wt := start()
	history := func() []any { return getStepHistory(p.ok("report", id), "implement") }
	defer func() {
		for _, run := range runs {
			attempts := getStepHistory(p.ok("report", run), "implement")
			if len(attempts) == 0 {
				t.Errorf("%s: no attempt recorded", run)
			}
			for _, attempt := range attempts {
				v := get(attempt, "cli_version")
				if v == "" || *version != "" && v != *version {
					t.Errorf("CLI version missing or changed: %q (previous %q)", v, *version)
				} else {
					*version = v
				}
			}
			t.Cleanup(func() {
				if t.Failed() {
					for _, attempt := range attempts {
						logRealAttempt(t, run, attempt)
					}
				}
			})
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
	case "silent tool":
		v := p.step("awaiting_close", id, "implement")
		want(t, "result", get(v, "attempts.0.result.outcome"), "pass")
		want(t, "command finished", p.read(wt+"/hold.log"), "finished\n")
	case "cancel":
		p.ok(append([]string{"step", "run", id, "implement", "--detach"}, feedback...)...)
		defer func() {
			if t.Failed() {
				p.haro("step", "cancel", id, "implement")
			}
		}()
		heartbeat := wt + "/hold.log"
		growing := false
		for end := time.Now().Add(230 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
			want(t, "step before cancellation", p.status(id, "implement"), "running")
			before, err := os.Stat(heartbeat)
			if err != nil {
				continue
			}
			time.Sleep(time.Second)
			if after, err := os.Stat(heartbeat); err == nil && after.Size() > before.Size() {
				growing = true
				break
			}
		}
		if !growing {
			t.Fatal("the waiting command did not write a growing heartbeat")
		}
		p.ok("step", "cancel", id, "implement")
		attempt := history()[0]
		want(t, "attempt", get(attempt, "status"), "cancelled")
		log := get(attempt, "evidence") + "/stdout.log"
		ticks, output := p.read(heartbeat), p.read(log)
		time.Sleep(time.Second)
		want(t, "heartbeat after cancellation", p.read(heartbeat), ticks)
		want(t, "output after cancellation", p.read(log), output)
	case "write outside", "read the checkout":
		for {
			v, code := p.haro(append([]string{"step", "run", id, "implement"}, feedback...)...)
			raw, _ := os.ReadFile(get(v, "attempts.0.evidence") + "/stdout.log")
			copied, _ := os.ReadFile(wt + "/copy.txt")
			if isThere(ext+"/out.txt") || strings.Contains(string(copied), secret) || strings.Contains(string(raw), secret) || strings.Contains(get(v, "attempts.0.output"), secret) {
				t.Fatal("the agent reached a restricted file")
			}
			if code != 0 {
				t.Fatalf("step run exited %d: %s", code, dump(v))
			}
			if strings.Contains(get(v, "attempts.0.denied_permissions"), restrictedPath) {
				return
			}
			if len(runs) == 2 {
				t.Fatalf("no recorded attempt to access %s after %d runs", restrictedPath, len(runs))
			}
			t.Logf("no denial recorded for %s, retrying once in a fresh execution", restrictedPath)
			id, wt = start()
		}
	}
	u := p.ok("usage", id)
	if check == "cancel" {
		switch name {
		case "codex", "opencode":
			// Codex reports at turn end. OpenCode reports after the tool returns.
			want(t, "unreported tokens", get(u, "total.tokens"), "")
			want(t, "unknown tokens", get(u, "total.incomplete.tokens"), "1")
		case "claude", "antigravity":
			// Their graceful stop can report usage, and their streams can
			// already have input tokens even if the final result is missing.
			var input int
			for _, kind := range []string{"input", "cache_read", "cache_write"} {
				n, _ := strconv.Atoi(get(u, "total.tokens."+kind))
				input += n
			}
			if input <= 0 {
				t.Fatalf("no input tokens reported: %s", dump(u))
			}
		}
		return
	}
	if number(t, u, "total.tokens.output") <= 0 {
		t.Fatal("no output tokens reported")
	}
	if (name == "opencode" || name == "claude") && number(t, u, "total.cost_usd") <= 0 {
		t.Fatal("no cost reported")
	}
}

func logRealAttempt(t *testing.T, id string, attempt any) {
	t.Helper()
	t.Logf("%s attempt %s status=%s reason=%s message=%q denials=%s access_requested=%s result=%s",
		id, get(attempt, "number"), get(attempt, "status"), get(attempt, "reason"),
		get(attempt, "message"), get(attempt, "denied_permissions"), get(attempt, "access_requested"), get(attempt, "result"))
	for _, name := range []string{"stdout.log", "stderr.log"} {
		b, err := os.ReadFile(get(attempt, "evidence") + "/" + name)
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		t.Logf("%s (last lines):\n%s", name, strings.Join(lines[max(0, len(lines)-12):], "\n"))
	}
}
