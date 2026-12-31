//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParallelWritingJoinsInListOrder(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	flow = strings.Replace(flow, "test ! -f broken", "test -f t1.txt && { test $HARO_ITEM = t1 || test -f t2.txt; }", 1)
	p, _ := newParallel(t, flow, "")
	p.list(items("t1", "t2"))
	for _, item := range []string{"t1", "t2"} {
		p.agent("implement@"+item, `touch "$SYNC/`+item+`"
i=0; while { [ ! -f "$SYNC/t1" ] || [ ! -f "$SYNC/t2" ]; } && [ "$i" -lt 200 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/t1" && test -f "$SYNC/t2" || exit 3
mkdir -p .haro/artifacts/task/`+item+`
echo notes > .haro/artifacts/task/`+item+`/notes.md
touch `+item+`.txt`)
	}
	id, _, branch := p.start()
	t.Cleanup(func() { _, _ = p.cmd("cancel", id).CombinedOutput() })
	p.closed(id, "specify")
	desc := p.ok("workflows", "describe", "flow")
	want(t, "overlap between items", get(desc, "at_the_same_time.items.0.steps"), "[implement consolidate]")
	p.begin(id, "implement@t2")
	p.begin(id, "implement@t1")
	waitStepStatus(t, p, id, "implement@t2", "awaiting_close")
	waitStepStatus(t, p, id, "implement@t1", "awaiting_close")
	contains(t, "part's prompt", p.prompt("implement@t2"), "on no branch", "you do not see their work")
	p.fails("not_its_turn", "step", "complete", id, "implement@t2")
	lacks(t, "not its turn", get(p.ok("status", id), "next"), "complete "+id+" implement@t2")
	p.ok("step", "complete", id, "implement@t1")
	p.step("completed", id, "test@t1")
	p.ok("step", "complete", id, "implement@t2")
	p.step("completed", id, "test@t2")
	p.partHistory(branch, "t1", "t2")
	want(t, "joined files", p.git("diff", "--name-only", "main", branch), "t1.txt\nt2.txt")
}

func TestParallelWritingConflict(t *testing.T) {
	t.Parallel()
	for _, resolution := range []string{"reopen", "skip"} {
		t.Run(resolution, func(t *testing.T) {
			flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
			p := newProject(t, flow)
			p.list(`{"items":[{"id":"t1","title":"First","details":"Write first"},{"id":"t2","title":"Second","details":"Write second"},{"id":"t3","title":"Third","details":"Depends on second","after":["t2"]}]}`)
			for _, item := range []string{"t1", "t2"} {
				p.agent("implement@"+item, "mkdir -p .haro/artifacts/task/"+item+"; echo notes > .haro/artifacts/task/"+item+"/notes.md; echo "+item+" > app.txt")
			}
			id, main, _ := p.start()
			p.closed(id, "specify")
			p.fails("dependencies_pending", "step", "run", id, "implement@t3")
			p.step("awaiting_close", id, "implement@t2")
			p.item(id, "t1")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			dir := get(conflict, "error.details.worktree")
			want(t, "conflicting files", get(conflict, "error.details.files"), "[app.txt]")
			contains(t, "marked part", p.read(filepath.Join(dir, "app.txt")), "<<<<<<<", "t1\n", "=======", "t2\n", ">>>>>>>")
			want(t, "branch left at first item", p.read(filepath.Join(main, "app.txt")), "t1\n")
			status := p.ok("status", id)
			want(t, "reported files", get(getStep(status, "implement@t2"), "conflicts"), "[app.txt]")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			if resolution == "skip" {
				p.ok("step", "skip", id, "implement@t2", "--reason", "leave the conflicting work out")
				want(t, "second test skipped", p.status(id, "test@t2"), "skipped")
				contains(t, "ready after skipped item", get(p.ok("status", id), "ready"), "implement@t3")
			} else {
				p.ok("step", "reopen", id, "implement@t2")
				p.item(id, "t2")
				want(t, "second item joined on retry", p.read(filepath.Join(main, "app.txt")), "t2\n")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("part folder still exists: %v", err)
			}
		})
	}
}

func TestParallelWritingCancellationKeepsThePart(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	p, sync := newParallel(t, flow, "")
	p.list(items("t1", "t2"))
	p.agent("implement@t2", `echo unfinished > t2.txt
touch "$SYNC/wrote"
i=0; while [ ! -f "$SYNC/release" ] && [ "$i" -lt 200 ]; do i=$((i+1)); sleep 0.05; done`)
	p.agent("implement@t1", `mkdir -p .haro/artifacts/task/t1; echo notes > .haro/artifacts/task/t1/notes.md`)
	id, _, _ := p.start()
	t.Cleanup(func() { _, _ = p.cmd("cancel", id).CombinedOutput() })
	p.closed(id, "specify")
	p.begin(id, "implement@t2")
	p.closed(id, "implement@t1")
	waitFor(t, "the second writer saved its file", func() bool { return isThere(filepath.Join(sync, "wrote")) })
	dir := get(p.partStatus(id, "t2"), "worktree")
	want(t, "work survives in the part", p.read(filepath.Join(dir, "t2.txt")), "unfinished\n")
	p.ok("step", "cancel", id, "implement@t2")
	p.ok("cancel", id)
	p.ok("resume", id)
	ext := p.folder("ext")
	p.agent("implement@t2", `test "$(cat t2.txt)" = unfinished || exit 3
DENY_READ="`+ext+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.step("awaiting_approval", id, "implement@t2")
	contains(t, "approval retry can detach", get(p.ok("status", id), "next"), "implement@t2 --feedback <text> --detach")
	p.step("completed", id, "test@t1")
	p.ok("step", "allow", id, "implement@t2")
	p.agent("implement@t2", `test "$(cat t2.txt)" = unfinished || exit 3
mkdir -p .haro/artifacts/task/t2
echo notes > .haro/artifacts/task/t2/notes.md`)
	p.item(id, "t2")
}

func TestParallelWritingHooksSeeJoinedCode(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	p := newProject(t, flow)
	p.list(items("t1", "t2"))
	p.agent("implement@t1", `mkdir -p .haro/artifacts/task/t1; echo notes > .haro/artifacts/task/t1/notes.md; touch from-first`)
	p.agent("implement@t2", `mkdir -p .haro/artifacts/task/t2; echo notes > .haro/artifacts/task/t2/notes.md; touch from-second`)
	id, main, branch := p.start()
	p.closed(id, "specify")
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntest -f from-first && test -f from-second || exit 2\necho refusing-joined-code\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	err := p.fails("commit_failed", "step", "complete", id, "implement@t2")
	contains(t, "hook ran after joining", get(err, "error.message"), "refusing-joined-code")
	if _, err := os.Stat(filepath.Join(main, "from-second")); !os.IsNotExist(err) {
		t.Fatalf("branch advanced after the hook refused: %v", err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntest -f from-first && test -f from-second\n"), 0755); err != nil {
		t.Fatal(err)
	}
	p.ok("step", "complete", id, "implement@t2")
	p.step("completed", id, "test@t2")
	p.partHistory(branch, "t1", "t2")
	want(t, "joined files", p.git("diff", "--name-only", "main", branch), "from-first\nfrom-second")
}
