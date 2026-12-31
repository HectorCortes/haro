//go:build !windows

package e2e

import (
	"path/filepath"
	"strings"
	"testing"
)

const includedWriter = `steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: write.md}
`

func includedProject(t *testing.T, flow, first, second string) *proj {
	t.Helper()
	return newProjectConfigured(t, flow, haroBin, func(p *proj) {
		p.nested("first", first)
		p.nested("second", second)
		for _, child := range []string{"first", "second"} {
			p.write(".haro/workflows/"+child+"/write.md", "Implement the change.")
		}
	})
}

func TestParallelIncludedListCommandsWait(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ordered", "parallel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			child := `steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: write.md, read_only: true, produces: [items.json]}
  - id: task
    for_each: items.json
    depends_on: [list]
    steps:
      - {id: prepare, type: command, run: 'test -f first && touch second'}
      - {id: scan, type: agent, agents: [{harness: claude}], instructions: write.md, read_only: true}
      - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
`
			if mode == "parallel" {
				child = strings.Replace(child, "    steps:", "    parallel: true\n    steps:", 1)
			}
			p := includedProject(t, parallelIncludedFlow, includedWriter, child)
			p.agent("b.implement", "touch first; echo first > app.txt")
			p.agent("c.list", `printf '%s' '`+items("t1")+`' > .haro/artifacts/c/items.json`)
			p.agent("c.write@t1", "echo second > app.txt")
			id, _, branch := p.start()
			p.closed(id, "c.list")
			assertBlocked := func(step string) {
				t.Helper()
				status := p.ok("status", id)
				if offers(status, step) {
					t.Errorf("next offers %s while b.implement is pending", step)
				}
				p.fails("dependencies_pending", "step", "run", id, step)
			}
			assertBlocked("c.prepare@t1")
			p.closed(id, "c.scan@t1")
			p.step("awaiting_close", id, "c.write@t1")
			p.closed(id, "b.implement")
			p.fails("join_conflict", "step", "complete", id, "c.write@t1")
			p.ok("step", "reopen", id, "b.implement", "--feedback", "recheck the first child")
			assertBlocked("c.prepare@t1")
			consolidator := "c.consolidate_task@t1"
			if mode == "parallel" {
				consolidator = "c.consolidate@t1"
			}
			status := p.ok("status", id)
			if offers(status, consolidator) {
				t.Errorf("next offers %s after b.implement was reopened", consolidator)
			}
			p.fails("dependencies_pending", "step", "run", id, consolidator)
			p.agent("b.implement", "test -f first")
			p.closed(id, "b.implement")
			p.agent(consolidator, "printf 'first\nsecond\n' > app.txt")
			p.closed(id, consolidator)
			p.step("completed", id, "c.prepare@t1")
			p.step("completed", id, "verify")
			want(t, "consolidated work", p.git("show", branch+":app.txt"), "first\nsecond")
		})
	}
}

func TestParallelIncludedDoctorConsolidationAgents(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(parallelIncludedFlow, "workflow: second, parallel: true}", "workflow: second, parallel: true, consolidate: {agents: [{harness: unknown-agent}]}}", 1)
	p := includedProject(t, flow, includedWriter, includedWriter)
	p.nested("outer", "steps:\n  - {id: check, type: workflow, workflow: flow}\n")
	report, _ := p.haro("doctor")
	check := doctorCheck(t, report, "workflows", "flow", "error")
	contains(t, "unknown agent", get(check, "found"), "unknown-agent")
	contains(t, "including workflow path", get(check, "do"), ".haro/workflows/flow")

	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(flow, "unknown-agent", "opencode", 1))
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude: {}\n  opencode: {binary: ./missing/opencode}\n")
	report, _ = p.haro("doctor")
	check = doctorCheck(t, report, "steps", "flow", "error")
	contains(t, "generated consolidator", get(check, "found"), "c.consolidate: none of its agents can be used (opencode)")
	for _, item := range report["checks"].([]any) {
		if get(item, "check") == "steps" && get(item, "name") == "outer" {
			t.Fatalf("duplicate step diagnostic: %v", item)
		}
	}
}

