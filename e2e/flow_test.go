//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const flow = `version: 1
description: Test flow
steps:
  - {id: design, type: agent, agents: [{harness: claude, model: m1, effort: high}], instructions: steps/design.md, produces: [design.md], skills: [skills/style.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: opencode, model: p/m2}, {harness: claude}], instructions: steps/implement.md, requires: [design.md]}
  - {id: check, type: command, depends_on: [implement], run: "test -f feature.txt && echo checked > /dev/null"}
  - {id: verify, type: agent, depends_on: [check], agents: [{harness: claude}], instructions: steps/verify.md, requires: [design.md], produces: [verification.md]}
`

func newFlow(t *testing.T) *proj { return newFlowWith(t, haroBin) }

func newFlowWith(t *testing.T, initBin string) *proj {
	p := newProjectWith(t, flow, initBin)
	p.write(".haro/skills/style.md", "SKILL-CONTENT")
	p.commit("skill")
	p.agent("design", `echo DESIGN-CONTENT > .haro/artifacts/design.md`)
	p.agent("implement", `echo feature > feature.txt; echo more >> app.txt`)
	p.agent("verify", `echo PASS > .haro/artifacts/verification.md`)
	return p
}

func TestFullFlow(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write("app.txt", "uncommitted user work\n")
	id, wt, branch := p.start("--task", "Add the feature")
	want(t, "branch", branch, "haro/flow-"+id)

	d := p.step("awaiting_close", id, "design")
	if pwd := p.fake + "/pwd-design"; isThere(pwd) { // OpenCode trusts PWD over its real directory
		want(t, "PWD", p.read(pwd), "PWD="+wt+"\n")
	}
	want(t, "carried", get(d, "carried_changes.0"), "")
	contains(t, "design prompt", p.prompt("design"), "Add the feature", "INSTRUCTIONS-design", "SKILL-CONTENT", wt+"/.haro/artifacts/design.md", "Read, Glob, Grep, Edit, Write", ".haro/artifacts/design.md", branch)
	args := p.read(p.fake + "/calls/00-claude-design.args")
	contains(t, "claude args", args, "dontAsk", "--model\nm1", "--effort\nhigh", "--allowedTools\nRead")
	p.fails("dependencies_pending", "step", "run", id, "verify")
	p.fails("dependencies_pending", "step", "run", id, "implement")
	c := p.ok("step", "complete", id, "design")
	want(t, "no code commit for a design", get(c, "commit"), "")
	want(t, "artifact", get(c, "artifacts.0.name"), "design.md")

	p.step("awaiting_close", id, "implement")
	contains(t, "implement prompt", p.prompt("implement"), "DESIGN-CONTENT", "INSTRUCTIONS-implement")
	args = p.read(p.fake + "/calls/01-opencode-implement.args")
	contains(t, "opencode args", args, "--agent\nbuild", "--model\np/m2")
	if strings.Contains(args, "--auto") {
		t.Fatal("opencode must not run with --auto")
	}
	if get(p.ok("step", "complete", id, "implement"), "commit") == "" {
		t.Fatal("implement must create a commit")
	}
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	end := p.ok("step", "complete", id, "verify")
	want(t, "execution", get(end, "execution.status"), "completed")
	if isThere(wt) {
		t.Fatal("the worktree must be removed once everything is committed")
	}

	r := p.ok("report", id)
	want(t, "Claude version", get(r, "steps.0.history.0.cli_version"), "2.1.358")
	want(t, "OpenCode version", get(r, "steps.1.history.0.cli_version"), "1.19.6")
	want(t, "command version", get(r, "steps.2.history.0.cli_version"), "")
	want(t, "changes", get(r, "changes"), "[map[path:app.txt status:modified] map[path:feature.txt status:added]]")
	want(t, "git agrees", p.git("diff", "--name-only", "main", branch), "app.txt\nfeature.txt")
	want(t, "cost", get(r, "cost_usd"), "1.25")
	want(t, "requested model", get(r, "steps.0.history.0.model"), "m1")
	want(t, "model that answered", get(r, "steps.0.history.0.models_used"), "[claude-exact-1]")
	want(t, "unknown when the CLI does not say it", get(r, "steps.1.history.0.models_used"), "")
	want(t, "user checkout untouched", p.read(p.dir+"/app.txt"), "uncommitted user work\n")
	want(t, "user branch untouched", p.git("branch", "--show-current"), "main")
	want(t, "nothing of haro is left to commit", p.git("status", "--porcelain"), "M app.txt")
}

func TestInitTemplateIsValidAndKeepsExistingFiles(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	list := p.ok("workflows", "list")["workflows"].([]any)
	want(t, "included workflows", get(list, "0.name")+" "+get(list, "1.name"), "complete feature")
	for _, entry := range list {
		want(t, get(entry, "name")+" valid", get(entry, "valid"), "true")
	}
	want(t, "steps", get(p.ok("workflows", "describe", "feature"), "steps.2.id"), "verify")
	p.write(".haro/config.yaml", "version: 1\n")
	want(t, "created again", get(p.ok("init"), "created"), "[]")
	want(t, "config kept", p.read(p.dir+"/.haro/config.yaml"), "version: 1\n")
}

func TestSuggestedTestStepWorksOnceUncommented(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	const file = ".haro/workflows/feature/workflow.yaml"
	text := p.read(p.dir + "/" + file)
	text = strings.NewReplacer("  # - id: test", "  - id: test", "  #   ", "    ", "depends_on: [implement]\n    agents", "depends_on: [test]\n    agents").Replace(text)
	p.write(file, text)
	v := p.ok("workflows", "describe", "feature")
	want(t, "step", get(v, "steps.2.id"), "test")
	want(t, "command", get(v, "steps.2.run"), "npm test")
	want(t, "verify", get(v, "steps.3.depends_on"), "[test]")
}

func TestMissingArtifactCannotBeClosed(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.agent("design", ``)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.fails("invalid_artifacts", "step", "complete", id, "design")
	want(t, "still open", p.status(id, "design"), "awaiting_close")
	p.agent("design", `mkdir -p .haro/artifacts; ln -sf /etc/hostname .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	p.fails("invalid_artifacts", "step", "complete", id, "design")
}

