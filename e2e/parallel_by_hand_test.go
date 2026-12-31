//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParallelByHandRecovery(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"cherry-pick --no-commit", "reset --mixed", "reset --soft", "recorded conflict",
		"accepted", "advanced", "accepted after move", "new conflict", "hook refused"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelByHand(t)
			args := []string{"step", "complete", id, "implement@t2"}
			beforeRecord := phase == "cherry-pick --no-commit" || phase == "reset --mixed" || phase == "reset --soft"
			dir := get(p.partStatus(id, "t2"), "worktree")
			file := filepath.Join(dir, "app.txt")
			journal := filepath.Join(p.run(id), "steps", "implement@t2.join")
			if beforeRecord {
				if phase == "reset --mixed" {
					first := journal + ".first-reset"
					action := fmt.Sprintf("if test -e %q; then kill -KILL \"$PPID\"; else touch %q; fi", first, first)
					interruptPart(t, p, args, phase, action)
				} else {
					killPartCommand(t, p, args, phase)
				}
				p.ok("status", id)
				want(t, "agent work restored", p.read(file), "second\n")
			}
			saved := journal + ".saved"
			if phase == "recorded conflict" {
				t.Cleanup(partGitWrapper(t, p, "reset --soft", fmt.Sprintf("cp %q %q", journal, saved)))
			}
			conflict := p.fails("join_conflict", args...)
			patch := get(conflict, "error.details.agent_changes")
			if beforeRecord {
				contains(t, "agent patch", p.read(patch), "+second")
				return
			}
			p.write(file, "solution\n")
			if phase == "recorded conflict" {
				p.write(journal, p.read(saved))
				p.ok("status", id)
				want(t, "recorded conflict leaves edits alone", p.read(file), "solution\n")
				contains(t, "agent patch", p.read(patch), "+second")
				return
			}
			args = append(args, "--accept-changes")
			switch phase {
			case "hook refused":
				hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
				if err := os.WriteFile(hook, []byte("#!/bin/sh\necho refused\nexit 1\n"), 0755); err != nil {
					t.Fatal(err)
				}
				p.fails("commit_failed", args...)
				want(t, "hook preserves solution", p.read(file), "solution\n")
				status := p.ok("status", id)
				want(t, "resolved conflict reason cleared", get(getStep(status, "implement@t2"), "reason"), "")
				contains(t, "retry the manual close", get(status, "next"), "haro step complete "+id+" implement@t2 --accept-changes")
				if err := os.Remove(hook); err != nil {
					t.Fatal(err)
				}
			case "new conflict":
				p.outsideCommit(main, "app.txt", "later edit")
				killPartCommand(t, p, args, "reset --soft")
				p.ok("status", id)
				want(t, "restored solution after second conflict", p.read(file), "solution\n")
				next := p.fails("join_conflict", args...)
				contains(t, "new marks", p.read(file), "later edit", "solution")
				earlier := filepath.Join(filepath.Dir(get(next, "error.details.agent_changes")), "earlier-by-hand.patch")
				contains(t, "earlier solution patch", p.read(earlier), "+solution")
				p.write(file, "solution\n")
			case "advanced":
				killPartCommand(t, p, args, "merge --ff-only")
				want(t, "advanced close recorded", p.status(id, "implement@t2"), "completed")
			default:
				if phase == "accepted after move" {
					p.outsideCommit(main, "unrelated.txt", "later edit")
				}
				killPartCommand(t, p, args, "cherry-pick --no-commit")
				p.ok("status", id)
				want(t, "interruption preserves solution", p.read(file), "solution\n")
			}
			if phase != "advanced" {
				p.ok(args...)
			}
			want(t, "solution on the branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
			contains(t, "agent patch", p.read(patch), "+second")
			report := p.ok("report", id)
			contains(t, "recovered close method", get(report, "steps"), "by_hand")
			if phase == "new conflict" && strings.Count(get(report, "events"), "join_conflict") != 2 {
				t.Fatalf("expected both conflict events: %s", get(report, "events"))
			}
		})
	}
}

func killPartCommand(t *testing.T, p *proj, args []string, command string) {
	t.Helper()
	interruptPart(t, p, args, command, "kill -KILL \"$PPID\"")
}

func interruptPart(t *testing.T, p *proj, args []string, command, action string) {
	t.Helper()
	remove := partGitWrapper(t, p, command, action)
	out, err := p.cmd(args...).CombinedOutput()
	remove()
	if err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("interrupting %s: %v: %s", command, err, out)
	}
}

