//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const codexQuotaMessage = "You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at 7:18 PM."
const goQuotaMessage = "AI_APICallError: OpenCode Go usage limit reached (5-hour, resets in 3h 29m). To keep going now, turn on Use balance at https://opencode.ai/console/wrk_EXAMPLE/go?use_balance=1 (it switches back to your Go allowance when the limit resets), or upgrade to Go Plus at https://opencode.ai/..."
const freeQuotaMessage = "AI_APICallError: Free usage limit reached. Free models work in OpenCode (https://opencode.ai); subscribe to OpenCode Go to keep going: https://opencode.ai/go?example"
const agyQuotaMessage = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 150h34m3s."

func TestQuotaFailureFallsBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, harness, message string
		delay                  time.Duration
		detach, quota          bool
	}{
		{"codex", "codex", codexQuotaMessage, 0, false, true},
		{"go", "opencode", goQuotaMessage, 3*time.Hour + 30*time.Minute, true, true},
		{"free", "opencode", freeQuotaMessage, 0, false, true},
		{"antigravity", "antigravity", agyQuotaMessage, 150*time.Hour + 34*time.Minute + 4*time.Second, false, true},
		{"claude", "claude", "You’ve hit your weekly limit", 0, false, true},
		{"balance", "opencode", "AI_APICallError: Insufficient Balance (request_id: invented)", 0, false, false},
		{"disk", "opencode", "Disk quota exceeded", 0, false, false},
		{"per minute", "opencode", "Usage limit reached per minute", 0, false, false},
		{"length", "opencode", "opencode stopped early: length", 0, false, false},
		{"429", "codex", "429 Too Many Requests", 0, false, false},
		{"API billing", "codex", "Quota exceeded. Check your plan and billing details.", 0, false, false},
		{"OpenCode API billing", "opencode", "You exceeded your current quota, please check your plan and billing details.", 0, false, false},
		{"Antigravity API billing", "antigravity", "You exceeded your current quota, please check your plan and billing details.", 0, false, false},
		{"Claude API billing", "claude", "You’ve hit your usage limit. Please check your plan and billing details.", 0, false, false},
		{"Codex usage limit with billing", "codex", "You’ve hit your usage limit. Please check your plan and billing details.", 0, false, false},
		{"sign-in", "codex", "Your access token could not be refreshed. Please log out and sign in again.", 0, false, false},
		{"agent text", "opencode", "", 0, false, false},
		{"tool error", "opencode", "", 0, false, false},
		{"timeout", "opencode", "", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			next := "claude"
			if tc.harness == next {
				next = "opencode"
			}
			timeout := ""
			if tc.name == "timeout" {
				timeout = ", timeout_seconds: 1"
			}
			p := newProject(t, fmt.Sprintf(`version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: %s}, {harness: %s}], instructions: steps/implement.md%s}
  - {id: verify, type: agent, agents: [{harness: %s}], instructions: steps/verify.md}
`, tc.harness, next, timeout, tc.harness))
			id, _, _ := p.start()
			moveOn := ""
			if tc.detach {
				moveOn = `touch "$FAKE/took-over"; while [ ! -f "$FAKE/release" ]; do sleep 0.05; done`
			}
			failure := "FAIL='" + tc.message + "'"
			switch tc.name {
			case "length":
				failure = `echo '{"type":"step_finish","part":{"reason":"length"}}'; exit 1`
			case "agent text":
				failure = `echo '{"type":"text","part":{"text":"Free usage limit reached"}}'; FAIL=boom`
			case "tool error":
				failure = `echo '{"type":"tool_use","part":{"tool":"bash","state":{"status":"error","error":"Individual quota reached."}}}'; FAIL=boom`
			case "timeout":
				failure = `echo 'usage limit reached' >&2; sleep 30`
			}
			p.agent("implement", fmt.Sprintf(`if [ ! -f "$FAKE/failed-once" ]; then
  touch "$FAKE/failed-once"
  %s
else
  %s
  :
fi`, failure, moveOn))
			check := func(v obj) {
				t.Helper()
				if !tc.quota {
					want(t, "no quota notice", get(v, "quota_used_up.agents.0.harness"), "")
					return
				}
				base := "quota_used_up.agents.0."
				want(t, "quota harness", get(v, base+"harness"), tc.harness)
				want(t, "quota message", get(v, base+"message"), tc.message)
				want(t, "takeover", get(v, base+"took_over.harness"), next)
				reset := get(v, base+"resets_at")
				if tc.delay == 0 {
					want(t, "unknown reset", reset, "")
				} else if at, err := time.Parse(time.RFC3339Nano, reset); err != nil || time.Until(at) > tc.delay || time.Until(at) < tc.delay-15*time.Second {
					t.Fatalf("unexpected reset %q (%v)", reset, err)
				}
			}
			var v obj
			if tc.detach {
				defer p.write(p.fake+"/release", "")
				p.ok("step", "run", id, "implement", "--detach")
				waitFor(t, "fallback agent", func() bool { return isThere(p.fake + "/took-over") })
				check(p.ok("step", "wait", id, "implement", "--timeout", "0"))
				p.write(p.fake+"/release", "")
				v = p.ok("step", "wait", id, "implement")
			} else {
				v = p.step("awaiting_close", id, "implement")
			}
			check(v)
			if tc.name == "length" {
				want(t, "ordinary failure fell back", get(v, "attempts.1.harness"), next)
				report := dump(p.ok("report", id))
				for _, field := range []string{"agent_exited", "gave_way"} {
					if strings.Contains(report, `"`+field+`"`) {
						t.Errorf("ordinary report exposed %s", field)
					}
				}
			}
			if tc.name == "timeout" {
				want(t, "failure remains a timeout", get(v, "attempts.0.reason"), "timeout")
			}
			if tc.delay != 0 {
				output := p.ok("step", "output", id, "implement")
				ended, err := time.Parse(time.RFC3339Nano, get(output, "attempts.0.ended_at"))
				if err != nil {
					t.Fatal(err)
				}
				want(t, "relative reset uses attempt end", get(output, "attempts.0.quota_used_up.resets_at"), ended.Add(tc.delay).Format(time.RFC3339Nano))
			}
			p.ok("step", "complete", id, "implement")
			v = p.ok("steps", "next", id)
			if tc.quota {
				want(t, "next step would hit the same quota", get(v, "still_without_quota.0.steps.0"), "verify")
			} else {
				want(t, "no notice beside next", get(v, "still_without_quota.0.harness"), "")
			}
			p.step("awaiting_close", id, "verify")
			want(t, "success clears quota warning", get(p.ok("steps", "next", id), "still_without_quota.0.harness"), "")
		})
	}
}

