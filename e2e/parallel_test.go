//go:build !windows

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	syncpkg "sync"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/lock"
)

func newParallel(t *testing.T, flow, config string) (*proj, string) {
	t.Helper()
	p := newProject(t, flow)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.write(".haro/workflows/flow/steps/fix.md", "FIX")
	if config != "" {
		p.write(".haro/config.yaml", config)
	}
	p.commit("parallel setup")
	sync := p.folder("sync")
	p.env = append(p.env, "SYNC="+sync)
	return p, sync
}

func (p *proj) begin(id, step string) { p.t.Helper(); p.ok("step", "run", id, step, "--detach") }

// patience is how long a test waits for something that must happen. It only
// costs time when a test fails, and the macOS runners of CI can be very slow.
const patience = 2 * time.Minute

func waitStepStatus(t *testing.T, p *proj, id, step, wantStatus string) {
	t.Helper()
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if p.status(id, step) == wantStatus {
			return
		}
	}
	t.Fatalf("%s did not reach %s; it is %s", step, wantStatus, p.status(id, step))
}

func TestParallelReviewsRunAtTheSameTime(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "")
	for _, s := range []string{"a", "b"} {
		other := "b"
		if s == "b" {
			other = "a"
		}
		p.agent(s, `touch "$SYNC/`+s+`"
i=0; while [ ! -f "$SYNC/`+other+`" ] && [ $i -lt 200 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/`+other+`" || exit 3
echo `+strings.ToUpper(s)+` > .haro/artifacts/`+s+`.md`)
	}
	id, _, _ := p.start()
	want(t, "ready", get(p.ok("status", id), "ready"), "[a b]")
	p.begin(id, "a")
	p.begin(id, "b")
	p.ok("step", "wait", id, "a", "--timeout", "30")
	p.ok("step", "wait", id, "b", "--timeout", "30")
	want(t, "a", p.status(id, "a"), "awaiting_close")
	want(t, "b", p.status(id, "b"), "awaiting_close")
	p.ok("step", "complete", id, "a")
	p.ok("step", "complete", id, "b")
}

func TestParallelFailureApprovalAndThird(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
  - {id: c, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [c.md]}
`, "version: 1\nmax_parallel: 3\n")
	ext := p.folder("ext")
	p.agent("a", `FAIL=no`)
	p.agent("b", `touch "$SYNC/b-start"
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.agent("c", `touch "$SYNC/c-start"
i=0; while [ ! -f "$SYNC/go" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/go" || exit 3
echo C > .haro/artifacts/c.md`)
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	p.begin(id, "c")
	waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
	waitFor(t, "c started", func() bool { return isThere(filepath.Join(sync, "c-start")) })
	waitStepStatus(t, p, id, "a", "failed")
	want(t, "b approval", p.status(id, "b"), "awaiting_approval")
	want(t, "c still running", p.status(id, "c"), "running")
	want(t, "approval does not count as a concurrent start", get(p.ok("steps", "next", id), "note"), "")
	p.ok("step", "allow", id, "b")
	p.agent("b", `touch "$SYNC/go"; echo B > .haro/artifacts/b.md`)
	p.begin(id, "b")
	waitStepStatus(t, p, id, "b", "awaiting_close")
	waitStepStatus(t, p, id, "c", "awaiting_close")
	want(t, "a", p.status(id, "a"), "failed")
	p.ok("step", "complete", id, "b")
	p.ok("step", "complete", id, "c")
}

