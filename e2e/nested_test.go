//go:build !windows

package e2e

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func (p *proj) nested(name, body string) {
	p.t.Helper()
	p.write(".haro/workflows/"+name+"/workflow.yaml", "version: 1\n"+body)
}

func TestNestedWorkflowArtifacts(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: command, produces: [design.md], run: 'echo SPEC > "$HARO_ARTIFACTS/design.md"'}
  - {id: implement, type: command, depends_on: [design], requires: [design.md], run: 'echo code > code.txt'}
  - {id: check, type: workflow, workflow: reviews, depends_on: [implement], with: {spec.md: design.md}}
  - {id: publish, type: command, depends_on: [check], requires: [check/risk.md], run: 'cat "$HARO_ARTIFACTS/check/risk.md"'}
`)
	p.nested("reviews", `inputs: [spec.md]
outputs: [risk.md]
steps:
  - {id: risk, type: agent, read_only: true, agents: [{harness: claude}], instructions: risk.md, uses: [spec.md], produces: [risk.md]}
  - id: tests
    type: command
    read_only: true
    run: |
      expected="$PWD/.haro/artifacts"
      if [ "$HARO_STEP" = check.tests ]; then expected="$expected/check"; fi
      test "$HARO_ARTIFACTS" = "$expected" && test -d "$HARO_ARTIFACTS"
`)
	p.write(".haro/workflows/flow/instructions.md", "Parent guide.\n")
	p.write(".haro/workflows/reviews/instructions.md", "Run risk and tests.\n")
	p.write(".haro/workflows/reviews/risk.md", "Read spec.md and write risk.md.\n")
	guide := "Parent guide.\n\n# Included workflow: reviews, as check\n\nWhere this part names a step `x`, its full name is `check.x`. Its files are in `check/`.\n\nRun risk and tests.\n"
	v := p.ok("workflows", "describe", "flow")
	want(t, "guide", get(v, "instructions"), guide)
	want(t, "source", get(v, "steps.2.from"), "reviews")
	want(t, "dependency on the whole child", get(v, "steps.4.depends_on"), "[check.risk check.tests]")
	start := p.ok("run", "flow")
	want(t, "start guide", get(start, "instructions"), guide)
	id := get(start, "execution_id")
	p.step("completed", id, "design")
	p.step("completed", id, "implement")
	want(t, "ready", get(p.ok("status", id), "ready"), "[check.risk check.tests]")
	p.agent("check.risk", `test "$(cat .haro/artifacts/check/spec.md)" = SPEC || exit 1
test -f code.txt || exit 1
echo RISK > .haro/artifacts/check/risk.md`)
	p.closed(id, "check.risk")
	contains(t, "child prompt", p.prompt("check.risk"), "Read spec.md and write risk.md.", "The files that the instructions of this step name are in ", "/.haro/artifacts/check.", "SPEC", "/.haro/artifacts/check/risk.md")
	p.step("completed", id, "check.tests")
	p.step("completed", id, "publish")
	contains(t, "published output", dump(p.ok("step", "output", id, "publish")), "RISK")
	branch := get(p.ok("status", id), "branch")
	want(t, "execution branch", p.git("show", branch+":code.txt"), "code")
	standalone := get(p.ok("run", "reviews"), "execution_id")
	p.agent("risk", `test ! -e .haro/artifacts/spec.md || exit 1; echo ALONE > .haro/artifacts/risk.md`)
	p.closed(standalone, "risk")
	contains(t, "standalone prompt", p.prompt("risk"), "# Artifact: spec.md\n\n"+inputNotGiven)
	p.step("completed", standalone, "tests")
	p.write(".haro/workflows/reviews/instructions.md", "")
	want(t, "empty included guide", get(p.ok("workflows", "describe", "flow"), "instructions"), strings.TrimSuffix(guide, "Run risk and tests.\n"))
}

func TestNestedWorkflowReuseAndParentGroup(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: first, type: workflow, workflow: child}
  - {id: second, type: workflow, workflow: child, depends_on: [first], with: {previous.json: first/tasks.json}}
  - {id: task, for_each: second/tasks.json, depends_on: [second], steps: [{id: item, type: command, run: 'test "$HARO_ITEM" = t1'}]}
`)
	p.nested("child", `inputs: [previous.json]
outputs: [tasks.json]
steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: list.md, uses: [previous.json], produces: [tasks.json]}
`)
	p.write(".haro/workflows/child/list.md", "List tasks.")
	id, _, _ := p.start()
	p.agent("first.list", `printf '%s' '`+items("t1")+`' > .haro/artifacts/first/tasks.json`)
	p.agent("second.list", `cp .haro/artifacts/second/previous.json .haro/artifacts/second/tasks.json`)
	p.closed(id, "first.list")
	p.closed(id, "second.list")
	p.step("completed", id, "item@t1")
	for _, step := range []string{"first.list", "second.list"} {
		want(t, "stats for "+step, get(statsRow(t, p.ok("stats"), step, "claude", "claude-exact-1"), "attempts"), "1")
	}
}

