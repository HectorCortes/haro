//go:build !windows

package e2e

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
)

const compareFlow = `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt"}
`

const implementOnlyFlow = `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
`

func newCompareProject(t *testing.T, flow string) *proj {
	t.Helper()
	p := newProject(t, flow)
	p.agent("implement", `echo feature > feature.txt`)
	return p
}

func runOriginal(t *testing.T, p *proj, step string) (id, wt string) {
	t.Helper()
	id, wt, _ = p.start()
	p.step("awaiting_close", id, step)
	p.ok("step", "complete", id, step)
	return id, wt
}

func compareCopy(wt, id, step string) string {
	return filepath.Join(filepath.Dir(wt), id+"."+step)
}

func stepState(t *testing.T, p *proj, id, step string) (status, reason string) {
	t.Helper()
	for _, s := range p.ok("status", id)["steps"].([]any) {
		st := s.(obj)
		if st["id"] == step {
			status, _ = st["status"].(string)
			reason, _ = st["reason"].(string)
			return status, reason
		}
	}
	t.Fatalf("execution %s has no step %s", id, step)
	return "", ""
}

func TestCompareStart(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: prep, type: command, run: "echo prep > prep.txt"}
  - {id: design, type: agent, read_only: true, depends_on: [prep], agents: [{harness: claude}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/implement.md, requires: [design.md]}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt"}
`)
	id, _, _ := p.start()
	prep := p.step("completed", id, "prep")
	start := get(prep, "commit")
	if start == "" {
		t.Fatal("prep did not commit")
	}
	p.agent("design", `echo DESIGN-1 > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo first > feature.txt`)
	p.step("awaiting_close", id, "implement", "--feedback", "FIRST-FEEDBACK")
	p.ok("step", "complete", id, "implement")

	p.ok("step", "reopen", id, "design", "--feedback", "AGAIN", "--cascade")
	p.agent("design", `echo DESIGN-2 > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo second > feature.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")

	script := `test -f prep.txt || exit 1
test ! -f feature.txt || exit 1
grep -q DESIGN-1 .haro/artifacts/design.md || exit 1
grep -q DESIGN-2 .haro/artifacts/design.md && exit 1 || true
echo candidate > feature.txt`
	p.agent("implement@a", script)
	p.agent("implement@b", script)
	v := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")
	want(t, "start", get(v, "comparison.start_commit"), start)
	cmp := v["execution_id"].(string)
	p.step("awaiting_close", cmp, "implement@a")
	p.step("awaiting_close", cmp, "implement@b")
	prompt := p.prompt("implement@a")
	contains(t, "candidate prompt", prompt, "FIRST-FEEDBACK", "DESIGN-1", "# Step: implement")
	lacks(t, "old design", prompt, "DESIGN-2")
	lacks(t, "other step", prompt, "# Step: implement@a")
}

func TestCompareReviewAfterAManualCommitStartsThere(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude, model: m1}], instructions: steps/review.md, produces: [review.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	id, wt, _ := p.start()
	p.write(filepath.Join(wt, "manual.txt"), "manual\n")
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "manual fix")
	tip := p.git("-C", wt, "rev-parse", "HEAD")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
	v := p.ok("compare", id, "review", "--agent", "claude m1", "--agent", "opencode p/m2")
	want(t, "start", get(v, "comparison.start_commit"), tip)
	cmp := v["execution_id"].(string)
	script := `test -f manual.txt || exit 1
echo REPORT > .haro/artifacts/review.md`
	p.agent("review@a", script)
	p.agent("review@b", script)
	p.step("awaiting_close", cmp, "review@a")
	p.step("awaiting_close", cmp, "review@b")
	want(t, "no warning", get(p.ok("step", "output", cmp, "review@a"), "attempts.0.warning"), "")
	p.ok("step", "complete", cmp, "review@a")
	p.ok("step", "complete", cmp, "review@b")
}

func TestCompareStartUnknown(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: prep, type: command, run: "echo p > prep.txt"}
  - {id: implement, type: agent, depends_on: [prep], agents: [{harness: claude}], instructions: steps/implement.md}
