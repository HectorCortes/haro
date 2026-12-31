//go:build !windows

package e2e

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsolidationKeepsRepairAfterRelist(t *testing.T) {
	for _, state := range []string{"failed", "awaiting_close", "awaiting_approval", "access_approved"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			p, id, _ := parallelConflictProject(t, "")
			const k = "consolidate@t2"
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent(k, `echo solution > app.txt; touch broken`)
			p.closed(id, k)
			p.step("failed", id, "test@t2")
			p.ok("step", "reopen", id, k, "--cascade", "--feedback", "remove the broken file")
			switch state {
			case "failed":
				p.agent(k, `RESULT='{"outcome":"fail","summary":"repair failed","findings":[]}'`)
				p.step(state, id, k)
			case "awaiting_close":
				p.agent(k, `rm broken`)
				p.step(state, id, k)
			default:
				outside := p.folder("outside")
				p.agent(k, `DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
				p.step("awaiting_approval", id, k)
				if state == "access_approved" {
					p.ok("step", "allow", id, k, "--path", outside)
				}
			}
			p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "reissue the same list")
			p.list(items("t1=", "t2="))
			p.closed(id, "specify")
			want(t, "writer restored", p.status(id, "implement@t2"), "completed")
			next := get(p.ok("status", id), "next")
			contains(t, "repair still offered", next, k)
			if strings.Contains(next, "step allow "+id+" "+k) {
				p.ok("step", "allow", id, k)
			}
			p.agent(k, `rm broken`)
			p.closed(id, k)
			contains(t, "original repair feedback", p.prompt(k), "remove the broken file")
			p.step("completed", id, "test@t2")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
		})
	}
}

func TestConsolidationSnapshotsSurviveGC(t *testing.T) {
	for _, state := range []string{"ask", "after attempt"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			policy := ""
			if state == "ask" {
				policy = "\n    consolidate: ask"
			}
			p, id, _ := parallelConflictProject(t, policy)
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			dir := get(conflict, "error.details.worktree")
			if state == "after attempt" {
				p.agent("consolidate@t2", `echo draft > app.txt; RESULT='{"outcome":"fail","summary":"needs another try","findings":[]}'`)
				p.step("failed", id, "consolidate@t2")
			}
			p.git("-C", dir, "gc", "--prune=now")
			contains(t, "snapshots retained in worktree refs", p.git("-C", dir, "for-each-ref", "refs/worktree/haro/"), "refs/worktree/haro/")
			want(t, "snapshots are private to the writer worktree", p.git("for-each-ref", "refs/worktree/haro/"), "")
			p.ok("status", id)
			if state == "ask" {
				p.ok("step", "allow", id, "consolidate@t2")
			}
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			p.git("-C", dir, "gc", "--prune=now")
			p.ok("status", id)
			p.ok("step", "complete", id, "consolidate@t2")
		})
	}
}

func TestConsolidationStatusWarnsAboutMissingSnapshot(t *testing.T) {
	p, id, _ := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	file := filepath.Join(p.run(id), "steps", "implement@t2.conflict")
	var record obj
	if err := json.Unmarshal([]byte(p.read(file)), &record); err != nil {
		t.Fatal(err)
	}
	record["Seen"] = strings.Repeat("a", 40)
	p.write(file, dump(record))
	contains(t, "missing snapshot warning", get(p.ok("status", id), "warnings"), "snapshot", "implement@t2")
}

func TestConsolidationLegacyDefinitionStillAsks(t *testing.T) {
	p := parallelFixture(t, "true")
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, _, _ := p.start()
	db, err := sql.Open("sqlite", filepath.Join(p.dir, ".haro", "state", "haro.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`UPDATE executions SET definition = json_set(
		json_set(json_remove(definition, '$.steps[1].steps[1]'),
			'$.steps[1].steps[1].depends_on', json_array('implement')),
		'$.steps[1].consolidate', 'ask') WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	p.closed(id, "specify")
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	contains(t, "legacy choices", get(conflict, "error.message"), "Ask the user")
	want(t, "no generated step", p.status(id, "consolidate@t2"), "missing")
	p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "by hand\n")
	p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	p.step("completed", id, "test@t2")
}

func TestConsolidationRelistDuringConflict(t *testing.T) {
	for _, second := range []string{"t2=", "t2=Second revised"} {
		t.Run(second, func(t *testing.T) {
			p, id, _ := parallelConflictProject(t, "")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			if second != "t2=" {
				p.agent("consolidate@t2", `echo draft > app.txt; RESULT='{"outcome":"fail","summary":"draft only","findings":[]}'`)
				p.step("failed", id, "consolidate@t2")
			}
			p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "remake the list")
			p.list(items("t1=", second))
			p.closed(id, "specify")
			p.writer("t2", "echo revised > revised.txt")
			p.item(id, "t2")
			want(t, "new writer joined cleanly", p.status(id, "consolidate@t2"), "skipped")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
		})
	}
}

func TestConsolidationWaitsForReopenedEarlierItem(t *testing.T) {
	p := parallelFixture(t, "true")
	p.list(items("t1", "t2", "t3"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	p.writer("t3", "echo third > third.txt")
	id, _, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "add a detail")
	p.fails("dependencies_pending", "step", "run", id, "consolidate@t2")
	p.step("awaiting_close", id, "implement@t3")
	p.fails("not_its_turn", "step", "complete", id, "implement@t3")
	p.writer("t1", "echo detail > first.txt")
	p.item(id, "t1")
	p.fails("branch_moved", "step", "run", id, "consolidate@t2")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", "echo solution > app.txt")
	p.closed(id, "consolidate@t2")
	p.step("completed", id, "test@t2")
	p.ok("step", "complete", id, "implement@t3")
	p.step("completed", id, "test@t3")
}

func TestConsolidationBranchMovesDuringRun(t *testing.T) {
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt; touch "$FAKE/solving"; while [ ! -f "$FAKE/continue" ]; do sleep 0.1; done`)
	p.ok("step", "run", id, "consolidate@t2", "--detach")
	waitFor(t, "agent is solving", func() bool { return isThere(filepath.Join(p.fake, "solving")) })
	p.fails("steps_running", "step", "reopen", id, "specify", "--cascade", "--feedback", "remake the list")
	p.outsideCommit(main, "unrelated.txt", "advanced during consolidation")
	p.write(filepath.Join(p.fake, "continue"), "")
	p.ok("step", "wait", id, "consolidate@t2")
	want(t, "branch still has the first writer", p.read(filepath.Join(main, "app.txt")), "first\n")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "solution", p.read(filepath.Join(main, "app.txt")), "solution\n")
	want(t, "outside commit kept", p.read(filepath.Join(main, "unrelated.txt")), "advanced during consolidation\n")
}

func TestConsolidationKeepsAuthorAcrossRepeatedJoin(t *testing.T) {
	for _, author := range []string{"agent", "user"} {
		t.Run(author, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			args := []string{"step", "complete", id, "consolidate@t2"}
			if author == "user" {
				p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "user solution\n")
				args = append(args, "--accept-changes")
			}
			p.outsideCommit(main, "app.txt", "later edit")
			p.fails("join_conflict", args...)
			p.outsideCommit(main, "app.txt", "first")
			p.fails("branch_moved", "step", "run", id, "consolidate@t2")
			p.ok("step", "complete", id, "implement@t2")
			joined := "consolidated"
			if author == "user" {
				joined = "by_hand"
			}
			writer := getStep(p.ok("report", id), "implement@t2")
			want(t, "original author", get(writer, "joined"), joined)
			want(t, "consolidator still completed", p.status(id, "consolidate@t2"), "completed")
			contains(t, "original trailer", p.git("-C", main, "log", "-1", "--format=%B"), "Haro-Consolidated-By: consolidate@t2")
		})
	}
}

func TestConsolidationRunsInMarkedFolder(t *testing.T) {
	p, id, main := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	dir := get(conflict, "error.details.worktree")
	p.agent("consolidate@t2", `grep '^|||||||' app.txt || exit 3; printf 'first\nsecond\n' > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	want(t, "work in the marked folder", p.read(filepath.Join(dir, "app.txt")), "first\nsecond\n")
	want(t, "branch still has first item", p.read(filepath.Join(main, "app.txt")), "first\n")
	contains(t, "prompt", p.prompt("consolidate@t2"), "Git could not join the work of implement@t2", "# Conflict", "# Part: implement@t1", "# Part: implement@t2", "_consolidate")
	p.fails("step_open", "step", "run", id, "implement@t2")
	p.fails("step_open", "step", "complete", id, "implement@t2", "--accept-changes")
}

func TestConsolidationClosesWriterAndRetainsItsArtifacts(t *testing.T) {
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `printf 'first\nsecond\n' > app.txt; touch supporting.txt; rm .haro/artifacts/task/t2/notes.md`)
	p.step("awaiting_close", id, "consolidate@t2")
	step := getStep(p.ok("status", id), "consolidate@t2")
	want(t, "writer in status", get(step, "consolidation.step"), "implement@t2")
	want(t, "attempt used", get(step, "consolidation.attempts_used"), "1")
	want(t, "additional file", get(step, "consolidation.other_files"), "[supporting.txt]")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "accepted solution", p.read(filepath.Join(main, "app.txt")), "first\nsecond\n")
	want(t, "writer is closed", p.status(id, "implement@t2"), "completed")
	want(t, "consolidator is closed", p.status(id, "consolidate@t2"), "completed")
	report := p.ok("report", id)
	want(t, "join in the report", get(getStep(report, "implement@t2"), "joined"), "consolidated")
	want(t, "consolidator in the report", get(getStep(report, "implement@t2"), "joined_by"), "consolidate@t2")
	contains(t, "consolidator in usage", get(p.ok("usage", id), "steps"), "consolidate@t2")
	contains(t, "consolidator in stats", dump(p.ok("stats")), "consolidate")
	contains(t, "trailer", p.git("-C", main, "log", "-1", "--format=%B"), "haro(flow): implement@t2", "Haro-Step: implement@t2", "Haro-Consolidated-By: consolidate@t2")
	p.step("completed", id, "test@t2")
	contains(t, "artifact saved before consolidation", p.read(filepath.Join(main, ".haro/artifacts/task/t2/notes.md")), "notes")
}

