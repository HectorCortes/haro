//go:build !windows

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const completeDir = ".haro/workflows/complete"

func TestIncludedWorkflowDefaults(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	list := p.ok("workflows", "list")["workflows"].([]any)
	if len(list) != 2 {
		t.Fatalf("want two included workflows, got %v", list)
	}
	for i, name := range []string{"complete", "feature"} {
		entry := list[i]
		want(t, "name", get(entry, "name"), name)
		contains(t, name+" description", get(entry, "description"), []string{"For large changes.", "For small changes."}[i])
		w := p.ok("workflows", "describe", name)
		steps := w["steps"].([]any)
		if name == "complete" {
			steps = append(steps, getStep(w, "task")["steps"].([]any)...)
			view := w["at_the_same_time"]
			want(t, "complete has no independent writing steps", get(view, "alone"), "")
			want(t, "the four reviews can overlap", get(view, "steps"), "[map[step:risk with:[reliability resilience readability]] map[step:reliability with:[risk resilience readability]] map[step:resilience with:[risk reliability readability]] map[step:readability with:[risk reliability resilience]]]")
		}
		for _, step := range steps {
			switch get(step, "type") {
			case "group":
				continue
			case "agent":
				agents := step.(obj)["agents"].([]any)
				want(t, get(step, "id")+" agents", dump(agents), dump([]obj{{"harness": "claude"}, {"harness": "opencode"}}))
			default:
				t.Fatalf("unexpected default step: %v", step)
			}
		}
	}
	want(t, "second init", get(p.ok("init"), "created"), "[]")
	if err := os.RemoveAll(filepath.Join(p.dir, completeDir)); err != nil {
		t.Fatal(err)
	}
	want(t, "init after intentional removal", get(p.ok("init"), "created"), "[]")
	p.fails("workflow_not_found", "workflows", "describe", "complete")
}

func getStep(w obj, id string) obj {
	for _, step := range w["steps"].([]any) {
		if get(step, "id") == id {
			return step.(obj)
		}
	}
	return nil
}

func TestAddIncludedWorkflow(t *testing.T) {
	t.Parallel()
	p := newProject(t, flow)
	want(t, "init leaves custom workflows alone", get(p.ok("init"), "created"), "[]")
	for _, name := range []string{"feature", "complete"} {
		p.fails("workflow_not_found", "workflows", "describe", name)
	}
	for _, name := range []string{"../x", "flow", "unknown"} {
		v := p.fails("workflow_not_included", "workflows", "add", name)
		contains(t, "included names", get(v, "error.message"), name, "complete, feature")
	}
	contains(t, "usage", get(p.fails("invalid_argument", "workflows", "add"), "error.message"), "haro workflows add <workflow>")

	v := p.ok("workflows", "add", "complete")
	want(t, "workflow", get(v, "workflow"), "complete")
	want(t, "checkout", get(v, "project"), p.dir)
	contains(t, "next actions", dump(v["next"]), completeDir+"/workflow.yaml", "commit "+completeDir, "haro workflows describe complete")
	want(t, "only the bundled folder was added", p.git("status", "--porcelain"), "?? "+completeDir+"/")
	p.ok("workflows", "describe", "complete")

	fresh := newProject(t, "")
	paths := strings.Split(fresh.git("ls-files", completeDir), "\n")
	created := v["created"].([]any)
	if len(created) != len(paths) {
		t.Fatalf("created %v, want %v", created, paths)
	}
	for i, path := range paths {
		want(t, "created path", created[i].(string), path)
		want(t, path, p.read(filepath.Join(p.dir, path)), fresh.read(filepath.Join(fresh.dir, path)))
	}
	p.write(completeDir+"/instructions.md", "local instructions")
	contains(t, "already exists", get(p.fails("workflow_exists", "workflows", "add", "complete"), "error.message"), completeDir)
	want(t, "edited file preserved", p.read(filepath.Join(p.dir, completeDir, "instructions.md")), "local instructions")

	for _, kind := range []string{"empty folder", "file", "link"} {
		t.Run(kind, func(t *testing.T) {
			p := newProject(t, flow)
			path := filepath.Join(p.dir, completeDir)
			var err error
			switch kind {
			case "empty folder":
				err = os.Mkdir(path, 0o755)
			case "file":
				err = os.WriteFile(path, []byte("keep me"), 0o644)
			case "link":
				err = os.Symlink("missing", path)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			p.fails("workflow_exists", "workflows", "add", "complete")
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() {
				t.Fatalf("existing %s changed: %v, %v", kind, after, err)
			}
		})
	}
}

func TestAddIncludedWorkflowProjectBoundaries(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	cmd := p.cmd("workflows", "add", "complete")
	cmd.Dir = wt
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add from worktree: %v\n%s", err, out)
	}
	if !isThere(filepath.Join(p.dir, completeDir)) || isThere(filepath.Join(wt, completeDir)) {
		t.Fatal("add from a worktree must write to the owning checkout")
	}
	p.env = append(p.env, "HARO_STEP=implement")
	p.fails("inside_step", "workflows", "add", "feature")
	p.env = p.env[:len(p.env)-1]
	p.ok("cancel", id)
	if err := os.RemoveAll(filepath.Join(p.dir, ".haro/workflows")); err != nil {
		t.Fatal(err)
	}
	p.ok("workflows", "add", "feature")
	p.ok("workflows", "describe", "feature")
	if err := os.Remove(filepath.Join(p.dir, ".haro/config.yaml")); err != nil {
		t.Fatal(err)
	}
	p.fails("not_initialized", "workflows", "add", "complete")
}