`)
	id, _, branch := p.start()
	p.step("completed", id, "prep")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	before := len(p.ok("status")["executions"].([]any))
	p.git("branch", "-D", branch)
	p.git("reflog", "expire", "--expire=now", "--all")
	p.git("gc", "--prune=now")
	p.fails("start_unknown", "compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")
	after := len(p.ok("status")["executions"].([]any))
	if after != before {
		t.Fatalf("a comparison was created: %d executions, %d before", after, before)
	}
}

func TestCompareRefusals(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "true"}
  - {id: later, type: agent, agents: [{harness: claude}], instructions: steps/verify.md}
`)
	id, _ := runOriginal(t, p, "implement")
	two := []string{"--agent", "claude m1", "--agent", "opencode p/m2"}
	p.fails("invalid_argument", "compare", id, "implement", "--agent", "claude m1")
	p.fails("invalid_argument", "compare", id, "implement", "--agent", "claude m1", "--agent", "claude m1")
	args := []string{"compare", id, "implement"}
	for i := range 6 {
		args = append(args, "--agent", fmt.Sprintf("claude m%d", i+1))
	}
	p.fails("invalid_argument", args...)
	p.fails("invalid_argument", append(append([]string{"compare", id, "implement"}, two...), "--judge", "x")...)
	p.fails("invalid_argument", append([]string{"compare", id, "test"}, two...)...)
	p.fails("invalid_state", append([]string{"compare", id, "later"}, two...)...)

	// A step repeated for a list cannot be compared.
	pf := newItems(t, "t0", "t1")
	listID, _, _ := pf.start()
	pf.closed(listID, "specify")
	pf.fails("invalid_argument", append([]string{"compare", listID, "implement@t0"}, two...)...)

	// A declared folder to write in is refused.
	pw := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, folders: [{path: ../outside, access: write}]}
`)
	pw.folder("outside")
	pw.agent("implement", `echo feature > feature.txt`)
	wID, _ := runOriginal(t, pw, "implement")
	pw.fails("invalid_argument", "compare", wID, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")

	// Asking for a folder to write in is refused during the comparison.
	ext := p.folder("ext")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `DENY_READ="`+ext+`/note.txt"; DENY_WRITE="`+ext+`/out.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.step("awaiting_approval", cmp, "implement@a")
	p.fails("invalid_argument", "step", "allow", cmp, "implement@a")
	p.fails("invalid_argument", "step", "allow", cmp, "implement@a", "--access", "write")
	p.ok("step", "allow", cmp, "implement@a", "--access", "read")
}

func TestComparePlan(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt"}
  - {id: lint, type: command, depends_on: [test], run: "true"}
`)
	id, _ := runOriginal(t, p, "implement")
	before := len(strings.Fields(p.calls()))
	v := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")
	if got := len(strings.Fields(p.calls())); got != before {
		t.Fatalf("compare ran agents: %d calls, %d before", got, before)
	}
	want(t, "workflow", get(v, "workflow"), "compare:flow")
	want(t, "execution", get(v, "comparison.execution"), id)
	want(t, "step", get(v, "comparison.step"), "implement")
	want(t, "checks", get(v, "comparison.checks"), "[test]")
	want(t, "not checked", get(v, "comparison.not_checked"), "[lint]")
	want(t, "candidates", get(v, "comparison.agents_to_run.candidates"), "2")
	want(t, "total", get(v, "comparison.agents_to_run.total"), "2")
	if get(v, "comparison.start_commit") == "" {
		t.Fatal("the plan does not say the start commit")
	}
	cmp := v["execution_id"].(string)
	next := get(v, "next")
	contains(t, "next", next, "haro step run "+cmp+" implement@a --detach", "haro step run "+cmp+" implement@b --detach")

	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		p.ok("step", "complete", cmp, "implement@"+c)
		p.step("completed", cmp, "test@"+c)
	}
	want(t, "status", get(p.ok("status", cmp), "status"), "completed")
	if got := len(strings.Fields(p.calls())) - before; got != 2 {
		t.Fatalf("agents_to_run said 2 and %d ran", got)
	}
}

func TestCompareOnlyChosenModel(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}, {harness: opencode, model: p/m2}], instructions: steps/implement.md}
`)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "opencode p/m2", "--agent", "claude m1")["execution_id"].(string)
	p.agent("implement@a", `FAIL="Free usage limit reached"`)
	v := p.step("failed", cmp, "implement@a")
	want(t, "harness", get(v, "attempts.0.harness"), "opencode")
	want(t, "attempts", get(v, "attempts.1.harness"), "")
	lacks(t, "no alternative", p.calls(), "claude-implement@a")
	next := p.ok("steps", "next", cmp)
	want(t, "warning uses the selected comparison model", get(next, "still_without_quota.0.model"), "p/m2")
	want(t, "only its comparison step is affected", get(next, "still_without_quota.0.steps"), "[implement@a]")
}

