//go:build !windows

package e2e

import (
	"database/sql"
	"math"
	"testing"
)

func usageTime(t *testing.T, v obj, prefix string) {
	t.Helper()
	elapsed := number(t, v, prefix+"elapsed_seconds")
	active := number(t, v, prefix+"active_seconds")
	idle := number(t, v, prefix+"idle_seconds")
	if active < 0 || idle < 0 || math.Abs(active+idle-elapsed) > 1e-9 {
		t.Fatalf("active and idle must partition elapsed time: %s", dump(v))
	}
}

func checkFinishingTime(t *testing.T, v, usage obj, path string) {
	t.Helper()
	usageTime(t, usage, "")
	usageTime(t, v, path+".")
	for _, field := range []string{"elapsed_seconds", "active_seconds", "idle_seconds"} {
		want(t, field, get(v, path+"."+field), get(usage, field))
	}
	want(t, "unknown attempt ends", get(v, path+".incomplete.duration"), get(usage, "total.incomplete.duration"))
	want(t, "short answer", get(v, path+".started_at")+get(v, path+".ended_at")+get(v, path+".steps"), "")
}

func TestUsageTimeOverlappingSteps(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude, effort: high}], instructions: steps/review.md}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md}
`, "")
	for _, pair := range [][2]string{{"a", "b"}, {"b", "a"}} {
		p.agent(pair[0], `touch "$SYNC/`+pair[0]+`"
i=0; while [ ! -f "$SYNC/`+pair[1]+`" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/`+pair[1]+`" || exit 3
sleep 0.25`)
	}
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	for _, step := range []string{"a", "b"} {
		waitStepStatus(t, p, id, step, "awaiting_close")
	}
	want(t, "still open", get(p.ok("step", "complete", id, "a"), "execution.time"), "")
	finish := p.ok("step", "complete", id, "b")
	v := p.ok("usage", id)
	checkFinishingTime(t, finish, v, "execution.time")
	if overlap := seconds(t, v, "total.") - number(t, v, "active_seconds"); overlap < 0.2 {
		t.Fatalf("the overlap must count only once: %s", dump(v))
	}
	want(t, "step effort", get(v, "steps.0.models.0.effort"), "high")
	want(t, "execution model rows", get(v, "models.0.attempts")+get(v, "models.0.effort")+get(v, "models.1"), "2")
}

func TestUsageTimeCancelResumeAndReopen(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
  - {id: finish, type: command, depends_on: [design], run: "true"}
`)
	id, _, _ := p.start()
	open := p.ok("usage", id)
	usageTime(t, open, "")
	want(t, "open", get(open, "ended_at")+get(open, "steps.0.started_at"), "")
	p.step("awaiting_close", id, "design")
	p.ok("cancel", id)
	cancelled := p.ok("usage", id)
	usageTime(t, cancelled, "")
	cancelledStepTime := number(t, cancelled, "steps.0.elapsed_seconds")
	want(t, "open step has no close", get(cancelled, "steps.0.ended_at"), "")
	want(t, "cancelled figures stay fixed", dump(p.ok("usage", id)), dump(cancelled))
	p.ok("resume", id)
	resumed := p.ok("usage", id)
	usageTime(t, resumed, "")
	want(t, "resumed", get(resumed, "ended_at"), "")
	want(t, "original start", get(resumed, "started_at"), get(open, "started_at"))
	if number(t, resumed, "idle_seconds") <= number(t, cancelled, "idle_seconds") {
		t.Fatalf("the cancellation gap must be idle: %s", dump(resumed))
	}
	if number(t, resumed, "steps.0.elapsed_seconds") <= cancelledStepTime {
		t.Fatalf("the open step must include the cancellation gap after resume: %s", dump(resumed))
	}
	p.ok("step", "complete", id, "design")
	finish := p.ok("step", "skip", id, "finish", "--reason", "enough")
	done := p.ok("usage", id)
	checkFinishingTime(t, finish, done, "time")
	want(t, "skipped before running", get(done, "steps.1.attempts")+get(done, "steps.1.started_at")+get(done, "steps.1.ended_at")+get(done, "steps.1.elapsed_seconds"), "0")
	checkFinishingTime(t, p.ok("resume", id), done, "time")

	id, _, _ = p.start()
	p.closed(id, "design")
	finish = p.step("completed", id, "finish")
	done = p.ok("usage", id)
	checkFinishingTime(t, finish, done, "execution.time")
	p.ok("step", "reopen", id, "finish", "--feedback", "repeat")
	reopened := p.ok("usage", id)
	usageTime(t, reopened, "")
	want(t, "open again", get(reopened, "ended_at")+get(reopened, "steps.1.ended_at"), "")
	doneAgain := p.step("completed", id, "finish")
	v := p.ok("usage", id)
	checkFinishingTime(t, doneAgain, v, "execution.time")
	want(t, "latest close", get(v, "ended_at"), get(v, "steps.1.ended_at"))
	if get(v, "ended_at") == get(done, "ended_at") {
		t.Fatalf("the old finish was retained: %s", dump(v))
	}
	want(t, "original command start", get(v, "steps.1.started_at"), get(done, "steps.1.started_at"))
}