func partGitWrapper(t *testing.T, p *proj, command, action string) func() {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(p.bins, "git")
	script := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in\n*' %s '*)\n%q \"$@\"\nstatus=$?\n%s\nexit \"$status\";;\nesac\nexec %q \"$@\"\n", command, git, action, git)
	if err := os.WriteFile(wrapper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := os.Remove(wrapper); err != nil {
			t.Fatal(err)
		}
	}
}

func TestParallelByHand(t *testing.T) {
	t.Parallel()
	p, id, main := parallelByHand(t)
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	dir := get(conflict, "error.details.worktree")
	file := filepath.Join(dir, "app.txt")
	marked := p.read(file)
	contains(t, "both versions", marked, "<<<<<<<", "first\n", "=======", "second\n", ">>>>>>>")
	patch := get(conflict, "error.details.agent_changes")
	contains(t, "agent patch", p.read(patch), "+second")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	want(t, "untouched conflict", p.read(file), marked)
	p.write(file, strings.Replace(marked, "first\n", "partial\n", 1))
	p.fails("changed_by_hand", "step", "complete", id, "implement@t2")
	p.fails("unresolved_conflicts", "step", "complete", id, "implement@t2", "--accept-changes")
	p.write(file, "solved\n")
	p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	p.step("completed", id, "test@t2")
	want(t, "joined solution", p.read(filepath.Join(main, "app.txt")), "solved\n")
	contains(t, "patch retained", p.read(patch), "+second")
	contains(t, "report", get(p.ok("report", id), "steps"), "by_hand", "by_git")
}

func TestParallelByHandUnmarked(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write(".gitignore", "part-keeps\n")
	p.write("part-keeps", "base\n")
	p.git("add", "-f", "part-keeps")
	p.write("part-deletes", "base\n")
	p.write("binary", "\x00base\n")
	p.commit("unmarked bases")
	p.writer("t1", "rm part-keeps; echo first > part-deletes; printf '\\000first' > binary")
	p.writer("t2", "echo second > part-keeps; rm part-deletes; printf '\\000second' > binary")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	want(t, "files without marks", get(conflict, "error.details.without_marks"), "[binary part-deletes part-keeps]")
	dir := get(conflict, "error.details.worktree")
	want(t, "part side", p.read(filepath.Join(dir, "part-keeps")), "second\n")
	want(t, "branch side", p.read(filepath.Join(dir, "part-deletes")), "first\n")
	if err := os.Remove(filepath.Join(dir, "part-deletes")); err != nil {
		t.Fatal(err)
	}
	result := p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	contains(t, "unmarked disposition", get(result, "warning"), "kept binary, part-keeps; deleted part-deletes")
	want(t, "force-added path joined", p.read(filepath.Join(main, "part-keeps")), "second\n")
	want(t, "binary kept as-is", p.read(filepath.Join(main, "binary")), "\x00first")
	if isThere(filepath.Join(main, "part-deletes")) {
		t.Fatal("deleted file is on the branch")
	}
}

