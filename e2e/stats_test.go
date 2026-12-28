//go:build !windows

package e2e

import (
	"database/sql"
	"strings"
	"testing"
)

func statsStep(t *testing.T, v obj, step string) obj {
	t.Helper()
	for _, w := range v["workflows"].([]any) {
		steps, _ := w.(obj)["steps"].([]any)
		for _, s := range steps {
			st := s.(obj)
			if st["step"] == step {
				return st
			}
		}
	}
	t.Fatalf("no stats step %q in %s", step, dump(v))
	return nil
}

func statsRow(t *testing.T, v obj, step, harness, id string) obj {
	t.Helper()
	for _, w := range v["workflows"].([]any) {
		steps, _ := w.(obj)["steps"].([]any)
		for _, s := range steps {
			st := s.(obj)
			if st["step"] != step {
				continue
			}
			for _, m := range st["models"].([]any) {
				row := m.(obj)
				got := get(row, "model")
				if got == "" {
					got = get(row, "requested_model")
				}
				if row["harness"] == harness && got == id {
					return row
				}
			}
		}
	}
	t.Fatalf("no stats row for %s %s %q in %s", step, harness, id, dump(v))
	return nil
}

func TestStatsFirstTryAfterQuotaFallbackAndAfterRepeats(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: opencode, model: p/m2}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: opencode, model: free}, {harness: claude}], instructions: steps/implement.md}
`)
	p.agent("design", `[ "$1" = run ] && FAIL="Free usage limit reached"`)
	id, _, _ := p.start()
	p.step("failed", id, "design")
	p.agent("design", ``)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")

	p.agent("implement", `[ "$1" = run ] && FAIL="Free usage limit reached"`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")

	v := p.ok("stats")
	design := statsRow(t, v, "design", "opencode", "p/m2")
	want(t, "after repeats", get(design, "attempts")+" "+get(design, "ended")+" "+get(design, "rounds"), "2 map[agent_failed:1 succeeded:1] map[after_repeats:1]")
	want(t, "only the outcomes that appeared", get(design, "ended.timeout")+get(design, "ended.permission_denied"), "")
	implement := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "the next model was first try", get(implement, "attempts")+" "+get(implement, "ended")+" "+get(implement, "rounds"), "1 map[succeeded:1] map[first_try:1]")
	failed := statsRow(t, v, "implement", "opencode", "free")
	want(t, "the model without quota", get(failed, "attempts")+" "+get(failed, "ended"), "1 map[agent_failed:1]")
}

func TestStatsRedoneOnReportedFailureAndReviewerWork(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.closed(id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.agent("verify", `RESULT='`+reported+`'`)
	p.step("failed", id, "verify")

	p.ok("step", "reopen", id, "implement", "--feedback", "BUG", "--cascade")
	v := p.ok("stats")
	implement := statsRow(t, v, "implement", "opencode", "p/m2")
	want(t, "rework", get(implement, "attempts")+" "+get(implement, "rounds")+" per_work="+get(implement, "per_work.works")+" cost="+get(implement, "usage.cost_usd"), "1 map[redone:1] per_work= cost=0.25")
	verify := statsRow(t, v, "verify", "claude", "claude-exact-1")
	want(t, "the reviewer found a defect", get(verify, "ended")+" "+get(verify, "corrections")+" rounds="+get(verify, "rounds"), "map[reported_failure:1] 1 rounds=")
	want(t, "its finding is work", get(verify, "usage.cost_usd")+" "+get(verify, "per_work.works")+" "+get(verify, "per_work.cost_usd")+" "+get(verify, "per_work.tokens"), "0.5 1 0.5 "+claudeTokens)

	p.agent("implement", `echo fixed > feature.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.agent("verify", `echo PASS > .haro/artifacts/verification.md`)
	p.step("awaiting_close", id, "verify")
	p.ok("step", "complete", id, "verify")

	v = p.ok("stats")
	implement = statsRow(t, v, "implement", "opencode", "p/m2")
	want(t, "redone attempts count in cost per work", get(implement, "attempts")+" "+get(implement, "rounds")+" "+get(implement, "usage.cost_usd")+" "+get(implement, "per_work.works")+" "+get(implement, "per_work.cost_usd"), "2 map[first_try:1 redone:1] 0.5 1 0.5")
	verify = statsRow(t, v, "verify", "claude", "claude-exact-1")
	want(t, "corrections and closures add to works", get(verify, "attempts")+" "+get(verify, "ended")+" "+get(verify, "corrections")+" "+get(verify, "rounds"), "2 map[reported_failure:1 succeeded:1] 1 map[first_try:1]")
	want(t, "per work", get(verify, "usage.cost_usd")+" "+get(verify, "per_work.works")+" "+get(verify, "per_work.cost_usd")+" "+get(verify, "per_work.tokens"), "1 2 0.5 "+claudeTokens)
}