func TestConsolidationBranchMovement(t *testing.T) {
	for _, phase := range []string{"before", "unrelated", "conflicts again"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
			if phase == "before" {
				p.outsideCommit(main, "app.txt", "second")
				p.fails("branch_moved", "step", "run", id, "consolidate@t2")
				p.ok("step", "complete", id, "implement@t2")
				want(t, "Git joined after branch move", p.status(id, "consolidate@t2"), "skipped")
				return
			}
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			if phase == "conflicts again" {
				p.outsideCommit(main, "app.txt", "later edit")
				p.fails("join_conflict", "step", "complete", id, "consolidate@t2")
				contains(t, "second conflict", p.read(file), "later edit", "solution")
				evidence := filepath.Dir(get(conflict, "error.details.agent_changes"))
				contains(t, "saved solution", p.read(filepath.Join(evidence, "earlier-consolidated.patch")), "+solution")
				p.agent("consolidate@t2", `echo solution > app.txt`)
				p.step("awaiting_close", id, "consolidate@t2")
			} else {
				p.outsideCommit(main, "unrelated.txt", "later edit")
			}
			p.ok("step", "complete", id, "consolidate@t2")
			want(t, "solution on advanced branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
		})
	}
}

func TestConsolidationLeavesMarksAndDetectsHandEdits(t *testing.T) {
	p, id, _ := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
	marked := p.read(file)
	p.agent("consolidate@t2", `true`)
	p.step("failed", id, "consolidate@t2")
	_, reason := stepState(t, p, id, "consolidate@t2")
	want(t, "marks failed the attempt", reason, "unresolved_conflicts")
	p.write(file, "hand edit before retry\n")
	p.fails("changed_by_hand", "step", "run", id, "consolidate@t2")
	p.agent("consolidate@t2", `grep 'hand edit before retry' app.txt || exit 3; echo first > app.txt`)
	p.ok("step", "run", id, "consolidate@t2", "--accept-changes")
	want(t, "one-side choice", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.one_side"), "map[app.txt:branch]")
	p.write(file, marked)
	p.fails("unresolved_conflicts", "step", "complete", id, "consolidate@t2", "--accept-changes")
	p.write(file, "hand edit after retry\n")
	p.fails("changed_by_hand", "step", "complete", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2", "--accept-changes")
	want(t, "manual changes in the report", get(getStep(p.ok("report", id), "implement@t2"), "joined"), "by_hand")
}

func TestConsolidationRecoversClosing(t *testing.T) {
	for _, phase := range []string{"cherry-pick --no-commit", "merge --ff-only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			args := []string{"step", "complete", id, "consolidate@t2"}
			killPartCommand(t, p, args, phase)
			p.git("-C", filepath.Dir(file), "gc", "--prune=now")
			if phase == "cherry-pick --no-commit" {
				want(t, "step awaits acceptance", p.status(id, "consolidate@t2"), "awaiting_close")
				want(t, "solution restored", p.read(file), "solution\n")
				p.ok(args...)
			}
			want(t, "consolidation close recovered", p.status(id, "consolidate@t2"), "completed")
			want(t, "writer close recovered", p.status(id, "implement@t2"), "completed")
			want(t, "solution on branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
			p.partHistory(p.git("-C", main, "branch", "--show-current"), "t1", "t2")
		})
	}
}

func TestConsolidationRepairsFailedCheck(t *testing.T) {
	p, id, main := parallelConflictProject(t, "\n    consolidate: {agents: [{harness: claude, model: resolver}], instructions: steps/verify.md}")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt; touch broken`)
	run := p.step("awaiting_close", id, "consolidate@t2")
	want(t, "configured candidate", get(run, "attempts.0.model"), "resolver")
	contains(t, "configured instructions", p.prompt("consolidate@t2"), "INSTRUCTIONS-verify")
	p.ok("step", "complete", id, "consolidate@t2")
	p.step("failed", id, "test@t2")
	contains(t, "repair suggested", get(p.ok("status", id), "next"), "consolidate@t2 --cascade --feedback <text>")
	p.ok("step", "reopen", id, "consolidate@t2", "--cascade", "--feedback", "remove broken")
	p.agent("consolidate@t2", `test -f broken || exit 3; rm broken`)
	p.step("awaiting_close", id, "consolidate@t2")
	worktree := get(getStep(p.ok("status", id), "consolidate@t2"), "worktree")
	if worktree == get(conflict, "error.details.worktree") || worktree == "" {
		t.Fatalf("repair must use its own worktree, got %q", worktree)
	}
	p.ok("step", "complete", id, "consolidate@t2")
	p.step("completed", id, "test@t2")
	if _, err := os.Stat(filepath.Join(main, "broken")); !os.IsNotExist(err) {
		t.Fatalf("broken file after repair: %v", err)
	}
	p.fails("attempts_used", "step", "reopen", id, "consolidate@t2", "--cascade", "--feedback", "one more repair")
}

func TestConsolidationStopPreservesWorkAndBudget(t *testing.T) {
	for _, action := range []string{"cancel", "kill"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `echo partial > app.txt; touch "$FAKE/consolidator-ready"; exec sleep 60`)
			cmd := p.cmd("step", "run", id, "consolidate@t2")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			waitFor(t, "consolidator wrote its partial solution", func() bool { return isThere(filepath.Join(p.fake, "consolidator-ready")) })
			used := "0"
			if action == "cancel" {
				p.ok("cancel", id)
				p.ok("resume", id)
			} else {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				used = "1"
			}
			_ = cmd.Wait()
			step := getStep(p.ok("status", id), "consolidate@t2")
			want(t, "stopped consolidation", get(step, "status"), "failed")
			want(t, "attempts charged", get(step, "consolidation.attempts_used"), used)
			p.agent("consolidate@t2", `test "$(cat app.txt)" = partial || exit 3; echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			p.ok("step", "complete", id, "consolidate@t2")
			want(t, "retained solution closes", p.read(filepath.Join(main, "app.txt")), "solution\n")
		})
	}
}

