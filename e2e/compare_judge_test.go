//go:build !windows

package e2e

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func compareWithJudge(t *testing.T, p *proj, id, step, judge string, agents ...string) string {
	t.Helper()
	args := []string{"compare", id, step}
	for _, a := range agents {
		args = append(args, "--agent", a)
	}
	if judge != "" {
		args = append(args, "--judge", judge)
	}
	return p.ok(args...)["execution_id"].(string)
}

func verdictTwoScript(pre, best1, best2 string) string {
	return pre + `
mkdir -p .haro/artifacts/comparison
if [ "$HARO_STEP" = "judge@2" ]; then BEST='` + best2 + `'; else BEST='` + best1 + `'; fi
cat > .haro/artifacts/comparison/verdict.json <<EOF
{"results":[
 {"id":"a","asked":{"grade":"good","why":"asked-a"},"correct":{"grade":"partial","why":"correct-a"},"complete":{"grade":"good","why":"complete-a"},"simple":{"grade":"good","why":"simple-a"},"defects":[{"file":"a.go","case":"case-$HARO_STEP"}]},
 {"id":"b","asked":{"grade":"good","why":"asked-b"},"correct":{"grade":"good","why":"correct-b"},"complete":{"grade":"partial","why":"complete-b"},"simple":{"grade":"good","why":"simple-b"},"defects":[{"file":"b.go","case":"case-$HARO_STEP"}]}
],"best":$BEST,"why":"why-$HARO_STEP"}
EOF`
}

func completeTwoCandidates(t *testing.T, p *proj, cmp, step string) {
	t.Helper()
	for _, ref := range []string{"a", "b"} {
		p.step("awaiting_close", cmp, step+"@"+ref)
		p.ok("step", "complete", cmp, step+"@"+ref)
	}
}

func TestCompareJudgePlan(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")

	// Without a judge the plan is unchanged, plus the shared-memory warning.
	before := len(strings.Fields(p.calls()))
	plain := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")
	if got := len(strings.Fields(p.calls())); got != before {
		t.Fatalf("compare ran agents: %d calls, %d before", got, before)
	}
	want(t, "candidates", get(plain, "comparison.agents_to_run.candidates"), "2")
	want(t, "judge", get(plain, "comparison.agents_to_run.judge"), "")
	want(t, "total", get(plain, "comparison.agents_to_run.total"), "2")
	want(t, "judge field", get(plain, "comparison.judge"), "")
	contains(t, "warning", get(plain, "warnings"), "memory server over MCP")
	plainID := plain["execution_id"].(string)
	p.fails("step_not_found", "step", "run", plainID, "judge@1")

	// With a judge: two more agent runs, announced before anything starts.
	before = len(strings.Fields(p.calls()))
	withJudge := p.ok("compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2", "--judge", "antigravity gemini-helium-low")
	if got := len(strings.Fields(p.calls())); got != before {
		t.Fatalf("compare ran agents: %d calls, %d before", got, before)
	}
	want(t, "judge harness", get(withJudge, "comparison.judge.harness"), "antigravity")
	want(t, "judge model", get(withJudge, "comparison.judge.model"), "gemini-helium-low")
	want(t, "judge count", get(withJudge, "comparison.agents_to_run.judge"), "2")
	want(t, "total", get(withJudge, "comparison.agents_to_run.total"), "4")
	contains(t, "warning", get(withJudge, "warnings"), "memory server over MCP")
	cmp := withJudge["execution_id"].(string)
	next := get(withJudge, "next")
	contains(t, "next", next, "haro step run "+cmp+" implement@a --detach", "haro step run "+cmp+" implement@b --detach")
	lacks(t, "no judge yet", next, "judge@1")

	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	p.agent("judge@2", verdictTwoScript("", `["a"]`, `["a"]`))
	before = len(strings.Fields(p.calls()))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	for _, step := range []string{"judge@1", "judge@2"} {
		p.step("awaiting_close", cmp, step)
		p.ok("step", "complete", cmp, step)
	}
	if got := len(strings.Fields(p.calls())) - before; got != 4 {
		t.Fatalf("agents_to_run said 4 and %d ran", got)
	}
	r := p.ok("report", cmp)
	if get(r, "comparison.opinion.outcome") != "agreement" {
		t.Fatalf("want agreement, got %v", get(r, "comparison.opinion"))
	}
	plainReport := p.ok("report", plainID)
	want(t, "no opinion without judge", get(plainReport, "comparison.opinion"), "")
}