func TestStatsCommandFailedVerdictIsReworkWithoutCorrection(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: check, type: command, depends_on: [implement], run: "exit 1"}
`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("failed", id, "check")
	p.ok("step", "reopen", id, "implement", "--feedback", "FIX", "--cascade")
	row := statsRow(t, p.ok("stats"), "implement", "claude", "claude-exact-1")
	want(t, "a failed command is a verdict", get(row, "rounds")+" corrections="+get(row, "corrections"), "map[redone:1] corrections=")
}

func TestStatsResetAndPlannedReopenAreNotRework(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.closed(id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	p.ok("step", "complete", id, "verify")

	p.ok("step", "reopen", id, "implement", "--feedback", "PLANNED", "--cascade")
	v := p.ok("stats")
	implement := statsRow(t, v, "implement", "opencode", "p/m2")
	want(t, "planned reopen", get(implement, "rounds"), "map[first_try:1]")
	verify := statsRow(t, v, "verify", "claude", "claude-exact-1")
	want(t, "reset is not rework", get(verify, "rounds")+" corrections="+get(verify, "corrections"), "map[first_try:1] corrections=")
}

func TestStatsNonVerdictFailuresAreNotRework(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: slow, type: agent, depends_on: [implement], timeout_seconds: 1, agents: [{harness: claude}], instructions: steps/slow.md}
  - {id: denied, type: agent, depends_on: [implement], agents: [{harness: claude}], instructions: steps/denied.md}
  - {id: stopped, type: agent, depends_on: [implement], agents: [{harness: claude}], instructions: steps/stopped.md}
`)
	for _, s := range []string{"slow", "denied", "stopped"} {
		p.write(".haro/workflows/flow/steps/"+s+".md", "INSTRUCTIONS-"+s)
	}
	p.commit("instructions")
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.agent("slow", `sleep 30`)
	p.step("failed", id, "slow")
	p.agent("denied", `DENY_NOTEBOOK="$PWD/a.ipynb"`+needsAccess)
	p.step("failed", id, "denied")
	p.agent("stopped", `echo half > half.txt; sleep 60`)
	p.ok("step", "run", id, "stopped", "--detach")
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	p.ok("step", "cancel", id, "stopped")

	p.ok("step", "reopen", id, "implement", "--feedback", "PLANNED", "--cascade")
	v := p.ok("stats")
	implement := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "not a verdict", get(implement, "rounds"), "map[first_try:1]")
	for _, c := range []struct{ step, id, reason string }{
		{"slow", "", "timeout"},
		{"denied", "claude-exact-1", "permission_denied"},
		{"stopped", "", "cancelled"},
	} {
		row := statsRow(t, v, c.step, "claude", c.id)
		want(t, c.step+" is its own outcome", get(row, "ended")+" corrections="+get(row, "corrections"), "map["+c.reason+":1] corrections=")
	}
}

func TestStatsPerWorkUnknownAndIncomplete(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
`)
	id, _, _ := p.start()
	p.agent("design", `USED=',"total_cost_usd":0.5'`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.ok("step", "reopen", id, "design", "--feedback", "AGAIN")
	p.agent("design", `USED=',"modelUsage":{"claude-exact-1":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4}}'`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `USED=''`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")

	v := p.ok("stats")
	design := statsRow(t, v, "design", "claude", "claude-exact-1")
	want(t, "minimum and unknown", get(design, "usage.cost_usd")+" "+get(design, "usage.estimated_cost_usd")+" "+get(design, "usage.tokens")+" "+get(design, "usage.incomplete"), "0.5  map[cache_read:3 cache_write:4 input:1 output:2] map[cost:1 tokens:1]")
	want(t, "rounded tokens per work", get(design, "per_work.works")+" "+get(design, "per_work.cost_usd")+" "+get(design, "per_work.tokens")+" "+get(design, "per_work.incomplete"), "2 0.25 map[cache_read:2 cache_write:2 input:1 output:1] map[cost:1 tokens:1]")
	bare := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "unknown is omitted", get(bare, "usage.cost_usd")+get(bare, "usage.estimated_cost_usd")+get(bare, "usage.tokens")+" "+get(bare, "usage.incomplete"), " map[cost:1 tokens:1]")
	want(t, "per work omits it too", get(bare, "per_work.works")+" cost="+get(bare, "per_work.cost_usd")+" tokens="+get(bare, "per_work.tokens")+" "+get(bare, "per_work.incomplete"), "1 cost= tokens= map[cost:1 tokens:1]")
}

func TestStatsOpenSkippedAndClosed(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: verify, type: agent, agents: [{harness: claude}], instructions: steps/verify.md}
`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.agent("implement", `RESULT='`+reported+`'`)
	p.step("failed", id, "implement")
	p.ok("step", "skip", id, "implement", "--reason", "not needed")
	p.step("awaiting_close", id, "verify")
	p.ok("step", "complete", id, "verify")

	v := p.ok("stats")
	open := statsRow(t, v, "design", "claude", "claude-exact-1")
	want(t, "never closed", get(open, "attempts")+" "+get(open, "ended")+" "+get(open, "usage.attempts")+" "+get(open, "open")+" cost="+get(open, "usage.cost_usd")+" works="+get(open, "per_work.works"), "1 map[succeeded:1] 0 1 cost= works=")
	skipped := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "skipped counts but has no works", get(skipped, "attempts")+" "+get(skipped, "usage.attempts")+" "+get(skipped, "usage.cost_usd")+" open="+get(skipped, "open")+" works="+get(skipped, "per_work.works"), "1 1 0.5 open= works=")
	closed := statsRow(t, v, "verify", "claude", "claude-exact-1")
	want(t, "closed counts", get(closed, "attempts")+" "+get(closed, "usage.attempts")+" "+get(closed, "rounds")+" "+get(closed, "per_work.works"), "1 1 map[first_try:1] 1")
}