func TestConsolidationAlternativesAndApproval(t *testing.T) {
	p, id, _ := parallelConflictProject(t, "\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	outside := p.folder("outside")
	p.agent("consolidate@t2", `NAME_FAIL=opencode; DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
	v := p.step("awaiting_approval", id, "consolidate@t2")
	want(t, "first alternative failed", get(v, "attempts.0.reason"), "agent_failed")
	want(t, "second alternative needs access", get(v, "attempts.1.harness"), "claude")
	want(t, "neither uses an attempt", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.attempts_used"), "0")
	p.ok("step", "allow", id, "consolidate@t2", "--path", outside)
	p.agent("consolidate@t2", `echo solution > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2")
}

func TestConsolidationSkipKeepsPatch(t *testing.T) {
	p, id, main := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo partial > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "skip", id, "consolidate@t2", "--reason", "leave it out")
	want(t, "writer skipped", p.status(id, "implement@t2"), "skipped")
	want(t, "check skipped", p.status(id, "test@t2"), "skipped")
	want(t, "earlier part stays on branch", p.read(filepath.Join(main, "app.txt")), "first\n")
	evidence := filepath.Dir(get(conflict, "error.details.agent_changes"))
	contains(t, "saved solution", p.read(filepath.Join(evidence, "by-hand.patch")), "+partial")
}

func TestConsolidationRecordsAResolutionThatMatchesTheBranch(t *testing.T) {
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo first > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2")
	branch := p.git("-C", main, "branch", "--show-current")
	p.partHistory(branch, "t1", "t2")
	want(t, "accepted resolution has no tree changes", p.git("-C", main, "diff", "HEAD^", "HEAD"), "")
}

func TestConsolidationTimeoutStopsBeforeTheLastAlternative(t *testing.T) {
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}", 1)
	flow = strings.Replace(flow, "id: implement, type: agent", "id: implement, type: agent, timeout_seconds: 1", 1)
	p, _ := newParallel(t, flow, "")
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `exec sleep 30`)
	run := p.step("failed", id, "consolidate@t2")
	want(t, "first attempt timed out", get(run, "attempts.0.reason"), "timeout")
	want(t, "alternative used the last attempt", get(run, "attempts.1.reason"), "timeout")
	p.fails("attempts_used", "step", "run", id, "consolidate@t2")
	p.ok("step", "allow", id, "consolidate@t2")
	run = p.step("failed", id, "consolidate@t2")
	want(t, "added attempt timed out", get(run, "attempts.0.reason"), "timeout")
	want(t, "no alternative after the last attempt", get(run, "attempts.1.reason"), "")
	want(t, "timeouts did not move the branch", p.read(filepath.Join(main, "app.txt")), "first\n")
}

