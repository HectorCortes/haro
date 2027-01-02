//go:build !windows

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

func TestSilenceFallsBack(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode}, {harness: claude}], instructions: steps/implement.md, timeout_seconds: 90}
`)
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 16\n")
	id, wt, _ := p.start()
	p.agent("implement", `if [ ! -f work.txt ]; then
  echo work > work.txt
  echo '{"type":"step_start","sessionID":"quiet"}'
  echo 'last diagnostic' >&2
  exec sleep 80
fi
touch "$FAKE/took-over"
while [ ! -f "$FAKE/release" ]; do
  echo '{"type":"assistant","message":{"content":[]}}'
  sleep 0.5
done
`)
	defer p.write(p.fake+"/release", "")
	p.ok("step", "run", id, "implement", "--detach")
	defer p.haro("step", "cancel", id, "implement")
	waitFor(t, "a silence notice", func() bool {
		return get(p.ok("status", id), "steps.0.silent.since") != ""
	})
	v := p.ok("step", "wait", id, "implement", "--timeout", "0")
	if get(v, "no_activity.0.attempt") == "" {
		contains(t, "notice", get(v, "execution.steps.0.silent.message"), "Haro stops this agent")
		if get(v, "execution.steps.0.silent.stops_at") == "" {
			t.Fatal("the notice does not give a stop time")
		}
	}
	waitFor(t, "the fallback agent to start", func() bool { return isThere(p.fake + "/took-over") })
	v = p.ok("step", "wait", id, "implement", "--timeout", "0")
	want(t, "ongoing", get(v, "finished"), "false")
	want(t, "stopped harness", get(v, "no_activity.0.harness"), "opencode")
	want(t, "fallback", get(v, "no_activity.0.took_over.harness"), "claude")
	want(t, "message", get(v, "no_activity.0.message"), "stopped after 16s without a sign of life\nlast diagnostic")
	want(t, "notice cleared at takeover", get(v, "execution.steps.0.silent"), "")
	want(t, "work preserved", p.read(wt+"/work.txt"), "work\n")
	contains(t, "handoff prompt", p.prompt("implement"), "This step was attempted before", "work.txt")
	want(t, "recorded session", get(p.ok("step", "output", id, "implement"), "attempts.0.session_id"), "quiet")
	p.write(p.fake+"/release", "")
	want(t, "finished", get(p.ok("step", "wait", id, "implement", "--timeout", "60"), "status"), "awaiting_close")
}

func TestSilenceIgnoresRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ harness, event, diagnostic string }{
		{"opencode", `{"type":"error","error":{"name":"APIError"}}`, "stream error: 503"},
		{"claude", `{"type":"system","subtype":"api_retry"}`, ""},
		{"codex", `{"type":"error","message":"Reconnecting... 2/5"}`, ""},
	} {
		t.Run(tc.harness, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, fmt.Sprintf(`version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: %s}], instructions: steps/implement.md, timeout_seconds: 60}
`, tc.harness))
			p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 4\n")
			id, _, _ := p.start()
			p.agent("implement", fmt.Sprintf(`while [ ! -f "$FAKE/release" ]; do
  echo '%s'
  echo '%s' >&2
  sleep 0.2
done
`, tc.event, tc.diagnostic))
			v := p.step("failed", id, "implement")
			want(t, "reason", get(v, "reason"), "no_activity")
			want(t, "notice on run", get(v, "no_activity.0.attempt"), "1")
			want(t, "no fallback", get(v, "no_activity.0.took_over"), "")
			p.write(p.fake+"/release", "")
			want(t, "old notice cleared on retry", get(p.step("awaiting_close", id, "implement"), "no_activity"), "")
		})
	}
}

func TestSilenceAfterApproval(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, timeout_seconds: 60}
`)
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 4\n")
	ext := p.folder("external")
	id, _, _ := p.start()
	p.agent("implement", `DENY_READ="`+ext+`/note.txt"`+needsAccess)
	p.step("awaiting_approval", id, "implement")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", `exec sleep 50`)
	v := p.step("failed", id, "implement")
	want(t, "reason", get(v, "reason"), "no_activity")
	want(t, "one attempt after approval", get(v, "attempts.1.number"), "")
	contains(t, "session resumed", p.args("01-claude-implement"), "--resume\nc-1")
	p.agent("implement", `true`)
	p.step("awaiting_close", id, "implement")
	lacks(t, "fresh session", p.args("02-claude-implement"), "--resume")
	contains(t, "approval kept", p.args("02-claude-implement"), "Read(/"+ext+")")
}