func TestCompareNoHistory(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, wt := runOriginal(t, p, "implement")
	p.write("later.txt", "later\n")
	p.commit("later commit")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `if [ -f feature.txt ] || [ -f later.txt ]; then exit 1; fi
git status >/dev/null && git diff >/dev/null || exit 1
git log --oneline > commits.txt || exit 1
grep -q "later commit" commits.txt && exit 1 || true
echo feature > feature.txt`)
	p.step("awaiting_close", cmp, "implement@a")
	copy := compareCopy(wt, cmp, "implement@a")
	if isThere(filepath.Join(copy, "later.txt")) {
		t.Fatal("the copy has a later commit")
	}
	lacks(t, "history", p.read(filepath.Join(copy, "commits.txt")), "later commit")
}

func TestCompareChecks(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "test -f new.txt && test ! -f del.txt && grep -q changed app.txt && cmp -s bin.dat expected.bin && touch build.txt"}
`)
	p.write("del.txt", "gone\n")
	p.write("expected.bin", "\x00\x01\x02")
	p.commit("files for the check")
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	contains(t, "two candidates", get(p.ok("steps", "next", cmp), "note"), "haro step wait "+cmp+" implement@a implement@b")
	p.agent("implement@a", `RESULT='{"outcome":"fail","summary":"no","findings":[]}'`)
	want(t, "candidate that reports a failure", get(p.step("failed", cmp, "implement@a"), "reason"), "reported_failure")
	next := p.ok("steps", "next", cmp)
	contains(t, "both can still start", get(next, "next"), "step run "+cmp+" implement@a", "step run "+cmp+" implement@b")
	want(t, "a reported failure is not named", get(next, "note"), "")
	p.agent("implement@a", `echo changed > app.txt
rm del.txt
echo new > new.txt
printf '\000\001\002' > bin.dat
echo feature > feature.txt`)
	p.agent("implement@b", `echo feature > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		want(t, "comparison candidate has no discard warning", get(p.ok("step", "complete", cmp, "implement@"+c), "warning"), "")
	}
	check := p.step("completed", cmp, "test@a")
	contains(t, "comparison check discarded files", get(check, "discarded_changes"), "build.txt")
	want(t, "comparison check has no discard warning", get(check, "warning"), "")
	want(t, "waiting for a comparison check has no discard warning", get(p.ok("step", "wait", cmp, "test@a"), "warning"), "")
	p.step("failed", cmp, "test@b")
	r := p.ok("report", cmp)
	want(t, "a check", get(r, "comparison.results.0.id")+" "+get(r, "comparison.results.0.checks.test"), "a passed")
	want(t, "b check", get(r, "comparison.results.1.id")+" "+get(r, "comparison.results.1.checks.test"), "b failed")
	want(t, "a identity", get(r, "comparison.results.0.harness")+" "+get(r, "comparison.results.0.model")+" req="+get(r, "comparison.results.0.requested_model"), "claude claude-exact-1 req=")
	want(t, "b identity", get(r, "comparison.results.1.harness")+" "+get(r, "comparison.results.1.model")+" req="+get(r, "comparison.results.1.requested_model"), "opencode  req=p/m2")
	patch := get(r, "comparison.results.0.patch")
	if patch == "" {
		t.Fatal("the report does not say where the patch is")
	}
	contains(t, "patch", p.read(patch), "app.txt", "new.txt", "del.txt", "bin.dat")
}

