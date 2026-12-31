//go:build !windows

package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkflowDescribesConcurrentSteps(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: explore, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [notes.md]}
  - {id: audit, type: command, read_only: true, run: 'true'}
  - {id: implement, type: command, depends_on: [explore, audit], run: 'true'}
  - {id: check, type: workflow, workflow: reviews, depends_on: [implement], with: {spec.md: notes.md}}
  - {id: docs, type: command, depends_on: [implement], run: 'true'}
  - {id: summary, type: command, read_only: true, depends_on: [check], requires: [check/risk.md], run: 'true'}
`)
	p.write(".haro/workflows/flow/steps/review.md", "Review.")
	p.nested("reviews", `inputs: [spec.md]
outputs: [risk.md]
steps:
  - {id: risk, type: agent, read_only: true, agents: [{harness: claude}], instructions: risk.md, uses: [spec.md], produces: [risk.md]}
  - {id: tests, type: command, read_only: true, run: 'true'}
`)
	p.write(".haro/workflows/reviews/risk.md", "Review the risk.")
	view := p.ok("workflows", "describe", "flow")["at_the_same_time"]
	want(t, "concurrency", dump(view), dump(obj{
		"max_parallel": 2,
		"steps": []obj{
			{"step": "explore", "with": []string{"audit"}},
			{"step": "audit", "with": []string{"explore"}},
			{"step": "check.risk", "with": []string{"check.tests"}},
			{"step": "check.tests", "with": []string{"check.risk"}},
		},
		"alone":         []string{"docs"},
		"alone_because": "they do not have read_only: true. Add it only to a step that does not have to change code: its changes are discarded",
	}))
	p.write(".haro/config.yaml", "version: 1\nmax_parallel: 4\n")
	want(t, "configured limit", get(p.ok("workflows", "describe", "flow"), "at_the_same_time.max_parallel"), "4")
	p.nested("linear", `steps:
  - {id: a, type: command, read_only: true, run: 'true'}
  - {id: b, type: command, depends_on: [a], run: 'true'}
`)
	want(t, "linear workflow", get(p.ok("workflows", "describe", "linear"), "at_the_same_time"), "")
}

func TestWorkflowDescribesOrderingAcrossChildrenAndGroups(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: first, type: workflow, workflow: child}
  - {id: second, type: workflow, workflow: child}
`)
	p.nested("child", `steps:
  - {id: write, type: command, run: 'true'}
  - {id: a, type: command, read_only: true, depends_on: [write], run: 'true'}
  - {id: b, type: command, read_only: true, depends_on: [write], run: 'true'}
`)
	view := p.ok("workflows", "describe", "flow")["at_the_same_time"]
	want(t, "pairs within children", get(view, "steps"), "[map[step:first.a with:[first.b]] map[step:first.b with:[first.a]] map[step:second.a with:[second.b]] map[step:second.b with:[second.a]]]")
	p.nested("grouped", `steps:
  - {id: list, type: command, run: 'true', produces: [tasks.json]}
  - id: task
    for_each: tasks.json
    depends_on: [list]
    steps:
      - {id: check, type: command, read_only: true, run: 'true'}
  - {id: beside, type: command, read_only: true, depends_on: [list], run: 'true'}
  - {id: after, type: command, read_only: true, depends_on: [task, beside], run: 'true'}
`)
	view = p.ok("workflows", "describe", "grouped")["at_the_same_time"]
	want(t, "group members", get(view, "steps"), "[map[step:check with:[beside]] map[step:beside with:[check]]]")
	want(t, "no independent writer", get(view, "alone"), "")
}

func TestStepsNextSuggestsConcurrentStartsWithinLimit(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: check, type: workflow, workflow: checks}
  - {id: finish, type: command, depends_on: [check], run: 'true'}
`, "")
	p.nested("checks", `steps:
  - id: a
    type: command
    read_only: true
    run: |
      touch "$SYNC/a"
      for i in $(seq 200); do test -f "$SYNC/b" && exit 0; sleep 0.05; done
      exit 1
  - id: b
    type: command
    read_only: true
    run: |
      test -f "$SYNC/a" && touch "$SYNC/b"
  - {id: c, type: command, read_only: true, run: 'true'}