func TestParallelIncludedSkipRequiresAnotherClosedWriter(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"c.implement", "c.optional"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			second := includedWriter + "  - {id: test, type: command, depends_on: [implement], run: 'test -f fixed'}\n"
			if target == "c.optional" {
				second += "  - {id: optional, type: agent, agents: [{harness: claude}], instructions: write.md, depends_on: [test]}\n"
			}
			p := includedProject(t, parallelIncludedFlow, includedWriter, second)
			p.agent("b.implement", "touch first")
			p.agent("c.implement", "touch second")
			id, _, branch := p.start()
			p.closed(id, "b.implement")
			p.closed(id, "c.implement")
			p.step("failed", id, "c.test")
			p.ok("step", "reopen", id, "c.implement", "--cascade", "--feedback", "add the missing fix")

			refusal := p.fails("invalid_state", "step", "skip", id, target, "--reason", "omit writer")
			want(t, "joined work cannot be left out", get(refusal, "error.message"),
				"included workflow c already has a commit on the branch; run "+target+" so its work is checked")
			want(t, "joined work remains", p.git("diff", "--name-only", "main", branch), "first\nsecond")
			want(t, "reopened writer remains pending", p.status(id, "c.implement"), "pending")
			p.agent("c.implement", "test -f second && touch fixed")
			p.closed(id, "c.implement")
			contains(t, "reopen feedback survives", p.prompt("c.implement"), "add the missing fix")
			p.step("completed", id, "c.test")
		})
	}
}

func TestParallelIncludedSkipKeepsAnotherWritersSolution(t *testing.T) {
	t.Parallel()
	second := includedWriter + `  - {id: change, type: agent, agents: [{harness: claude}], instructions: write.md, depends_on: [implement]}
  - {id: optional, type: agent, agents: [{harness: claude}], instructions: write.md, depends_on: [implement]}
`
	p := includedProject(t, parallelIncludedFlow, includedWriter, second)
	p.agent("b.implement", "touch first")
	p.agent("c.implement", "touch second")
	p.agent("c.change", "echo change > app.txt")
	p.agent("c.consolidate", "printf 'outside\nchange\n' > app.txt")
	id, main, branch := p.start()
	p.closed(id, "b.implement")
	p.closed(id, "c.implement")
	p.step("awaiting_close", id, "c.change")
	p.outsideCommit(main, "app.txt", "outside")
	conflict := p.fails("join_conflict", "step", "complete", id, "c.change")
	p.step("awaiting_close", id, "c.consolidate")
	p.ok("step", "skip", id, "c.optional", "--reason", "optional writer")
	want(t, "solution still awaits acceptance", p.status(id, "c.consolidate"), "awaiting_close")
	want(t, "solution still on disk", p.read(filepath.Join(get(conflict, "error.details.worktree"), "app.txt")), "outside\nchange\n")
	p.ok("step", "complete", id, "c.consolidate")
	p.step("completed", id, "verify")
	want(t, "solution joined unchanged", p.git("show", branch+":app.txt"), "outside\nchange")
}