func TestConsolidationUnmarkedFilesAndAgentCommit(t *testing.T) {
	p := parallelFixture(t, "true")
	p.write("removed", "base\n")
	p.write("original", "line one\nline two\nline three\nbase\n")
	p.commit("unmarked and renamed paths")
	p.writer("t1", `rm removed; printf '\000first' > binary; mv original renamed; echo first >> renamed`)
	p.writer("t2", `echo second > removed; printf '\000second' > binary; mv original renamed; echo second >> renamed`)
	id, main, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	failure := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	contains(t, "unmarked files", get(failure, "error.details.without_marks"), "binary", "removed")
	p.agent("consolidate@t2", `echo kept > removed; printf '\000both' > binary; echo combined > renamed; git add binary removed renamed; git commit -qm temporary`)
	p.step("awaiting_close", id, "consolidate@t2")
	contains(t, "unmarked conflict explains both sides", p.prompt("consolidate@t2"), "removed has no marks: the branch deleted it and the part changed it.")
	p.partHistory(branch, "t1")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "retained removed file", p.read(filepath.Join(main, "removed")), "kept\n")
	want(t, "combined binary", p.read(filepath.Join(main, "binary")), "\x00both")
	want(t, "resolved rename", p.read(filepath.Join(main, "renamed")), "combined\n")
	p.partHistory(branch, "t1", "t2")
}

