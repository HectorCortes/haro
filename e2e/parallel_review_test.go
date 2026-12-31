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

func parallelFixture(t *testing.T, check string) *proj {
	t.Helper()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	p := newProject(t, strings.Replace(flow, "test ! -f broken", check, 1))
	p.list(items("t1", "t2"))
	return p
}

func (p *proj) writer(item, work string) {
	p.t.Helper()
	prefix := "mkdir -p .haro/artifacts/task/" + item + "; echo notes > .haro/artifacts/task/" + item + "/notes.md\n"
	p.agent("implement@"+item, prefix+work)
}

func (p *proj) startParts() (string, string, string) {
	p.t.Helper()
	id, main, branch := p.start()
	p.closed(id, "specify")
	return id, main, branch
}

func (p *proj) partStatus(id, item string) obj {
	p.t.Helper()
	return getStep(p.ok("status", id), "implement@"+item)
}

func (p *proj) partHistory(branch string, steps ...string) {
	p.t.Helper()
	var expected []string
	for _, step := range steps {
		if !strings.Contains(step, "@") {
			step = "implement@" + step
		}
		expected = append(expected, "haro(flow): "+step)
	}
	want(p.t, "part commits in order, without duplicates", p.git("log", "--reverse", "--format=%s", "main.."+branch), strings.Join(expected, "\n"))
	want(p.t, "linear history", p.git("rev-list", "--merges", "main.."+branch), "")
}

func TestParallelWritingExcludedEvidence(t *testing.T) {
	for _, action := range []string{"complete", "skip", "reopen", "feedback"} {
		t.Run(action, func(t *testing.T) {
			p := parallelFixture(t, "true")
			p.write(".gitignore", "local.env\n.env\nlarge/\n")
			config := filepath.Join(p.dir, ".haro/config.yaml")
			p.write(config, strings.NewReplacer("  ignore: []", "  ignore: [private.txt]", "  copy: []", "  copy: [.env]").Replace(p.read(config)))
			p.write(".env", "original\n")
			p.commit("configure ignored files")
			p.writer("t1", "echo first > shared")
			p.writer("t2", `echo second > shared; echo local > local.env; echo private > private.txt
mkdir large; dd if=/dev/zero of=large/blob bs=1048576 count=2 2>/dev/null`)
			id, _, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			p.write(filepath.Join(dir, ".env"), "edited\n")
			var res obj
			if action == "complete" {
				p.writer("t1", "echo first > first")
				p.item(id, "t1")
				res = p.ok("step", "complete", id, "implement@t2")
				contains(t, "excluded paths", get(res, "not_in_branch"), "local.env", "private.txt", "large")
				contains(t, "kept folder warning", get(res, "execution.warnings"), dir, ".env")
				want(t, "copied file preserved", p.read(filepath.Join(dir, ".env")), "edited\n")
				p.partHistory(branch, "t1", "t2")
			} else {
				p.item(id, "t1")
				p.fails("join_conflict", "step", "complete", id, "implement@t2")
				switch action {
				case "skip":
					res = p.ok("step", "skip", id, "implement@t2", "--reason", "leave it out")
				case "reopen":
					res = p.ok("step", "reopen", id, "implement@t2")
				case "feedback":
					p.writer("t2", "echo retry > retry")
					res = p.step("awaiting_close", id, "implement@t2", "--feedback", "write again")
				}
				p.partHistory(branch, "t1")
				kept := dir
				if action != "skip" {
					kept = dir + ".kept-1-1"
				}
				contains(t, "kept folder disclosed", dump(res), kept, ".env")
				want(t, "edited copy survived", p.read(filepath.Join(kept, ".env")), "edited\n")
			}
			evidence := filepath.Join(p.run(id), "attempts", "implement@t2", "1")
			contains(t, "excluded files are disclosed", dump(res), "not in the branch", "local.env", "private.txt", "large", evidence)
			for name, content := range map[string]string{"local.env": "local\n", "private.txt": "private\n"} {
				want(t, name, p.read(filepath.Join(evidence, "not_in_branch", name)), content)
			}
			if isThere(filepath.Join(evidence, "not_in_branch", "large", "blob")) {
				t.Fatal("large ignored file was copied")
			}
			if action != "complete" {
				want(t, "produced notes", p.read(filepath.Join(evidence, "produced", "task/t2/notes.md")), "notes\n")
			}
		})
	}
}