func startComplete(p *proj) (id, wt, branch string) {
	p.t.Helper()
	p.agent("explore", `echo EXPLORED > .haro/artifacts/exploration.md`)
	p.list(items("t1", "t2"))
	p.agent("implement@t1", `echo broken > t1.txt`)
	p.agent("implement@t2", `echo second > t2.txt`)
	p.agent("verify", `test -f t1.txt && test -f t2.txt || exit 1
echo VERIFIED > .haro/artifacts/verification.md`)
	p.agent("fix", `echo fixed > t1.txt; echo CORRECTED > .haro/artifacts/correction.md`)
	p.agent("check", `test "$(cat t1.txt)" = fixed || exit 1
echo CHECKED > .haro/artifacts/check.md`)
	v := p.ok("run", "complete", "--task", "Implement two changes")
	id, wt, branch = get(v, "execution_id"), get(v, "worktree"), get(v, "branch")
	p.closed(id, "explore")
	p.closed(id, "specify")
	return id, wt, branch
}

func skipComplete(p *proj, id string, steps ...string) {
	p.t.Helper()
	for _, step := range steps {
		p.ok("step", "skip", id, step, "--reason", "not needed for this change")
	}
}

func TestCompleteIncludedWorkflow(t *testing.T) {
	t.Parallel()
	for _, harness := range []string{"claude", "opencode"} {
		t.Run(harness, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "")
			dir := p.folder("path")
			if err := os.Symlink(filepath.Join(p.bins, harness), filepath.Join(dir, harness)); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"git", "ls", "wc", "cat", "mv", "tr", "grep", "mkdir", "touch", "sleep"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
					t.Fatal(err)
				}
			}
			p.env = append(p.env, "PATH="+dir)
			id, wt, branch := startComplete(p)
			for _, step := range []string{"implement@t1", "implement@t2", "verify"} {
				p.closed(id, step)
			}
			const release = `touch "$FAKE/$HARO_STEP-start"
i=0; while [ ! -f "$FAKE/release" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done
test -f "$FAKE/release" || exit 1
`
			p.agent("risk", release+`RESULT='{"outcome":"fail","summary":"found defect","findings":[]}'`)
			p.agent("reliability", release+`echo CLEAR > .haro/artifacts/reliability.md`)
			t.Cleanup(func() { p.write(filepath.Join(p.fake, "release"), "") })
			p.begin(id, "risk")
			p.begin(id, "reliability")
			for _, review := range []string{"risk", "reliability"} {
				waitFor(t, review+" started", func() bool { return isThere(filepath.Join(p.fake, review+"-start")) })
			}
			p.fails("too_many_running", "step", "run", id, "resilience")
			p.write(filepath.Join(p.fake, "release"), "")
			for _, review := range []string{"risk", "reliability"} {
				p.ok("step", "wait", id, review, "--timeout", "30")
			}
			want(t, "failed review", p.status(id, "risk"), "failed")
			contains(t, "failure reason", p.states(id), "risk:failed(reported_failure)")
			p.ok("step", "complete", id, "reliability")
			p.agent("risk", `echo DEFECT-IN-T1 > .haro/artifacts/risk.md`)
			p.step("awaiting_close", id, "risk", "--feedback", "Finding a defect is a pass")
			contains(t, "review feedback", p.prompt("risk"), "Finding a defect is a pass")
			p.ok("step", "complete", id, "risk")
			skipComplete(p, id, "resilience", "readability")
			p.closed(id, "fix")
			contains(t, "defect reaches fix", p.prompt("fix"), "DEFECT-IN-T1")
			end := p.closed(id, "check")
			want(t, "execution", get(end, "execution.status"), "completed")
			if isThere(wt) {
				t.Fatal("finished execution left its worktree")
			}
			want(t, "changed files", p.git("diff", "--name-only", "main", branch), "t1.txt\nt2.txt")
			want(t, "corrected file", p.git("show", branch+":t1.txt"), "fixed")
			for _, call := range strings.Fields(p.calls()) {
				if !strings.HasPrefix(call, harness+"-") {
					t.Fatalf("unexpected CLI call: %s", call)
				}
			}
		})
	}
}