func TestParallelByHandRenamedWithDiff3(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.git("config", "merge.conflictStyle", "diff3")
	p.write(".gitattributes", "renamed conflict-marker-size=11\n")
	p.write("original", "<<<<<<< literal\nsame line one\nsame line two\nsame line three\nbase\n")
	p.write("local.txt", "original\n")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [local.txt]\n")
	p.commit("conflict setup")
	work := "mv original renamed; sed -i.bak 's/^base$/%s/' renamed; rm renamed.bak"
	p.writer("t1", fmt.Sprintf(work, "branch"))
	p.writer("t2", fmt.Sprintf(work, "agent")+"; echo local-edit > local.txt")
	id, main, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	failure := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	dir := get(failure, "error.details.worktree")
	path := filepath.Join(dir, "renamed")
	marked := p.read(path)
	contains(t, "diff3 conflict", marked, "<<<<<<<<<<<", "|||||||||||", "===========", ">>>>>>>>>>>", "base\n", "agent\n", "branch\n")
	want(t, "tracked ignored edit", p.read(filepath.Join(dir, "local.txt")), "local-edit\n")
	if err := os.Remove(filepath.Join(dir, "original")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	p.write(path, "<<<<<<< literal\nsolved\n")
	p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	want(t, "literal line preserved", p.read(filepath.Join(main, "renamed")), "<<<<<<< literal\nsolved\n")
	want(t, "ignored edit stays off branch", p.read(filepath.Join(main, "local.txt")), "original\n")
	p.partHistory(branch, "t1", "t2")
}

func TestParallelUntouchedConflictCanRetryAfterBranchMoves(t *testing.T) {
	t.Parallel()
	p, id, main := parallelByHand(t)
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.outsideCommit(main, "app.txt", "second")
	p.ok("step", "complete", id, "implement@t2")
	want(t, "already joined", p.read(filepath.Join(main, "app.txt")), "second\n")
	contains(t, "Git joined", get(p.ok("report", id), "steps"), "by_git")
}

func TestParallelUntouchedConflictRetryRefusedByHook(t *testing.T) {
	t.Parallel()
	p, id, main := parallelByHand(t)
	dir := get(p.partStatus(id, "t2"), "worktree")
	p.write(filepath.Join(dir, "extra.txt"), "second part\n")
	args := []string{"step", "complete", id, "implement@t2"}
	p.fails("join_conflict", args...)
	p.outsideCommit(main, "app.txt", "second")
	hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	p.fails("commit_failed", args...)
	status := p.ok("status", id)
	want(t, "old conflict reason cleared", get(getStep(status, "implement@t2"), "reason"), "")
	contains(t, "retry the close", get(status, "next"), "haro step complete "+id+" implement@t2")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	p.ok(args...)
}

func TestParallelByHandSettlesRecordedClose(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelByHand(t)
	args := []string{"step", "complete", id, "implement@t2"}
	conflict := p.fails("join_conflict", args...)
	dir := get(conflict, "error.details.worktree")
	step := filepath.Join(p.run(id), "steps", "implement@t2")
	record := p.read(step + ".conflict")
	p.write(filepath.Join(dir, "app.txt"), "solution\n")
	// Retain the folder after the close and reconstruct the files a kill
	// immediately after recording the close would leave behind.
	remove := partGitWrapper(t, p, "merge --ff-only", fmt.Sprintf("cp %q %q; echo 'keep the folder' > %q", step+".join", step+".saved", step+".evidence-error"))
	p.ok(append(args, "--accept-changes")...)
	remove()
	p.write(step+".join", p.read(step+".saved"))
	p.write(step+".conflict", record)
	want(t, "completed part has no conflicts", get(p.partStatus(id, "t2"), "conflicts"), "")
	want(t, "the folder is still present", p.read(filepath.Join(dir, "app.txt")), "solution\n")
}

func TestParallelUncheckedWarning(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	for _, line := range strings.Split(flow, "\n") {
		if strings.Contains(line, "{id: test,") {
			flow = strings.Replace(flow, line+"\n", "", 1)
		}
	}
	p := newProject(t, flow)
	const warning = "no step checks the joined code of task after implement"
	contains(t, "describe warning", get(p.ok("workflows", "describe", "flow"), "warnings"), warning)
	contains(t, "doctor warning", dump(p.ok("doctor")), warning)
	p.write(".haro/workflows/flow/workflow.yaml", flow+"  - {id: combined, type: command, depends_on: [task], run: 'true'}\n")
	lacks(t, "dependent check in describe", dump(p.ok("workflows", "describe", "flow")), warning)
	lacks(t, "dependent check in doctor", dump(p.ok("doctor")), warning)
}

func TestParallelByHandLeave(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"skip", "reopen", "feedback", "cascade"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p, id, _ := parallelByHand(t)
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			path := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
			half := strings.Replace(p.read(path), "second\n", "partial\n", 1)
			p.write(path, half)
			p.ok("cancel", id)
			p.ok("resume", id)
			want(t, "cancel and resume preserve edits", p.read(path), half)
			switch action {
			case "skip":
				result := p.ok("step", "skip", id, "implement@t2", "--reason", "leave it out")
				contains(t, "saved resolution warning", get(result, "warnings"), "by-hand.patch")
				contains(t, "left out", get(p.ok("report", id), "steps"), "left_out")
			case "reopen":
				p.ok("step", "reopen", id, "implement@t2")
			case "feedback":
				p.writer("t2", "test \"$(cat app.txt)\" = first || exit 3")
				p.step("awaiting_close", id, "implement@t2", "--feedback", "write it again")
				p.ok("step", "complete", id, "implement@t2")
				contains(t, "written again", get(p.ok("report", id), "steps"), "written_again")
			case "cascade":
				p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "revisit the list")
				p.closed(id, "specify")
				p.writer("t2", "test \"$(cat app.txt)\" = first || exit 3")
				p.step("awaiting_close", id, "implement@t2")
			}
			patch := get(conflict, "error.details.agent_changes")
			contains(t, "agent patch", p.read(patch), "+second")
			contains(t, "user patch", p.read(filepath.Join(filepath.Dir(patch), "by-hand.patch")), "+partial")
		})
	}
}