func TestDeniedPermissionStopsTheStepWithoutTryingAnotherAgent(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.agent("design", `DENY="npm test"; RESULT=none`)
	id, _, _ := p.start()
	v := p.step("awaiting_approval", id, "design")
	contains(t, "message", get(v, "attempts.0.message"), "run `npm test`")
	p.ok("step", "allow", id, "design")
	p.agent("design", `echo d > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `DENY="npm run x"; RESULT=none`)
	p.step("awaiting_approval", id, "implement")
	want(t, "calls", p.calls(), "claude-design claude-design opencode-implement")
}

func TestDenialOfAnOptionalToolIsOnlyRecorded(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    optional: ['Ba*']\n")
	p.agent("design", `DENY="npm test"; echo d > .haro/artifacts/design.md`+needsAccess)
	id, _, _ := p.start()
	v := p.step("failed", id, "design") // it is not asked for
	want(t, "reason", get(v, "reason"), "reported_failure")
	contains(t, "recorded", get(v, "attempts.0.denied_permissions"), "Bash(npm test)")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    optional: ['[']\n")
	p.fails("invalid_config", "status")
}

func TestAlternativesAndOverrides(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design", "--harness", "opencode", "--model", "x/y")
	contains(t, "override", p.read(p.fake+"/calls/00-opencode-design.args"), "x/y")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `[ "$1" = run ] && { echo boom >&2; exit 7; }
echo x > feature.txt`)
	v := p.step("awaiting_close", id, "implement")
	want(t, "first", get(v, "attempts.0.status")+" "+get(v, "attempts.0.reason"), "failed agent_failed")
	want(t, "first message", get(v, "attempts.0.message"), "exit status 7\nboom")
	want(t, "second", get(v, "attempts.1.status")+" "+get(v, "attempts.1.harness"), "succeeded claude")
	contains(t, "second prompt", p.prompt("implement"), "Previous attempt", "boom")

	if err := os.Remove(p.bins + "/claude"); err != nil {
		t.Fatal(err)
	}
	p.env = append(p.env, "PATH="+p.bins+":/usr/bin:/bin")
	id2, _, _ := p.start()
	p.fails("no_agent_available", "step", "run", id2, "design")
	p.fails("invalid_argument", "step", "run", id2, "design", "--harness", "gemini")
}

func TestAnAgentThatHangsGivesWayToTheNext(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, timeout_seconds: 1, agents: [{harness: opencode}, {harness: claude}], instructions: steps/implement.md}
`)
	p.agent("implement", `[ "$1" = run ] && { echo 'usage limit reached' >&2; sleep 30; }`)
	id, _, _ := p.start()
	v := p.step("awaiting_close", id, "implement")
	want(t, "first", get(v, "attempts.0.reason"), "timeout")
	contains(t, "why", get(v, "attempts.0.message"), "usage limit reached")
	want(t, "second", get(v, "attempts.1.harness"), "claude")
	contains(t, "logs are on", p.read(p.fake+"/calls/00-opencode-implement.args"), "--print-logs")
}