func TestQuotaWarningSkipsMissingCLI(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: codex}, {harness: opencode}], instructions: steps/implement.md}
`)
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  codex: {binary: ./missing/codex}\n")
	id, _, _ := p.start()
	p.agent("implement", "FAIL='"+freeQuotaMessage+"'")
	run := p.step("failed", id, "implement")
	want(t, "run starts with the installed CLI", get(run, "attempts.0.harness"), "opencode")
	for _, v := range []obj{p.ok("status", id), p.ok("steps", "next", id)} {
		want(t, "warning names the installed CLI", get(v, "still_without_quota.0.harness"), "opencode")
		want(t, "warning names the step", get(v, "still_without_quota.0.steps.0"), "implement")
	}
}

func TestQuotaWarningFollowsApprovedSession(t *testing.T) {
	t.Parallel()
	const agents = "[{harness: opencode}, {harness: claude}]"
	for _, name := range []string{"implement", "consolidate@t2"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var p *proj
			var id string
			if name == "implement" {
				p = newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: `+agents+`, instructions: steps/implement.md}
`)
				id, _, _ = p.start()
			} else {
				p, id, _ = parallelConflictProject(t, "\n    consolidate: {agents: "+agents+"}")
				p.fails("join_conflict", "step", "complete", id, "implement@t2")
			}
			outside := p.folder("outside")
			p.agent(name, `if [ ! -f "$FAKE/ran-out" ]; then
  touch "$FAKE/ran-out"
  FAIL='`+freeQuotaMessage+`'
else
  DENY_READ="`+outside+`/notes.txt"`+needsAccess+`
fi`)
			paused := p.step("awaiting_approval", id, name)
			want(t, "first agent ran out", get(paused, "quota_used_up.agents.0.harness"), "opencode")
			want(t, "alternative paused", get(paused, "attempts.1.harness"), "claude")
			p.ok("step", "allow", id, name, "--path", outside)
			for _, v := range []obj{p.ok("status", id), p.ok("steps", "next", id)} {
				contains(t, "resume is offered", get(v, "next"), "haro step run "+id+" "+name)
				want(t, "the paused agent goes before the exhausted one", get(v, "still_without_quota.0.harness"), "")
			}
			p.agent(name, "echo joined > app.txt")
			run := p.step("awaiting_close", id, name)
			want(t, "run resumes with the alternative", get(run, "attempts.0.harness"), "claude")
			contains(t, "run uses the paused session", p.prompt(name), "You stopped because you needed something that was denied.")
		})
	}
}