func TestCompareCleanRepeat(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, implementOnlyFlow)
	id, wt := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "opencode p/m2", "--agent", "claude m1")["execution_id"].(string)
	p.fails("invalid_argument", "step", "run", cmp, "implement@a", "--feedback", "x")
	p.fails("invalid_argument", "step", "run", cmp, "implement@a", "--model", "other")
	p.agent("implement@a", `echo draft > draft.txt; FAIL=no`)
	p.step("failed", cmp, "implement@a")
	p.agent("implement@a", `test ! -f draft.txt || exit 1; echo feature > feature.txt`)
	p.step("awaiting_close", cmp, "implement@a")
	lacks(t, "fresh attempt", p.prompt("implement@a"), "Previous attempt")
	if isThere(filepath.Join(compareCopy(wt, cmp, "implement@a"), "draft.txt")) {
		t.Fatal("the second attempt saw the first")
	}
	p.fails("invalid_state", "step", "run", cmp, "implement@a")
	p.fails("invalid_state", "step", "reopen", cmp, "implement@a", "--feedback", "x")

	ext := p.folder("ext")
	p.agent("implement@b", `echo first >> progress.txt
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.step("awaiting_approval", cmp, "implement@b")
	p.ok("step", "allow", cmp, "implement@b")
	p.agent("implement@b", `test "$(cat progress.txt)" = first || exit 1; echo second >> progress.txt; echo feature > feature.txt`)
	p.step("awaiting_close", cmp, "implement@b")
	contains(t, "same copy", p.read(filepath.Join(compareCopy(wt, cmp, "implement@b"), "progress.txt")), "first", "second")
	contains(t, "same session", p.args("04-claude-implement@b"), "--resume")
	p.ok("step", "complete", cmp, "implement@a")
	p.ok("step", "complete", cmp, "implement@b")
}

func TestCompareLeavingOut(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `FAIL="Free usage limit reached"`)
	p.step("failed", cmp, "implement@a")
	p.ok("step", "skip", cmp, "implement@a", "--reason", "ran out of quota")
	want(t, "candidate", p.status(cmp, "implement@a"), "skipped")
	want(t, "its check", p.status(cmp, "test@a"), "skipped")
	want(t, "other candidate", p.status(cmp, "implement@b"), "pending")
	p.agent("implement@b", `echo feature > feature.txt`)
	p.step("awaiting_close", cmp, "implement@b")
	p.ok("step", "complete", cmp, "implement@b")
	p.step("completed", cmp, "test@b")
	want(t, "comparison ends", get(p.ok("status", cmp), "status"), "completed")
	results := p.ok("report", cmp)["comparison"].(obj)["results"].([]any)
	if len(results) != 2 || get(results[0], "id") != "a" || get(results[1], "id") != "b" {
		t.Fatalf("want a and b, got %v", results)
	}
	want(t, "a left out", get(results[0], "left_out")+" "+get(results[0], "attempts")+" "+get(results[0], "harness")+" "+get(results[0], "model"), "ran out of quota 1 claude claude-exact-1")
	want(t, "a check", get(results[0], "checks.test"), "skipped")
	want(t, "b check", get(results[1], "checks.test"), "passed")
}

func TestCompareSkipCheckLeavesResultOut(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt && test -f extra.txt"}
`)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `echo feature > feature.txt; echo x > extra.txt`)
	p.agent("implement@b", `echo feature > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		p.ok("step", "complete", cmp, "implement@"+c)
	}
	p.step("completed", cmp, "test@a")
	p.step("failed", cmp, "test@b")
	p.ok("step", "skip", cmp, "test@b", "--reason", "machine")
	results := p.ok("report", cmp)["comparison"].(obj)["results"].([]any)
	if len(results) != 2 || get(results[0], "id") != "a" || get(results[1], "id") != "b" {
		t.Fatalf("want a and b, got %v", results)
	}
	want(t, "a check", get(results[0], "checks.test"), "passed")
	want(t, "b check and reason", get(results[1], "checks.test")+" "+get(results[1], "left_out"), "failed machine")
	want(t, "b cost still shown", get(results[1], "attempts")+" "+get(results[1], "cost_usd")+" "+get(results[1], "requested_model"), "1 0.25 p/m2")
}

func TestCompareSameModelTwoEfforts(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "opencode p/m2 low", "--agent", "opencode p/m2 high")["execution_id"].(string)
	p.agent("implement@a", `echo low > feature.txt`)
	p.agent("implement@b", `echo high > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		p.ok("step", "complete", cmp, "implement@"+c)
		p.step("completed", cmp, "test@"+c)
	}
	r := p.ok("report", cmp)
	want(t, "a identity", get(r, "comparison.results.0.harness")+" "+get(r, "comparison.results.0.requested_model")+" "+get(r, "comparison.results.0.effort"), "opencode p/m2 low")
	want(t, "b identity", get(r, "comparison.results.1.harness")+" "+get(r, "comparison.results.1.requested_model")+" "+get(r, "comparison.results.1.effort"), "opencode p/m2 high")
	for _, i := range []string{"0", "1"} {
		prefix := "comparison.results." + i + "."
		want(t, "usage of "+i, get(r, prefix+"attempts")+" "+get(r, prefix+"cost_usd")+" est="+get(r, prefix+"estimated_cost_usd")+" "+get(r, prefix+"tokens")+" inc="+get(r, prefix+"incomplete"), "1 0.25 est= map[cache_read:1100 cache_write:0 input:5 output:80 reasoning:15] inc=")
		if get(r, prefix+"duration_seconds") == "" {
			t.Fatal("the result has no duration")
		}
	}
}