func TestConsolidationAttemptBudget(t *testing.T) {
	for _, trial := range []struct {
		name, policy string
		automatic    int
	}{
		{"default", "", 2},
		{"ask", "\n    consolidate: ask", 0},
	} {
		t.Run(trial.name, func(t *testing.T) {
			p, id, _ := parallelConflictProject(t, trial.policy)
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `RESULT='{"outcome":"fail","summary":"the plans contradict each other","findings":[]}'`)
			for i := 0; i < trial.automatic; i++ {
				p.step("failed", id, "consolidate@t2")
			}
			p.fails("attempts_used", "step", "run", id, "consolidate@t2")
			p.fails("invalid_argument", "step", "allow", id, "consolidate@t2", "--path", ".")
			p.ok("step", "allow", id, "consolidate@t2")
			p.fails("invalid_state", "step", "allow", id, "consolidate@t2")
			p.step("failed", id, "consolidate@t2")
			p.fails("attempts_used", "step", "run", id, "consolidate@t2")
			p.ok("step", "reopen", id, "implement@t2")
			want(t, "consolidation waits after reopening writer", p.status(id, "consolidate@t2"), "pending")
		})
	}
}

func TestConsolidationWaitsAndSkipsCleanJoin(t *testing.T) {
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	flow = strings.Replace(flow, "      - {id: test,", "      - {id: finish_part, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, depends_on: [implement]}\n      - {id: test,", 1)
	p, _ := newParallel(t, flow, "")
	p.list(`{"items":[{"id":"t1","title":"First","details":"Write first"},{"id":"t2","title":"Second","details":"Depends on first","after":["t1"]}]}`)
	p.writer("t1", "touch clean.txt")
	p.writer("t2", "touch second.txt")
	id, _, _ := p.start()
	p.closed(id, "specify")
	want(t, "consolidation waits", p.status(id, "consolidate@t1"), "pending")
	lacks(t, "waiting consolidation is not ready", get(p.ok("status", id), "ready"), "consolidate@t1")
	p.fails("invalid_state", "step", "run", id, "consolidate@t1")
	p.fails("invalid_state", "step", "skip", id, "consolidate@t1", "--reason", "no conflict")
	p.closed(id, "implement@t1")
	want(t, "still waiting for the final writer", p.status(id, "consolidate@t1"), "pending")
	p.closed(id, "finish_part@t1")
	state, reason := stepState(t, p, id, "consolidate@t1")
	want(t, "clean join", state, "skipped")
	want(t, "clean join reason", reason, "joined without a conflict")
	p.step("completed", id, "test@t1")
	p.step("awaiting_close", id, "implement@t2")
	lacks(t, "cleanly joined item is available to its dependents", p.prompt("implement@t2"), "The part t1 was left out.")
}