func TestParallelWritingRecoveryIsLocal(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			p := parallelFixture(t, "true")
			p.writer("t1", "echo first > first")
			p.writer("t2", "echo second > second")
			id, _, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			base := p.git("rev-parse", branch)
			journal := filepath.Join(p.run(id), "steps", "implement@t2.join")
			p.write(journal, fmt.Sprintf(`{"Base":%q,"Tip":%q}`, base, base))
			indexLock := filepath.Join(p.git("-C", dir, "rev-parse", "--absolute-git-dir"), "index.lock")
			if missing {
				p.git("worktree", "remove", "--force", dir)
			} else {
				p.write(indexLock, "git is busy")
			}
			status := p.ok("status", id)
			if missing {
				if isThere(journal) {
					t.Fatal("missing folder left a join journal")
				}
			} else {
				contains(t, "recovery warning", get(status, "warnings"), "implement@t2", "index.lock", dir)
				for _, action := range []string{"complete", "run", "reopen", "skip"} {
					args := []string{"step", action, id, "implement@t2"}
					switch action {
					case "reopen":
						args = append(args, "--feedback", "retry")
					case "skip":
						args = append(args, "--reason", "retry")
					}
					p.fails("join_recovery_failed", args...)
				}
				want(t, "uncommitted work preserved", p.read(filepath.Join(dir, "second")), "second\n")
			}
			p.item(id, "t1")
			p.ok("cancel", id)
			p.ok("resume", id)
			if !missing {
				if err := os.Remove(indexLock); err != nil {
					t.Fatal(err)
				}
				p.ok("step", "complete", id, "implement@t2")
			} else {
				p.ok("step", "reopen", id, "implement@t2", "--feedback", "restore missing work")
				p.closed(id, "implement@t2")
			}
			p.step("completed", id, "test@t2")
			p.partHistory(branch, "t1", "t2")
		})
	}
}

func TestParallelWritingJoinedPartReopensWithItsWork(t *testing.T) {
	p := parallelFixture(t, "true")
	p.writer("t1", "echo first > first")
	id, _, branch := p.startParts()
	p.item(id, "t1")
	p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "check the work")
	p.fails("invalid_state", "step", "skip", id, "implement@t1", "--reason", "leave out")
	want(t, "joined code still needs its check", p.status(id, "test@t1"), "pending")
	p.writer("t1", "test -f first || exit 3")
	p.item(id, "t1")
	contains(t, "prior work context", p.prompt("implement@t1"), "already joined")
	lacks(t, "prior work is present", p.prompt("implement@t1"), "Earlier unjoined work is absent")
	p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "again after no-op")
	p.fails("invalid_state", "step", "skip", id, "implement@t1", "--reason", "leave out")
	p.partHistory(branch, "t1")
}

func TestParallelWritingNextOffersDetachedFailureRetry(t *testing.T) {
	p := parallelFixture(t, "true")
	p.writer("t1", `RESULT='{"outcome":"fail","summary":"try again","findings":[]}'`)
	id, _, branch := p.startParts()
	p.step("failed", id, "implement@t1")
	contains(t, "failure retry can detach", get(p.ok("status", id), "next"), "implement@t1 --feedback <text> --detach")
	p.writer("t1", "touch first")
	p.step("awaiting_close", id, "implement@t1", "--feedback", "try again")
	p.ok("step", "complete", id, "implement@t1")
	p.step("completed", id, "test@t1")
	p.partHistory(branch, "t1")
}

func TestParallelWritingRecordedJoinWithKeptFolder(t *testing.T) {
	p := parallelFixture(t, "true")
	p.writer("t1", "echo first > first; git init -q nested; echo local > nested/file")
	id, _, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t1")
	dir := get(p.partStatus(id, "t1"), "worktree")
	// Git cannot stage a nested repository without a commit. Exclude it from the join.
	p.git("-C", dir, "config", "core.excludesFile", filepath.Join(p.dir, "exclude"))
	p.write("exclude", "nested/\n")
	res := p.ok("step", "complete", id, "implement@t1")
	contains(t, "kept repository", get(res, "execution.warnings"), dir, "nested")
	if isThere(filepath.Join(p.run(id), "steps", "implement@t1.join")) {
		t.Fatal("recorded part still has a join journal")
	}
	want(t, "nested repository survived", p.read(filepath.Join(dir, "nested/file")), "local\n")
	p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "change the first item")
	p.list(items("t1=Changed", "t2"))
	p.closed(id, "specify")
	// A journal left by an earlier build must never undo a later list reset.
	head := p.git("rev-parse", branch)
	p.write(filepath.Join(p.run(id), "steps", "implement@t1.join"), fmt.Sprintf(`{"Joined":%q}`, head))
	want(t, "list reset survived the old journal", p.status(id, "implement@t1"), "pending")
	p.writer("t1", "test -f first && echo retry > retry || exit 2")
	p.item(id, "t1")
	want(t, "nested repository survived replacement", p.read(filepath.Join(dir+".kept-1-1", "nested/file")), "local\n")
	p.partHistory(branch, "t1", "t1")
	want(t, "joined files", p.git("diff", "--name-only", "main", branch), "first\nretry")
}

