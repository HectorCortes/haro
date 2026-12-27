//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Each test pins a loss of work or control found by independent review.

func TestSimultaneousRunsCannotShareABranch(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	p.git("branch", "feat")
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := p.cmd("run", "flow", "--branch", "feat")
			_ = cmd.Run()
			codes[i] = cmd.ProcessState.ExitCode()
		}()
	}
	wg.Wait()
	started := 0
	for _, c := range codes {
		if c == 0 {
			started++
		}
	}
	if started != 1 {
		t.Fatalf("want exactly one execution on the branch, got %d", started)
	}
}

func TestBranchBeingRebasedIsInUse(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	p.git("switch", "-qc", "feat")
	p.write("app.txt", "feat\n")
	p.commit("feat")
	p.git("switch", "-q", "main")
	p.write("app.txt", "main\n")
	p.commit("main")
	p.git("switch", "-q", "feat")
	cmd := p.cmd()
	cmd.Path, cmd.Args = "/usr/bin/git", []string{"git", "rebase", "main"}
	if cmd.Run() == nil {
		t.Fatal("the rebase must stop on a conflict")
	}
	p.fails("branch_in_use", "run", "flow", "--branch", "feat")
}

func TestTagWithTheSameNameAsTheBranch(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	p.git("branch", "feat")
	p.write("later.txt", "x")
	p.commit("later")
	p.git("tag", "feat")
	id, _, _ := p.start("--branch", "feat")
	p.step("completed", id, "a")
	want(t, "commits go to the branch", p.git("rev-list", "--count", "refs/heads/feat"), "2")
}

func TestNestedRepositoriesAreNotLost(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "mkdir lib; cd lib; git init -q; echo x > f; git add f; git commit -qm x; cd ..; git add -A 2>/dev/null"}
`)
	id, wt, _ := p.start()
	contains(t, "embedded", get(p.step("failed", id, "a"), "reason"), "lib")
	want(t, "kept", p.read(wt+"/lib/f"), "x\n")

	sub := filepath.Join(filepath.Dir(p.dir), "sub")
	p.git("init", "-q", "-b", "main", sub)
	p.git("-C", sub, "commit", "-q", "--allow-empty", "-m", "sub")
	p.git("-c", "protocol.file.allow=always", "submodule", "--quiet", "add", sub, "sub")
	p.write(".haro/workflows/flow/workflow.yaml", `version: 1
steps:
  - {id: a, type: command, run: "git -c protocol.file.allow=always submodule --quiet update --init; eval $DO"}
`)
	p.commit("submodule")
	p.env = append(p.env, "DO=true")
	id, wt, _ = p.start()
	p.step("completed", id, "a")
	if isThere(wt) {
		t.Fatal("an untouched submodule must not keep the worktree")
	}
	p.env = append(p.env, "DO=cd sub; echo y > g; git add g; git commit -qm y")
	id, wt, _ = p.start()
	v := p.step("completed", id, "a")
	contains(t, "warning", get(v, "execution.warnings"), "sub")
	want(t, "kept", p.read(wt+"/sub/g"), "y\n")
}

func TestHiddenAndUnsavedFilesAreNotLost(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: 'eval "$DO"'}
`)
	p.write(".gitignore", "local/\n")
	p.write("local/s.txt", "s\n")
	p.write("tool/t.txt", "t\n")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  copy: [local]\n  ignore: [tool]\n")
	p.commit("config")
	run := func(do string) (obj, string, string) {
		t.Helper()
		p.env = append(p.env, "DO="+do)
		id, wt, branch := p.start()
		return p.step("completed", id, "a"), wt, branch
	}
	_, wt, branch := run("git update-index --skip-worktree app.txt; echo hidden > app.txt")
	want(t, "hidden edit is committed", p.git("show", branch+":app.txt"), "hidden")
	if isThere(wt) {
		t.Fatal("nothing is unsaved, so the worktree must be removed")
	}
	v, wt, _ := run("echo edited > local/s.txt")
	contains(t, "copied file", get(v, "execution.warnings"), "local/s.txt")
	want(t, "kept", p.read(wt+"/local/s.txt"), "edited\n")
	v, wt, _ = run("echo edited > tool/t.txt")
	contains(t, "tracked file under ignore", get(v, "execution.warnings"), "tool/t.txt")
	want(t, "kept", p.read(wt+"/tool/t.txt"), "edited\n")
	v, _, _ = run("echo note > .haro/artifacts/extra.md")
	contains(t, "undeclared artifact", get(v, "not_in_branch"), "extra.md")
	want(t, "saved", p.read(filepath.Join(p.run(get(v, "execution.execution_id")), "leftover", "extra.md")), "note\n")
}