func TestQuotaWarningClearsWhenItemsAreInvalid(t *testing.T) {
	t.Parallel()
	p := newItems(t)
	id, _, _ := p.start()
	p.agent("specify", `FAIL="You’ve hit your weekly limit"`)
	p.step("failed", id, "specify")
	want(t, "quota warning", get(p.ok("steps", "next", id), "still_without_quota.0.steps.0"), "specify")

	p.list("not json")
	v := p.step("failed", id, "specify")
	want(t, "Haro rejected the list", get(v, "reason"), "invalid_items")
	next := p.ok("steps", "next", id)
	contains(t, "step can still be retried", get(next, "next"), "haro step run "+id+" specify")
	want(t, "the finished CLI clears the warning", get(next, "still_without_quota.0.harness"), "")
}

func TestQuotaWarningSurvivesPermissionDenied(t *testing.T) {
	t.Parallel()
	p := newItems(t)
	id, _, _ := p.start()
	p.agent("specify", `FAIL="You’ve hit your weekly limit"`)
	p.step("failed", id, "specify")
	denied := func(message string) string {
		return `echo '{"type":"result","subtype":"success","is_error":true,"result":"` + message + `","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"x\u200b"}}]}'
exit 1`
	}
	p.agent("specify", denied("You’ve hit your weekly limit"))
	v := p.step("failed", id, "specify")
	want(t, "reason stays permission_denied", get(v, "reason"), "permission_denied")
	want(t, "the retry still meets the quota", get(p.ok("status", id), "still_without_quota.0.steps.0"), "specify")

	p.agent("specify", denied("boom"))
	v = p.step("failed", id, "specify")
	want(t, "the ordinary denial has the same reason", get(v, "reason"), "permission_denied")
	want(t, "the ordinary denial clears the warning", get(p.ok("status", id), "still_without_quota.0.harness"), "")
}

func TestQuotaWarningForConsolidatorCandidates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, policy, writer, first string }{
		{"default", "", "opencode", "claude"},
		{"author", authorPolicy, "opencode", "opencode"},
		{"explicit", "\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}", "claude", "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const step = "consolidate@t2"
			flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+tc.policy, 1)
			p := newProject(t, flow)
			p.list(items("t1", "t2"))
			p.writer("t2", "echo second > app.txt")
			id, _, _ := p.start()
			p.closed(id, "specify")
			writer := p.step("awaiting_close", id, "implement@t2", "--harness", tc.writer)
			message := freeQuotaMessage
			if tc.first == "claude" {
				message = "You’ve hit your weekly limit"
			}
			p.agent("implement@t1", "FAIL='"+message+"'")
			v := p.step("failed", id, "implement@t1", "--harness", tc.first)
			want(t, "writer hit quota", get(v, "quota_used_up.agents.0.harness"), tc.first)
			p.writer("t1", "echo first > app.txt")
			p.step("awaiting_close", id, "implement@t1", "--harness", "antigravity")
			p.ok("step", "complete", id, "implement@t1")
			p.step("completed", id, "test@t1")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			for _, v := range []obj{p.ok("status", id), p.ok("steps", "next", id)} {
				contains(t, "consolidator is offered", get(v, "next"), "haro step run "+id+" "+step)
				want(t, "offered run would start with the limited agent", get(v, "still_without_quota.0.harness"), tc.first)
				want(t, "warning names the consolidator", get(v, "still_without_quota.0.steps.0"), step)
			}
			p.agent(step, "echo joined > app.txt")
			run := p.step("awaiting_close", id, step)
			want(t, "run starts with the agent shown in the warning", get(run, "attempts.0.harness"), tc.first)
			if tc.name == "author" {
				want(t, "no session reuse warning", get(run, "attempts.0.warning"), "")
				want(t, "run reuses the author's session", get(run, "attempts.0.session_id"), get(writer, "attempts.0.session_id"))
			}
		})
	}
}

func TestQuotaWarningForConsolidationRepair(t *testing.T) {
	t.Parallel()
	const step = "consolidate@t2"
	p, id, main := parallelConflictProject(t, "\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(step, "echo joined > app.txt")
	p.closed(id, step)
	p.ok("step", "reopen", id, step, "--feedback", "repair the joined work")
	p.agent(step, `if [ ! -f "$FAKE/quota-once" ]; then
  touch "$FAKE/quota-once"
  FAIL='Free usage limit reached.'
else
  echo repair > app.txt
fi`)
	v := p.step("awaiting_close", id, step)
	want(t, "first consolidator ran out", get(v, "quota_used_up.agents.0.harness"), "opencode")
	p.outsideCommit(main, "app.txt", "outside")
	conflict := p.fails("join_conflict", "step", "complete", id, step)
	next := p.ok("steps", "next", id)
	contains(t, "budget exhausted", get(next, "next"), "haro step allow "+id+" "+step)
	want(t, "no run offered", get(next, "still_without_quota.0.harness"), "")
	p.ok("step", "allow", id, step)
	next = p.ok("steps", "next", id)
	contains(t, "repair run offered", get(next, "next"), "haro step run "+id+" "+step+" --detach")
	want(t, "repair would meet the same limit", get(next, "still_without_quota.0.steps.0"), step)
	p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "repaired by hand\n")
	p.ok("step", "complete", id, step, "--accept-changes")
}

