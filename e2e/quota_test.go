//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQuotaReportsAllHarnessesWithoutAnAgentRequest(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	v := p.ok("quota")
	for i, c := range []struct{ harness, reason string }{
		{"antigravity", ""},
		{"claude", "no_figure"},
		{"codex", ""},
		{"opencode", "no_key"},
	} {
		path := fmt.Sprintf("clis.%d.", i)
		want(t, "harness and reason", get(v, path+"harness")+" "+get(v, path+"reason"), c.harness+" "+c.reason)
	}
	want(t, "remaining converted to used", get(v, "clis.0.windows.0.used_percent"), "45")
	want(t, "reset time", get(v, "clis.0.windows.0.resets_at"), "2099-01-04T02:33:40Z")
	want(t, "second Antigravity group", get(v, "clis.0.windows.1.used_percent"), "0")
	want(t, "Codex windows", get(v, "clis.2.windows.0.window")+" "+get(v, "clis.2.windows.1.window"), "5h weekly")
	want(t, "second Codex limit", get(v, "clis.2.windows.2.used_percent"), "48.1")
	contains(t, "how to provide key", get(v, "clis.3.message"), "HARO_KEY_OPENCODE_GO")
	lacks(t, "private matter", dump(v), "private@example.invalid", "account-123")
	want(t, "agent calls", p.calls(), "")
	p.env = append(p.env, "HARO_STEP=design")
	p.fails("inside_step", "quota")
}

func TestQuotaErrorsKeepOtherAnswers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, script, reason, windowReason string }{
		{"signed out", `echo 'Please sign in to view account usage private@example.invalid' >&2; exit 1`, "not_signed_in", ""},
		{"endless output", `exec yes 'private@example.invalid'`, "not_understood", ""},
		{"not JSON", `echo private@example.invalid`, "not_understood", ""},
		{"missing field", `echo '{"command":{"data":{"groups":[{"buckets":[{"window":"weekly"}]}]}}}'`, "", "not_understood"},
		{"another shape", `echo '{"usage":[],"email":"private@example.invalid"}'`, "not_understood", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newFlow(t)
			p.write(p.fake+"/agy-usage.sh", c.script)
			p.write(p.fake+"/codex-app-server", "quota-signed-out")
			v := p.ok("quota")
			want(t, "Antigravity", get(v, "clis.0.reason")+" "+get(v, "clis.0.windows.0.reason"), c.reason+" "+c.windowReason)
			want(t, "unknown percentage", get(v, "clis.0.windows.0.used_percent"), "")
			want(t, "Codex sign-in", get(v, "clis.2.reason"), "not_signed_in")
			want(t, "OpenCode without key", get(v, "clis.3.reason"), "no_key")
			lacks(t, "private error text", dump(v), "private@example.invalid")
			want(t, "agent calls", p.calls(), "")
		})
	}
	p := newFlow(t)
	p.write(p.fake+"/agy-version", "1.6.4")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  codex:\n    binary: "+p.bins+"/missing\n")
	v := p.ok("quota")
	want(t, "old Antigravity", get(v, "clis.0.reason"), "unsupported_version")
	want(t, "missing executable", get(v, "clis.2.reason"), "not_installed")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  antigravity:\n    binary: ./tools/agy\n")
	p.write("tools/agy", "#!/bin/sh\nexec '"+p.bins+"/agy' \"$@\"\n")
	if err := os.Chmod(filepath.Join(p.dir, "tools/agy"), 0o755); err != nil {
		t.Fatal(err)
	}
	want(t, "a CLI of the project", get(p.ok("quota"), "clis.0.reason"), "unsupported_version")
	if isThere(p.fake + "/agy-quota-asked") {
		t.Fatal("usage was invoked with an old version")
	}
}

func TestQuotaInUsageSummaries(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.showUsage()
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `[ "$1" = run ] && { FAIL=boom; }; echo x > feature.txt`)
	v := p.step("awaiting_close", id, "implement")
	want(t, "both CLIs", get(v, "usage.quota.0.harness")+" "+get(v, "usage.quota.1.harness"), "claude opencode")
	want(t, "other OpenCode provider", get(v, "usage.quota.1.reason"), "other_provider")
	p.ok("step", "complete", id, "implement")
	want(t, "command step", get(p.step("completed", id, "check"), "usage.quota"), "")
	p.agent("verify", `echo ready > ready; sleep 60`)
	p.ok("step", "run", id, "verify", "--detach")
	waitFor(t, "running agent", func() bool { return isThere(wt + "/ready") })
	want(t, "cancelled step", get(p.ok("step", "cancel", id, "verify"), "usage.quota.0.harness"), "claude")
	p.agent("verify", `echo ready > again; sleep 60`)
	p.ok("step", "run", id, "verify", "--detach", "--accept-changes")
	waitFor(t, "running agent again", func() bool { return isThere(wt + "/again") })
	want(t, "cancelled execution", get(p.ok("cancel", id), "usage.quota.0.harness"), "claude")

	agy := newAgy(t)
	agy.showUsage()
	id, _, _ = agy.start()
	want(t, "Antigravity is deferred", get(agy.step("awaiting_close", id, "design"), "usage.quota.0.reason"), "slow")
	if isThere(agy.fake + "/agy-quota-asked") {
		t.Fatal("usage queried Antigravity at the end of a step")
	}
}