func TestParallelByHandLeaveAfterInterruptedReplacement(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelByHand(t)
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	agent := get(conflict, "error.details.agent_changes")
	dir := get(conflict, "error.details.worktree")
	p.write(filepath.Join(dir, "app.txt"), "my solution\n")
	second := filepath.Join(filepath.Dir(filepath.Dir(agent)), "2")
	interruptPart(t, p, []string{"step", "run", id, "implement@t2", "--feedback", "rewrite"}, "status --porcelain=v1",
		fmt.Sprintf("if test -d %q; then kill -KILL \"$PPID\"; fi", second))
	if isThere(filepath.Join(second, "changes.patch")) {
		t.Fatal("interrupted attempt unexpectedly saved a patch")
	}
	result := p.ok("step", "skip", id, "implement@t2", "--reason", "leave it out")
	manual := filepath.Join(filepath.Dir(agent), "by-hand.patch")
	contains(t, "warning names the conflict attempt's patches", get(result, "warnings"), agent, manual)
	contains(t, "user patch", p.read(manual), "+my solution")
}

func TestParallelByHandPatchSurvivesStaleConflict(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelByHand(t)
	evidence := filepath.Join(p.run(id), "attempts", "implement@t2", "1")
	prior := filepath.Join(evidence, "changes.patch")
	p.write(prior, "previous patch\n")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
	agent := filepath.Join(evidence, "changes-2.patch")
	want(t, "numbered patch reported", get(conflict, "error.details.agent_changes"), agent)
	contains(t, "agent patch", p.read(agent), "+second")
	want(t, "prior patch preserved", p.read(prior), "previous patch\n")
	record := filepath.Join(p.run(id), "steps", "implement@t2.conflict")
	stale := p.read(record)
	p.write(file, "my solution\n")
	p.writer("t2", "echo replacement > app.txt")
	p.step("awaiting_close", id, "implement@t2", "--feedback", "rewrite")
	manual := filepath.Join(evidence, "by-hand.patch")
	solution := p.read(manual)
	contains(t, "saved solution", solution, "+my solution")
	for _, feedback := range []string{"try again", "repeat the replacement"} {
		p.write(record, stale)
		p.step("awaiting_close", id, "implement@t2", "--feedback", feedback)
		want(t, "original solution preserved", p.read(manual), solution)
		contains(t, "different patch saved separately", p.read(filepath.Join(evidence, "by-hand-2.patch")), "+replacement")
		if isThere(record) || isThere(filepath.Join(evidence, "by-hand-3.patch")) {
			t.Fatal("replacement kept a stale conflict or duplicated an identical patch")
		}
	}
}

func TestParallelRetiresUnjoinedPart(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"cascade", "changed item"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			p := parallelFixture(t, "true")
			p.writer("t2", "echo unjoined > old.txt")
			id, _, _ := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			if action == "changed item" {
				p.ok("step", "reopen", id, "implement@t2", "--feedback", "reconsider")
				p.list(items("t1", "t2=Changed"))
			}
			p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "review the list")
			p.closed(id, "specify")
			p.writer("t2", "test ! -e old.txt || exit 3; echo replacement > new.txt")
			p.step("awaiting_close", id, "implement@t2")
			want(t, "new folder content", p.read(filepath.Join(dir, "new.txt")), "replacement\n")
			patch := filepath.Join(p.run(id), "attempts", "implement@t2", "1", "changes.patch")
			contains(t, "unjoined work preserved", p.read(patch), "+unjoined")
		})
	}
}