func TestCompareJudgeRefusals(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, implementOnlyFlow)
	id, _ := runOriginal(t, p, "implement")
	base := []string{"compare", id, "implement", "--agent", "claude m1", "--agent", "opencode p/m2"}
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "claude M1")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "antigravity m1")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "opencode p/M1")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "claude")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "x model")...)
	p.fails("invalid_argument", append(append([]string{}, base...), "--judge", "antigravity a", "--judge", "claude b")...)
}

func TestCompareJudgeReads(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/implement.md, requires: [design.md], produces: [notes.md, changes.patch]}
  - {id: test, type: command, depends_on: [implement], run: "test -f feature.txt"}
`)
	p.write("start.txt", "START-CODE\n")
	p.commit("start code")
	id, wt, _ := p.start("--task", "TASK-READS")
	p.agent("design", `echo DESIGN-1 > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo first > feature.txt; echo N > .haro/artifacts/notes.md; echo PRODUCED > .haro/artifacts/changes.patch`)
	p.step("awaiting_close", id, "implement", "--feedback", "FB-FIRST")
	p.ok("step", "complete", id, "implement")

	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	big := `head -c 6000000 /dev/zero | tr '\0' 'x' > big.txt
echo feature > feature.txt
echo NOTES > .haro/artifacts/notes.md
echo PRODUCED > .haro/artifacts/changes.patch`
	p.agent("implement@a", big)
	p.agent("implement@b", `echo feature > feature.txt; echo NOTES > .haro/artifacts/notes.md; echo PRODUCED > .haro/artifacts/changes.patch`)
	judgeCheck := `test -f start.txt || exit 1
grep -q START-CODE start.txt || exit 1
grep -q DESIGN-1 .haro/artifacts/design.md || exit 1
[ -d .haro/artifacts/comparison/a ] && [ -d .haro/artifacts/comparison/b ] || exit 1
[ "$(ls .haro/artifacts/comparison | wc -l)" -eq 2 ] || exit 1
for d in .haro/artifacts/comparison/*; do
  test -f "$d/changes.patch" || exit 1
  grep -q feature.txt "$d/changes.patch" || exit 1
  test -f "$d/files/notes.md" || exit 1
  test -f "$d/files/changes.patch" || exit 1
  grep -q PRODUCED "$d/files/changes.patch" || exit 1
done
size=$(wc -c .haro/artifacts/comparison/*/changes.patch | tail -1 | awk '{print $1}')
[ "$size" -gt 5000000 ] || exit 1
echo OK > "$FAKE/judge-read"`
	p.agent("judge@1", verdictTwoScript(judgeCheck, `["a"]`, `["a"]`))
	p.agent("judge@2", verdictTwoScript(judgeCheck, `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	p.step("awaiting_close", cmp, "judge@1")
	p.step("awaiting_close", cmp, "judge@2")
	if !isThere(filepath.Join(p.fake, "judge-read")) {
		t.Fatal("the judge did not see all its inputs in its copy")
	}
	prompt1 := p.prompt("judge@1")
	prompt2 := p.prompt("judge@2")
	contains(t, "judge prompt", prompt1, "TASK-READS", "# What was asked: Task", "FB-FIRST", "DESIGN-1", "# What was asked: Step: implement",
		".haro/artifacts/comparison/a/files/notes.md", ".haro/artifacts/comparison/b/files/changes.patch")
	contains(t, "judge prompt2", prompt2, "TASK-READS", "FB-FIRST")
	lacks(t, "no candidate identity", prompt1, "p/m2", "m1", "claude", "opencode")
	lacks(t, "no candidate identity 2", prompt2, "p/m2", "m1", "claude", "opencode")
	i1a, i1b := strings.Index(prompt1, "Result a:"), strings.Index(prompt1, "Result b:")
	i2a, i2b := strings.Index(prompt2, "Result a:"), strings.Index(prompt2, "Result b:")
	if i1a < 0 || i1b < 0 || i1a >= i1b || i2a < 0 || i2b < 0 || i2b >= i2a {
		t.Fatalf("orders are not opposite: %d %d / %d %d", i1a, i1b, i2a, i2b)
	}
	p.ok("step", "complete", cmp, "judge@1")
	ev := filepath.Join(p.run(cmp), "attempts", "judge@1", "1", "artifacts")
	if isThere(filepath.Join(ev, "comparison", "a", "changes.patch")) {
		t.Fatal("the judge evidence has a second copy of a result")
	}
	// The starting code is still not in the original worktree.
	lacks(t, "original", p.read(filepath.Join(wt, "start.txt")), "candidate")
}

func TestCompareJudgeOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, best1, best2, outcome, both string
	}{
		{"agreement", `["b"]`, `["b"]`, "agreement", "[b]"},
		{"tie", `["a","b"]`, `["a","b"]`, "tie", "[a b]"},
		{"disagreement", `["a"]`, `["b"]`, "disagreement", "[]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCompareProject(t, compareFlow)
			id, _ := runOriginal(t, p, "implement")
			cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
			p.agent("implement@a", `echo a > feature.txt`)
			p.agent("implement@b", `echo b > feature.txt`)
			p.agent("judge@1", verdictTwoScript("", tc.best1, tc.best2))
			p.agent("judge@2", verdictTwoScript("", tc.best1, tc.best2))
			before := len(strings.Fields(p.calls()))
			completeTwoCandidates(t, p, cmp, "implement")
			for _, ref := range []string{"a", "b"} {
				p.step("completed", cmp, "test@"+ref)
			}
			for _, step := range []string{"judge@1", "judge@2"} {
				p.step("awaiting_close", cmp, step)
				p.ok("step", "complete", cmp, step)
			}
			if got := len(strings.Fields(p.calls())) - before; got != 4 {
				t.Fatalf("4 agents should run, got %d", got)
			}
			r := p.ok("report", cmp)
			want(t, "outcome", get(r, "comparison.opinion.outcome"), tc.outcome)
			want(t, "in both", get(r, "comparison.opinion.best_in_both"), tc.both)
			want(t, "about", get(r, "comparison.opinion.about"), "Opinions of the judge. Haro did not check them.")
			for i, ref := range []string{"a", "b"} {
				base := fmt.Sprintf("comparison.opinion.results.%d", i)
				want(t, "result id", get(r, base+".id"), ref)
				if got := strings.Count(get(r, base+".opinions"), "answer:"); got != 2 {
					t.Fatalf("want two opinions, got %d", got)
				}
				want(t, "answer 1", get(r, base+".opinions.0.answer")+" "+get(r, base+".opinions.0.asked.grade"), "judge@1 good")
				want(t, "answer 2", get(r, base+".opinions.1.answer")+" "+get(r, base+".opinions.1.correct.grade"), "judge@2 "+map[string]string{"a": "partial", "b": "good"}[ref])
				want(t, "defects 1", get(r, base+".opinions.0.defects.0.file")+" "+get(r, base+".opinions.0.defects.0.case"), ref+".go case-judge@1")
				want(t, "defects 2", get(r, base+".opinions.1.defects.0.file")+" "+get(r, base+".opinions.1.defects.0.case"), ref+".go case-judge@2")
			}
		})
	}
}