func TestQuotaFailureResetEvidence(t *testing.T) {
	t.Parallel()
	tomorrow := time.Now().UTC().Add(24 * time.Hour)
	at := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 19, 18, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, codexMessage, mode, claudeStatus string
		codexReset, other                      time.Time
		claudeFails, wantCodex                 bool
	}{
		{"matching resets", codexQuotaMessage, "", "rejected", at, time.Time{}, true, true},
		{"different hour", codexQuotaMessage, "", "rejected", at.Add(time.Hour), time.Time{}, true, false},
		{"no hour", "You've hit your usage limit. Try again later.", "", "allowed", at, time.Time{}, true, false},
		{"silent", codexQuotaMessage, "quota-silent", "", at, time.Time{}, true, false},
		{"different limits", codexQuotaMessage, "", "rejected", at, at.Add(time.Hour), true, false},
		{"same reset", codexQuotaMessage, "", "", at, at, true, true},
		{"ordinary failure", codexQuotaMessage, "", "", at, time.Time{}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: codex}, {harness: claude}], instructions: steps/implement.md}
`)
			p.env = append(p.env, "TZ=UTC")
			id, _, _ := p.start()
			window := func(at time.Time) obj {
				return obj{"primary": obj{"usedPercent": 100, "windowDurationMins": 300, "resetsAt": at.Unix()}}
			}
			limits := obj{"codex": window(tc.codexReset)}
			if !tc.other.IsZero() {
				limits["other"] = window(tc.other)
			}
			payload, err := json.Marshal(obj{"rateLimitsByLimitId": limits})
			if err != nil {
				t.Fatal(err)
			}
			p.write(p.fake+"/codex-quota.json", string(payload))
			p.write(p.fake+"/codex-app-server", tc.mode)
			claude := "boom"
			if tc.claudeFails {
				claude = "You’ve reached your weekly limit"
			}
			claudeReset := at.Add(-time.Hour)
			event := ":"
			if tc.claudeStatus != "" {
				event = fmt.Sprintf(`echo '{"type":"rate_limit_event","rate_limit_info":{"status":%q,"rateLimitType":"seven_day","resetsAt":%d,"unifiedWindows":{"seven_day":{"resetsAt":%d}}}}'`, tc.claudeStatus, at.Unix(), claudeReset.Unix())
			}
			p.agent("implement", fmt.Sprintf(`if [ ! -f "$FAKE/failed-once" ]; then
  touch "$FAKE/failed-once"
  FAIL=%q
else
  %s
  FAIL='%s'
fi`, tc.codexMessage, event, claude))
			v := p.step("failed", id, "implement")
			reset, earliest := "", ""
			if tc.wantCodex {
				reset, earliest = at.Format(time.RFC3339), at.Format(time.RFC3339)
			}
			want(t, "Codex reset", get(v, "quota_used_up.agents.0.resets_at"), reset)
			claudeTime := ""
			if tc.claudeStatus == "rejected" {
				claudeTime, earliest = claudeReset.Format(time.RFC3339), claudeReset.Format(time.RFC3339)
			}
			want(t, "Claude reset", get(v, "quota_used_up.agents.1.resets_at"), claudeTime)
			if !tc.claudeFails {
				earliest = ""
			}
			want(t, "step reason", get(v, "reason"), "agent_failed")
			want(t, "earliest reset", get(v, "quota_used_up.earliest_reset"), earliest)
			want(t, "failed step can be retried", get(v, "execution.still_without_quota.0.steps.0"), "implement")
			if asked := isThere(p.fake + "/codex-quota-asked"); asked != strings.Contains(tc.codexMessage, "try again at") {
				t.Fatalf("unexpected quota query: %t", asked)
			}
			wait := p.ok("step", "wait", id, "implement")
			want(t, "wait earliest reset", get(wait, "quota_used_up.earliest_reset"), earliest)
			report := p.ok("report", id)
			contains(t, "report preserves event evidence", dump(report["events"]), `"quota_used_up"`)
			p.agent("implement", `:`)
			p.step("awaiting_close", id, "implement")
			want(t, "second run does not replay the first", get(p.ok("step", "wait", id, "implement"), "quota_used_up.agents.0.harness"), "")
		})
	}
}