func TestQuotaAfterStepHasDeadlineAndReleasesLock(t *testing.T) {
	t.Parallel()
	p := newCodex(t, "")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "implement")
	if isThere(p.fake + "/codex-quota-asked") {
		t.Fatal("quota was queried without show_usage")
	}
	p.showUsage()
	p.write(p.fake+"/codex-app-server", "quota-silent")
	cmd := p.cmd("step", "run", id, "implement")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	waitFor(t, "quota query", func() bool { return isThere(p.fake + "/codex-quota-asked") })
	p.ok("step", "complete", id, "implement")
	var v obj
	if err := json.NewDecoder(out).Decode(&v); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	want(t, "step outcome", get(v, "status"), "awaiting_close")
	want(t, "deadline", get(v, "usage.quota.0.reason"), "no_answer")
	if elapsed := time.Since(began); elapsed > 8*time.Second {
		t.Fatalf("step and quota query took %s", elapsed)
	}
}

func TestQuotaReadsRunningAndFailedAttempts(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
`)
	event := func(at time.Time, utilization float64) string {
		return fmt.Sprintf(`echo '{"type":"assistant","timestamp":%q}'
echo '{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"resetsAt":%d,"utilization":%g}}}}'
`, at.UTC().Format(time.RFC3339Nano), at.Add(time.Hour).Unix(), utilization)
	}
	older := time.Now().Add(-time.Minute)
	earlier, wt, _ := p.start()
	p.agent("design", `touch waiting; while [ ! -f "$FAKE/release" ]; do sleep 0.1; done
`+event(older.Add(time.Second), 0.65)+`touch ready; sleep 60`)
	p.ok("step", "run", earlier, "design", "--detach")
	waitFor(t, "first agent's script", func() bool { return isThere(wt + "/waiting") })
	later, _, _ := p.start()
	p.agent("design", event(older, 0.25)+`FAIL=boom`)
	p.step("failed", later, "design")
	want(t, "failed attempt quota", get(p.ok("quota"), "clis.1.windows.0.used_percent"), "25")
	p.write(p.fake+"/release", "")
	waitFor(t, "running quota event", func() bool { return isThere(wt + "/ready") })
	want(t, "newest event in an earlier, running attempt", get(p.ok("quota"), "clis.1.windows.0.used_percent"), "65")
	p.ok("step", "cancel", earlier, "design")
	want(t, "cancelled attempt quota", get(p.ok("quota"), "clis.1.windows.0.used_percent"), "65")
}

func TestQuotaFromClaudeEvidence(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.showUsage()
	id, _, _ := p.start()
	old := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	p.agent("design", fmt.Sprintf(`echo D > .haro/artifacts/design.md
echo '{"type":"assistant","timestamp":%q}'
echo '{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":0.04,"resetsAt":%d},"seven_day":{"utilization":0.14,"resetsAt":%d}}}}'
printf '{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{'
sleep 1
`, old.Format(time.RFC3339), old.Unix(), old.Add(48*time.Hour).Unix()))
	check := func(v obj, path string) {
		t.Helper()
		want(t, "source and time", get(v, path+"source")+" "+get(v, path+"obtained_at"), "last_attempt "+old.Format(time.RFC3339))
		if n := number(t, v, path+"age_seconds"); n < 3600 {
			t.Fatalf("incorrect age %v", n)
		}
		want(t, "expired window", get(v, path+"windows.0.reason")+get(v, path+"windows.0.used_percent"), "already_reset")
		want(t, "weekly quota", get(v, path+"windows.1.used_percent"), "14")
	}
	check(p.step("awaiting_close", id, "design"), "usage.quota.0.")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	check(p.step("awaiting_close", id, "design", "--feedback", "again"), "usage.quota.0.")
	check(p.ok("step", "wait", id, "design"), "usage.quota.0.")
	check(p.ok("quota"), "clis.1.")
}
