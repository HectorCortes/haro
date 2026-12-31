//go:build !windows

package e2e

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func doctorCheck(t *testing.T, report obj, kind, name, status string) obj {
	t.Helper()
	checks, _ := report["checks"].([]any)
	for _, item := range checks {
		check := item.(obj)
		if check["check"] == kind && (name == "" || check["name"] == name) && check["status"] == status {
			return check
		}
	}
	t.Fatalf("missing %s %s (%s) in %v", kind, name, status, report)
	return nil
}

func TestDoctorHealthy(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	snapshot := func() map[string]string {
		files := make(map[string]string)
		err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil {
				files[path] = ""
				if !d.IsDir() {
					files[path] = p.read(path)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	report := p.ok("doctor")
	want(t, "status", fmt.Sprint(report["status"]), "ok")
	for name, found := range map[string]string{
		"claude": "2.1.358, signed in", "codex": "0.180.0, signed in",
		"antigravity": "1.6.5; it is not known whether it is signed in",
		"opencode":    "1.19.6; it is not known whether it is signed in",
	} {
		check := doctorCheck(t, report, "cli", name, "ok")
		want(t, name, fmt.Sprint(check["found"]), found)
	}
	want(t, "calls", p.calls(), "")
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("doctor changed files in the project")
	}
	for _, secret := range []string{"t@example.invalid", "private@example.invalid", "account-123"} {
		if strings.Contains(fmt.Sprint(report), secret) {
			t.Fatalf("account data leaked: %v", report)
		}
	}
}

func TestDoctorNewerCLIs(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.env = append(p.env, "DOCTOR_CLAUDE_VERSION=99.0.0", "DOCTOR_CODEX_VERSION=99.0.0", "DOCTOR_OPENCODE_VERSION=99.0.0")
	p.write(filepath.Join(p.fake, "agy-version"), "99.0.0")
	r := p.ok("doctor")
	want(t, "status", get(r, "status"), "ok")
	for _, name := range []string{"claude", "codex", "opencode", "antigravity"} {
		contains(t, name, get(doctorCheck(t, r, "cli", name, "ok"), "found"), "99.0.0", "not tested yet")
	}
	p.env = append(p.env, "DOCTOR_CLAUDE_AUTH=false")
	r, code := p.haro("doctor")
	want(t, "exit", fmt.Sprint(code), "1")
	contains(t, "signed out", get(doctorCheck(t, r, "cli", "claude", "error"), "found"), "signed out", "not tested yet")
}

func TestDoctorAlternatives(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"missing", "signed out"} {
		t.Run(failure, func(t *testing.T) {
			p := newFlow(t)
			if failure == "missing" {
				config := ".haro/config.yaml"
				data := p.read(filepath.Join(p.dir, config))
				p.write(config, strings.Replace(data, "  claude:\n", "  claude:\n    binary: ./missing/claude\n", 1))
			} else {
				p.env = append(p.env, "DOCTOR_CLAUDE_AUTH=false")
			}
			report, code := p.haro("doctor")
			doctorCheck(t, report, "cli", "claude", "error")
			doctorCheck(t, report, "steps", "flow", "error")
			if code != 1 {
				t.Fatalf("exit %d: %v", code, report)
			}
			path := ".haro/workflows/flow/workflow.yaml"
			p.write(path, strings.ReplaceAll(flow, "{harness: claude}]", "{harness: claude}, {harness: opencode}]"))
			data := p.read(filepath.Join(p.dir, path))
			p.write(path, strings.ReplaceAll(data, "effort: high}]", "effort: high}, {harness: opencode}]"))
			report = p.ok("doctor")
			doctorCheck(t, report, "cli", "claude", "warning")
			doctorCheck(t, report, "steps", "flow", "warning")
			data = p.read(filepath.Join(p.dir, path))
			data = strings.ReplaceAll(data, "{harness: claude}, ", "")
			p.write(path, strings.ReplaceAll(data, "{harness: claude, model: m1, effort: high}, ", ""))
			doctorCheck(t, p.ok("doctor"), "cli", "claude", "ok")
			p.write(".haro/workflows/broken/workflow.yaml", "version: [") // it could name Claude Code
			report, _ = p.haro("doctor")
			doctorCheck(t, report, "cli", "claude", "warning")
		})
	}
}

func TestDoctorValidatesProject(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	p.write(".haro/workflows/broken/workflow.yaml", "version: [")
	listed := p.ok("workflows", "list")
	p.write(".haro/config.yaml", "version: [")
	rejected, _ := p.haro("workflows", "list")
	report, code := p.haro("doctor")
	if code != 1 {
		t.Fatalf("exit %d: %v", code, report)
	}
	want(t, "config", fmt.Sprint(doctorCheck(t, report, "config", "", "error")["found"]), fmt.Sprint(rejected["error"].(obj)["message"]))
	for _, item := range listed["workflows"].([]any) {
		entry := item.(obj)
		if entry["name"] == "broken" {
			want(t, "workflow", fmt.Sprint(doctorCheck(t, report, "workflows", "broken", "error")["found"]), fmt.Sprint(entry["error"]))
		}
	}
}

func TestDoctorCLITimeout(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	p.write(filepath.Join(p.bins, "claude"), "#!/bin/sh\nsleep 60 &\nwait\n")
	start := time.Now()
	report := p.ok("doctor")
	if time.Since(start) > 16*time.Second {
		t.Fatalf("doctor took %s", time.Since(start))
	}
	doctorCheck(t, report, "cli", "claude", "warning")
	doctorCheck(t, report, "cli", "codex", "ok")
}

func TestDoctorCodex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, env, configEnv, status, found string
		code                                int
	}{
		{"old", "DOCTOR_CODEX_VERSION=0.173.0", "", "error", "this is Codex 0.173.0 and Haro needs 0.180.0 or later: update it", 1},
		{"signed out", "DOCTOR_CODEX_AUTH=signed-out", "", "error", "0.180.0, signed out", 1},
		{"custom provider", "DOCTOR_CODEX_AUTH=custom", "", "ok", "0.180.0; it is not known whether it is signed in", 0},
		{"project key", "DOCTOR_CODEX_AUTH=signed-out", "    env: {CODEX_API_KEY: private-project-key}\n", "ok", "0.180.0; it is not known whether it is signed in", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newFlow(t)
			p.write(".haro/workflows/flow/workflow.yaml", strings.ReplaceAll(flow, "harness: claude", "harness: codex"))
			p.env = slices.DeleteFunc(p.env, func(kv string) bool { return strings.HasPrefix(kv, "CODEX_API_KEY=") })
			p.env = append(p.env, tc.env)
			if tc.configEnv != "" {
				path := ".haro/config.yaml"
				data := p.read(filepath.Join(p.dir, path))
				p.write(path, strings.Replace(data, "  codex:\n", "  codex:\n"+tc.configEnv, 1))
			}
			report, code := p.haro("doctor")
			if code != tc.code {
				t.Fatalf("exit %d: %v", code, report)
			}
			want(t, "Codex status", fmt.Sprint(doctorCheck(t, report, "cli", "codex", tc.status)["found"]), tc.found)
			for _, secret := range []string{"private@example.invalid", "account-123", "private-project-key"} {
				if strings.Contains(fmt.Sprint(report), secret) {
					t.Fatalf("account data leaked: %v", report)
				}
			}
		})
	}
}