func TestWorkOfAnotherOpenStepNeedsAcceptance(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: c, type: command, run: "test -f ok-c || { touch ok-c; exit 1; }"}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
`)
	id, _, branch := p.start()
	p.step("failed", id, "c")
	v := p.fails("unclosed_changes", "step", "run", id, "implement")
	contains(t, "message", get(v, "error.message"), "ok-c", "--accept-changes")
	p.agent("implement", `echo half > half.txt; FAIL=x`)
	want(t, "disclosed", get(p.step("failed", id, "implement", "--accept-changes"), "carried_changes"), "[ok-c]")
	p.fails("unclosed_changes", "step", "run", id, "c")
	want(t, "nothing was committed", p.git("rev-list", "--count", "main.."+branch), "0")
}

func TestMergeWithoutChangesIsRecorded(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "git merge -q --no-commit --no-ff -s ours other"}
`)
	p.git("switch", "-qc", "other")
	p.write("o.txt", "o")
	p.commit("other")
	p.git("switch", "-q", "main")
	id, _, branch := p.start()
	p.step("completed", id, "a")
	want(t, "merged", p.git("merge-base", "other", branch), p.git("rev-parse", "other"))
}

func TestArtifactsFolderReplacedByALink(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", `rm -rf .haro/artifacts; ln -s .. .haro/artifacts; echo D > design.md`)
	want(t, "reason", get(p.step("failed", id, "design"), "reason"), "invalid_result")
	p.fails("invalid_artifacts", "step", "run", id, "design")
	want(t, "nothing moved", p.read(wt+"/design.md"), "D\n")
}