func TestParallelWritingCombinedCheckAndReopen(t *testing.T) {
	p := parallelFixture(t, "! { test -f first && test -f incompatible; }")
	p.writer("t1", "echo first > first")
	p.writer("t2", "test ! -f first || exit 2; echo second > second; touch incompatible")
	id, _, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	dir := get(p.partStatus(id, "t2"), "worktree")
	p.ok("step", "reopen", id, "implement@t2", "--feedback", "check the existing work")
	p.writer("t2", "test -f second && test ! -f first || exit 2")
	p.step("awaiting_close", id, "implement@t2")
	want(t, "reopen reused the part folder", get(p.partStatus(id, "t2"), "worktree"), dir)
	p.item(id, "t1")
	p.ok("step", "complete", id, "implement@t2")
	p.step("failed", id, "test@t2")
	p.ok("step", "reopen", id, "implement@t2", "--cascade", "--feedback", "remove the incompatibility")
	p.writer("t2", "test -f first && test -f second && rm incompatible || exit 2")
	p.item(id, "t2")
	p.agent("verify", "test -f first && test -f second || exit 2")
	want(t, "execution finished", get(p.closed(id, "verify"), "execution.status"), "completed")
	contains(t, "report records the failed check and the join", dump(p.ok("report", id)), "test@t2", "step_reopened", "step_completed", "failed")
	p.partHistory(branch, "t1", "t2", "t2")
	want(t, "only the two surviving changes", p.git("diff", "--name-only", "main", branch), "first\nsecond")
	for _, file := range []string{"first", "second"} {
		want(t, file+" added once", p.git("rev-list", "--count", "main.."+branch, "--", file), "1")
	}
}

func TestParallelWritingFileOperationsAndMainChanges(t *testing.T) {
	p := parallelFixture(t, "true")
	p.write("old", "rename me\n")
	p.write("obsolete", "delete me\n")
	p.commit("old files")
	p.writer("t1", "echo identical > common; echo first > first")
	p.writer("t2", "echo identical > common; mv old renamed; rm obsolete; echo new > new")
	id, main, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.write(filepath.Join(main, "old"), "overlapping local edit\n")
	p.write(filepath.Join(main, "unrelated"), "unrelated local edit\n")
	before := p.git("rev-parse", branch)
	blocked := p.fails("unclosed_changes", "step", "complete", id, "implement@t2")
	contains(t, "overlap is named", get(blocked, "error.details.files"), "old")
	want(t, "join failure left the ref alone", p.git("rev-parse", branch), before)
	want(t, "local edit survived", p.read(filepath.Join(main, "old")), "overlapping local edit\n")
	p.write(filepath.Join(main, "old"), "rename me\n")
	p.ok("step", "complete", id, "implement@t2")
	want(t, "unrelated edit survived", p.read(filepath.Join(main, "unrelated")), "unrelated local edit\n")
	if err := os.Remove(filepath.Join(main, "unrelated")); err != nil {
		t.Fatal(err)
	}
	p.step("completed", id, "test@t2")
	p.partHistory(branch, "t1", "t2")
	want(t, "exact changes", p.git("diff", "--name-status", "-M", "main", branch), "A\tcommon\nA\tfirst\nA\tnew\nD\tobsolete\nR100\told\trenamed")
	want(t, "same change joined once", p.git("rev-list", "--count", "main.."+branch, "--", "common"), "1")
}

func TestParallelWritingIdenticalPartHasNoSecondCommit(t *testing.T) {
	p := parallelFixture(t, "true")
	for _, item := range []string{"t1", "t2"} {
		p.writer(item, "echo identical > common")
	}
	id, _, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.ok("step", "complete", id, "implement@t2")
	p.step("completed", id, "test@t2")
	p.partHistory(branch, "t1")
	want(t, "common contents", p.git("show", branch+":common"), "identical")
}