func TestNestedWorkflowReadOnlyChildren(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, `version: 1
steps:
  - {id: a, type: workflow, workflow: review}
  - {id: b, type: workflow, workflow: review}
  - {id: join, type: command, depends_on: [a, b], requires: [a/risk.md, b/risk.md], run: 'test "$(cat "$HARO_ARTIFACTS/a/risk.md" "$HARO_ARTIFACTS/b/risk.md")" = ab'}
`, "version: 1\nmax_parallel: 2\n")
	p.nested("review", `outputs: [risk.md]
steps:
  - {id: risk, type: agent, read_only: true, agents: [{harness: claude}], instructions: risk.md, produces: [risk.md]}
`)
	p.write(".haro/workflows/review/risk.md", "Review.")
	for i, name := range []string{"a", "b"} {
		other := []string{"b", "a"}[i]
		p.agent(name+".risk", `touch "$SYNC/`+name+`"
i=0; while [ ! -f "$SYNC/`+other+`" ] && [ $i -lt 200 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/`+other+`" || exit 1
printf `+name+` > .haro/artifacts/`+name+`/risk.md`)
	}
	id, _, _ := p.start()
	want(t, "both ready", get(p.ok("status", id), "ready"), "[a.risk b.risk]")
	for _, name := range []string{"a.risk", "b.risk"} {
		p.begin(id, name)
	}
	for _, name := range []string{"a.risk", "b.risk"} {
		waitStepStatus(t, p, id, name, "awaiting_close")
		p.ok("step", "complete", id, name)
	}
	p.step("completed", id, "join")
}

func TestNestedWorkflowReadyOrder(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: b, type: workflow, workflow: child, depends_on: [d]}
  - {id: c, type: workflow, workflow: child}
  - {id: read, type: workflow, workflow: reader}
  - id: d
    type: command
    produces: [tasks.json]
    run: |
      printf '%s' '`+items("t1")+`' > "$HARO_ARTIFACTS/tasks.json"
  - {id: task, for_each: tasks.json, depends_on: [d], steps: [{id: item, type: command, run: 'true'}]}
  - {id: e, type: workflow, workflow: child}
`)
	p.nested("child", `steps:
  - {id: first, type: workflow, workflow: writer}
  - {id: second, type: workflow, workflow: writer}
`)
	p.nested("writer", "steps:\n  - {id: write, type: command, run: 'echo \"$HARO_STEP\" >> order.txt'}\n")
	p.nested("reader", "steps:\n  - {id: review, type: command, read_only: true, run: 'true'}\n")
	id, _, branch := p.start()
	want(t, "independent read", get(p.ok("status", id), "ready"), "[c.first.write read.review]")
	p.step("completed", id, "read.review")
	for _, next := range []string{"c.first.write", "c.second.write", "d", "b.first.write", "b.second.write", "item@t1", "e.first.write", "e.second.write"} {
		want(t, "ready", get(p.ok("status", id), "ready"), "["+next+"]")
		p.step("completed", id, next)
	}
	want(t, "work on one branch", p.git("show", branch+":order.txt"), "c.first.write\nc.second.write\nb.first.write\nb.second.write\ne.first.write\ne.second.write")
}

func TestNestedWorkflowReopenOrder(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"failed first", "ended", "half done", "awaiting close", "repeat", "repeat fails", "running writer", "running reader", "failed test"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			p, sync := newParallel(t, `version: 1
steps:
  - {id: b, type: workflow, workflow: child}
  - {id: c, type: workflow, workflow: child}