func TestParallelCancelOneLeavesTheOtherRunning(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "version: 1\nmax_parallel: 2\n")
	p.agent("a", `touch "$SYNC/a-start"; sleep 60`)
	p.agent("b", `touch "$SYNC/b-start"
i=0; while [ ! -f "$SYNC/go" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/go" || exit 3
echo B > .haro/artifacts/b.md`)
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
	waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
	v := p.ok("step", "cancel", id, "a")
	want(t, "cancelled", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed cancelled")
	want(t, "other still running", p.status(id, "b"), "running")
	if err := os.WriteFile(filepath.Join(sync, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitStepStatus(t, p, id, "b", "awaiting_close")
	p.ok("step", "complete", id, "b")
}

func TestParallelCancelOneDuringSetup(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: command, read_only: true, run: "echo a"}
  - {id: b, type: command, read_only: true, run: "echo b"}
`, `version: 1
max_parallel: 2
worktree:
  setup: ['step=$(echo "$HARO_ATTEMPT" | cut -d/ -f2); touch "$SYNC/setup-$step"; i=0; while [ ! -f "$SYNC/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done']
`)
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	waitFor(t, "a setup", func() bool { return isThere(filepath.Join(sync, "setup-a")) })
	waitFor(t, "b setup", func() bool { return isThere(filepath.Join(sync, "setup-b")) })
	v := p.ok("step", "cancel", id, "a")
	want(t, "a cancelled", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed cancelled")
	want(t, "b still running", p.status(id, "b"), "running")
	if err := os.WriteFile(filepath.Join(sync, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitStepStatus(t, p, id, "b", "completed")
}

func TestParallelCancelStopsAllAndListsUsage(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "version: 1\nmax_parallel: 2\nshow_usage: true\n")
	const report = `trap 'echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true$USED}"; exit 0' INT; `
	for _, s := range []string{"a", "b"} {
		p.agent(s, report+`touch "$SYNC/`+s+`-start"; sleep 60 & wait`)
	}
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
	waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
	v := p.ok("cancel", id)
	want(t, "cancelled", get(v, "status"), "cancelled")
	want(t, "a", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed cancelled")
	want(t, "b", get(v, "steps.1.status")+" "+get(v, "steps.1.reason"), "failed cancelled")
	contains(t, "usage", dump(v["usage"]), `"id": "a"`, `"id": "b"`)
	p.ok("resume", id)
	for _, s := range []string{"a", "b"} {
		p.agent(s, `echo `+s+` > .haro/artifacts/`+s+`.md`)
		p.step("awaiting_close", id, s)
		p.ok("step", "complete", id, s)
	}
}

func TestParallelInterruptAndKillOnlyTheNamedStep(t *testing.T) {
	t.Parallel()
	flow := `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`
	t.Run("signal", func(t *testing.T) {
		t.Parallel()
		p, sync := newParallel(t, flow, "version: 1\nmax_parallel: 2\n")
		p.agent("b", `touch "$SYNC/b-start"
i=0; while [ ! -f "$SYNC/go" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/go" || exit 3
echo B > .haro/artifacts/b.md`)
		const report = `trap 'echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true$USED}"; exit 0' INT; `
		p.agent("a", report+`touch "$SYNC/a-start"; sleep 60 & wait`)
		id, _, _ := p.start()
		p.begin(id, "b")
		waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
		cmd := p.cmd("step", "run", id, "a")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		v := p.ok("status", id)
		want(t, "a", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed interrupted")
		want(t, "b", get(v, "steps.1.status"), "running")
		u := p.ok("usage", id)
		want(t, "a usage", get(u, "steps.0.cost_usd"), "0.5")
		if err := os.WriteFile(filepath.Join(sync, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitStepStatus(t, p, id, "b", "awaiting_close")
	})
	t.Run("kill", func(t *testing.T) {
		t.Parallel()
		p, sync := newParallel(t, flow, "version: 1\nmax_parallel: 2\n")
		p.agent("b", `touch "$SYNC/b-start"
i=0; while [ ! -f "$SYNC/go" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/go" || exit 3
echo B > .haro/artifacts/b.md`)
		p.agent("a", oneTurn+`; touch "$SYNC/a-start"; sleep 60`)
		id, _, _ := p.start()
		p.begin(id, "b")
		waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
		cmd := p.cmd("step", "run", id, "a", "--harness", "opencode")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		v := p.ok("status", id)
		want(t, "a", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed interrupted")
		want(t, "b", get(v, "steps.1.status"), "running")
		u := p.ok("usage", id)
		want(t, "a usage", get(u, "steps.0.cost_usd"), "0.04")
		if err := os.WriteFile(filepath.Join(sync, "go"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitStepStatus(t, p, id, "b", "awaiting_close")
	})
}

func TestParallelWritingAndReopenWaitForRunningSteps(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: base, type: command, run: "echo base"}
  - {id: review, type: agent, read_only: true, depends_on: [base], agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: implement, type: agent, depends_on: [base], agents: [{harness: claude}], instructions: steps/fix.md}
`, "version: 1\nmax_parallel: 2\n")
	p.agent("review", `touch "$SYNC/review-start"
i=0; while [ ! -f "$SYNC/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
echo R > .haro/artifacts/review.md`)
	p.agent("implement", `echo I > implement.txt`)
	id, _, _ := p.start()
	p.step("completed", id, "base")
	p.begin(id, "review")
	waitFor(t, "review started", func() bool { return isThere(filepath.Join(sync, "review-start")) })
	p.fails("steps_running", "step", "run", id, "implement")
	p.fails("steps_running", "step", "reopen", id, "base", "--feedback", "x", "--cascade")
	p.fails("steps_running", "step", "reopen", id, "review", "--feedback", "x")
	want(t, "base unchanged", p.status(id, "base"), "completed")
	want(t, "review unchanged", p.status(id, "review"), "running")
	p.ok("step", "cancel", id, "review")
	p.ok("step", "reopen", id, "base", "--feedback", "x", "--cascade")
	p.step("completed", id, "base")
	p.step("awaiting_close", id, "implement")
}

func TestParallelMaxParallel(t *testing.T) {
	t.Parallel()
	flow := `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
  - {id: c, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [c.md]}
`
	t.Run("default", func(t *testing.T) {
		t.Parallel()
		p, sync := newParallel(t, flow, "")
		for _, s := range []string{"a", "b"} {
			p.agent(s, `touch "$SYNC/`+s+`-start"
i=0; while [ ! -f "$SYNC/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
echo `+s+` > .haro/artifacts/`+s+`.md`)
		}
		p.agent("c", `echo C > .haro/artifacts/c.md`)
		id, _, _ := p.start()
		p.begin(id, "a")
		p.begin(id, "b")
		waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
		waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
		v := p.fails("too_many_running", "step", "run", id, "c")
		contains(t, "running steps", dump(v), `"a"`, `"b"`)
		st := p.ok("status", id)
		contains(t, "ready is not limited", dump(st["ready"]), `"c"`)
		if strings.Contains(dump(st["next"]), `step run `+id+` c`) {
			t.Fatalf("next offers over the limit: %s", dump(st["next"]))
		}
		if err := os.WriteFile(filepath.Join(sync, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitStepStatus(t, p, id, "a", "awaiting_close")
		waitStepStatus(t, p, id, "b", "awaiting_close")
		next := dump(p.ok("status", id)["next"])
		contains(t, "next when a place is free", next, `haro step run `+id+` c --detach`)
	})
	t.Run("one", func(t *testing.T) {
		t.Parallel()
		p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "version: 1\nmax_parallel: 1\n")
		p.agent("a", `touch "$SYNC/a-start"
i=0; while [ ! -f "$SYNC/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
echo A > .haro/artifacts/a.md`)
		p.agent("b", `echo B > .haro/artifacts/b.md`)
		id, _, _ := p.start()
		p.begin(id, "a")
		waitFor(t, "a started", func() bool { return isThere(filepath.Join(sync, "a-start")) })
		p.fails("too_many_running", "step", "run", id, "b")
		if strings.Contains(dump(p.ok("status", id)["next"]), `step run `+id+` b`) {
			t.Fatal("next offers b while a runs at limit 1")
		}
		if err := os.WriteFile(filepath.Join(sync, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		waitStepStatus(t, p, id, "a", "awaiting_close")
		next := dump(p.ok("status", id)["next"])
		contains(t, "next when a place is free", next, `haro step run `+id+` b --detach`)
	})
	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"0", "-1"} {
			p, _ := newParallel(t, flow, "version: 1\nmax_parallel: "+value+"\n")
			contains(t, "message", dump(p.fails("invalid_config", "status")), "max_parallel")
		}
	})
}

func TestParallelSixStartsOfOneStep(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
`, "version: 1\nmax_parallel: 2\n")
	p.agent("review", `touch "$SYNC/started"
i=0; while [ ! -f "$SYNC/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
echo R > .haro/artifacts/review.md`)
	id, _, _ := p.start()
	// With the execution busy, the six wait and then compete for the start.
	busy, held, err := lock.Try(filepath.Join(p.dir, ".haro", "state", "runs", id, "lock"))
	if err != nil || !held {
		t.Fatalf("holding the execution: %v, %v", held, err)
	}
	time.AfterFunc(time.Second, busy.Release)
	var wg syncpkg.WaitGroup
	ok := make([]bool, 6)
	for i := range ok {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := p.cmd("step", "run", id, "review", "--detach")
			var out bytes.Buffer
			cmd.Stdout = &out
			_ = cmd.Run()
			ok[i] = cmd.ProcessState.ExitCode() == 0
		}(i)
	}
	wg.Wait()
	started := 0
	for _, v := range ok {
		if v {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("want one start, got %d", started)
	}
	out := p.ok("step", "output", id, "review")
	if n := len(out["attempts"].([]any)); n != 1 {
		t.Fatalf("want one attempt, got %d", n)
	}
	if err := os.WriteFile(filepath.Join(sync, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitStepStatus(t, p, id, "review", "awaiting_close")
}

func TestParallelReviewsEndWhileListCloses(t *testing.T) {
	t.Parallel()
	flow := `version: 1
steps:
  - {id: specify, type: agent, agents: [{harness: claude}], instructions: steps/design.md, produces: [tasks.json]}
  - id: task
    depends_on: [specify]
    for_each: tasks.json
    steps:
      - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
  - {id: c, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [c.md]}
`
	p, sync := newParallel(t, flow, "version: 1\nmax_parallel: 3\n")
	for iter := range 3 {
		prefix := fmt.Sprintf("i%d-", iter)
		p.agent("specify", `printf '%s' '`+items("t1")+`' > .haro/artifacts/tasks.json`)
		for _, s := range []string{"a", "b", "c"} {
			p.agent(s, `touch "$SYNC/`+prefix+s+`"
i=0; while [ ! -f "$SYNC/`+prefix+`release" ] && [ $i -lt 800 ]; do i=$((i+1)); sleep 0.02; done
test -f "$SYNC/`+prefix+`release" || exit 3
echo `+s+` > .haro/artifacts/`+s+`.md`)
		}
		id, _, _ := p.start()
		p.step("awaiting_close", id, "specify")
		for _, s := range []string{"a", "b", "c"} {
			p.begin(id, s)
		}
		for _, s := range []string{"a", "b", "c"} {
			waitFor(t, s+" started", func() bool { return isThere(filepath.Join(sync, prefix+s)) })
		}
		res := p.ok("step", "complete", id, "specify")
		contains(t, "items created", dump(res["items"]), "t1")
		if err := os.WriteFile(filepath.Join(sync, prefix+"release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"a", "b", "c"} {
			waitStepStatus(t, p, id, s, "awaiting_close")
			p.ok("step", "complete", id, s)
			contains(t, "artifact", strings.TrimSpace(p.read(p.run(id)+"/artifacts/"+s+"/1/"+s+".md")), s)
		}
		v := p.ok("status", id)
		want(t, "specify", get(v, "steps.0.status"), "completed")
		want(t, "item step", get(v, "steps.2.status"), "pending")
		want(t, "a", get(v, "steps.3.status"), "completed")
		want(t, "b", get(v, "steps.4.status"), "completed")
		want(t, "c", get(v, "steps.5.status"), "completed")
	}
	t.Run("release and close at the same moment", func(t *testing.T) {
		p, sync := newParallel(t, flow, "version: 1\nmax_parallel: 3\n")
		for iter := range 5 {
			prefix := fmt.Sprintf("same%d-", iter)
			p.agent("specify", `printf '%s' '`+items("t1")+`' > .haro/artifacts/tasks.json`)
			for _, s := range []string{"a", "b", "c"} {
				p.agent(s, `touch "$SYNC/`+prefix+s+`"
i=0; while [ ! -f "$SYNC/`+prefix+`release" ] && [ $i -lt 800 ]; do i=$((i+1)); sleep 0.02; done
test -f "$SYNC/`+prefix+`release" || exit 3
echo `+s+` > .haro/artifacts/`+s+`.md`)
			}
			id, _, _ := p.start()
			p.step("awaiting_close", id, "specify")
			for _, s := range []string{"a", "b", "c"} {
				p.begin(id, s)
			}
			for _, s := range []string{"a", "b", "c"} {
				waitFor(t, s+" started", func() bool { return isThere(filepath.Join(sync, prefix+s)) })
			}
			start := make(chan struct{})
			var wg syncpkg.WaitGroup
			var out bytes.Buffer
			var completeErr, releaseErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				cmd := p.cmd("step", "complete", id, "specify")
				cmd.Stdout = &out
				completeErr = cmd.Run()
			}()
			go func() {
				defer wg.Done()
				<-start
				releaseErr = os.WriteFile(filepath.Join(sync, prefix+"release"), nil, 0o600)
			}()
			close(start)
			wg.Wait()
			if completeErr != nil {
				t.Fatalf("step complete specify failed: %v\n%s", completeErr, out.String())
			}
			if releaseErr != nil {
				t.Fatal(releaseErr)
			}
			contains(t, "items created", out.String(), "t1")
			for _, s := range []string{"a", "b", "c"} {
				waitStepStatus(t, p, id, s, "awaiting_close")
				p.ok("step", "complete", id, s)
				contains(t, "artifact", strings.TrimSpace(p.read(p.run(id)+"/artifacts/"+s+"/1/"+s+".md")), s)
			}
			v := p.ok("status", id)
			want(t, "specify", get(v, "steps.0.status"), "completed")
			want(t, "item step", get(v, "steps.2.status"), "pending")
			want(t, "a", get(v, "steps.3.status"), "completed")
			want(t, "b", get(v, "steps.4.status"), "completed")
			want(t, "c", get(v, "steps.5.status"), "completed")
		}
	})
}

func TestParallelNextOffersWritingBesideReadOnlySteps(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"a", "b", "w"}, {"w", "a", "b"}} {
		t.Run(strings.Join(order, "-"), func(t *testing.T) {
			t.Parallel()
			def := map[string]string{
				"a": "{id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}",
				"b": "{id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}",
				"w": "{id: w, type: agent, agents: [{harness: claude}], instructions: steps/fix.md}",
			}
			var lines []string
			for _, name := range order {
				lines = append(lines, "  - "+def[name])
			}
			p, _ := newParallel(t, "version: 1\nsteps:\n"+strings.Join(lines, "\n")+"\n", "")
			id, _, _ := p.start()
			st := p.ok("status", id)
			want(t, "ready", get(st, "ready"), "["+strings.Join(order, " ")+"]")
			next := dump(st["next"])
			contains(t, "next offers every ready step", next,
				`haro step run `+id+` a --detach`,
				`haro step run `+id+` b --detach`,
				`haro step run `+id+` w`)
		})
	}
}

func TestParallelCancelDuringSecondAgentOfReadOnlyStep(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}, {harness: opencode}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "version: 1\nmax_parallel: 2\n")
	p.agent("a", `if [ ! -f "$SYNC/a-first" ]; then
  touch "$SYNC/a-first"
  NAME_FAIL=claude
else
  touch "$SYNC/a-second"
  sleep 60
fi`)
	p.agent("b", `touch "$SYNC/b-start"; sleep 60`)
	id, _, _ := p.start()
	p.begin(id, "b")
	waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
	p.begin(id, "a")
	waitFor(t, "a second agent started", func() bool { return isThere(filepath.Join(sync, "a-second")) })
	v := p.ok("cancel", id)
	want(t, "execution", get(v, "status"), "cancelled")
	for _, i := range []string{"0", "1"} {
		want(t, "step "+i, get(v, "steps."+i+".status")+" "+get(v, "steps."+i+".reason"), "failed cancelled")
	}
	out := p.ok("step", "output", id, "a")
	if n := len(out["attempts"].([]any)); n != 2 {
		t.Fatalf("want two attempts of a, got %d", n)
	}
	want(t, "first attempt", get(out, "attempts.0.status")+" "+get(out, "attempts.0.reason"), "failed agent_failed")
	want(t, "second attempt", get(out, "attempts.1.status")+" "+get(out, "attempts.1.reason"), "cancelled cancelled")
	st := p.ok("status", id)
	want(t, "status", get(st, "status"), "cancelled")
	for _, i := range []string{"0", "1"} {
		want(t, "not running "+i, get(st, "steps."+i+".status"), "failed")
	}
}

func TestParallelWaitWithSeveralNames(t *testing.T) {
	t.Parallel()
	p, sync := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [b.md]}
`, "version: 1\nmax_parallel: 2\n")
	p.agent("a", `echo A > .haro/artifacts/a.md`)
	p.agent("b", `touch "$SYNC/b-start"
i=0; while [ ! -f "$SYNC/go" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/go" || exit 3
echo B > .haro/artifacts/b.md`)
	id, _, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	waitFor(t, "b started", func() bool { return isThere(filepath.Join(sync, "b-start")) })
	waitStepStatus(t, p, id, "a", "awaiting_close")
	v := p.ok("step", "wait", id, "b", "a", "--timeout", "2")
	want(t, "ended before the call", get(v, "step")+" "+get(v, "finished")+" "+get(v, "status"), "a true awaiting_close")
	if err := os.WriteFile(filepath.Join(sync, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitStepStatus(t, p, id, "b", "awaiting_close")
	v = p.ok("step", "wait", id, "a", "b", "--timeout", "1")
	want(t, "first in the order given", get(v, "step")+" "+get(v, "status"), "a awaiting_close")
	v = p.ok("step", "wait", id, "b", "a", "--timeout", "1")
	want(t, "order is respected", get(v, "step")+" "+get(v, "status"), "b awaiting_close")
}