func TestCompareNoChanges(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude, model: m1}], instructions: steps/implement.md}
  - {id: test, type: command, depends_on: [implement], run: "true"}
`)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `echo feature > feature.txt`)
	p.agent("implement@b", `true`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		p.ok("step", "complete", cmp, "implement@"+c)
	}
	p.step("completed", cmp, "test@a")
	p.step("failed", cmp, "test@b")
	status, reason := stepState(t, p, cmp, "test@b")
	want(t, "the check does not run on the starting code", status+" "+reason, "failed no_changes")
	p.ok("step", "skip", cmp, "test@b", "--reason", "no changes")
	results := p.ok("report", cmp)["comparison"].(obj)["results"].([]any)
	want(t, "a check", get(results[0], "checks.test"), "passed")
	want(t, "b check", get(results[1], "checks.test")+" "+get(results[1], "left_out"), "no_changes no changes")

	p2 := newCompareProject(t, implementOnlyFlow)
	id2, _ := runOriginal(t, p2, "implement")
	cmp2 := p2.ok("compare", id2, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p2.agent("implement@a", `true`)
	p2.agent("implement@b", `echo feature > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p2.step("awaiting_close", cmp2, "implement@"+c)
		p2.ok("step", "complete", cmp2, "implement@"+c)
	}
	want(t, "a step without checks ends with no changes", get(p2.ok("status", cmp2), "status"), "completed")
}

func TestCompareCut(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, implementOnlyFlow)
	id, wt := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `echo half > half.txt; sleep 60`)
	cmd := p.cmd("step", "run", cmp, "implement@a")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool {
		return isThere(filepath.Join(compareCopy(wt, cmp, "implement@a"), "half.txt"))
	})
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	p.ok("resume", cmp)
	status, reason := stepState(t, p, cmp, "implement@a")
	want(t, "interrupted", status+" "+reason, "failed interrupted")
	want(t, "other pending", p.status(cmp, "implement@b"), "pending")
	p.agent("implement@a", `test ! -f half.txt || exit 1; echo feature > feature.txt`)
	p.step("awaiting_close", cmp, "implement@a")
	p.ok("step", "complete", cmp, "implement@a")
	lacks(t, "only a repeated", p.calls(), "implement@b")
	p.ok("step", "skip", cmp, "implement@b", "--reason", "enough")
}

func promptAfterHowToWork(t *testing.T, prompt string) string {
	t.Helper()
	const marker = "# How to work\n\n"
	start := strings.Index(prompt, marker)
	if start < 0 {
		t.Fatalf("the prompt has no How to work section:\n%s", prompt)
	}
	rest := prompt[start+len(marker):]
	next := strings.Index(rest, "\n# ")
	if next < 0 {
		return ""
	}
	return rest[next+1:]
}

func normalizedPrompt(t *testing.T, prompt string, dirs ...string) string {
	t.Helper()
	text := promptAfterHowToWork(t, prompt)
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if d != "" {
			text = strings.ReplaceAll(text, d, "<dir>")
		}
	}
	return text
}

func TestComparePromptMatchesFirstAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, flow, step, first, later, candidate string
	}{
		{
			name: "writes",
			flow: `version: 1
steps:
  - {id: prep, type: command, run: "echo prep > prep.txt"}
  - {id: design, type: agent, read_only: true, depends_on: [prep], agents: [{harness: claude}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/implement.md, requires: [design.md]}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt"}
`,
			step:  "implement",
			first: `echo first > feature.txt`,
			later: `echo second > feature.txt`,
			candidate: `test -f prep.txt || exit 1
test ! -f feature.txt || exit 1
grep -q DESIGN-1 .haro/artifacts/design.md || exit 1
echo candidate > feature.txt`,
		},
		{
			name: "review",
			flow: `version: 1
steps:
  - {id: prep, type: command, run: "echo prep > prep.txt"}
  - {id: design, type: agent, read_only: true, depends_on: [prep], agents: [{harness: claude}], instructions: steps/design.md, produces: [design.md]}
  - {id: review, type: agent, read_only: true, depends_on: [design], agents: [{harness: claude}], instructions: steps/verify.md, requires: [design.md], produces: [review.md]}
`,
			step:  "review",
			first: `echo REVIEW-1 > .haro/artifacts/review.md`,
			later: `echo REVIEW-2 > .haro/artifacts/review.md`,
			candidate: `test -f prep.txt || exit 1
grep -q DESIGN-1 .haro/artifacts/design.md || exit 1
echo REVIEW > .haro/artifacts/review.md`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t, tc.flow)
			id, wt, _ := p.start()
			prep := p.step("completed", id, "prep")
			start := get(prep, "commit")
			p.agent("design", `echo DESIGN-1 > .haro/artifacts/design.md`)
			p.step("awaiting_close", id, "design", "--feedback", "DESIGN-FIRST")
			p.ok("step", "complete", id, "design")

			p.agent(tc.step, tc.first)
			p.step("awaiting_close", id, tc.step, "--feedback", "TARGET-FIRST")
			origPrompt := p.read(filepath.Join(p.run(id), "attempts", tc.step, "1", "prompt.md"))
			active := wt
			if tc.name == "review" {
				active = readOnlyCopy(wt, id, tc.step)
			}
			origDiff := p.read(filepath.Join(active, ".haro/artifacts/changes.diff"))
			contains(t, "original changes.diff", origDiff, "prep.txt")
			p.ok("step", "complete", id, tc.step)

			p.ok("step", "reopen", id, "design", "--feedback", "DESIGN-LATE", "--cascade")
			p.agent("design", `echo DESIGN-2 > .haro/artifacts/design.md`)
			p.step("awaiting_close", id, "design")
			p.ok("step", "complete", id, "design")
			p.agent(tc.step, tc.later)
			p.step("awaiting_close", id, tc.step)
			p.ok("step", "complete", id, tc.step)

			v := p.ok("compare", id, tc.step, "--agent", "claude m1", "--agent", "opencode p/m2")
			want(t, "start", get(v, "comparison.start_commit"), start)
			cmp := v["execution_id"].(string)
			p.agent(tc.step+"@a", tc.candidate)
			p.agent(tc.step+"@b", tc.candidate)
			p.step("awaiting_close", cmp, tc.step+"@a")
			p.step("awaiting_close", cmp, tc.step+"@b")

			orig := normalizedPrompt(t, origPrompt, wt, active)
			candDir := compareCopy(wt, cmp, tc.step+"@a")
			candPrompt := p.read(filepath.Join(p.run(cmp), "attempts", tc.step+"@a", "1", "prompt.md"))
			cand := normalizedPrompt(t, candPrompt, wt, active, candDir)
			contains(t, "original prompt", orig, "Feedback given to design", "DESIGN-FIRST",
				"Artifact: design.md", "DESIGN-1", "Changes so far",
				"Step: "+tc.step, "Feedback to address now", "TARGET-FIRST")
			want(t, "candidate prompt after How to work", cand, orig)
			lacks(t, "later work", candPrompt, "DESIGN-LATE", "DESIGN-2", "Previous attempt")

			candDiff := p.read(filepath.Join(candDir, ".haro/artifacts/changes.diff"))
			want(t, "candidate changes.diff", candDiff, origDiff)
		})
	}
}

func TestCompareNothingMixed(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	p.agent("implement", `echo orig > feature.txt`)
	id, _, branch := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "test")
	branches := p.git("branch", "--list")
	report := dump(p.ok("report", id))
	stats := dump(p.ok("stats"))
	cmp := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	for _, c := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, "implement@"+c)
		p.ok("step", "complete", cmp, "implement@"+c)
		p.step("completed", cmp, "test@"+c)
	}
	want(t, "branches", p.git("branch", "--list"), branches)
	want(t, "original report", dump(p.ok("report", id)), report)
	want(t, "stats", dump(p.ok("stats")), stats)
	want(t, "original branch", p.git("show", branch+":feature.txt"), "orig")
}
