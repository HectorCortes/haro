//go:build !windows

package e2e

import (
	"strings"
	"testing"
)

const reported = `{"outcome":"fail","summary":"SUMMARY-1","findings":[{"file":"app.txt","line":3,"message":"FINDING-1"}]}`

func TestResultIsRequestedAndRecorded(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, branch := p.start()
	p.agent("design", `echo D > .haro/artifacts/design.md; RESULT='{"outcome":"pass","summary":"Designed","findings":[{"message":"a note"}],"extra":1}'`)
	v := p.step("awaiting_close", id, "design")
	contains(t, "prompt", p.prompt("design"), wt+"/.haro/artifacts/result.json", `"outcome"`, `"summary"`, `"findings"`)
	want(t, "attempt", get(v, "attempts.0.result.outcome"), "pass")
	want(t, "status", get(p.ok("status", id), "steps.0.result.summary"), "Designed")
	c := p.ok("step", "complete", id, "design")
	want(t, "it is not an undeclared file", get(c, "not_in_branch"), "")
	want(t, "report", get(p.ok("report", id), "steps.0.history.0.result.findings.0.message"), "a note")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	want(t, "not committed", p.git("diff", "--name-only", "main", branch), "app.txt\nfeature.txt")
	want(t, "command steps have none", get(p.step("completed", id, "check"), "attempts.0.result"), "")
}

func TestReportedFailureCannotBeClosed(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo half > feature.txt; RESULT='`+reported+`'`)
	v := p.step("failed", id, "implement")
	want(t, "reason", get(v, "reason"), "reported_failure")
	contains(t, "message", get(v, "attempts.0.message"), "SUMMARY-1")
	want(t, "finding", get(v, "attempts.0.result.findings.0.line"), "3")
	want(t, "status", get(p.ok("status", id), "steps.1.result.outcome"), "fail")
	want(t, "no other agent is tried", p.calls(), "claude-design opencode-implement")
	p.fails("invalid_state", "step", "complete", id, "implement")
	p.fails("dependencies_pending", "step", "run", id, "check")
	p.agent("implement", `echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement", "--feedback", "AGAIN")
	contains(t, "the next attempt sees it", p.prompt("implement"), "SUMMARY-1", "FINDING-1")
	want(t, "current result", get(p.ok("status", id), "steps.1.result.outcome"), "pass")
	p.ok("step", "complete", id, "implement")
}

func TestMissingOrInvalidResultCannotBeClosed(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design") // leaves a valid result that must not count again
	for result, message := range map[string]string{
		`none`:                               "did not write",
		`not json`:                           "not valid",
		`{"outcome":"PASSED","summary":"x"}`: "outcome",
		`{"outcome":"pass","summary":" "}`:   "summary",
		`{"outcome":"fail","summary":"x","findings":[{"file":"a"}]}`: "message",
	} {
		p.agent("design", `echo D > .haro/artifacts/design.md; RESULT='`+result+`'`)
		v := p.step("failed", id, "design")
		want(t, "reason for "+result, get(v, "reason"), "invalid_result")
		contains(t, "message", get(v, "attempts.0.message"), message)
		p.fails("invalid_state", "step", "complete", id, "design")
	}
	p.agent("design", `echo D > .haro/artifacts/design.md; RESULT=none; ln -s /etc/hostname .haro/artifacts/result.json`)
	want(t, "link", get(p.step("failed", id, "design"), "reason"), "invalid_result")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	contains(t, "the agent is told", p.prompt("design"), "result.json", "not a regular file")
}

func TestReportedFailureCanBeSkippedWithAReason(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.fails("invalid_state", "step", "skip", id, "design", "--reason", "x")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")

	p.agent("verify", `echo EVIDENCE > .haro/artifacts/verification.md; echo x > stray.txt; RESULT='`+reported+`'`)
	p.step("failed", id, "verify")
	p.fails("unclosed_changes", "step", "skip", id, "verify", "--reason", "wrong verdict")
	p.agent("verify", `echo EVIDENCE > .haro/artifacts/verification.md; rm -f stray.txt; RESULT='`+reported+`'`)
	v := p.step("failed", id, "verify")
	want(t, "end", get(p.ok("step", "skip", id, "verify", "--reason", "wrong verdict"), "status"), "completed")
	r := p.ok("report", id)
	want(t, "shown as skipped", get(r, "steps.3.status"), "skipped")
	want(t, "why", get(r, "steps.3.reason"), "wrong verdict")
	want(t, "verdict kept", get(r, "steps.3.history.1.result.outcome"), "fail")
	want(t, "file kept", p.read(get(v, "attempts.0.evidence")+"/produced/verification.md"), "EVIDENCE\n")
	if isThere(wt) {
		t.Fatal("worktree left behind")
	}
}

func TestResultHidesSecrets(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	p.agent("design", `echo D > .haro/artifacts/design.md; RESULT='{"outcome":"pass","summary":"`+secret+`","findings":[{"message":"`+secret+`"}]}'`)
	v := dump(p.step("awaiting_close", id, "design"))
	contains(t, "result", v, `"outcome"`)
	if strings.Contains(v, secret) {
		t.Fatal("secret shown")
	}
}