func TestParallelPromptAfterFailedReplacement(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept=%t", keep), func(t *testing.T) {
			t.Parallel()
			p := parallelFixture(t, "true")
			trigger := filepath.Join(p.dir, "reject-setup")
			p.write(".haro/config.yaml", fmt.Sprintf("version: 1\nworktree:\n  copy: [local.env]\n  setup: [%q]\n", "test ! -e '"+trigger+"'"))
			p.write(".gitignore", "local.env\nreject-setup\n")
			p.write("local.env", "original\n")
			p.commit("set up local copy")
			work := "echo joined > joined.txt"
			if keep {
				work += "; echo local-edit > local.env"
			}
			p.writer("t1", work)
			id, _, _ := p.startParts()
			p.item(id, "t1")
			p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "check again")
			p.write(trigger, "yes\n")
			want(t, "setup failed", get(p.step("failed", id, "implement@t1"), "reason"), "setup_failed")
			if err := os.Remove(trigger); err != nil {
				t.Fatal(err)
			}
			p.writer("t1", "test -f joined.txt || exit 3")
			p.step("awaiting_close", id, "implement@t1", "--feedback", "retry setup")
			contains(t, "retired folder's work was joined", p.prompt("implement@t1"), "Its work was already joined and is in this folder.")
		})
	}
}

func TestParallelNestedRepository(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"unborn", "committed", "staged"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			p := parallelFixture(t, "true")
			work := "git init -q nested && echo work > nested/file"
			if stage != "unborn" {
				work += " && git -C nested add file && git -C nested commit -qm local"
			}
			if stage == "staged" {
				work += " && git add nested"
			}
			p.writer("t1", work)
			id, _, _ := p.startParts()
			p.step("awaiting_close", id, "implement@t1")
			failure := p.fails("commit_failed", "step", "complete", id, "implement@t1")
			want(t, "nested path", get(failure, "error.details.files"), "[nested]")
			contains(t, "nested diagnostic", get(failure, "error.message"), "nested: another git repository; its content cannot be committed")
		})
	}
}

func TestParallelIgnoredNestedRepository(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [tools]\n")
	p.commit("ignore local tools")
	p.writer("t1", "git init -q tools/dep && echo joined > app.txt")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t1")
	hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ngit init -q .haro/artifacts/local\n"), 0755); err != nil {
		t.Fatal(err)
	}
	p.ok("step", "complete", id, "implement@t1")
	want(t, "work joined", p.read(filepath.Join(main, "app.txt")), "joined\n")
	if isThere(filepath.Join(main, "tools")) || isThere(filepath.Join(main, ".haro/artifacts/local")) {
		t.Fatal("excluded repositories reached the joined folder")
	}
}

func TestParallelIgnoresStagedNestedRepository(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [tools/]\n")
	p.commit("ignore local tools")
	p.writer("t1", "git init -q tools/dep && echo local > tools/dep/file && git -C tools/dep add file && git -C tools/dep commit -qm local && git add tools/dep && echo joined > app.txt")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t1")
	p.ok("step", "complete", id, "implement@t1")
	want(t, "work joined", p.read(filepath.Join(main, "app.txt")), "joined\n")
	want(t, "excluded gitlink absent from branch", p.git("-C", main, "ls-tree", "-r", "HEAD", "--", "tools"), "")
}

func TestParallelNamesExcludedGitlinkStagedByHook(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [tools]\n")
	p.commit("ignore local tools")
	p.writer("t1", "git init -q tools/dep && echo local > tools/dep/file && git -C tools/dep add file && git -C tools/dep commit -qm local && echo joined > app.txt")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t1")
	hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ngit add tools/dep\n"), 0755); err != nil {
		t.Fatal(err)
	}
	failure := p.fails("commit_failed", "step", "complete", id, "implement@t1")
	want(t, "hook-staged path", get(failure, "error.details.files"), "[tools/dep]")
	contains(t, "hook-staged diagnostic", get(failure, "error.message"), "tools/dep: another git repository; its content cannot be committed")
	want(t, "excluded gitlink absent from branch", p.git("-C", main, "ls-tree", "-r", "HEAD", "--", "tools"), "")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	p.ok("step", "complete", id, "implement@t1")
	want(t, "restored work joined", p.read(filepath.Join(main, "app.txt")), "joined\n")
}

func parallelByHand(t *testing.T) (*proj, string, string) {
	t.Helper()
	return parallelConflictProject(t, "\n    consolidate: ask")
}

func parallelConflictProject(t *testing.T, policy string) (*proj, string, string) {
	t.Helper()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+policy, 1)
	p := newProject(t, flow)
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, main, _ := p.start()
	p.closed(id, "specify")
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	return p, id, main
}