func TestStatsModelIdentities(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: claude, model: other-x}], instructions: steps/implement.md}
  - {id: requested, type: agent, agents: [{harness: opencode, model: deepseek/deepseek-flash}], instructions: steps/requested.md}
  - {id: verify, type: agent, agents: [{harness: opencode}], instructions: steps/verify.md}
`)
	p.write(".haro/workflows/flow/steps/requested.md", "INSTRUCTIONS-requested")
	p.commit("instructions")
	id, _, _ := p.start()
	p.agent("design", `USED=',"total_cost_usd":0.6,"modelUsage":{"m1":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4,"costUSD":0.4},"sub":{"inputTokens":5,"outputTokens":6,"cacheReadInputTokens":7,"cacheCreationInputTokens":8,"costUSD":0.2}}'`)
	for _, s := range []string{"design", "implement", "requested", "verify"} {
		if s != "design" {
			p.agent(s, ``)
		}
		p.step("awaiting_close", id, s)
		p.ok("step", "complete", id, s)
	}

	v := p.ok("stats")
	design := statsRow(t, v, "design", "claude", "m1")
	want(t, "subagent stays in one row", get(design, "model")+" "+get(design, "requested_model")+" "+get(design, "usage.cost_usd")+" "+get(design, "usage.tokens"), "m1  0.6 map[cache_read:10 cache_write:12 input:6 output:8]")
	if n := len(statsStep(t, v, "design")["models"].([]any)); n != 1 {
		t.Fatalf("one row for the attempt: %d in %s", n, dump(v))
	}
	answered := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "the only answer wins", get(answered, "model")+" "+get(answered, "requested_model"), "claude-exact-1 ")
	requested := statsRow(t, v, "requested", "opencode", "deepseek/deepseek-flash")
	want(t, "CLI is silent", get(requested, "model")+" "+get(requested, "requested_model"), " deepseek/deepseek-flash")
	unnamed := statsRow(t, v, "verify", "opencode", "")
	want(t, "no model requested or reported", get(unnamed, "model")+get(unnamed, "requested_model"), "")
}

func TestStatsItemsUseBaseNamesAndConcreteDependencies(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	id, _, _ := p.start()
	p.closed(id, "specify")
	p.item(id, "t1")
	p.item(id, "t2")
	p.agent("verify", `RESULT='`+reported+`'`)
	p.step("failed", id, "verify")
	p.ok("step", "reopen", id, "implement@t1", "--feedback", "FIX", "--cascade")

	v := p.ok("stats")
	implement := statsRow(t, v, "implement", "claude", "claude-exact-1")
	want(t, "items together", get(implement, "attempts")+" "+get(implement, "rounds"), "2 map[first_try:1 redone:1]")
	verify := statsRow(t, v, "verify", "claude", "claude-exact-1")
	want(t, "its dependent failed", get(verify, "corrections"), "1")
}

func TestStatsRestoredItemStepKeepsItsRound(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(itemsFlow, "steps:\n  - {id: specify,",
		"steps:\n  - {id: explore, type: command, run: \"true\"}\n  - {id: specify, depends_on: [explore],", 1))
	p.commit("workflow")
	id, _, _ := p.start()
	p.step("completed", id, "explore")
	p.closed(id, "specify")
	p.item(id, "t1")
	p.ok("step", "reopen", id, "explore", "--feedback", "AGAIN", "--cascade")
	p.step("completed", id, "explore")
	p.closed(id, "specify")

	row := statsRow(t, p.ok("stats"), "implement", "claude", "claude-exact-1")
	want(t, "kept work keeps its round", get(row, "attempts")+" "+get(row, "rounds"), "1 map[first_try:1]")

	p.item(id, "t2")
	p.agent("verify", `RESULT='`+reported+`'`)
	p.step("failed", id, "verify")
	p.ok("step", "reopen", id, "implement@t1", "--feedback", "FIX", "--cascade")
	row = statsRow(t, p.ok("stats"), "implement", "claude", "claude-exact-1")
	want(t, "its round can still be redone", get(row, "attempts")+" "+get(row, "rounds"), "2 map[first_try:1 redone:1]")
}

func TestStatsItemStepRestoredWhenListStepIsSkippedCanBeRedone(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	flow := strings.Replace(itemsFlow, "steps:\n  - {id: specify,",
		"steps:\n  - {id: explore, type: command, run: \"true\"}\n  - {id: specify, depends_on: [explore],", 1)
	flow = strings.Replace(flow, "steps/verify.md, requires: [spec.md]", "steps/verify.md", 1)
	p.write(".haro/workflows/flow/workflow.yaml", flow)
	p.commit("workflow")
	id, _, _ := p.start()
	p.step("completed", id, "explore")
	p.closed(id, "specify")
	p.item(id, "t1")
	p.item(id, "t2")
	p.ok("step", "reopen", id, "explore", "--feedback", "AGAIN", "--cascade")
	p.step("completed", id, "explore")
	p.agent("specify", `RESULT='`+reported+`'`)
	p.step("failed", id, "specify")
	p.ok("step", "skip", id, "specify", "--reason", "no list")
	p.agent("verify", `RESULT='`+reported+`'`)
	p.step("failed", id, "verify")
	p.ok("step", "reopen", id, "implement@t1", "--feedback", "FIX", "--cascade")

	row := statsRow(t, p.ok("stats"), "implement", "claude", "claude-exact-1")
	want(t, "restored item step can be redone", get(row, "attempts")+" "+get(row, "rounds"), "2 map[first_try:1 redone:1]")
}

func TestStatsWorkflowFilterAndEmpty(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".haro/workflows/second/workflow.yaml", `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
`)
	p.write(".haro/workflows/second/steps/design.md", "SECOND")
	p.write(".haro/workflows/commands/workflow.yaml", `version: 1