`)
	id, _, _ := p.start()
	next := func() string { return get(p.ok("steps", "next", id), "note") }
	want(t, "two starts", next(), "start these read-only steps together, each with --detach, and then wait for them: haro step wait "+id+" check.a check.b")
	want(t, "status", get(p.ok("status", id), "note"), "")
	p.begin(id, "check.a")
	waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a")) })
	want(t, "one free place", next(), "")
	p.begin(id, "check.b")
	for _, name := range []string{"check.a", "check.b"} {
		want(t, name, get(p.ok("step", "wait", id, name), "status"), "completed")
	}
	want(t, "one read-only step", next(), "")
	p.step("completed", id, "check.c")
	want(t, "one writing step", next(), "")
}

func TestReadOnlyCommandWarningOnRunAndWait(t *testing.T) {
	t.Parallel()
	const flow = `version: 1
steps:
  - {id: edit, type: command, read_only: true, run: 'echo changed > feature.txt'}
  - {id: check, type: command, read_only: true, depends_on: [edit], run: 'test -f feature.txt'}
`
	p := newProject(t, flow)
	id, wt, branch := p.start()
	patch := filepath.Join(p.run(id), "attempts", "edit", "1", "changes.patch")
	res := p.step("completed", id, "edit")
	want(t, "warning", get(res, "warning"), "edit changed files, and they are not in the branch because the step has read_only: feature.txt. They are saved in "+patch+". If they belong in the result, apply that patch on branch "+branch+" and commit it. To let the step change code, remove read_only from it in the workflow and start a new execution; this one keeps the workflow it started with. If they are only files left by tests or a build, there is nothing to do")
	contains(t, "patch", p.read(patch), "feature.txt")
	p.git("-C", wt, "apply", patch)
	p.git("-C", wt, "add", "feature.txt")
	p.git("-C", wt, "commit", "-qm", "Apply review patch")
	want(t, "next step sees the applied patch without a warning", get(p.step("completed", id, "check"), "warning"), "")
	contains(t, "manual commit", get(p.ok("status", id), "outside_commits"), "Apply review patch")

	id, _, _ = p.start()
	p.begin(id, "edit")
	res = p.ok("step", "wait", id, "edit")
	want(t, "detached command completed", get(res, "status"), "completed")
	contains(t, "detached warning", get(res, "warning"), "feature.txt", filepath.Join(p.run(id), "attempts", "edit", "1", "changes.patch"))
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(flow, "read_only: true, ", "", 1))
	p.ok("step", "reopen", id, "edit", "--feedback", "again")
	want(t, "reopened step has no old warning", get(p.ok("step", "wait", id, "edit"), "warning"), "")
	p.begin(id, "edit")
	res = p.ok("step", "wait", id, "edit")
	want(t, "reopened command completed", get(res, "status"), "completed")
	contains(t, "reopened step still discards changes", get(res, "warning"), filepath.Join(p.run(id), "attempts", "edit", "2", "changes.patch"))
}

func TestWaitWarnsAboutEveryEndedCommand(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: clean, type: command, read_only: true, run: 'true'}
  - {id: one, type: command, read_only: true, run: 'echo x > one.txt'}
  - {id: many, type: command, read_only: true, run: 'for i in $(seq 10 21); do echo x > "file$i.txt"; done'}
`)
	id, _, _ := p.start()
	for _, step := range []string{"clean", "one", "many"} {
		p.step("completed", id, step)
	}
	res := p.ok("step", "wait", id, "clean", "one", "many")
	want(t, "first step", get(res, "step"), "clean")
	lines := strings.Split(get(res, "warning"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d warnings: %q", len(lines), lines)
	}
	contains(t, "first warning", lines[0], "one changed files", "one.txt")
	contains(t, "second warning", lines[1], "many changed files", "file19.txt and 2 more")
	want(t, "only the named steps", get(p.ok("step", "wait", id, "one"), "warning"), lines[0])
	want(t, "nothing changed", get(p.ok("step", "wait", id, "clean"), "warning"), "")
	report := p.ok("report", id)
	want(t, "report without changes", get(report, "steps.0.warning"), "")
	want(t, "report of the first", get(report, "steps.1.warning"), lines[0])
	want(t, "report of the second", get(report, "steps.2.warning"), lines[1])
}