`, "")
			p.nested("child", `steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: work.md}
  - {id: test, type: command, depends_on: [implement], run: 'if [ "$HARO_STEP" = b.test ] && [ ! -f fixed ]; then test ! -f c.txt; else test ! -f broken; fi'}
  - {id: review, type: agent, read_only: true, depends_on: [test], agents: [{harness: claude}], instructions: work.md}
`)
			p.write(".haro/workflows/child/work.md", "Work on the change.")
			p.agent("b.implement", "echo B >> b.txt")
			p.agent("b.review", "true")
			p.agent("c.implement", "echo C >> c.txt")
			p.agent("c.review", "true")
			id, wt, _ := p.start()
			ready := func(step string) { want(t, "ready", get(p.ok("status", id), "ready"), "["+step+"]") }
			ready("b.implement")
			v := p.fails("dependencies_pending", "step", "run", id, "c.implement")
			want(t, "early start", get(v, "error.message"), "c.implement depends on unfinished steps: b.implement, b.test, b.review")
			if state == "failed first" {
				p.agent("b.implement", `RESULT='`+reported+`'`)
				p.step("failed", id, "b.implement")
				ready("b.implement")
				p.fails("dependencies_pending", "step", "run", id, "c.implement")
				p.ok("step", "skip", id, "b.implement", "--reason", "skip failed work")
			} else {
				p.closed(id, "b.implement")
			}
			ready("b.test")
			p.step("completed", id, "b.test")
			ready("b.review")
			p.closed(id, "b.review")
			ready("c.implement")
			reopen := func() { p.ok("step", "reopen", id, "b.implement", "--feedback", "fix b", "--cascade") }
			startRunning := func(step string) {
				p.agent(step, `touch "$SYNC/running"; sleep 60`)
				p.begin(id, step)
				waitFor(t, step+" started", func() bool { return isThere(filepath.Join(sync, "running")) })
			}
			switch state {
			case "failed first":
				p.closed(id, "c.implement")
				return
			case "ended", "half done", "running reader", "failed test":
				p.closed(id, "c.implement")
				if state == "failed test" {
					p.write(filepath.Join(wt, "broken"), "broken")
					p.step("failed", id, "c.test", "--accept-changes")
				} else if state != "half done" {
					p.step("completed", id, "c.test")
					if state == "ended" {
						p.closed(id, "c.review")
					} else {
						startRunning("c.review")
					}
				}
				reopen()
				if state == "running reader" {
					p.fails("steps_running", "step", "run", id, "b.implement")
					p.ok("step", "cancel", id, "c.review")
				}
			case "running writer":
				startRunning("c.implement")
				p.fails("execution_busy", "step", "reopen", id, "b.implement", "--feedback", "fix b", "--cascade")
				p.ok("step", "cancel", id, "c.implement")
				reopen()
			default:
				p.step("awaiting_close", id, "c.implement")
				reopen()
				contains(t, "next closes open work first", dump(p.ok("steps", "next", id)), "step complete "+id+" c.implement")
				if state == "repeat fails" {
					p.agent("c.implement", "echo partial >> c.txt; FAIL=no")
					p.step("failed", id, "c.implement", "--feedback", "retry c")
				} else {
					if state == "repeat" {
						p.step("awaiting_close", id, "c.implement", "--feedback", "retry c")
					}
					p.ok("step", "complete", id, "c.implement")
				}
			}
			ready("b.implement")
			p.agent("b.implement", "rm -f broken; touch fixed")
			if state == "repeat fails" || state == "failed test" {
				p.fails("unclosed_changes", "step", "run", id, "b.implement")
				p.step("awaiting_close", id, "b.implement", "--accept-changes")
				p.ok("step", "complete", id, "b.implement")
			} else {
				p.closed(id, "b.implement")
			}
			ready("b.test")
			p.step("completed", id, "b.test")
			ready("b.review")
			p.closed(id, "b.review")
			if state == "ended" {
				want(t, "c stays closed", p.status(id, "c.review"), "completed")
				ready("")
				return
			}
			if state == "running writer" || state == "repeat fails" {
				p.agent("c.implement", "echo C >> c.txt")
				p.closed(id, "c.implement")
			}
			if state != "running reader" {
				p.step("completed", id, "c.test")
			}
			p.agent("c.review", "true")
			p.closed(id, "c.review")
			ready("")
		})
	}
}

func TestNestedWorkflowInputsAtDepth(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	p.nested("deep", `inputs: [extra.md]
steps:
  - {id: tests, type: agent, agents: [{harness: claude}], instructions: test.md, uses: [extra.md]}
  - {id: override, type: command, env: {HARO_ARTIFACTS: override}, run: 'test "$HARO_ARTIFACTS" = override'}