func TestUsageTimeAfterProcessDeath(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
`)
	p.agent("design", `echo half > half.txt; sleep 60`)
	id, wt, _ := p.start()
	cmd := p.cmd("step", "run", id, "design")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	v := p.ok("usage", id)
	usageTime(t, v, "")
	want(t, "unknown end excluded", get(v, "active_seconds")+" "+get(v, "steps.0.incomplete.duration"), "0 1")
	p.agent("design", "rm -f half.txt")
	finish := p.closed(id, "design")
	checkFinishingTime(t, finish, p.ok("usage", id), "execution.time")
	want(t, "unknown end in short answer", get(finish, "execution.time.incomplete.duration"), "1")
}

func TestUsageTimeRetryAndReopen(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude, effort: high}], instructions: steps/design.md}
`)
	p.agent("design", `FAIL=boom`)
	id, _, _ := p.start()
	p.step("failed", id, "design")
	first := p.ok("usage", id)
	usageTime(t, first, "")
	want(t, "failed is open", get(first, "ended_at")+get(first, "steps.0.ended_at"), "")
	p.agent("design", "true")
	p.closed(id, "design")
	done := p.ok("usage", id)
	p.ok("step", "reopen", id, "design", "--feedback", "again")
	p.step("awaiting_close", id, "design", "--effort", "low")
	finish := p.ok("step", "complete", id, "design")
	v := p.ok("usage", id)
	checkFinishingTime(t, finish, v, "execution.time")
	want(t, "first attempt", get(v, "steps.0.started_at"), get(first, "steps.0.started_at"))
	want(t, "latest close", get(v, "steps.0.ended_at"), get(v, "ended_at"))
	want(t, "same model in separate effort rows",
		get(v, "steps.0.models.1.model")+" "+get(v, "steps.0.models.1.effort")+" "+
			get(v, "steps.0.models.2.model")+" "+get(v, "steps.0.models.2.effort"),
		"claude-exact-1 high claude-exact-1 low")
	if number(t, v, "steps.0.elapsed_seconds") <= number(t, done, "steps.0.elapsed_seconds") {
		t.Fatalf("the reopened step must include the gap: %s", dump(v))
	}
}

func usageStep(t *testing.T, v obj, id string) obj {
	t.Helper()
	for _, raw := range v["steps"].([]any) {
		step := raw.(obj)
		if step["id"] == id {
			return step
		}
	}
	t.Fatalf("missing step %s: %s", id, dump(v))
	return nil
}

func TestUsageTimeRelistedSteps(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	id, _, _ := p.start()
	p.closed(id, "specify")
	p.item(id, "t1")
	p.agent("implement@t2", "true")
	p.step("awaiting_close", id, "implement@t2")
	before := p.ok("usage", id)
	p.ok("step", "reopen", id, "specify", "--feedback", "update the list", "--cascade")
	p.list(items("t1"))
	p.closed(id, "specify")
	after := p.ok("usage", id)
	usageTime(t, after, "")
	kept := usageStep(t, after, "implement@t1")
	number(t, kept, "elapsed_seconds")
	want(t, "kept close", get(kept, "ended_at"), get(usageStep(t, before, "implement@t1"), "ended_at"))
	removed := usageStep(t, after, "implement@t2")
	want(t, "removed without a close", get(removed, "status")+" "+get(removed, "ended_at")+get(removed, "elapsed_seconds"), "skipped ")
	want(t, "removed attempt kept", get(removed, "started_at"), get(usageStep(t, before, "implement@t2"), "started_at"))
}

func TestUsageTimeConsolidation(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt`)
	p.closed(id, "consolidate@t2")
	v := p.ok("usage", id)
	usageTime(t, v, "")
	step := usageStep(t, v, "consolidate@t2")
	number(t, step, "elapsed_seconds")
	if get(step, "started_at") == "" || get(step, "ended_at") == "" {
		t.Fatalf("missing consolidation times: %s", dump(step))
	}
}

func TestUsageTimeWaitAndEarlierState(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: check, type: command, run: "true"}
`)
	id, _, _ := p.start()
	p.begin(id, "check")
	finish := p.ok("step", "wait", id, "check", "--timeout", "30")
	v := p.ok("usage", id)
	checkFinishingTime(t, finish, v, "execution.time")
	want(t, "status stays short", get(p.ok("status", id), "time"), "")
	db, err := sql.Open("sqlite", p.dir+"/.haro/state/haro.db")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("PRAGMA user_version = 10")
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("set older state version: %v, close: %v", err, closeErr)
	}
	want(t, "same answer with v0.7.0 state version", dump(p.ok("usage", id)), dump(v))
}

func TestUsageTimeWithShowUsage(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude, effort: high}], instructions: steps/design.md}
`)
	p.showUsage()
	id, _, _ := p.start()
	run := p.step("awaiting_close", id, "design")
	want(t, "summary has only existing usage", get(run, "usage.step.attempts")+get(run, "usage.step.started_at")+get(run, "usage.step.ended_at")+get(run, "usage.step.elapsed_seconds")+get(run, "usage.step.models.0.effort"), "1")
	finish := p.ok("step", "complete", id, "design")
	v := p.ok("usage", id)
	checkFinishingTime(t, finish, v, "execution.time")
	want(t, "full usage has effort", get(v, "steps.0.models.0.effort"), "high")
}