func TestCompleteIncludedOptionalTests(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	path := completeDir + "/workflow.yaml"
	yaml := p.read(filepath.Join(p.dir, path))
	yaml = strings.NewReplacer(
		"      # - id: test\n      #   type: command\n      #   depends_on: [implement]\n      #   run: npm test",
		"      - id: test\n        type: command\n        depends_on: [implement]\n        run: test -f task-tests-pass",
		"  # - id: test_fix\n  #   type: command\n  #   depends_on: [fix]\n  #   run: npm test",
		"  - id: test_fix\n    type: command\n    depends_on: [fix]\n    run: test -f fix-tests-pass",
		"    depends_on: [fix]\n    agents:", "    depends_on: [test_fix]\n    agents:",
	).Replace(yaml)
	p.write(path, yaml)
	p.commit("enable project tests")
	id, _, _ := startComplete(p)
	p.closed(id, "implement@t1")
	p.step("failed", id, "test@t1")
	p.fails("dependencies_pending", "step", "run", id, "implement@t2")
	p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "project tests failed")
	p.agent("implement@t1", `echo broken > t1.txt; touch task-tests-pass`)
	p.closed(id, "implement@t1")
	p.step("completed", id, "test@t1")
	p.closed(id, "implement@t2")
	p.fails("dependencies_pending", "step", "run", id, "verify")
	p.step("completed", id, "test@t2")
	p.closed(id, "verify")
	p.agent("risk", `echo DEFECT-IN-T1 > .haro/artifacts/risk.md`)
	p.closed(id, "risk")
	skipComplete(p, id, "reliability", "resilience", "readability")
	p.closed(id, "fix")
	p.step("failed", id, "test_fix")
	p.fails("dependencies_pending", "step", "run", id, "check")
	p.fails("invalid_state", "step", "skip", id, "test_fix", "--reason", "test failed")
	p.ok("step", "reopen", id, "fix", "--cascade", "--feedback", "correction tests failed")
	p.agent("fix", `echo fixed > t1.txt; touch fix-tests-pass; echo CORRECTED > .haro/artifacts/correction.md`)
	p.closed(id, "fix")
	p.step("completed", id, "test_fix")
	want(t, "execution", get(p.closed(id, "check"), "execution.status"), "completed")
}

func TestCompleteIncludedEndings(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"no defects", "correct again", "accept findings"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, "")
			id, wt, _ := startComplete(p)
			for _, step := range []string{"implement@t1", "implement@t2", "verify"} {
				p.closed(id, step)
			}
			p.agent("risk", `echo DEFECT-IN-T1 > .haro/artifacts/risk.md`)
			if ending == "no defects" {
				p.agent("risk", `echo CLEAR > .haro/artifacts/risk.md`)
			}
			p.closed(id, "risk")
			skipComplete(p, id, "reliability", "resilience", "readability")
			if ending == "no defects" {
				skipComplete(p, id, "fix", "check")
			} else {
				p.agent("fix", `echo still-broken > t1.txt; echo TRIED > .haro/artifacts/correction.md`)
				p.closed(id, "fix")
				p.agent("check", `if [ "$(cat t1.txt)" = fixed ]; then
  echo CHECKED > .haro/artifacts/check.md
else
  RESULT='{"outcome":"fail","summary":"defect remains","findings":[]}'
fi`)
				want(t, "check failure", get(p.step("failed", id, "check"), "reason"), "reported_failure")
				if ending == "correct again" {
					p.ok("step", "reopen", id, "fix", "--cascade", "--feedback", "defect remains")
					p.agent("fix", `echo fixed > t1.txt; echo CORRECTED > .haro/artifacts/correction.md`)
					p.closed(id, "fix")
					p.closed(id, "check")
				} else {
					p.ok("step", "skip", id, "check", "--reason", "user accepts remaining defect")
				}
			}
			want(t, "execution", get(p.ok("status", id), "status"), "completed")
			if isThere(wt) {
				t.Fatal("finished execution left its worktree")
			}
		})
	}
}
