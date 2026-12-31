//go:build !windows

package e2e

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const parallelIncludedFlow = `version: 1
steps:
  - {id: b, type: workflow, workflow: first, parallel: true}
  - {id: c, type: workflow, workflow: second, parallel: true}
  - {id: verify, type: command, depends_on: [b, c], run: 'test -f first && test -f second'}
`

func TestParallelIncludedWalk(t *testing.T) {
	t.Parallel()
	seeds := []int{0, 1, 2, 3, 4, 6}
	if value := os.Getenv("HARO_PARALLEL_INCLUDED_WALK_SEEDS"); value != "" {
		count, err := strconv.Atoi(value)
		if err != nil || count < 1 {
			t.Fatalf("invalid seed count %q", value)
		}
		seeds = make([]int, count)
		for i := range seeds {
			seeds[i] = i
		}
	}
	for _, seed := range seeds {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(uint64(seed), 71))
			skipFix := random.IntN(2) == 0
			reopenAt := seed % 5
			skipChild, editSolution := seed%7 == 6, random.IntN(3) == 0
			flow := parallelIncludedFlow
			if skipChild {
				flow = strings.Replace(flow, "test -f second", "test ! -f second", 1)
			}
			p, sync := newParallel(t, flow, "version: 1\nmax_parallel: 4\n")
			const implement = `steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: write.md}
`
			p.nested("first", implement+`  - {id: test, type: command, depends_on: [implement], run: 'test -f first && test ! -f broken-first'}
`)
			p.nested("second", implement+`  - {id: test, type: command, depends_on: [implement], run: 'test -f first && test -f second && test ! -f broken-second'}
  - {id: review, type: agent, agents: [{harness: claude}], read_only: true, instructions: write.md, depends_on: [test]}
  - {id: fix, type: agent, agents: [{harness: claude}], instructions: write.md, depends_on: [review]}
`)
			p.write(".haro/workflows/first/write.md", "FIRST INSTRUCTIONS")
			p.write(".haro/workflows/second/write.md", "SECOND INSTRUCTIONS")
			p.commit("Included workflows")
			p.agent("b.implement", "touch first broken-first; echo first > app.txt; touch \"$SYNC/first\"; while [ ! -f \"$SYNC/second\" ]; do sleep 0.05; done")
			second := "touch second; echo second > app.txt; touch \"$SYNC/second\"; while [ ! -f \"$SYNC/first\" ]; do sleep 0.05; done"
			if reopenAt == 1 {
				second += "; while [ ! -f \"$SYNC/release\" ]; do sleep 0.05; done"
			}
			p.agent("c.implement", second)
			id, _, branch := p.start()
			p.begin(id, "b.implement")
			p.begin(id, "c.implement")
			waitStepStatus(t, p, id, "b.implement", "awaiting_close")
			if reopenAt != 1 {
				waitStepStatus(t, p, id, "c.implement", "awaiting_close")
				p.fails("not_its_turn", "step", "complete", id, "c.implement")
			}
			p.ok("step", "complete", id, "b.implement")
			p.step("failed", id, "b.test")
			if reopenAt != 1 {
				p.fails("not_its_turn", "step", "complete", id, "c.implement")
			}
			p.ok("step", "reopen", id, "b.implement", "--cascade", "--feedback", "First test feedback")
			if reopenAt == 1 {
				want(t, "later writer still running", p.status(id, "c.implement"), "running")
				p.write(filepath.Join(sync, "release"), "")
				waitStepStatus(t, p, id, "c.implement", "awaiting_close")
			}
			p.agent("b.implement", "rm broken-first")
			p.closed(id, "b.implement")
			contains(t, "first writer feedback", p.prompt("b.implement"), "First test feedback")
			want(t, "later writer's file stays off the branch", p.git("ls-tree", branch, "second"), "")
			p.step("completed", id, "b.test")
			p.fails("join_conflict", "step", "complete", id, "c.implement")
			firstHistory := "haro(flow): b.implement\nharo(flow): b.implement"
			reopenFirstCheck := func() {
				p.ok("step", "reopen", id, "b.test", "--cascade", "--feedback", "recheck earlier child")
				p.step("completed", id, "b.test")
			}
			if reopenAt == 2 {
				if random.IntN(2) == 0 {
					p.ok("step", "reopen", id, "b.implement", "--cascade", "--feedback", "advance the earlier child")
					p.agent("b.implement", "echo also-first > first")
					p.closed(id, "b.implement")
					p.step("completed", id, "b.test")
					firstHistory += "\nharo(flow): b.implement"
					next := walkNext(p.ok("status", id), "retry")
					if len(next) < 5 {
						t.Fatalf("no conflict retry offered: %v", next)
					}
					want(t, "retry offered after branch moves", next[2]+" "+next[4], "complete c.implement")
					p.fails("join_conflict", next[1:]...)
				} else {
					reopenFirstCheck()
				}
				want(t, "later conflict retained", p.status(id, "c.implement"), "awaiting_close")
			}
			if skipChild {
				conflict := getStep(p.ok("status", id), "c.implement")
				folder := get(conflict, "worktree")
				p.write(filepath.Join(folder, "app.txt"), "user edit to skipped work\n")
				p.ok("step", "skip", id, "c.consolidate", "--reason", "leave second child out")
				for _, step := range []string{"c.implement", "c.consolidate", "c.test", "c.review", "c.fix"} {
					want(t, step, p.status(id, step), "skipped")
				}
				patches := walkPatches(t, p, id)
				contains(t, "writer draft kept", patches, "+second")
				contains(t, "user edit kept", patches, "+user edit to skipped work")
				p.step("completed", id, "verify")
				want(t, "only the earlier child joined", p.git("diff", "--name-only", "main", branch), "app.txt\nfirst")
				return
			}
			p.agent("c.consolidate", "printf 'first\nsecond\n' > app.txt; touch broken-second")
			p.step("awaiting_close", id, "c.consolidate")
			if reopenAt == 3 {
				p.ok("step", "reopen", id, "b.test", "--cascade", "--feedback", "check before accepting the resolution")
				p.fails("not_its_turn", "step", "complete", id, "c.consolidate")
				want(t, "next rechecks the earlier child", strings.Fields(get(p.ok("status", id), "next.0"))[4], "b.test")
				p.step("completed", id, "b.test")
			}
			expectedApp := "first\nsecond"
			if editSolution {
				folder := get(getStep(p.ok("status", id), "c.consolidate"), "worktree")
				p.write(filepath.Join(folder, "manual.txt"), "user contribution\n")
				p.ok("step", "complete", id, "c.consolidate", "--accept-changes")
				want(t, "user contribution reached branch", p.git("show", branch+":manual.txt"), "user contribution")
			} else {
				p.ok("step", "complete", id, "c.consolidate")
			}
			if reopenAt == 4 {
				reopenFirstCheck()
				want(t, "later join retained", p.status(id, "c.implement"), "completed")
			}
			p.step("failed", id, "c.test")
			p.agent("c.consolidate", "rm broken-second")
			p.agent("c.fix", "test -f first && test -f second && touch fixed")
			var actions []string
			for turn := range 12 {
				status := p.ok("status", id)
				if get(status, "status") == "completed" {
					want(t, "merged work", p.git("show", branch+":app.txt"), expectedApp)
					history := firstHistory + "\nharo(flow): c.implement\nharo(flow): c.consolidate"
					if !skipFix {
						history += "\nharo(flow): c.fix"
					}
					want(t, "joins in order", p.git("log", "--reverse", "--format=%s", "main.."+branch), history)
					report := getStep(p.ok("report", id), "c.implement")
					want(t, "consolidation author", get(report, "joined_by"), "c.consolidate")
					if editSolution {
						want(t, "manual author", get(report, "joined"), "by_hand")
					}
					return
				}
				args := walkNext(status, "Second-test-feedback")
				actions = append(actions, strings.Join(args, " "))
				if len(args) < 5 || args[1] != "step" {
					t.Fatalf("turn %d has no actionable next: %s", turn, dump(status))
				}
				if turn == 0 {
					want(t, "offered repair", args[4], "c.consolidate")
				}
				if skipFix && args[2] == "run" && args[4] == "c.fix" {
					p.ok("step", "skip", id, "c.fix", "--reason", "optional")
					continue
				}
				p.ok(slices.DeleteFunc(args[1:], func(arg string) bool { return arg == "--detach" })...)
				if args[2] == "run" && args[4] == "c.consolidate" {
					contains(t, "repair feedback", p.prompt("c.consolidate"), "Second-test-feedback")
				}
			}
			t.Fatalf("execution did not finish after %v: %s", actions, dump(p.ok("status", id)))
		})
	}
}