func TestExhaustedQuotaGivesWayAtOnce(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode}, {harness: claude}], instructions: steps/implement.md}
`)
	p.agent("implement", `[ "$1" = run ] && { echo 'level=ERROR message="stream error" error.error="AI_APICallError: Free usage limit reached. Subscribe"' >&2; sleep 60; }`)
	id, _, _ := p.start()
	began := time.Now()
	v := p.step("awaiting_close", id, "implement")
	want(t, "first", get(v, "attempts.0.reason"), "agent_failed")
	contains(t, "why", get(v, "attempts.0.message"), "Free usage limit reached")
	want(t, "second", get(v, "attempts.1.harness"), "claude")
	if time.Since(began) > 15*time.Second {
		t.Fatal("it waited for an agent that could not continue")
	}
}

func TestCommitMessageCanBeChosen(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, branch := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement", "--message", "feat: add the feature\n\nWith a reason.")
	contains(t, "message", p.git("log", "-1", "--format=%B", branch), "feat: add the feature\n\nWith a reason.\n\nHaro-Execution: "+id)
}

func TestFeedbackReopenAndCascade(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, branch := p.start()
	p.step("awaiting_close", id, "design")
	p.step("awaiting_close", id, "design", "--feedback", "SHORTER")
	contains(t, "feedback", p.prompt("design"), "SHORTER", "Previous attempt")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.agent("verify", `echo BUG > .haro/artifacts/verification.md; RESULT='{"outcome":"fail","summary":"bug"}'`)
	p.step("failed", id, "verify")

	p.fails("feedback_required", "step", "reopen", id, "implement")
	p.fails("cascade_required", "step", "reopen", id, "implement", "--feedback", "BUG-1")
	r := p.ok("step", "reopen", id, "implement", "--feedback", "BUG-1", "--cascade")
	want(t, "reset", get(r, "reset"), "[check verify]")
	p.agent("implement", `echo fixed > feature.txt`)
	p.step("awaiting_close", id, "implement", "--feedback", "BUG-2")
	contains(t, "both feedbacks", p.prompt("implement"), "BUG-1", "BUG-2")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.agent("verify", `echo PASS > .haro/artifacts/verification.md`)
	p.step("awaiting_close", id, "verify")
	contains(t, "later steps know what changed", p.prompt("verify"), "Feedback given to design", "SHORTER", "Feedback given to implement", "BUG-1", "BUG-2")
	p.ok("step", "complete", id, "verify")
	want(t, "final content", p.git("show", branch+":feature.txt"), "fixed")
	want(t, "history kept", p.git("rev-list", "--count", "main.."+branch), "2")
	if isThere(wt) {
		t.Fatal("worktree left behind")
	}
}

func TestSkip(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "true"}
  - {id: b, type: command, depends_on: [a], run: "echo b > b.txt"}
`)
	id, _, _ := p.start()
	p.fails("reason_required", "step", "skip", id, "a")
	p.ok("step", "skip", id, "a", "--reason", "not needed")
	want(t, "end", get(p.step("completed", id, "b"), "execution.status"), "completed")
	want(t, "event", get(p.ok("report", id), "events.1.detail.reason"), "not needed")
}

