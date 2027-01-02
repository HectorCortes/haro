//go:build windows

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const windowsFlow = `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/do.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/do.md, requires: [design.md]}
  - {id: test, type: command, depends_on: [implement], run: 'if exist "feature.txt" (echo "it works") else (exit 1)'}
  - {id: review, type: agent, read_only: true, depends_on: [test], agents: [{harness: claude}], instructions: steps/do.md, produces: [review.md]}
  - {id: long, type: agent, depends_on: [review], agents: [{harness: claude}], instructions: steps/do.md}
  - {id: silent, type: agent, depends_on: [long], agents: [{harness: claude}], instructions: steps/do.md, timeout_seconds: 90}
`

// TestWindows runs a whole execution: the other end-to-end tests are not built
// in Windows.
func TestWindows(t *testing.T) {
	bin, repo := t.TempDir(), filepath.Join(t.TempDir(), "my project")
	for name, from := range map[string]string{"haro.exe": "..", "claude.exe": "./winsim"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), from).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	haro := func(args ...string) map[string]any {
		t.Helper()
		cmd := exec.Command(filepath.Join(bin, "haro.exe"), args...)
		cmd.Dir = repo
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("haro %v: %v: %s", args, err, out)
		}
		var v map[string]any
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatalf("haro %v: %v: %s", args, err, out)
		}
		return v
	}
	write := func(name, text string) {
		t.Helper()
		name = filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	haro("init")
	write(".haro/workflows/flow/workflow.yaml", windowsFlow)
	write(".haro/workflows/flow/steps/do.md", "Do it.\n")
	git("add", "-A")
	git("commit", "-q", "-m", "start")

	id := haro("run", "flow", "--task", "a task")["execution_id"].(string)
	stopped := func(step, want string) {
		t.Helper()
		if v := haro("step", "wait", id, step, "--timeout", "60"); v["status"] != want {
			t.Fatalf("%s: want %s, got %v", step, want, v)
		}
	}
	for _, step := range []string{"design", "implement"} {
		haro("step", "run", id, step, "--detach")
		stopped(step, "awaiting_close")
		haro("step", "complete", id, step)
	}
	haro("step", "run", id, "test")
	stopped("test", "completed")
	haro("step", "run", id, "review", "--detach")
	stopped("review", "awaiting_close")
	haro("step", "complete", id, "review")

	run := haro("step", "run", id, "long", "--detach")
	if run["status"] != "running" {
		t.Fatalf("long did not start: %v", run)
	}
	half := filepath.Join(haro("status", id)["worktree"].(string), "half.txt")
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(half); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("long did not write its file")
		}
	}
	start := time.Now()
	haro("step", "cancel", id, "long")
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("cancelling took %s", took)
	}
	haro("step", "run", id, "long", "--detach")
	stopped("long", "awaiting_close")
	haro("step", "complete", id, "long")

	configPath := filepath.Join(repo, ".haro", "config.yaml")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	write(".haro/config.yaml", string(config)+"\nstop_silent_after_seconds: 6\n")
	haro("step", "run", id, "silent", "--detach")
	v := haro("step", "wait", id, "silent", "--timeout", "60")
	if v["status"] != "failed" || v["last_attempt"].(map[string]any)["reason"] != "no_activity" {
		t.Fatalf("silent agent did not stop: %v", v)
	}
	haro("step", "run", id, "silent")
	haro("step", "complete", id, "silent")
	write(".haro/config.yaml", string(config))

	report := haro("report", id)
	if report["status"] != "completed" || report["cost_usd"] != 2.5 {
		t.Fatalf("unexpected report: %v", report)
	}
	if got := git("show", report["branch"].(string)+":feature.txt"); got != "done" {
		t.Fatalf("the branch has %q", got)
	}
	if got := git("status", "--porcelain"); got != "" {
		t.Fatalf("the user's checkout changed: %s", got)
	}
}