func TestParallelWritingKillDuringJoin(t *testing.T) {
	for _, phase := range []string{"before", "after", "after with missing folder"} {
		t.Run(phase, func(t *testing.T) {
			after := phase != "before"
			p := parallelFixture(t, "true")
			p.writer("t1", "echo first > first")
			p.writer("t2", "echo second > second")
			id, _, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			p.item(id, "t1")
			command := "cherry-pick --no-commit"
			if after {
				command = "merge --ff-only"
			}
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(p.bins, "git")
			script := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in *' %s '*) %q \"$@\" && kill -KILL \"$PPID\"; exit $?;; esac\nexec %q \"$@\"\n", command, git, git)
			if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := p.cmd("step", "complete", id, "implement@t2").CombinedOutput(); err == nil || !strings.Contains(err.Error(), "killed") {
				t.Fatalf("expected interrupted join, got %v: %s", err, out)
			}
			if err := os.Remove(wrapper); err != nil {
				t.Fatal(err)
			}
			if !isThere(filepath.Join(p.run(id), "steps", "implement@t2.join")) {
				t.Fatal("join did not leave its journal")
			}
			if phase == "after with missing folder" {
				p.git("worktree", "remove", "--force", dir)
			}
			if after {
				p.partHistory(branch, "t1", "t2")
				want(t, "advanced join was recorded", p.status(id, "implement@t2"), "completed")
			} else {
				p.partHistory(branch, "t1")
				want(t, "join restored for retry", p.status(id, "implement@t2"), "awaiting_close")
				want(t, "restored contents", p.read(filepath.Join(dir, "second")), "second\n")
				if isThere(filepath.Join(dir, "first")) {
					t.Fatal("the part still contains the joined tip")
				}
				p.ok("step", "complete", id, "implement@t2")
			}
			p.step("completed", id, "test@t2")
			p.partHistory(branch, "t1", "t2")
			want(t, "joined files", p.git("diff", "--name-only", "main", branch), "first\nsecond")
		})
	}
}

func TestParallelWritingStopOnePart(t *testing.T) {
	for _, action := range []string{"cancel", "kill"} {
		t.Run(action, func(t *testing.T) {
			p := parallelFixture(t, "true")
			p.writer("t1", `echo first > first; touch "$FAKE/first-ready"
i=0; while [ ! -f "$FAKE/releases" ] && [ "$i" -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$FAKE/releases" || exit 3`)
			p.writer("t2", `echo second > second; touch "$FAKE/second-ready"
exec sleep 60`)
			id, _, branch := p.startParts()
			t.Cleanup(func() { _, _ = p.cmd("cancel", id).CombinedOutput() })
			p.begin(id, "implement@t1")
			cmd := p.cmd("step", "run", id, "implement@t2")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			for _, marker := range []string{"first-ready", "second-ready"} {
				waitFor(t, marker, func() bool { return isThere(filepath.Join(p.fake, marker)) })
			}
			if action == "cancel" {
				p.ok("step", "cancel", id, "implement@t2")
			} else if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			want(t, "other step still running", p.status(id, "implement@t1"), "running")
			want(t, "stopped step", p.status(id, "implement@t2"), "failed")
			p.write(filepath.Join(p.fake, "releases"), "yes")
			waitStepStatus(t, p, id, "implement@t1", "awaiting_close")
			p.ok("step", "complete", id, "implement@t1")
			p.step("completed", id, "test@t1")
			p.writer("t2", "test -f second || exit 3")
			p.item(id, "t2")
			p.partHistory(branch, "t1", "t2")
			want(t, "joined files", p.git("diff", "--name-only", "main", branch), "first\nsecond")
		})
	}
}

func TestParallelWritingGroupInIncludedWorkflow(t *testing.T) {
	p := newProject(t, "version: 1\nsteps:\n  - {id: child, type: workflow, workflow: child}\n")
	p.nested("child", strings.Replace(strings.TrimPrefix(itemsFlow, "version: 1\n"), "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1))
	for _, name := range []string{"design", "implement", "verify"} {
		p.write(".haro/workflows/child/steps/"+name+".md", "Instructions")
	}
	p.agent("child.specify", `mkdir -p .haro/artifacts/child; echo spec > .haro/artifacts/child/spec.md; printf '%s' '`+items("t1", "t2")+`' > .haro/artifacts/child/tasks.json`)
	for _, item := range []string{"t1", "t2"} {
		path := ".haro/artifacts/child/task/" + item
		p.agent("child.implement@"+item, "mkdir -p "+path+"; echo notes > "+path+"/notes.md; touch "+item)
	}
	child := filepath.Join(p.dir, ".haro/workflows/child/workflow.yaml")
	p.write(child, strings.Replace(p.read(child), ".haro/artifacts/task/", ".haro/artifacts/child/task/", 1))
	p.commit("include parallel child")
	contains(t, "doctor checked valid workflows", dump(p.ok("doctor")), "workflows")
	contains(t, "describe lists overlapping parts", dump(p.ok("workflows", "describe", "flow")), "child.implement")
	id, _, branch := p.start()
	p.closed(id, "child.specify")
	p.step("awaiting_close", id, "child.implement@t2")
	p.closed(id, "child.implement@t1")
	p.step("completed", id, "child.test@t1")
	p.ok("step", "complete", id, "child.implement@t2")
	p.step("completed", id, "child.test@t2")
	p.partHistory(branch, "child.implement@t1", "child.implement@t2")
	want(t, "joined files", p.git("diff", "--name-only", "main", branch), "t1\nt2")
}