func TestCompareJudgeInvalidAnswers(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	valid := func(mutate string) string {
		s := `{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}`
		return s + mutate
	}
	cases := []struct {
		name, script, message string
	}{
		{"no file", `true`, "did not write"},
		{"not regular", `mkdir -p .haro/artifacts/comparison/verdict.json`, "not a regular file"},
		{"over 1 MiB", `head -c 1048577 /dev/zero | tr '\0' ' ' > .haro/artifacts/comparison/verdict.json`, "larger than"},
		{"not object", `printf '[]' > .haro/artifacts/comparison/verdict.json`, "not one JSON object"},
		{"text after", `printf '%s garbage' '` + valid("") + `' > .haro/artifacts/comparison/verdict.json`, "text after"},
		{"repeated key", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok","Why":"again"}' > .haro/artifacts/comparison/verdict.json`, "more than once"},
		{"missing result", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "result b is missing"},
		{"unknown result", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"c","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "c is not one of the results"},
		{"duplicate result", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "more than once"},
		{"missing grade", `printf '%s' '{"results":[{"id":"a","asked":{"why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "grade"},
		{"null grade", `printf '%s' '{"results":[{"id":"a","asked":{"grade":null,"why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "grade"},
		{"unknown grade", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"great","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "grade"},
		{"blank why", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"  "},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "why"},
		{"blank top why", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":""}' > .haro/artifacts/comparison/verdict.json`, "why"},
		{"missing defects", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"}},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "defects"},
		{"null defects", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":null},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "defects"},
		{"blank file", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[{"file":" ","case":"x"}]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "file"},
		{"blank case", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[{"file":"x.go","case":""}]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "case"},
		{"missing best", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "best"},
		{"null best", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":null,"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "best"},
		{"empty best", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":[],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "best"},
		{"repeated best", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["a","a"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "more than once"},
		{"unknown best", `printf '%s' '{"results":[{"id":"a","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"wa"},"correct":{"grade":"good","why":"wc"},"complete":{"grade":"good","why":"wco"},"simple":{"grade":"good","why":"ws"},"defects":[]}],"best":["c"],"why":"ok"}' > .haro/artifacts/comparison/verdict.json`, "c is not one of the results"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p.agent("judge@1", tc.script)
			v := p.step("failed", cmp, "judge@1")
			want(t, "reason", get(v, "reason"), "invalid_verdict")
			contains(t, "message", get(v, "attempts.0.message"), tc.message)
		})
	}
	// fail without a valid verdict is reported_failure.
	p.agent("judge@1", `RESULT='{"outcome":"fail","summary":"no verdict","findings":[]}'`)
	fv := p.step("failed", cmp, "judge@1")
	want(t, "fail without verdict", get(fv, "reason"), "reported_failure")

	// A clean repeat works; fail with a valid verdict counts as finished.
	// And a finished judge cannot run again.
	p.agent("judge@1", verdictTwoScript(`RESULT='{"outcome":"fail","summary":"defects found","findings":[{"file":"a.go","message":"bug"}]}'`, `["a"]`, `["a"]`))
	p.step("awaiting_close", cmp, "judge@1")
	p.fails("invalid_state", "step", "run", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	want(t, "judge completed", p.status(cmp, "judge@1"), "completed")
}

func TestCompareJudgeOneAnswerAndNoAnswer(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	p.step("awaiting_close", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	p.ok("step", "skip", cmp, "judge@2", "--reason", "one judge is enough")
	r := p.ok("report", cmp)
	want(t, "outcome", get(r, "comparison.opinion.outcome"), "one_answer")
	want(t, "no best in both", get(r, "comparison.opinion.best_in_both"), "")
	want(t, "second skipped", get(r, "comparison.opinion.answers.1.status"), "skipped")
	if got := strings.Count(get(r, "comparison.opinion.results.0.opinions"), "answer:"); got != 1 {
		t.Fatalf("want one opinion, got %d", got)
	}

	p.ok("step", "skip", cmp, "judge@1", "--reason", "no judge after all")
	r = p.ok("report", cmp)
	want(t, "no answer", get(r, "comparison.opinion.outcome"), "no_answer")
	want(t, "no best in both", get(r, "comparison.opinion.best_in_both"), "")
	want(t, "no opinions", get(r, "comparison.opinion.results.0.opinions"), "[]")
	// With both judges skipped, a candidate can be skipped again.
	p.ok("step", "skip", cmp, "implement@a", "--reason", "changed mind")
}

func TestCompareJudgeContinuesAfterApproval(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	ext := p.folder("ext")
	p.agent("judge@1", `if [ ! -f .haro/artifacts/comparison/verdict.json ]; then
mkdir -p .haro/artifacts/comparison
cat > .haro/artifacts/comparison/verdict.json <<'JSON'
{"results":[{"id":"a","asked":{"grade":"good","why":"w"},"correct":{"grade":"good","why":"w"},"complete":{"grade":"good","why":"w"},"simple":{"grade":"good","why":"w"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"w"},"correct":{"grade":"good","why":"w"},"complete":{"grade":"good","why":"w"},"simple":{"grade":"good","why":"w"},"defects":[]}],"best":["a"],"why":"w"}
JSON
fi
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.step("awaiting_approval", cmp, "judge@1")
	p.ok("step", "allow", cmp, "judge@1", "--access", "read")
	p.agent("judge@1", `RESULT='{"outcome":"pass","summary":"continued","findings":[]}'`)
	p.step("awaiting_close", cmp, "judge@1")
}

func TestCompareJudgeLeftOut(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2", "claude m3")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	p.agent("implement@c", `true`)
	for _, ref := range []string{"a", "b", "c"} {
		p.step("awaiting_close", cmp, "implement@"+ref)
		p.ok("step", "complete", cmp, "implement@"+ref)
	}
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	p.step("failed", cmp, "test@c")
	p.ok("step", "skip", cmp, "test@c", "--reason", "c had no changes")

	// A verdict that names the result left out has the same message as an unknown letter.
	cScript := `test ! -e .haro/artifacts/comparison/c || exit 1
test -d .haro/artifacts/comparison/a && test -d .haro/artifacts/comparison/b || exit 1
mkdir -p .haro/artifacts/comparison
cat > .haro/artifacts/comparison/verdict.json <<'JSON'
{"results":[{"id":"a","asked":{"grade":"good","why":"w"},"correct":{"grade":"good","why":"w"},"complete":{"grade":"good","why":"w"},"simple":{"grade":"good","why":"w"},"defects":[]},{"id":"b","asked":{"grade":"good","why":"w"},"correct":{"grade":"good","why":"w"},"complete":{"grade":"good","why":"w"},"simple":{"grade":"good","why":"w"},"defects":[]},{"id":"c","asked":{"grade":"good","why":"w"},"correct":{"grade":"good","why":"w"},"complete":{"grade":"good","why":"w"},"simple":{"grade":"good","why":"w"},"defects":[]}],"best":["a"],"why":"w"}
JSON`
	p.agent("judge@1", cScript)
	v := p.step("failed", cmp, "judge@1")
	want(t, "reason", get(v, "reason"), "invalid_verdict")
	contains(t, "message", get(v, "attempts.0.message"), "c is not one of the results")
	// The paths have the identifier of the execution, which can contain "m3".
	prompt := strings.ReplaceAll(p.prompt("judge@1"), cmp, "")
	lacks(t, "judge prompt", prompt, "comparison/c", "c had no changes", "m3")

	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	p.step("awaiting_close", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	// Skipping a candidate after an answer is refused.
	p.fails("invalid_state", "step", "skip", cmp, "implement@a", "--reason", "too late")

	// With one result left, the judges are skipped and the comparison ends.
	p2 := newCompareProject(t, compareFlow)
	id2, _ := runOriginal(t, p2, "implement")
	cmp2 := compareWithJudge(t, p2, id2, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p2.agent("implement@a", `echo a > feature.txt`)
	p2.agent("implement@b", `echo b > feature.txt`)
	completeTwoCandidates(t, p2, cmp2, "implement")
	for _, ref := range []string{"a", "b"} {
		p2.step("completed", cmp2, "test@"+ref)
	}
	p2.ok("step", "skip", cmp2, "implement@b", "--reason", "not needed")
	for _, step := range []string{"judge@1", "judge@2"} {
		status, reason := stepState(t, p2, cmp2, step)
		want(t, "skipped judge", status+" "+reason, "skipped fewer than two results left")
	}
	want(t, "comparison ends", get(p2.ok("status", cmp2), "status"), "completed")
}

func TestCompareJudgeQuota(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	p.agent("judge@1", `FAIL="Free usage limit reached"`)
	p.agent("judge@2", verdictTwoScript("", `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	before := len(strings.Fields(p.calls()))
	v := p.step("failed", cmp, "judge@1")
	if got := len(v["attempts"].([]any)); got != 1 {
		t.Fatalf("want 1 attempt, got %d", got)
	}
	if got := len(strings.Fields(p.calls())) - before; got != 1 {
		t.Fatalf("a quota error ran %d agents", got)
	}
	// A candidate cannot be the new judge.
	p.fails("invalid_argument", "step", "run", cmp, "judge@1", "--harness", "claude", "--model", "m1")
	// Another model works; the declared one is not tried after it.
	p.agent("judge@1", `FAIL="Free usage limit reached"`)
	before = len(strings.Fields(p.calls()))
	p.step("failed", cmp, "judge@1", "--harness", "opencode", "--model", "p/judge")
	calls := strings.Fields(p.calls())[before:]
	if len(calls) != 1 || !strings.Contains(calls[0], "opencode-judge@1") {
		t.Fatalf("the override did not run alone: %v", calls)
	}
	next := p.ok("steps", "next", cmp)
	want(t, "default retry still uses the declared judge", get(next, "still_without_quota.0.harness"), "antigravity")
	want(t, "the override is excluded from default candidates", get(next, "still_without_quota.1.harness"), "")
	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	p.step("awaiting_close", cmp, "judge@1", "--harness", "opencode", "--model", "p/judge")
	p.ok("step", "complete", cmp, "judge@1")
	r := p.ok("report", cmp)
	want(t, "answer", get(r, "comparison.opinion.answers.0.step")+" "+get(r, "comparison.opinion.answers.0.harness")+" "+get(r, "comparison.opinion.answers.0.requested_model"), "judge@1 opencode p/judge")
}

func TestCompareJudgeCancel(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, compareFlow)
	id, wt := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("implement@a", `echo a > feature.txt`)
	p.agent("implement@b", `echo b > feature.txt`)
	p.agent("judge@1", `echo started > judge-started; sleep 60`)
	p.agent("judge@2", verdictTwoScript("", `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	cmd := p.cmd("step", "run", cmp, "judge@1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "judge started", func() bool {
		return isThere(filepath.Join(compareCopy(wt, cmp, "judge@1"), "judge-started"))
	})
	p.ok("cancel", cmp)
	_ = cmd.Wait()
	p.ok("resume", cmp)
	status, reason := stepState(t, p, cmp, "judge@1")
	if status != "failed" || (reason != "cancelled" && reason != "interrupted") {
		t.Fatalf("judge after cancel: %s %s", status, reason)
	}
	want(t, "other judge pending", p.status(cmp, "judge@2"), "pending")
	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	before := len(strings.Fields(p.calls()))
	p.step("awaiting_close", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	calls := strings.Fields(p.calls())[before:]
	if len(calls) != 1 || !strings.Contains(calls[0], "judge@1") {
		t.Fatalf("only the cancelled judge should run: %v", calls)
	}
	lacks(t, "other judge not repeated", strings.Join(calls, " "), "judge@2")
}

func TestCompareJudgeDocumentsAndReviews(t *testing.T) {
	t.Parallel()
	// A design step is judged by its produced file and report.json. A produced
	// report.json does not collide with Haro's report.json.
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/design.md, produces: [design.md, report.json]}
`)
	p.agent("design", `echo DESIGN-ORIGINAL > .haro/artifacts/design.md; echo ORIGINAL-REPORT > .haro/artifacts/report.json`)
	id, _ := runOriginal(t, p, "design")
	cmp := compareWithJudge(t, p, id, "design", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	p.agent("design@a", `echo DESIGN-A > .haro/artifacts/design.md; echo A-REPORT > .haro/artifacts/report.json`)
	p.agent("design@b", `echo DESIGN-B > .haro/artifacts/design.md; echo B-REPORT > .haro/artifacts/report.json`)
	check := `for d in .haro/artifacts/comparison/*; do
  test -f "$d/files/design.md" || exit 1
  test -f "$d/files/report.json" || exit 1
  grep -q -- '-REPORT' "$d/files/report.json" || exit 1
  test -f "$d/report.json" || exit 1
  test ! -e "$d/changes.patch" || exit 1
  grep -q outcome "$d/report.json" || exit 1
  grep -q findings "$d/report.json" || exit 1
done`
	p.agent("judge@1", verdictTwoScript(check, `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "design")
	p.step("awaiting_close", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	prompt := p.prompt("judge@1")
	contains(t, "documents prompt", prompt, "files/design.md", "files/report.json", "report.json")

	// A review that reports fail counts as finished when there is a judge.
	flow := `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/verify.md, produces: [review.md]}
`
	reviewFail := `echo REVIEW > .haro/artifacts/review.md
RESULT='{"outcome":"fail","summary":"found a defect","findings":[{"file":"app.txt","line":1,"message":"FINDING-X"}]}'`
	pr := newProject(t, flow)
	pr.agent("review", `echo OK > .haro/artifacts/review.md`)
	rid, _ := runOriginal(t, pr, "review")
	plain := compareWithJudge(t, pr, rid, "review", "", "claude m1", "opencode p/m2")
	pr.agent("review@a", reviewFail)
	pr.agent("review@b", reviewFail)
	pr.step("failed", plain, "review@a")
	rj := compareWithJudge(t, pr, rid, "review", "antigravity gemini-helium-low", "claude m1", "opencode p/m2")
	check = `grep -q FINDING-X .haro/artifacts/comparison/a/report.json || exit 1
grep -q FINDING-X .haro/artifacts/comparison/b/report.json || exit 1`
	pr.agent("judge@1", verdictTwoScript(check, `["a"]`, `["a"]`))
	pr.agent("judge@2", verdictTwoScript(check, `["a"]`, `["a"]`))
	for _, ref := range []string{"a", "b"} {
		pr.step("awaiting_close", rj, "review@"+ref)
		pr.ok("step", "complete", rj, "review@"+ref)
	}
	for _, step := range []string{"judge@1", "judge@2"} {
		pr.step("awaiting_close", rj, step)
		pr.ok("step", "complete", rj, step)
	}
	want(t, "review judged", get(pr.ok("report", rj), "comparison.opinion.outcome"), "agreement")
}

func TestCompareJudgeRecognized(t *testing.T) {
	t.Parallel()
	p := newProject(t, compareFlow)
	p.write("app.txt", "deepseek-flash\nold\n")
	p.commit("model in unchanged line")
	p.agent("implement", `echo feature > feature.txt`)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "antigravity gemini-helium-low", "opencode p/deepseek-flash", "claude m1")
	long := strings.Repeat("Ⱥ", 40)
	p.agent("implement@a", `echo feature > feature.txt; echo '`+long+` deepseek-flash' > note.txt`)
	p.agent("implement@b", `echo feature > feature.txt; printf 'deepseek-flash\nnew\n' > app.txt`)
	p.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	completeTwoCandidates(t, p, cmp, "implement")
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "test@"+ref)
	}
	p.step("awaiting_close", cmp, "judge@1")
	p.ok("step", "complete", cmp, "judge@1")
	p.ok("step", "skip", cmp, "judge@2", "--reason", "one answer is enough")
	r := p.ok("report", cmp)
	warnings := get(r, "comparison.opinion.warnings")
	contains(t, "recognized", warnings, `result a has the text "deepseek-flash"`)
	lacks(t, "not in unchanged line", warnings, "result b has the text")

	// A judge whose answered model matches a candidate gives the other warning.
	p2 := newCompareProject(t, compareFlow)
	id2, _ := runOriginal(t, p2, "implement")
	cmp2 := compareWithJudge(t, p2, id2, "implement", "antigravity claude-exact-1", "claude m1", "opencode p/m2")
	p2.agent("implement@a", `echo a > feature.txt`)
	p2.agent("implement@b", `echo b > feature.txt`)
	p2.agent("judge@1", verdictTwoScript("", `["a"]`, `["a"]`))
	completeTwoCandidates(t, p2, cmp2, "implement")
	for _, ref := range []string{"a", "b"} {
		p2.step("completed", cmp2, "test@"+ref)
	}
	p2.step("awaiting_close", cmp2, "judge@1")
	p2.ok("step", "complete", cmp2, "judge@1")
	r2 := p2.ok("report", cmp2)
	contains(t, "same model", get(r2, "comparison.opinion.warnings"), "answered with the same model as result")
	contains(t, "model", get(r2, "comparison.opinion.warnings"), "claude-exact-1")
}

func TestCompareOtherTools(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, implementOnlyFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := p.ok("compare", id, "implement",
		"--agent", "opencode p/m2", "--agent", "claude m1", "--agent", "opencode p/m3")["execution_id"].(string)
	p.agent("implement@a", `echo '{"type":"tool_use","sessionID":"o-1","part":{"tool":"mcp__memory__search","state":{"status":"completed","input":{}}}}'
echo feature > feature.txt`)
	p.agent("implement@b", `echo feature > feature.txt`)
	p.agent("implement@c", `echo '{"type":"tool_use","sessionID":"o-1","part":{"tool":"mcp__memory__write","state":{"status":"error","input":{},"error":"The user has specified a rule which prevents this tool."}}}'
echo feature > feature.txt`)
	for _, ref := range []string{"a", "b", "c"} {
		p.step("awaiting_close", cmp, "implement@"+ref)
		p.ok("step", "complete", cmp, "implement@"+ref)
	}
	r := p.ok("report", cmp)
	want(t, "used", get(r, "comparison.results.0.other_tools.status")+" "+get(r, "comparison.results.0.other_tools.names"), "used [mcp__memory__search]")
	want(t, "none", get(r, "comparison.results.1.other_tools.status"), "none")
	want(t, "denied not used", get(r, "comparison.results.2.other_tools.status"), "none")

	// A first attempt that used one still counts after a clean repeat.
	p2 := newCompareProject(t, implementOnlyFlow)
	id2, _ := runOriginal(t, p2, "implement")
	cmp2 := p2.ok("compare", id2, "implement", "--agent", "opencode p/m2", "--agent", "opencode p/m3")["execution_id"].(string)
	p2.agent("implement@a", `echo '{"type":"tool_use","sessionID":"o-1","part":{"tool":"mcp__memory__search","state":{"status":"completed","input":{}}}}'
FAIL=no`)
	p2.step("failed", cmp2, "implement@a")
	p2.agent("implement@a", `echo feature > feature.txt`)
	p2.step("awaiting_close", cmp2, "implement@a")
	p2.ok("step", "complete", cmp2, "implement@a")
	p2.agent("implement@b", `echo feature > feature.txt`)
	p2.step("awaiting_close", cmp2, "implement@b")
	p2.ok("step", "complete", cmp2, "implement@b")
	r2 := p2.ok("report", cmp2)
	want(t, "first attempt counts", get(r2, "comparison.results.0.other_tools.status")+" "+get(r2, "comparison.results.0.other_tools.names"), "used [mcp__memory__search]")

	// Antigravity is always unknown; a killed attempt is unknown.
	p3 := newProject(t, implementOnlyFlow)
	p3.agent("implement", `echo feature > feature.txt`)
	id3, _ := runOriginal(t, p3, "implement")
	cmp3 := p3.ok("compare", id3, "implement", "--agent", "antigravity gemini-helium-low", "--agent", "opencode p/m2")["execution_id"].(string)
	p3.agent("implement@a", `echo feature > feature.txt`)
	p3.agent("implement@b", `echo feature > feature.txt`)
	for _, ref := range []string{"a", "b"} {
		p3.step("awaiting_close", cmp3, "implement@"+ref)
		p3.ok("step", "complete", cmp3, "implement@"+ref)
	}
	r3 := p3.ok("report", cmp3)
	want(t, "antigravity unknown", get(r3, "comparison.results.0.other_tools.status"), "unknown")

	p4 := newCompareProject(t, implementOnlyFlow)
	id4, wt4 := runOriginal(t, p4, "implement")
	cmp4 := p4.ok("compare", id4, "implement", "--agent", "claude m1", "--agent", "opencode p/m2")["execution_id"].(string)
	p4.agent("implement@a", `sleep 60`)
	p4.agent("implement@b", `echo feature > feature.txt`)
	cmd := p4.cmd("step", "run", cmp4, "implement@a")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "copy created", func() bool {
		return isThere(compareCopy(wt4, cmp4, "implement@a"))
	})
	p4.step("awaiting_close", cmp4, "implement@b")
	p4.ok("step", "complete", cmp4, "implement@b")
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	p4.ok("resume", cmp4)
	p4.ok("step", "skip", cmp4, "implement@a", "--reason", "killed")
	r4 := p4.ok("report", cmp4)
	want(t, "killed unknown", get(r4, "comparison.results.0.other_tools.status"), "unknown")
}