func TestParallelIncludedWithListsAndNestedWorkflow(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, parallelIncludedFlow, "version: 1\nmax_parallel: 4\n")
	const list = `steps:
  - id: list
    type: agent
    agents: [{harness: claude}]
    instructions: write.md
    produces: [items.json]
  - id: task
    depends_on: [list]
    for_each: items.json
    steps:
      - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
      - {id: test, type: command, depends_on: [write], run: 'test -f app.txt'}
`
	p.nested("first", list)
	p.nested("second", strings.Replace(list, "    steps:", "    parallel: true\n    steps:", 1)+`  - {id: nested, type: workflow, workflow: nested, depends_on: [task]}
  - {id: early, type: workflow, workflow: nested, parallel: true, depends_on: [nested]}
  - {id: late, type: workflow, workflow: nested, parallel: true, depends_on: [nested]}
`)
	p.nested("nested", `steps:
  - {id: write_extra, type: agent, agents: [{harness: claude}], instructions: write.md}
`)
	for _, child := range []string{"first", "second", "nested"} {
		p.write(".haro/workflows/"+child+"/write.md", "Write the work.")
	}
	p.commit("Included lists")
	p.agent("b.list", `mkdir -p .haro/artifacts/b; printf '%s' '`+items("t1", "t2")+`' > .haro/artifacts/b/items.json`)
	p.agent("c.list", `mkdir -p .haro/artifacts/c; printf '%s' '`+items("t1", "t2")+`' > .haro/artifacts/c/items.json`)
	p.agent("b.write@t1", "touch first ordered-1; echo ordered > app.txt")
	p.agent("b.write@t2", "test -f ordered-1 || exit 3; touch ordered-2")
	p.agent("c.write@t1", "touch second parallel-1")
	p.agent("c.write@t2", "test ! -f parallel-1 || exit 3; touch parallel-2")
	p.agent("c.nested.write_extra", "test -f ordered-2 && test -f parallel-1 && test -f parallel-2 || exit 3; touch extra")
	p.agent("c.early.write_extra", "touch early")
	p.agent("c.late.write_extra", "test ! -f early || exit 3; touch late")
	id, main, branch := p.start()
	p.step("awaiting_close", id, "c.list")
	p.fails("not_its_turn", "step", "complete", id, "c.list")
	p.closed(id, "b.list")
	p.fails("dependencies_pending", "step", "run", id, "b.write@t2")
	p.step("awaiting_close", id, "b.write@t1")
	p.outsideCommit(main, "app.txt", "outside")
	p.fails("join_conflict", "step", "complete", id, "b.write@t1")
	p.agent("b.consolidate_task@t1", "printf 'ordered\noutside\n' > app.txt")
	p.closed(id, "b.consolidate_task@t1")
	p.step("completed", id, "b.test@t1")
	p.step("awaiting_close", id, "b.write@t2")
	p.ok("step", "reopen", id, "b.write@t1", "--cascade", "--feedback", "ordered list retry")
	p.ok("step", "complete", id, "b.write@t2")
	p.agent("b.write@t1", "touch first ordered-1")
	p.closed(id, "b.write@t1")
	p.step("completed", id, "b.test@t1")
	p.step("completed", id, "b.test@t2")
	p.ok("step", "complete", id, "c.list")
	p.step("awaiting_close", id, "c.write@t2")
	p.closed(id, "c.write@t1")
	p.fails("not_its_turn", "step", "complete", id, "c.write@t2")
	p.step("completed", id, "c.test@t1")
	p.ok("step", "complete", id, "c.write@t2")
	p.step("completed", id, "c.test@t2")
	p.closed(id, "c.nested.write_extra")
	p.step("awaiting_close", id, "c.late.write_extra")
	p.fails("not_its_turn", "step", "complete", id, "c.late.write_extra")
	p.closed(id, "c.early.write_extra")
	p.ok("step", "complete", id, "c.late.write_extra")
	p.step("completed", id, "verify")
	want(t, "all included work joined", p.git("diff", "--name-only", "main", branch), "app.txt\nearly\nextra\nfirst\nlate\nordered-1\nordered-2\nparallel-1\nparallel-2\nsecond")
}