func TestSilenceStopHonorsCancellation(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}, {harness: opencode}], instructions: steps/implement.md, timeout_seconds: 60}
`)
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 4\n")
	id, _, _ := p.start()
	p.agent("implement", `if [ "$1" = run ]; then
  touch "$FAKE/took-over"
  exit 0
fi
trap 'touch "$FAKE/stopping"' INT
sleep 50 &
wait
wait
`)
	p.ok("step", "run", id, "implement", "--detach")
	waitFor(t, "the agent to receive the silence stop", func() bool { return isThere(p.fake + "/stopping") })
	v := p.ok("step", "cancel", id, "implement")
	want(t, "step reason", get(v, "steps.0.reason"), "cancelled")
	v = p.ok("step", "output", id, "implement")
	want(t, "attempt status", get(v, "attempts.0.status"), "cancelled")
	want(t, "attempt reason", get(v, "attempts.0.reason"), "cancelled")
	want(t, "no fallback attempt", get(v, "attempts.1.number"), "")
	if isThere(p.fake + "/took-over") {
		t.Fatal("the next agent started after cancellation")
	}
}

func TestSilenceWatchesParallelStepsIndependently(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"read-only", "parts"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var p *proj
			quiet, busy := "implement", "verify"
			if kind == "parts" {
				p, _ = newParallel(t, strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1), "")
				p.list(items("t1", "t2"))
				quiet, busy = "implement@t1", "implement@t2"
			} else {
				p = newProject(t, `version: 1
steps:
  - {id: implement, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: verify, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/verify.md}
`)
			}
			p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 6\n")
			id, _, _ := p.start()
			defer p.haro("cancel", id)
			if kind == "parts" {
				p.closed(id, "specify")
			}
			p.agent(quiet, `exec sleep 90`)
			p.agent(busy, `touch "$FAKE/busy"
while [ ! -f "$FAKE/release" ]; do
  echo '{"type":"assistant","message":{"content":[]}}'
  sleep 0.25
done
`)
			p.ok("step", "run", id, busy, "--detach")
			waitFor(t, "the active agent", func() bool { return isThere(p.fake + "/busy") })
			p.ok("step", "run", id, quiet, "--detach")
			want(t, "silent agent", get(p.ok("step", "wait", id, quiet, "--timeout", "60"), "last_attempt.reason"), "no_activity")
			want(t, "active agent", p.status(id, busy), "running")
			p.write(p.fake+"/release", "")
			want(t, "active agent finishes", get(p.ok("step", "wait", id, busy, "--timeout", "60"), "status"), "awaiting_close")
		})
	}
}

func TestSilenceLetsRunningToolFinish(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, timeout_seconds: 90}
  - {id: command, type: command, depends_on: [implement], run: "sleep 8"}
`)
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 4\n")
	id, _, _ := p.start()
	defer p.haro("cancel", id)
	p.agent("implement", `echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"one","name":"Bash","input":{"command":"tests"}}]}}'
sleep 8
while [ ! -f "$FAKE/release" ]; do sleep 0.2; done
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"one"}]}}'
`)
	p.ok("step", "run", id, "implement", "--detach")
	waitFor(t, "notice for the running tool", func() bool {
		v := p.ok("step", "wait", id, "implement", "--timeout", "0")
		if get(v, "execution.steps.0.silent.tool") == "" {
			return false
		}
		want(t, "running tool", get(v, "execution.steps.0.silent.tool"), "Bash")
		want(t, "no stop scheduled", get(v, "execution.steps.0.silent.stops_at"), "")
		return true
	})
	p.write(p.fake+"/release", "")
	want(t, "tool finishes", get(p.ok("step", "wait", id, "implement", "--timeout", "60"), "status"), "awaiting_close")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "command")
}

func TestSilenceLeavesActiveAgentToTimeout(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode}], instructions: steps/implement.md, timeout_seconds: 10}
`)
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 4\n")
	id, _, _ := p.start()
	p.agent("implement", `while :; do echo '{"type":"text","part":{"text":"working"}}'; sleep 0.25; done`)
	want(t, "active attempt", get(p.step("failed", id, "implement"), "reason"), "timeout")
}