steps:
  - {id: check, type: command, run: "true"}
`)
	p.commit("workflows")

	id1, _, _ := p.start()
	p.step("awaiting_close", id1, "design")
	p.ok("step", "complete", id1, "design")
	second := p.ok("run", "second")
	id2 := second["execution_id"].(string)
	p.step("awaiting_close", id2, "design")
	p.ok("step", "complete", id2, "design")
	third := p.ok("run", "commands")
	id3 := third["execution_id"].(string)
	p.step("completed", id3, "check")

	v := p.ok("stats")
	want(t, "all stored executions", get(v, "executions"), "3")
	want(t, "two workflows with agent steps", get(v, "workflows.0.workflow")+" "+get(v, "workflows.1.workflow")+" "+get(v, "workflows.2.workflow"), "flow second ")
	other := p.ok("stats", "--workflow", "flow")
	want(t, "filter", get(other, "executions")+" "+get(other, "workflows.0.workflow"), "1 flow")
	commands := p.ok("stats", "--workflow", "commands")
	want(t, "no agent steps", get(commands, "executions")+" "+get(commands, "workflows"), "1 []")
	empty := p.ok("stats", "--workflow", "nope")
	want(t, "no match is empty", get(empty, "executions")+" "+get(empty, "workflows"), "0 []")
	p.env = append(p.env, "HARO_STEP=design")
	p.ok("stats")
}

func TestStatsOfAnEarlierVersion(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md}
`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")

	db, err := sql.Open("sqlite", p.dir+"/.haro/state/haro.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE approved_commands; ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; PRAGMA user_version = 4;"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	row := statsRow(t, p.ok("stats"), "design", "claude", "claude-exact-1")
	want(t, "cost kept, tokens unknown", get(row, "attempts")+" "+get(row, "rounds")+" "+get(row, "usage.cost_usd")+" "+get(row, "usage.tokens")+" "+get(row, "usage.incomplete"), "1 map[first_try:1] 0.5  map[tokens:1]")
}