func TestParallelIncludedConsolidationPolicyAndInputs(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"ask", "author", "{agents: [{harness: claude}], instructions: steps/verify.md}"} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, `version: 1
steps:
  - {id: plan, type: command, produces: [api.md, web.md], run: 'echo API > "$HARO_ARTIFACTS/api.md"; echo WEB > "$HARO_ARTIFACTS/web.md"'}
  - {id: b, type: workflow, workflow: build, parallel: true, depends_on: [plan], with: {spec.md: api.md}}
  - {id: c, type: workflow, workflow: build, parallel: true, depends_on: [plan], with: {spec.md: web.md}, consolidate: `+policy+`}
`)
			p.nested("build", `inputs: [spec.md]
steps:
  - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md, requires: [spec.md]}
  - {id: test, type: command, depends_on: [write], run: 'test -s app.txt'}
`)
			p.write(".haro/workflows/build/write.md", "Read your specification and edit app.txt.")
			p.commit("Workflow specs")
			p.agent("b.write", "echo API > app.txt")
			p.agent("c.write", "echo WEB > app.txt")
			p.agent("c.consolidate", "printf 'API\nWEB\n' > app.txt")
			id, _, branch := p.start()
			p.step("completed", id, "plan")
			written := p.step("awaiting_close", id, "c.write")
			p.closed(id, "b.write")
			p.step("completed", id, "b.test")
			p.fails("join_conflict", "step", "complete", id, "c.write")
			if policy == "ask" {
				p.fails("attempts_used", "step", "run", id, "c.consolidate")
				p.ok("step", "allow", id, "c.consolidate")
			}
			resolved := p.step("awaiting_close", id, "c.consolidate")
			prompt := p.prompt("c.consolidate")
			for _, text := range []string{"Included workflow build, as b.", "Included workflow build, as c.", "Read your specification and edit app.txt.", "Input b/spec.md", "Input c/spec.md"} {
				contains(t, "consolidation context", prompt, text)
			}
			if policy == "author" {
				want(t, "included writer session", get(resolved, "attempts.0.session_id"), get(written, "attempts.0.session_id"))
				want(t, "no warning", get(resolved, "attempts.0.warning"), "")
				contains(t, "author context", prompt, "You wrote c.write in this session")
				contains(t, "resume flag", p.args("02-claude-c.consolidate"), "--resume\nc-1\n")
			} else if policy != "ask" {
				contains(t, "configured instructions in including workflow", prompt, "INSTRUCTIONS-verify")
			}
			folder := get(getStep(p.ok("status", id), "c.consolidate"), "worktree")
			want(t, "first saved input", p.read(filepath.Join(folder, ".haro/artifacts/c/_consolidate/b.write-1-input-1-spec.md")), "API\n")
			want(t, "second saved input", p.read(filepath.Join(folder, ".haro/artifacts/c/_consolidate/c.write-input-1-spec.md")), "WEB\n")
			p.ok("step", "complete", id, "c.consolidate")
			p.step("completed", id, "c.test")
			want(t, "both specifications joined", p.git("show", branch+":app.txt"), "API\nWEB")
		})
	}
}