func TestTimeoutReachesDetachedDescendants(t *testing.T) {
	t.Parallel()
	if !isThere("/proc/self/environ") {
		t.Skip("needs /proc")
	}
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, timeout_seconds: 1, run: "setsid sh -c 'sleep 3; touch late.txt' & sleep 30"}
`)
	id, wt, _ := p.start()
	p.step("failed", id, "a")
	time.Sleep(3 * time.Second)
	if isThere(wt + "/late.txt") {
		t.Fatal("a detached descendant survived")
	}
}

func TestCancelDuringPreparation(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"cancel"}, {"step", "cancel"}} {
		p := newFlow(t)
		p.write(".haro/config.yaml", "version: 1\nworktree:\n  setup: ['touch preparing; sleep 30']\n")
		id, wt, _ := p.start()
		cmd := p.cmd("step", "run", id, "design")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "preparation", func() bool { return isThere(wt + "/preparing") })
		began := time.Now()
		args = append(args, id)
		if args[0] == "step" {
			args = append(args, "design")
		}
		p.ok(args...)
		_ = cmd.Wait()
		if time.Since(began) > 10*time.Second || p.calls() != "" {
			t.Fatalf("cancel took %s; agents launched: %q", time.Since(began), p.calls())
		}
	}
}

func TestUsersOwnWorktreesAreLeftAlone(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	other := filepath.Join(filepath.Dir(p.dir), "other")
	p.git("worktree", "add", "-q", "-b", "mine", other)
	if err := os.Rename(other, other+"-unplugged"); err != nil {
		t.Fatal(err)
	}
	p.start()
	p.fails("branch_in_use", "run", "flow", "--branch", "mine")
	if err := os.Rename(other+"-unplugged", other); err != nil {
		t.Fatal(err)
	}
	want(t, "still works", p.git("-C", other, "branch", "--show-current"), "mine")
}

func TestArtifactOfAnEarlierAttemptIsNotAccepted(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.ok("step", "reopen", id, "design", "--feedback", "again")
	p.agent("design", ``)
	p.step("awaiting_close", id, "design")
	contains(t, "the agent still sees it", p.prompt("design"), "DESIGN-CONTENT")
	p.fails("invalid_artifacts", "step", "complete", id, "design")
}

func TestLastLineWithoutNewlineCounts(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.agent("design", `printf '{"type":"result","subtype":"success","result":"ok","permission_denials":[{"tool_name":"X"}]}'; exit 0`)
	id, _, _ := p.start()
	want(t, "denials", get(p.step("failed", id, "design"), "attempts.0.denied_permissions"), "[X]")
}

func TestSimultaneousFirstUse(t *testing.T) {
	t.Parallel()
	for range 5 {
		p := newProject(t, one)
		var wg sync.WaitGroup
		out := make([]string, 6)
		for i := range out {
			wg.Add(1)
			go func() {
				defer wg.Done()
				data, _ := p.cmd("run", "flow").Output()
				out[i] = string(data)
			}()
		}
		wg.Wait()
		for _, o := range out {
			if strings.Contains(o, `"error"`) {
				t.Fatal(o)
			}
		}
	}
}

func TestFailedCheckoutHookLeavesNoWorktree(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	hook := filepath.Join(p.dir, ".git/hooks/post-checkout")
	p.write(hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	p.fails("worktree_failed", "run", "flow")
	if n := strings.Count(p.git("worktree", "list", "--porcelain"), "worktree "); n != 1 {
		t.Fatalf("%d worktrees registered", n)
	}
}

func TestBuildFilesInASubmoduleDoNotBlockClosing(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	sub := filepath.Join(filepath.Dir(p.dir), "sub")
	p.git("init", "-q", "-b", "main", sub)
	p.git("-C", sub, "commit", "-q", "--allow-empty", "-m", "sub")
	p.git("-c", "protocol.file.allow=always", "submodule", "--quiet", "add", sub, "sub")
	p.write(".haro/workflows/flow/workflow.yaml", `version: 1
steps:
  - {id: a, type: command, run: "git -c protocol.file.allow=always submodule --quiet update --init; echo o > sub/build.o"}
`)
	p.commit("submodule")
	id, wt, _ := p.start()
	p.step("completed", id, "a")
	want(t, "kept", p.read(wt+"/sub/build.o"), "o\n")
}

func TestCancelOnlyStopsTheNamedStep(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  setup: ['touch preparing; sleep 3']\n")
	id, wt, _ := p.start()
	cmd := p.cmd("step", "run", id, "design")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "preparation", func() bool { return isThere(wt + "/preparing") })
	p.fails("invalid_state", "step", "cancel", id, "verify")
	_ = cmd.Wait()
	want(t, "design ran", p.status(id, "design"), "awaiting_close")
}

func TestStatusAfterACrashDoesNotBlockTheNextRun(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	for range 5 {
		p.agent("design", `touch started; sleep 60`)
		cmd := p.cmd("step", "run", id, "design")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the agent", func() bool { return isThere(wt + "/started") })
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		p.agent("design", ``)
		status := p.cmd("status", id)
		if err := status.Start(); err != nil {
			t.Fatal(err)
		}
		p.step("awaiting_close", id, "design")
		_ = status.Wait()
		if err := os.Remove(wt + "/started"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartCutShortCanBeResumed(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	id, wt, branch := p.start()
	// As left by a crash before the branch and the worktree were created.
	p.git("worktree", "remove", "--force", wt)
	p.git("branch", "-D", branch)
	p.ok("resume", id)
	p.step("completed", id, "a")
}