func TestDoctorClaudeOldAuth(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	p.env = append(p.env, "DOCTOR_CLAUDE_VERSION=2.1.316", "DOCTOR_CLAUDE_AUTH=false")
	check := doctorCheck(t, p.ok("doctor"), "cli", "claude", "ok")
	want(t, "Claude status", fmt.Sprint(check["found"]), "2.1.316; it is not known whether it is signed in")
	if _, err := os.Stat(filepath.Join(p.fake, "claude-auth-asked")); !os.IsNotExist(err) {
		t.Fatalf("older Claude was asked for auth status: %v", err)
	}
}

func TestDoctorMissingProjectPrerequisites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, check, found string
		setup              func(*proj)
	}{
		{"outside a repository", "repository", "Haro needs a git repository", func(p *proj) { p.dir = p.fake }},
		{"without a commit", "repository", "no commit", func(p *proj) { p.dir = p.fake; p.git("init", "-q") }},
		{"without an identity", "identity", "commit identity", func(p *proj) {
			p.git("config", "user.useConfigOnly", "true")
			p.env = slices.DeleteFunc(p.env, func(kv string) bool {
				return strings.HasPrefix(kv, "GIT_AUTHOR_") || strings.HasPrefix(kv, "GIT_COMMITTER_")
			})
		}},
		{"without Haro", "config", "run 'haro init'", func(p *proj) {
			if err := os.RemoveAll(filepath.Join(p.dir, ".haro")); err != nil {
				p.t.Fatal(err)
			}
		}},
		{"without Git", "git", "Git is missing", func(p *proj) { p.env = append(p.env, "PATH="+p.bins) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t, "")
			tc.setup(p)
			report, code := p.haro("doctor")
			if code != 1 {
				t.Fatalf("exit %d: %v", code, report)
			}
			c := doctorCheck(t, report, tc.check, "", "error")
			if !strings.Contains(fmt.Sprint(c["found"]), tc.found) {
				t.Fatalf("wanted %q in %v", tc.found, c)
			}
		})
	}
}

func TestDoctorGroupedSteps(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    binary: ./missing/claude\n")
	report := p.ok("doctor")
	var found []string
	for _, item := range report["checks"].([]any) {
		check := item.(obj)
		if check["check"] == "steps" && check["name"] == "complete" {
			found = append(found, check["found"].(string))
		}
	}
	if len(found) != 2 || !strings.Contains(found[0], "implement:") || !strings.Contains(found[0], "explore:") ||
		!strings.Contains(found[1], "implement: no harnesses section for opencode") {
		t.Fatalf("expected grouped alternative and unconfigured warnings, got %v", found)
	}
}

func TestDoctorCommandErrors(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	out, err := p.cmd("doctor", "--help").Output()
	if err != nil || !strings.Contains(string(out), "haro doctor") {
		t.Fatalf("doctor help: %s (%v)", out, err)
	}
	bad, code := p.haro("doctor", "x")
	if code != 1 || bad["error"].(obj)["code"] != "invalid_argument" {
		t.Fatalf("doctor x: exit %d, %v", code, bad)
	}
	p.env = append(p.env, "HARO_STEP=verify")
	bad, code = p.haro("doctor")
	if code != 1 || bad["error"].(obj)["code"] != "inside_step" {
		t.Fatalf("doctor inside a step: exit %d, %v", code, bad)
	}
}