func TestCommandFailureKeepsEvidenceAndHidesSecrets(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, env: {MODE: strict}, run: "echo mode=$MODE; echo API_TOKEN=abcdef123456 >&2; echo kept > w.txt; exit 3"}
`)
	id, wt, _ := p.start()
	v := p.step("failed", id, "a")
	out := get(v, "attempts.0.output")
	contains(t, "output", out, "mode=strict", "API_TOKEN=***")
	want(t, "work kept", p.read(wt+"/w.txt"), "kept\n")
	contains(t, "full evidence", p.read(get(v, "attempts.0.evidence")+"/stderr.log"), "abcdef123456")
	want(t, "uncommitted shown", get(p.ok("report", id), "uncommitted_changes.0"), "w.txt")
}

func TestTimeoutKillsTheWholeTree(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, timeout_seconds: 1, run: "(sleep 3; touch late.txt) & sleep 30"}
`)
	id, wt, _ := p.start()
	began := time.Now()
	want(t, "reason", get(p.step("failed", id, "a"), "reason"), "timeout")
	if time.Since(began) > 10*time.Second {
		t.Fatal("timeout took too long")
	}
	time.Sleep(3 * time.Second)
	if isThere(wt + "/late.txt") {
		t.Fatal("a descendant survived the timeout")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

func TestInterruptedProcessKeepsClosedWorkAndResumes(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo half > half.txt; sleep 60`)
	cmd := p.cmd("step", "run", id, "implement")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	want(t, "while running", p.status(id, "implement"), "running")
	p.fails("execution_busy", "step", "run", id, "implement")
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	v := p.ok("resume", id)
	want(t, "design still closed", get(v, "steps.0.status"), "completed")
	want(t, "implement", get(v, "steps.1.status")+" "+get(v, "steps.1.reason"), "failed interrupted")
	want(t, "ready", get(v, "ready"), "[implement]")
	want(t, "partial work kept", p.read(wt+"/half.txt"), "half\n")
	p.agent("implement", `echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
	contains(t, "prompt", p.prompt("implement"), "Previous attempt", "interrupted")
	want(t, "design ran once", p.calls(), "claude-design opencode-implement opencode-implement")
}

func TestSignalStopsTheAgentAndRecordsIt(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", `echo half > half.txt; (sleep 6; touch late.txt) & sleep 60`)
	cmd := p.cmd("step", "run", id, "design")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	began := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	want(t, "recorded", get(p.ok("step", "output", id, "design"), "attempts.0.status"), "interrupted")
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("it took %s to stop", d) // it has 3 seconds to do it by itself
	}
	time.Sleep(time.Until(began.Add(7 * time.Second)))
	if isThere(wt + "/late.txt") {
		t.Fatal("a descendant survived the signal")
	}
}

func TestCommandsWorkFromInsideTheWorktree(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.dir = wt
	want(t, "same project", get(p.ok("status", id), "execution_id"), id)
}

// A command closes itself: until its work is committed it is still running.
func TestWaitForACommandToClose(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: build, type: command, run: "echo built > built.txt"}
`)
	p.write(".gitattributes", "built.txt filter=slow\n")
	// The commit waits in the filter until the test lets it go on.
	entered, release := filepath.Join(t.TempDir(), "entered"), filepath.Join(t.TempDir(), "release")
	p.git("config", "filter.slow.clean", fmt.Sprintf("echo > '%s'; n=0; while [ ! -e '%s' ] && [ $n -lt 600 ]; do sleep 0.1; n=$((n+1)); done; cat", filepath.ToSlash(entered), filepath.ToSlash(release)))
	p.commit("slow")
	id, _, branch := p.start()
	p.ok("step", "run", id, "build", "--detach")
	waitFor(t, "the commit to start", func() bool { return isThere(entered) })
	want(t, "status", get(p.ok("status", id), "steps.0.status"), "running")
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w := p.ok("step", "wait", id, "build", "--timeout", "20")
	want(t, "waited", get(w, "finished")+" "+get(w, "status"), "true completed")
	want(t, "committed", p.git("show", branch+":built.txt"), "built")
}

func TestDetachWaitAndCancel(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", `sleep 1; echo D > .haro/artifacts/design.md`)
	want(t, "detached", get(p.ok("step", "run", id, "design", "--detach", "--feedback", "HELLO"), "status"), "running")
	w := p.ok("step", "wait", id, "design", "--timeout", "20")
	want(t, "waited", get(w, "finished")+" "+get(w, "status"), "true awaiting_close")
	contains(t, "prompt", p.prompt("design"), "HELLO")
	p.ok("step", "complete", id, "design")
	p.fails("dependencies_pending", "step", "run", id, "verify", "--detach")

	p.agent("implement", `echo half > half.txt; sleep 60`)
	p.ok("step", "run", id, "implement", "--detach")
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	want(t, "wait times out", get(p.ok("step", "wait", id, "implement", "--timeout", "1"), "finished"), "false")
	v := p.ok("step", "cancel", id, "implement")
	want(t, "cancelled", get(v, "steps.1.status")+" "+get(v, "steps.1.reason"), "failed cancelled")

	p.ok("step", "run", id, "implement", "--detach")
	want(t, "execution cancelled", get(p.ok("cancel", id), "status"), "cancelled")
	want(t, "work kept", p.read(wt+"/half.txt"), "half\n")
	p.fails("execution_cancelled", "step", "run", id, "implement")
	want(t, "resumed", get(p.ok("resume", id), "ready"), "[implement]")
}

const one = `version: 1
steps:
  - {id: a, type: command, run: "echo a >> a.txt"}
  - {id: b, type: command, depends_on: [a], run: "echo b > b.txt"}