func TestParallelIncludedCancelApproveAndRecoverJoin(t *testing.T) {
	t.Parallel()
	p := includedProject(t, parallelIncludedFlow, includedWriter, includedWriter)
	p.agent("b.implement", `touch first "$FAKE/b-ready"; while [ ! -f "$FAKE/release" ]; do sleep 0.05; done`)
	p.agent("c.implement", `echo draft > second; touch "$FAKE/c-ready"; exec sleep 60`)
	id, _, branch := p.start()
	t.Cleanup(func() { _, _ = p.cmd("cancel", id).CombinedOutput() })
	p.begin(id, "b.implement")
	p.begin(id, "c.implement")
	for _, step := range []string{"b-ready", "c-ready"} {
		waitFor(t, step, func() bool { return isThere(filepath.Join(p.fake, step)) })
	}
	p.ok("step", "cancel", id, "c.implement")
	want(t, "earlier writer keeps running", p.status(id, "b.implement"), "running")
	want(t, "cancelled writer stopped", p.status(id, "c.implement"), "failed")
	outside := p.folder("outside")
	p.agent("c.implement", `test "$(cat second)" = draft || exit 3
DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
	p.step("awaiting_approval", id, "c.implement")
	p.ok("step", "allow", id, "c.implement", "--path", outside)
	p.agent("c.implement", `test "$(cat second)" = draft || exit 3; echo approved >> second`)
	p.step("awaiting_close", id, "c.implement")
	p.fails("not_its_turn", "step", "complete", id, "c.implement")
	p.write(filepath.Join(p.fake, "release"), "")
	waitStepStatus(t, p, id, "b.implement", "awaiting_close")
	p.ok("step", "complete", id, "b.implement")

	folder := get(getStep(p.ok("status", id), "c.implement"), "worktree")
	interruptPart(t, p, []string{"step", "complete", id, "c.implement"}, "cherry-pick --no-commit",
		"if test \"$status\" = 0; then kill -KILL \"$PPID\"; fi")
	if !isThere(filepath.Join(p.run(id), "steps", "c.implement.join")) {
		t.Fatal("interrupted join did not leave its journal")
	}
	want(t, "interrupted join restored for retry", p.status(id, "c.implement"), "awaiting_close")
	want(t, "draft and approved changes survive", p.read(filepath.Join(folder, "second")), "draft\napproved\n")
	want(t, "interrupted join kept earlier branch work", p.git("diff", "--name-only", "main", branch), "first")
	p.ok("step", "complete", id, "c.implement")
	p.step("completed", id, "verify")
	want(t, "recovered part joins once", p.git("log", "--reverse", "--format=%s", "main.."+branch),
		"haro(flow): b.implement\nharo(flow): c.implement")
}

func TestParallelIncludedCompareAndStandalone(t *testing.T) {
	t.Parallel()
	p := includedProject(t, parallelIncludedFlow, includedWriter, includedWriter+`  - {id: test, type: command, depends_on: [implement], run: 'test -f second'}
`)
	p.nested("standalone", `steps:
  - {id: consolidate, type: agent, agents: [{harness: claude}], instructions: write.md}
`)
	p.nested("serial", "steps:\n  - {id: child, type: workflow, workflow: standalone}\n")
	p.write(".haro/workflows/standalone/write.md", "Run the user-defined step.")
	p.commit("Standalone workflow")
	p.agent("b.implement", "touch first")
	p.agent("c.implement", "touch second")
	id, _, branch := p.start()
	p.closed(id, "b.implement")
	p.closed(id, "c.implement")
	want(t, "clean join needs no consolidator", p.status(id, "c.consolidate"), "skipped")
	p.step("completed", id, "c.test")
	head := p.git("rev-parse", branch)
	refusal := p.fails("invalid_argument", "compare", id, "c.consolidate", "--agent", "claude m1", "--agent", "claude m2")
	contains(t, "consolidation cannot be compared", get(refusal, "error.message"), "solves conflicts and cannot be compared")
	plan := p.ok("compare", id, "c.implement", "--agent", "claude m1", "--agent", "claude m2")
	want(t, "check retained", get(plan, "comparison.checks.0"), "c.test")
	cmp := get(plan, "execution_id")
	for _, candidate := range []string{"a", "b"} {
		p.agent("c.implement@"+candidate, "touch second")
		p.closed(cmp, "c.implement@"+candidate)
		p.step("completed", cmp, "c.test@"+candidate)
	}
	want(t, "comparison leaves the branch", p.git("rev-parse", branch), head)

	serial := p.ok("workflows", "describe", "serial")
	want(t, "ordinary inclusion retains the user's step", get(serial, "steps.0.id"), "child.consolidate")
	want(t, "ordinary inclusion has no generated steps", get(serial, "steps.1.id"), "")
	alone := get(p.ok("run", "standalone"), "execution_id")
	p.agent("consolidate", "touch standalone")
	p.closed(alone, "consolidate")
	status := p.ok("status", alone)
	want(t, "standalone workflow completes", get(status, "status"), "completed")
	want(t, "ordinary step has no consolidation state", get(getStep(status, "consolidate"), "consolidation"), "")
}

func TestParallelIncludedRefusesSubmodules(t *testing.T) {
	t.Parallel()
	p := includedProject(t, parallelIncludedFlow, includedWriter, includedWriter)
	base := p.git("rev-parse", "HEAD")
	p.git("update-index", "--add", "--cacheinfo", "160000,"+base+",lib/nested")
	p.git("commit", "-m", "add gitlink")
	branches := p.git("branch", "--list")
	worktrees := p.git("worktree", "list", "--porcelain")
	const advice = `this project has git submodules, and included workflows cannot be written at the same time with them yet: remove "parallel: true" from b, c`
	start := p.fails("invalid_state", "run", "flow")
	want(t, "start refusal", get(start, "error.message"), advice)
	want(t, "no branch created", p.git("branch", "--list"), branches)
	want(t, "no worktree created", p.git("worktree", "list", "--porcelain"), worktrees)
	contains(t, "describe warning", get(p.ok("workflows", "describe", "flow"), "warnings"), advice)
	check := doctorCheck(t, p.ok("doctor"), "parallel", "flow", "warning")
	want(t, "doctor warning", get(check, "found"), advice)

	id, _, branch := p.start("--base", base)
	p.agent("b.implement", "touch first")
	p.step("awaiting_close", id, "b.implement")
	folder := get(getStep(p.ok("status", id), "b.implement"), "worktree")
	p.git("-C", folder, "update-index", "--add", "--cacheinfo", "160000,"+base+",lib/nested")
	close := p.fails("invalid_state", "step", "complete", id, "b.implement")
	want(t, "join refusal", get(close, "error.message"), advice)
	want(t, "refused join keeps the branch tip", p.git("rev-parse", branch), base)
	contains(t, "staged gitlink is preserved", p.git("-C", folder, "ls-files", "--stage"), "160000 "+base+" 0\tlib/nested")
}