`)
	p.write(".haro/workflows/deep/test.md", "Review extra.md.")
	p.write(".haro/workflows/deep/instructions.md", "Run tests.\n")
	p.nested("security", `inputs: [notes.md]
steps:
  - {id: assess, type: workflow, workflow: deep, with: {extra.md: notes.md}}
`)
	for _, tc := range []struct{ name, mapping, prefix, file string }{
		{"given", ", with: {notes.md: design.md}", "release.assess.", "release/assess/extra.md"},
		{"not given", "", "release.assess.", "release/assess/extra.md"},
		{"standalone", "", "assess.", "assess/extra.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := *p
			p.t = t
			name := "flow"
			if tc.name == "standalone" {
				name = "security"
			}
			p.nested("flow", `steps:
  - {id: seed, type: command, produces: [design.md], run: 'echo DESIGN > "$HARO_ARTIFACTS/design.md"'}
  - {id: release, type: workflow, workflow: security, depends_on: [seed]`+tc.mapping+`}
`)
			start := p.ok("run", name)
			id, wt := get(start, "execution_id"), get(start, "worktree")
			contains(t, "guide", get(start, "instructions"), "# Included workflow: deep, as "+strings.TrimSuffix(tc.prefix, "."))
			if name == "flow" {
				p.step("completed", id, "seed")
			}
			given := p.ok("workflows", "describe", name)["given"].(obj)
			source := map[string]string{"given": "design.md", "not given": "release/notes.md", "standalone": "notes.md"}[tc.name]
			want(t, "original input name", fmt.Sprint(given[tc.file]), source)
			p.write(filepath.Join(wt, ".haro/artifacts", tc.file), "STALE\n")
			check, prompt := "test ! -e .haro/artifacts/"+tc.file, inputNotGiven
			if tc.name == "given" {
				check, prompt = `test "$(cat .haro/artifacts/`+tc.file+`)" = DESIGN`, "DESIGN"
			}
			p.agent(tc.prefix+"tests", check+" || exit 1")
			p.closed(id, tc.prefix+"tests")
			contains(t, "input", p.prompt(tc.prefix+"tests"), prompt)
			lacks(t, "stale input", p.prompt(tc.prefix+"tests"), "STALE")
			p.step("completed", id, tc.prefix+"override")
		})
	}
	p.nested("deep", "inputs: [extra.md]\nsteps:\n  - {id: tests, type: command, requires: [extra.md], run: 'true'}\n")
	v := p.fails("workflow_needs_inputs", "run", "security")
	want(t, "mandatory reason", get(v, "error.message"), `workflow security cannot run on its own: security needs "notes.md", because its step assess gives it to deep as "extra.md", and there the step tests has it in requires. Run a workflow that includes it, or move the file to uses there so that it is optional`)
	want(t, "listed need", get(p.ok("workflows", "list"), "workflows.2.needs"), "notes.md")
}

func TestNestedWorkflowValidation(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	p.nested("reviews", `inputs: [spec.md]
outputs: [risk.md]
steps:
  - {id: risk, type: command, requires: [spec.md], produces: [risk.md], run: 'true'}