`

func TestBranches(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	first := p.git("rev-parse", "HEAD")
	p.write("second.txt", "2")
	p.commit("second")

	_, _, branch := p.start("--branch", "feat/new")
	want(t, "new from current", p.git("rev-parse", branch), p.git("rev-parse", "HEAD"))
	p.start("--branch", "feat/from-base", "--base", first)
	want(t, "new from base", p.git("rev-parse", "feat/from-base"), first)
	v := p.fails("branch_in_use", "run", "flow", "--branch", "main")
	want(t, "where", get(v, "error.details.path"), p.dir)
	p.fails("branch_in_use", "run", "flow", "--branch", "feat/new")

	p.git("branch", "existing", first)
	p.fails("branch_exists", "run", "flow", "--branch", "existing", "--base", "main")
	id, _, _ := p.start("--branch", "existing")
	p.step("completed", id, "a")
	p.step("completed", id, "b")
	want(t, "continues history", p.git("merge-base", first, "existing"), first)
	want(t, "report only its changes", get(p.ok("report", id), "changes"), "[map[path:a.txt status:added] map[path:b.txt status:added]]")
	p.fails("invalid_branch", "run", "flow", "--branch", "bad..name")
	p.fails("invalid_branch", "run", "flow", "--branch", "-f")
	p.fails("invalid_base", "run", "flow", "--branch", "x", "--base", "nope")
	if strings.Contains(p.git("branch", "--list", "x"), "x") {
		t.Fatal("a failed start must not leave a branch")
	}
}

func TestClosingOnAnotherBranchStops(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, branch := p.start()
	p.agent("design", `echo d > .haro/artifacts/design.md; git switch -qc other`)
	p.step("awaiting_close", id, "design")
	p.fails("branch_changed", "step", "complete", id, "design")
	p.git("-C", wt, "switch", "-q", branch)
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo x > feature.txt; git add .; git commit -qm own`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	want(t, "agent commits are kept", p.git("log", "-1", "--format=%s", branch), "own")
	p.git("-C", wt, "commit", "-q", "--amend", "-m", "rewritten")
	p.fails("history_rewritten", "step", "run", id, "check")
}

func TestLostWorktreeIsRestored(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	id, wt, _ := p.start()
	p.step("completed", id, "a")
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	p.ok("resume", id)
	want(t, "closed work", p.read(wt+"/a.txt"), "a\n")
	p.step("completed", id, "b")
	want(t, "end", get(p.ok("status", id), "status"), "completed")
}

