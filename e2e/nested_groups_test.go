//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNestedGroupLifecycle(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: first, type: workflow, workflow: seed}
  - {id: check, type: workflow, workflow: child}
  - {id: final, type: command, depends_on: [check], run: 'true'}
`)
	p.nested("seed", "steps:\n  - {id: write, type: command, run: 'echo seed > seed.txt'}\n")
	p.nested("child", `steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: list.md, produces: [tasks.json]}
  - id: task
    for_each: tasks.json
    depends_on: [list]
    steps:
      - {id: work, type: agent, agents: [{harness: claude}], instructions: work.md, produces: [note.md]}
      - {id: test, type: command, depends_on: [work], requires: [note.md], run: 'test "$HARO_ARTIFACTS" = "$PWD/.haro/artifacts/check" && cat "$HARO_ARTIFACTS/task/$HARO_ITEM/note.md"'}
`)
	p.write(".haro/workflows/child/list.md", "Write tasks.json.")
	p.write(".haro/workflows/child/work.md", "Write note.md.")
	list := func(ids ...string) {
		p.agent("check.list", `test -f seed.txt || exit 1; printf '%s' '`+items(ids...)+`' > .haro/artifacts/check/tasks.json`)
	}
	work := func(item string) {
		folder := ".haro/artifacts/check/task/" + item
		p.agent("check.work@"+item, "mkdir -p "+folder+"; echo NOTE > "+folder+"/note.md")
	}
	list("t1", "t2")
	id, wt, _ := p.start()
	p.fails("dependencies_pending", "step", "run", id, "check.list")
	p.step("completed", id, "first.write")
	p.closed(id, "check.list")
	contains(t, "list format", p.prompt("check.list"), wt+"/.haro/artifacts/check/tasks.json", `{"items": [{"id": `)
	work("t1")
	want(t, "item artifact", get(p.closed(id, "check.work@t1"), "artifacts.0.name"), "check/task/t1/note.md")
	contains(t, "item prompt", p.prompt("check.work@t1"), "Write note.md.", "# Item: t1", wt+"/.haro/artifacts/check/task/t1/note.md")
	want(t, "command environment", get(p.step("completed", id, "check.test@t1"), "attempts.0.output"), "NOTE")
	p.ok("step", "reopen", id, "first.write", "--feedback", "repeat earlier work")
	p.fails("dependencies_pending", "step", "run", id, "check.work@t2")
	p.step("completed", id, "first.write")
	p.fails("cascade_required", "step", "reopen", id, "check.list", "--feedback", "update the list")
	p.ok("step", "reopen", id, "check.list", "--feedback", "update the list", "--cascade")
	list("t1=", "t3")
	want(t, "reconciled list", get(p.closed(id, "check.list"), "items"), "map[added:[t3] kept:[t1] removed:[t2]]")
	want(t, "kept work", p.status(id, "check.work@t1"), "completed")
	for _, command := range []string{"output", "wait"} {
		message := get(p.fails("step_not_found", "step", command, id, "check"), "error.message")
		contains(t, "steps of the node", message, "check.work@t3")
		lacks(t, "steps of the node", message, "@t2")
	}

	p.agent("check.work@t3", `DENY="npm test"`+needsAccess)
	p.step("awaiting_approval", id, "check.work@t3")
	p.ok("step", "allow", id, "check.work@t3")
	p.agent("check.work@t3", `touch running; sleep 60`)
	p.ok("step", "run", id, "check.work@t3", "--detach")
	waitFor(t, "nested item started", func() bool { return isThere(filepath.Join(wt, "running")) })
	p.ok("step", "cancel", id, "check.work@t3")
	p.ok("cancel", id)
	contains(t, "resume", get(p.ok("resume", id), "next"), "check.work@t3")
	work("t3")
	script := p.read(filepath.Join(p.fake, "check.work@t3.sh"))
	p.agent("check.work@t3", "rm -f running; "+script)
	p.closed(id, "check.work@t3")
	p.ok("step", "skip", id, "check.test@t3", "--reason", "unneeded")
	p.step("completed", id, "final")
}

func TestNestedGroupMappedList(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: steps/design.md, produces: [plan.json]}
  - {id: release, type: workflow, workflow: middle, depends_on: [list], with: {tasks.json: plan.json}}
  - {id: final, type: command, depends_on: [release], run: 'true'}
`)
	p.nested("middle", `inputs: [tasks.json, notes.md]
steps:
  - {id: check, type: workflow, workflow: child, with: {list.json: tasks.json, spec.md: notes.md}}
`)
	p.nested("child", `inputs: [list.json, spec.md]
steps:
  - id: task
    for_each: list.json
    steps:
      - {id: work, type: agent, agents: [{harness: claude}], instructions: work.md, uses: [spec.md], produces: [note.md]}
`)
	p.write(".haro/workflows/child/work.md", "Work on this item.")
	p.fails("workflow_needs_inputs", "run", "middle")
	p.fails("workflow_needs_inputs", "run", "child")
	p.agent("list", `printf '%s' '`+items("t1")+`' > .haro/artifacts/plan.json`)
	id, wt, _ := p.start()
	desc := p.ok("workflows", "describe", "flow")
	want(t, "list source", get(desc, "steps.1.for_each"), "plan.json")
	want(t, "item step source", get(desc, "steps.1.steps.0.from"), "child")
	p.closed(id, "list")
	contains(t, "list format", p.prompt("list"), wt+"/.haro/artifacts/plan.json", `{"items": [{"id": `)
	p.agent("release.check.work@t1", `test ! -e .haro/artifacts/release/check/spec.md || exit 1
mkdir -p .haro/artifacts/release/check/task/t1
echo NOTE > .haro/artifacts/release/check/task/t1/note.md`)
	want(t, "item path", get(p.closed(id, "release.check.work@t1"), "artifacts.0.name"), "release/check/task/t1/note.md")
	contains(t, "optional input", p.prompt("release.check.work@t1"), "# Artifact: spec.md\n\n"+inputNotGiven)
	p.step("completed", id, "final")
	p.fails("cascade_required", "step", "reopen", id, "list", "--feedback", "redo")
	r := p.ok("step", "reopen", id, "list", "--feedback", "redo", "--cascade")
	contains(t, "across levels", get(r, "reset"), "release.check.work@t1", "final")

	unlisted, _, _ := p.start()
	p.ok("step", "skip", unlisted, "list", "--reason", "no tasks")
	p.ok("step", "skip", unlisted, "release.check.task", "--reason", "no list")
	p.step("completed", unlisted, "final")
}

func TestNestedCompleteWorkflow(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	p.nested("flow", "steps:\n  - {id: check, type: workflow, workflow: complete}\n")
	p.agent("check.explore", `echo EXPLORED > .haro/artifacts/check/exploration.md`)
	p.agent("check.specify", `echo SPEC > .haro/artifacts/check/spec.md; printf '%s' '`+items("t1")+`' > .haro/artifacts/check/tasks.json`)
	p.agent("check.implement@t1", `echo implemented > t1.txt`)
	p.agent("check.verify", `test -f t1.txt || exit 1; echo VERIFIED > .haro/artifacts/check/verification.md`)
	p.agent("check.risk", `echo RISK > .haro/artifacts/check/risk.md`)
	p.agent("check.fix", `test "$(cat .haro/artifacts/check/risk.md)" = RISK || exit 1
echo fixed > t1.txt; echo FIXED > .haro/artifacts/check/correction.md`)
	p.agent("check.check", `test "$(cat t1.txt)" = fixed || exit 1; echo CHECKED > .haro/artifacts/check/check.md`)
	id, _, branch := p.start()
	for _, step := range []string{"explore", "specify", "implement@t1", "verify", "risk"} {
		p.closed(id, "check."+step)
	}
	skipComplete(p, id, "check.reliability", "check.resilience", "check.readability")
	p.closed(id, "check.fix")
	want(t, "completed child", get(p.closed(id, "check.check"), "execution.status"), "completed")
	want(t, "child's code", p.git("show", branch+":t1.txt"), "fixed")
}

func TestNestedCompareInputsAndChecks(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: command, produces: [design.md], run: 'echo DESIGN > "$HARO_ARTIFACTS/design.md"'}
  - {id: release, type: workflow, workflow: middle, depends_on: [design], with: {notes.md: design.md}}
  - {id: all, type: command, depends_on: [release], run: 'true'}
`)
	p.nested("middle", `inputs: [notes.md]
steps:
  - {id: assess, type: workflow, workflow: child, with: {spec.md: notes.md}}
  - {id: test, type: command, depends_on: [assess], run: 'test -f feature.txt'}
`)
	p.nested("child", `inputs: [spec.md, other.md]
steps:
  - {id: work, type: agent, agents: [{harness: claude}], instructions: work.md, requires: [spec.md], uses: [other.md]}
`)
	p.write(".haro/workflows/child/work.md", "Use spec.md for the change.")
	id, _, _ := p.start("--task", "Keep the same request")
	step := "release.assess.work"
	const inputs = `test "$(cat .haro/artifacts/release/assess/spec.md)" = DESIGN || exit 1
test ! -e .haro/artifacts/release/assess/other.md || exit 1
`
	p.agent(step, inputs+`echo changed > feature.txt`)
	p.step("completed", id, "design")
	p.closed(id, step)
	cmp := compareWithJudge(t, p, id, step, "claude m3", "claude m1", "claude m2")
	for _, ref := range []string{"a", "b"} {
		p.agent(step+"@"+ref, inputs+`echo changed > feature.txt`)
	}
	completeTwoCandidates(t, p, cmp, step)
	request := func(step string) string {
		_, tail, _ := strings.Cut(p.prompt(step), "# Task\n")
		head, _, _ := strings.Cut(tail, "# Changes so far")
		// Candidate-specific and checkout-specific directions are outside the request.
		head, _, _ = strings.Cut(head, "# How to work")
		return strings.TrimSpace(head)
	}
	contains(t, "original request", request(step), "Keep the same request", "# Artifact: spec.md", "DESIGN", "# Artifact: other.md", inputNotGiven)
	want(t, "same request", request(step+"@a"), request(step))
	for _, ref := range []string{"a", "b"} {
		p.step("completed", cmp, "release.test@"+ref)
	}
	p.agent("judge@1", verdictTwoScript(inputs, `["a"]`, `["a"]`))
	p.closed(cmp, "judge@1")
	contains(t, "judge prompt", p.prompt("judge@1"), "# What was asked: Artifact: spec.md", "# What was asked: Artifact: other.md", "/.haro/artifacts/release/assess.")
	lacks(t, "judge input names", p.prompt("judge@1"), "# What was asked: Artifact: release/assess/")
	report := p.ok("report", cmp)
	want(t, "single-step node check", get(report, "comparison.checks"), "[release.test]")
	want(t, "multi-step node check", get(report, "comparison.not_checked"), "[all]")
}

func TestNestedNodeNames(t *testing.T) {
	t.Parallel()
	p := newProject(t, "version: 1\nsteps:\n  - {id: release, type: workflow, workflow: middle}\n")
	p.nested("middle", "steps:\n  - {id: assess, type: workflow, workflow: child}\n")
	p.nested("child", "steps:\n  - {id: risk, type: command, run: 'true'}\n  - {id: tests, type: command, run: 'true'}\n")
	id, _, _ := p.start()
	for _, node := range []string{"release", "release.assess"} {
		check := func(args ...string) {
			t.Helper()
			v := p.fails("step_not_found", args...)
			want(t, "node message", get(v, "error.message"), node+" is an included workflow; name one of its steps: release.assess.risk, release.assess.tests")
			want(t, "node steps", get(v, "error.details.steps"), "[release.assess.risk release.assess.tests]")
		}
		for _, args := range [][]string{{"run"}, {"complete"}, {"reopen", "--feedback", "retry", "--cascade"}, {"skip", "--reason", "done"}, {"allow"}, {"cancel"}, {"wait"}, {"output"}} {
			check(append([]string{"step", args[0], id, node}, args[1:]...)...)
		}
		check("compare", id, node, "--agent", "claude m1", "--agent", "claude m2")
	}
	var steps strings.Builder
	var names []string
	steps.WriteString("steps:\n")
	for i := 1; i <= 11; i++ {
		name := fmt.Sprintf("test%02d", i)
		fmt.Fprintf(&steps, "  - {id: %s, type: command, run: 'true'}\n", name)
		names = append(names, "release.assess."+name)
	}
	p.nested("child", steps.String())
	many, _, _ := p.start()
	v := p.fails("step_not_found", "step", "wait", many, "release.assess")
	want(t, "abbreviated node message", get(v, "error.message"), "release.assess is an included workflow; name one of its steps: "+strings.Join(names[:10], ", ")+" and 1 more")
	want(t, "all names in details", get(v, "error.details.steps"), "["+strings.Join(names, " ")+"]")
}

func TestNestedDoctor(t *testing.T) {
	t.Parallel()
	p := newProject(t, "version: 1\nsteps:\n  - {id: release, type: workflow, workflow: middle}\n")
	p.nested("middle", "steps:\n  - {id: assess, type: workflow, workflow: child}\n")
	p.nested("child", "steps:\n  - {id: risk, type: agent, agents: [{harness: claude}], instructions: risk.md}\n")
	p.write(".haro/workflows/child/risk.md", "Review.")
	config := ".haro/config.yaml"
	p.write(config, strings.Replace(p.read(filepath.Join(p.dir, config)), "  claude:\n", "  claude:\n    binary: ./missing/claude\n", 1))
	report, _ := p.haro("doctor")
	doctorCheck(t, report, "steps", "child", "error")
	for _, item := range report["checks"].([]any) {
		if get(item, "check") == "steps" && get(item, "name") != "child" {
			t.Fatalf("duplicate step diagnostic: %v", item)
		}
	}
	p.nested("child", "steps:\n  - {id: risk, type: comand}\n")
	report, _ = p.haro("doctor")
	for _, name := range []string{"child", "middle", "flow"} {
		want(t, "child advice for "+name, get(doctorCheck(t, report, "workflows", name, "error"), "do"), "Fix the workflow in .haro/workflows/child.")
	}
}

func TestNestedScratchSweep(t *testing.T) {
	t.Parallel()
	p := newProject(t, "version: 1\nsteps:\n  - {id: check, type: workflow, workflow: child}\n")
	p.nested("child", `steps:
  - {id: haro, type: agent, agents: [{harness: claude}], instructions: work.md}
`)
	p.write(".haro/workflows/child/work.md", "Work.")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "check.haro")
	folder := p.scratch("check.haro")
	old := time.Now().AddDate(0, 0, -40)
	if err := os.Chtimes(folder, old, old); err != nil {
		t.Fatal(err)
	}
	other, _, _ := p.start()
	p.step("awaiting_close", other, "check.haro")
	if !isThere(folder) {
		t.Fatal("the sweep removed a directory whose mark was current")
	}
	p.age(folder, 40)
	third, _, _ := p.start()
	p.step("awaiting_close", third, "check.haro")
	if isThere(folder) || isThere(folder+".haro") {
		t.Fatal("the sweep kept a directory with an expired mark")
	}
}