`)
	p.nested("security", "inputs: [notes.md]\nsteps:\n  - {id: assess, type: workflow, workflow: deep, with: {extra.md: notes.md}}\n")
	p.nested("deep", "inputs: [extra.md]\nsteps:\n  - {id: tests, type: command, requires: [extra.md], run: 'true'}\n")
	const check = "  - {id: check, type: workflow, workflow: reviews, depends_on: [design], with: {spec.md: design.md}}\n"
	const design = "  - {id: design, type: command, produces: [design.md], run: 'true'}\n"
	long := strings.Repeat("r", 90)
	p.nested("long", "steps:\n  - {id: "+long+", type: command, run: 'true'}\n")
	p.nested("long-group", "inputs: [tasks.json]\nsteps:\n  - {id: task, for_each: tasks.json, steps: [{id: "+long+", type: command, run: 'true'}]}\n")
	p.nested("plain", "steps:\n  - {id: work, type: command, run: 'true'}\n")
	for _, tc := range []struct{ name, steps, err string }{
		{"missing", "  - {id: check, type: workflow, workflow: nothing}", `steps.check.workflow: there is no workflow "nothing" in .haro/workflows`},
		{"required", "  - {id: check, type: workflow}", `steps.check.workflow: required; it is the name of a folder in .haro/workflows`},
		{"mandatory", "  - {id: check, type: workflow, workflow: reviews}", `steps.check.with: reviews cannot work without "spec.md": its step risk has it in requires; say which file it is`},
		{"mandatory at depth", "  - {id: release, type: workflow, workflow: security}", `steps.release.with: security cannot work without "notes.md": its step assess gives it to deep as "extra.md", and there the step tests has it in requires; say which file it is`},
		{"unknown input", "  - {id: check, type: workflow, workflow: reviews, with: {other.md: x}}", `steps.check.with: "other.md" is not in the inputs of reviews (spec.md)`},
		{"no inputs", "  - {id: check, type: workflow, workflow: plain, with: {other.md: x}}", `steps.check.with: "other.md" is not in the inputs of plain (it has none)`},
		{"no outputs", "  - {id: check, type: workflow, workflow: plain}\n  - {id: publish, type: command, depends_on: [check], requires: [check/x.md], run: 'true'}", `steps.publish.requires: "check/x.md" is not in the outputs of plain (it has none)`},
		{"no producer", "  - {id: check, type: workflow, workflow: reviews, with: {spec.md: nope.md}}", `steps.check.with: no step produces "nope.md"`},
		{"missing dependency", design + "  - {id: check, type: workflow, workflow: reviews, with: {spec.md: design.md}}", `steps.check.with: "design.md" comes from design, which is not in depends_on`},
		{"private output", design + check + "  - {id: publish, type: command, depends_on: [check], requires: [check/tests.md], run: 'true'}", `steps.publish.requires: "check/tests.md" is not in the outputs of reviews (risk.md)`},
		{"duplicate", design + check + "  - {id: check, type: command, run: 'true'}", `steps.check: duplicate id`},
		{"folder", design + check + "  - {id: implement, type: command, produces: [check/x.md], run: 'true'}", `steps.implement.produces: "check/x.md" is in a folder reserved for the files of check`},
		{"inner dependency", design + check + "  - {id: publish, type: command, depends_on: [check.risk], run: 'true'}", `steps.publish.depends_on: "check.risk" is a step of an included workflow; depend on check`},
		{"node fields", "  - {id: check, type: workflow, workflow: reviews, read_only: true}", `steps.check.type: a workflow step has only id, type, depends_on, workflow, with, parallel and consolidate`},
		{"zero-value node field", "  - {id: check, type: workflow, workflow: reviews, read_only: false}", `steps.check.type: a workflow step has only id, type, depends_on, workflow, with, parallel and consolidate`},
		{"ordinary fields", "  - {id: plan, type: command, workflow: reviews, run: 'true'}", `steps.plan.type: workflow and with only apply to steps of type "workflow"`},
		{"empty workflow field", "  - {id: plan, type: command, workflow: '', run: 'true'}", `steps.plan.type: workflow and with only apply to steps of type "workflow"`},
		{"node inside group", design + "  - {id: task, for_each: design.md, depends_on: [design], steps: [{id: x, type: workflow, workflow: reviews}]}", `steps.x.type: a workflow cannot be included inside a group`},
		{"long item step name", design + "  - {id: assess, type: workflow, workflow: long-group, depends_on: [design], with: {tasks.json: design.md}}", "steps: assess." + long + " is a name of 97 characters; with included workflows the limit is 80"},
		{"long name", "  - {id: assess, type: workflow, workflow: long}", "steps: assess." + long + " is a name of 97 characters; with included workflows the limit is 80"},
		{"unknown type", "  - {id: tests, type: comand}", `steps.tests.type: must be "command", "agent" or "workflow", found "comand"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.nested("bad", "steps:\n"+tc.steps+"\n")
			p.nested("middle", "steps:\n  - {id: assess, type: workflow, workflow: bad}\n")
			p.nested("flow", "steps:\n  - {id: security, type: workflow, workflow: middle}\n")
			for name, message := range map[string]string{"bad": tc.err, "flow": ".haro/workflows/bad/workflow.yaml, included as security.assess: " + tc.err} {
				v := p.fails("invalid_workflow", "run", name, "--branch", "unused")
				want(t, "validation", get(v, "error.message"), "workflow "+name+": "+message)
			}
		})
	}
	for _, tc := range []struct{ declaration, err string }{
		{"outputs: [nope.md]", `outputs: no step produces "nope.md"`},
		{"outputs: [note.md]", `outputs: "note.md" is produced once for each item of task, so it cannot be an output`},
		{"inputs: [risk.md]", `inputs: "risk.md" is also produced by risk`},
		{"inputs: [more.md]", `inputs: no step uses "more.md"`},
		{"inputs: [spec.md, spec.md]", `inputs: "spec.md" is repeated`},
		{"outputs: [risk.md, risk.md]", `outputs: "risk.md" is repeated`},
		{"inputs: [result.json]", `inputs: "result.json" is reserved for Haro`},
	} {
		p.nested("bad", tc.declaration+`
steps:
  - {id: risk, type: command, produces: [risk.md, tasks.json], run: 'true'}
  - {id: task, for_each: tasks.json, depends_on: [risk], steps: [{id: item, type: command, produces: [note.md], run: 'true'}]}
`)
		want(t, "contract at depth", get(p.fails("invalid_workflow", "run", "flow"), "error.message"), "workflow flow: .haro/workflows/bad/workflow.yaml, included as security.assess: "+tc.err)
	}
	p.nested("bad", "steps:\n  - {id: again, type: workflow, workflow: bad}\n")
	for name, location := range map[string]string{"bad": "", "flow": ".haro/workflows/bad/workflow.yaml, included as security.assess: "} {
		want(t, "self cycle", get(p.fails("invalid_workflow", "run", name), "error.message"), "workflow "+name+": "+location+"steps.again.workflow: cycle: bad -> bad")
	}
	p.nested("a", "steps:\n  - {id: b, type: workflow, workflow: b}\n")
	p.nested("b", "steps:\n  - {id: c, type: workflow, workflow: c}\n")
	p.nested("c", "steps:\n  - {id: again, type: workflow, workflow: a}\n")
	v := p.fails("invalid_workflow", "run", "a")
	want(t, "cycle", get(v, "error.message"), "workflow a: .haro/workflows/c/workflow.yaml, included as b.c: steps.again.workflow: cycle: a -> b -> c -> a")
	p.nested("level40", "steps:\n  - {id: work, type: command, run: 'true'}\n")
	for i := 39; i >= 0; i-- {
		p.nested(fmt.Sprintf("level%d", i), fmt.Sprintf("steps:\n  - {id: a, type: workflow, workflow: level%d}\n  - {id: b, type: workflow, workflow: level%d}\n", i+1, i+1))
	}
	contains(t, "step limit", get(p.fails("invalid_workflow", "run", "level0"), "error.message"), "steps: with the included workflows there are 256; the limit is 200")
	want(t, "step limit at root", get(p.fails("invalid_workflow", "run", "level32"), "error.message"), "workflow level32: steps: with the included workflows there are 256; the limit is 200")
	want(t, "step limit at depth", get(p.fails("invalid_workflow", "run", "level30"), "error.message"), "workflow level30: .haro/workflows/level32/workflow.yaml, included as a.a: steps: with the included workflows there are 256; the limit is 200")
	want(t, "no execution", get(p.ok("status"), "executions"), "[]")
	want(t, "no branch", p.git("branch", "--list", "unused"), "")
}