func TestWorktreePreparation(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "cat local/settings.txt setup.log > result.txt; mkdir -p .tool deps; touch .tool/x deps/y"}
`)
	p.write(".gitignore", "local/\nsetup.log\ndeps/\n")
	p.write("local/settings.txt", "settings\n")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  copy: [local]\n  setup: ['echo ready > setup.log']\n  ignore: [.tool]\n")
	p.commit("config")
	id, _, branch := p.start()
	v := p.step("completed", id, "a")
	want(t, "prepared", p.git("show", branch+":result.txt"), "settings\nready")
	want(t, "files", p.git("diff", "--name-only", "main", branch), "result.txt")
	contains(t, "reported", get(v, "not_in_branch"), "deps/", ".tool", "setup.log")

	p.write(".haro/config.yaml", "version: 1\nworktree:\n  setup: ['echo nope; exit 1']\n")
	id, _, _ = p.start()
	contains(t, "setup failure", get(p.fails("setup_failed", "step", "run", id, "a"), "error.details.output"), "nope")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  copy: [app.txt]\n")
	id, _, _ = p.start()
	p.fails("setup_failed", "step", "run", id, "a")
}

func TestIgnoredFilesAreReportedOnce(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "mkdir -p .tool deps/cache only out/x; touch .tool/x deps/cache/y only/z out/x/1 out/x/2.log"}
`)
	p.write(".gitignore", ".tool\ndeps/\n*.log\n")
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [.tool, deps/cache, only/, out]\n")
	p.commit("config")
	id, _, _ := p.start()
	want(t, "reported", get(p.step("completed", id, "a"), "not_in_branch"), "[.tool/ deps/ only out]")
}

func TestAgentsSeeWhatChangedWithoutGit(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, branch := p.start()
	diff := wt + "/.haro/artifacts/changes.diff"
	p.step("awaiting_close", id, "design")
	if strings.Contains(p.prompt("design"), "changes.diff") || isThere(diff) {
		t.Fatal("nothing has changed yet")
	}
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo feature > "new ñ.txt"; echo more >> app.txt; RESULT='`+reported+`'`)
	p.step("failed", id, "implement")
	p.agent("implement", `echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
	contains(t, "changes of the earlier attempt", p.prompt("implement"), "- app.txt\n", "- new ñ.txt\n")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")

	p.agent("verify", `cp .haro/artifacts/changes.diff "$FAKE/seen"; echo broken > .haro/artifacts/changes.diff; echo V > .haro/artifacts/verification.md`)
	for range 2 { // what an agent does to the file does not reach the next one
		p.step("awaiting_close", id, "verify")
		contains(t, "prompt", p.prompt("verify"), diff)
		contains(t, "diff", p.read(p.fake+"/seen"), "+more", "+++ b/feature.txt", "+++ b/new ñ.txt")
	}
	v := p.ok("step", "complete", id, "verify")
	want(t, "not an undeclared file", get(v, "not_in_branch"), "")
	want(t, "not committed", p.git("ls-tree", "-r", "--name-only", branch, ".haro/artifacts"), "")
	if isThere(wt) {
		t.Fatal("the worktree was kept")
	}
}

func TestFailedCommitHookKeepsTheWork(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	hook := filepath.Join(p.dir, ".git/hooks/pre-commit")
	p.write(hook, "#!/bin/sh\necho hook says no; exit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	p.step("awaiting_close", id, "implement")
	contains(t, "error", get(p.fails("commit_failed", "step", "complete", id, "implement"), "error.message"), "hook says no")
	want(t, "work kept", p.read(wt+"/feature.txt"), "feature\n")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	p.ok("step", "complete", id, "implement")
}

func TestCommitTakesExactlyTheWork(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: a, type: command, run: "rm app.txt; echo 1 > 'a [x].txt'; echo two two two > :odd; mkdir .tool; touch .tool/x; git add -A"}
  - {id: b, type: command, depends_on: [a], run: "git init -q nested; touch nested/f"}
`)
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [.tool]\n")
	p.commit("config")
	id, wt, branch := p.start()
	p.step("completed", id, "a")
	want(t, "files", p.git("diff", "--name-status", "main", branch), "A\t:odd\nA\ta [x].txt\nD\tapp.txt")
	contains(t, "nested repository", get(p.step("failed", id, "b"), "reason"), "nested/")
	if !isThere(wt + "/nested/f") {
		t.Fatal("work lost")
	}
}

func TestDefinitionIsFixedAtStart(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.write(".haro/workflows/flow/steps/design.md", "CHANGED")
	p.write(".haro/workflows/flow/workflow.yaml", "broken")
	p.step("awaiting_close", id, "design")
	contains(t, "prompt", p.prompt("design"), "INSTRUCTIONS-design")
	p.fails("invalid_workflow", "run", "flow")
}

func TestAgentsCannotDriveHaro(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.env = append(p.env, "HARO_STEP=design")
	p.fails("inside_step", "step", "complete", id, "design")
	p.ok("status", id)
}

func TestInvalidDefinitions(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	step := func(rest string) string { return "version: 1\nsteps:\n  - {id: a, " + rest + "}\n" }
	for name, c := range map[string]struct{ yaml, message string }{
		"cycle":     {"version: 1\nsteps:\n  - {id: a, type: command, run: x, depends_on: [b]}\n  - {id: b, type: command, run: x, depends_on: [a]}\n", "cycle: a -> b -> a"},
		"unknown":   {step("type: command, run: x, retries: 3"), "retries"},
		"dep":       {step("type: command, run: x, depends_on: [z]"), `unknown step "z"`},
		"requires":  {step("type: command, run: x, requires: [z]"), `no step produces "z"`},
		"uses":      {step("type: command, run: x, uses: [z]"), `a.uses: no step produces "z"`},
		"both":      {"version: 1\nsteps:\n  - {id: a, type: command, run: x, produces: [z]}\n  - {id: b, type: command, run: x, depends_on: [a], requires: [z], uses: [z]}\n", `"z" is already in requires`},
		"escape":    {step("type: command, run: x, produces: [../z]"), "without '..'"},
		"reserved":  {step("type: command, run: x, produces: [Result.json]"), "reserved"},
		"changes":   {step("type: command, run: x, produces: [changes.diff]"), "reserved"},
		"harness":   {step("type: agent, agents: [{harness: gemini}], instructions: steps/design.md"), "gemini"},
		"flag":      {step("type: agent, agents: [{harness: claude, model: --x}], instructions: steps/design.md"), "invalid model"},
		"outside":   {step("type: agent, agents: [{harness: claude}], instructions: ../../../app.txt"), "instructions"},
		"version":   {"version: 9\nsteps: []\n", "version"},
		"unrelated": {"version: 1\nsteps:\n  - {id: a, type: command, run: x, produces: [z]}\n  - {id: b, type: command, run: x, requires: [z]}\n", "not in depends_on"},
	} {
		p.write(".haro/workflows/flow/workflow.yaml", c.yaml)
		contains(t, name, get(p.fails("invalid_workflow", "run", "flow"), "error.message"), c.message)
	}
}

// A tool that writes in every folder where an agent starts leaves files that
// do not belong to the task.
func TestDoesNotCommitFilesOfOtherTools(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".tool/cache", "x")
	p.write("notes.txt", "mine")
	id, _, branch := p.start()
	p.agent("design", `mkdir -p .tool .haro/artifacts; echo y > .tool/cache; echo z > new.txt; echo D > .haro/artifacts/design.md`)
	v := p.step("awaiting_close", id, "design")
	want(t, "what closing commits", get(v, "execution.uncommitted_changes"), "[.tool/cache new.txt]")
	warnings := get(v, "execution.warnings")
	contains(t, "warning", warnings, ".tool/cache", "worktree.ignore")
	if strings.Contains(warnings, "new.txt") || strings.Contains(warnings, "notes.txt") {
		t.Fatal("only the file that is in both places is suspicious: " + warnings)
	}
	refused := p.fails("unexpected_files", "step", "complete", id, "design")
	contains(t, "refusal", get(refused, "error.message"), ".tool/cache", "worktree.ignore", "--accept-changes")
	want(t, "nothing committed", p.git("rev-parse", branch), p.git("rev-parse", "main"))
	p.write(".haro/config.yaml", strings.Replace(p.read(p.dir+"/.haro/config.yaml"), "ignore: []", "ignore: [.tool]", 1))
	want(t, "no warning once ignored", get(p.ok("status", id), "warnings"), "")
	p.ok("step", "complete", id, "design")
	want(t, "files", p.git("diff", "--name-only", "main", branch), "new.txt")

	p.write("mine.txt", "draft")
	p.agent("implement", `echo done > mine.txt`)
	p.step("awaiting_close", id, "implement")
	p.fails("unexpected_files", "step", "complete", id, "implement")
	p.ok("step", "complete", id, "implement", "--accept-changes")
	want(t, "accepted", p.git("diff", "--name-only", "main", branch), "mine.txt\nnew.txt")
	want(t, "the user's file is untouched", p.read(p.dir+"/mine.txt"), "draft")
}
