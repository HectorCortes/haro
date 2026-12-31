//go:build !windows

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const reviewFlow = `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
`

func newReviewProject(t *testing.T, flow string) *proj {
	t.Helper()
	p := newProject(t, flow)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	return p
}

func readOnlyCopy(wt, id, step string) string {
	return filepath.Join(filepath.Dir(wt), id+"."+step)
}

func TestReadOnlyAgentRunsInCopyAndDiscardsChanges(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo changed > feature.txt
echo REPORT > .haro/artifacts/review.md
git add feature.txt && git commit -qm "inside the copy"`)
	id, wt, _ := p.start()
	copyDir := readOnlyCopy(wt, id, "review")

	v := p.step("awaiting_close", id, "review")
	want(t, "read only", get(v, "execution.steps.0.read_only"), "true")
	if !isThere(copyDir) {
		t.Fatal("the copy does not exist")
	}
	if isThere(filepath.Join(wt, "feature.txt")) {
		t.Fatal("the copy changed the main worktree")
	}
	if isThere(filepath.Join(p.dir, "feature.txt")) {
		t.Fatal("the copy changed the user checkout")
	}
	contains(t, "prompt", p.prompt("review"), "temporary copy", "discarded", copyDir, wt)
	if !strings.Contains(p.read(filepath.Join(copyDir, "feature.txt")), "changed") {
		t.Fatal("the agent did not work in the copy")
	}

	res := p.ok("step", "complete", id, "review")
	contains(t, "discarded", get(res, "discarded_changes"), "feature.txt")
	want(t, "status after discarding", get(res, "status"), "completed")
	contains(t, "warning", get(res, "warning"), "feature.txt", filepath.Join(p.run(id), "attempts", "review", "1", "changes.patch"), "start a new execution")
	want(t, "artifact", get(res, "artifacts.0.name"), "review.md")
	want(t, "artifact content", strings.TrimSpace(p.read(p.run(id)+"/artifacts/review/1/review.md")), "REPORT")
	contains(t, "patch", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "feature.txt")
	if isThere(copyDir) {
		t.Fatal("the copy must be removed after closing")
	}
	if strings.Contains(p.git("ls-tree", "-r", "--name-only", "main"), "feature.txt") {
		t.Fatal("the branch has the copy work")
	}
}

func TestReadOnlyCommandRunsAndClosesInCopy(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: edit, type: command, read_only: true, run: "test -f app.txt && echo changed >> app.txt && echo made > made.txt && echo output"}
`)
	p.agent("edit", "rm -rf app.txt") // not used: command steps never run an agent
	id, wt, _ := p.start()
	v := p.step("completed", id, "edit")
	contains(t, "discarded", get(v, "discarded_changes"), "app.txt", "made.txt")
	if isThere(filepath.Join(wt, "made.txt")) {
		t.Fatal("the command changed the main worktree")
	}
	if isThere(readOnlyCopy(wt, id, "edit")) {
		t.Fatal("the copy must be removed after the command closes")
	}
	contains(t, "patch", p.read(p.run(id)+"/attempts/edit/1/changes.patch"), "app.txt", "made.txt")
	want(t, "main branch", p.git("show", "main:app.txt"), "base")
}

func TestReadOnlySetupRunsInCopyAndFailureIsAnAttempt(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  setup: ['echo BAD-SETUP >&2; exit 7']\n")
	p.commit("setup failure")
	id, wt, _ := p.start()
	v := p.step("failed", id, "review")
	want(t, "reason", get(v, "reason"), "setup_failed")
	want(t, "attempt", get(v, "attempts.0.status"), "failed")
	contains(t, "output", get(v, "attempts.0.output"), "BAD-SETUP")
	if isThere(readOnlyCopy(wt, id, "review")) {
		t.Fatal("a failed setup must not leave a copy")
	}

	p.write(".haro/config.yaml", "version: 1\n")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	v = p.step("awaiting_close", id, "review")
	want(t, "second attempt", get(v, "attempts.0.number"), "2")
	p.ok("step", "complete", id, "review")

	p.write(".haro/config.yaml", "version: 1\nworktree:\n  copy: [local.txt]\n  setup: ['test \"$(cat local.txt)\" = LOCAL', 'echo SETUP > setup.txt']\n")
	p.write(".gitignore", "local.txt\n")
	p.commit("worktree settings")
	p.write("local.txt", "LOCAL")
	id2, wt2, _ := p.start()
	p.agent("review", `test -f setup.txt || exit 1
test "$(cat local.txt)" = LOCAL || exit 1
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id2, "review")
	contains(t, "prompt still copy", p.prompt("review"), "temporary copy")
	v = p.ok("step", "complete", id2, "review")
	contains(t, "setup discarded", get(v, "discarded_changes"), "setup.txt")
	contains(t, "setup file warning", get(v, "warning"), "setup.txt")
	if isThere(readOnlyCopy(wt2, id2, "review")) {
		t.Fatal("the copy must be removed")
	}
}

func TestReadOnlyFailedAttemptCanBeSkippedAndKeepsPatch(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo draft > draft.txt; FAIL=no`)
	id, wt, _ := p.start()
	v := p.step("failed", id, "review")
	want(t, "reason", get(v, "reason"), "agent_failed")
	contains(t, "failed copy exists", p.read(filepath.Join(readOnlyCopy(wt, id, "review"), "draft.txt")), "draft")
	s := p.ok("step", "skip", id, "review", "--reason", "not needed")
	want(t, "skipped", get(s, "steps.0.status"), "skipped")
	want(t, "skip has no discard warning", get(s, "warning"), "")
	contains(t, "patch kept", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "draft.txt")
	if isThere(readOnlyCopy(wt, id, "review")) {
		t.Fatal("the copy must be removed after skipping")
	}
}

func TestReadOnlyApprovalKeepsTheSameCopy(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	ext := p.folder("ext")
	p.agent("review", `echo first >> progress.txt
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	p.write(".haro/config.yaml", "version: 1\n")
	p.commit("config")
	id, wt, _ := p.start()
	p.step("awaiting_approval", id, "review")
	contains(t, "copy prompt", p.prompt("review"), "temporary copy", wt)
	p.ok("step", "allow", id, "review")
	p.agent("review", `echo second >> progress.txt; echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	contains(t, "resumed", p.args("01-claude-review"), "--resume\nc-1")
	contains(t, "continuation", p.prompt("review"), "still in this copy")
	contains(t, "same copy", p.read(filepath.Join(readOnlyCopy(wt, id, "review"), "progress.txt")), "first", "second")
	p.ok("step", "complete", id, "review")
}

func TestReadOnlyReopenStartsFreshWithPreviousReport(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo FIRST > .haro/artifacts/review.md`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
	p.ok("step", "reopen", id, "review", "--feedback", "do it again")
	p.agent("review", `echo SECOND > .haro/artifacts/review.md`)
	v := p.step("awaiting_close", id, "review")
	contains(t, "previous report", p.prompt("review"), "FIRST")
	_ = v
	want(t, "second report", get(p.ok("step", "complete", id, "review"), "artifacts.0.name"), "review.md")
	want(t, "artifact", strings.TrimSpace(p.read(p.run(id)+"/artifacts/review/2/review.md")), "SECOND")
}

func TestReadOnlyStepDoesNotNeedTheMainWorktree(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	id, wt, _ := p.start()
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
}

func TestReadOnlyKeepsUndeclaredArtifactsAndExcludesIgnoredFiles(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: [ignored.txt]\n")
	p.commit("ignore")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
echo EXTRA > .haro/artifacts/extra.txt
echo IGNORED > ignored.txt`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "review")
	res := p.ok("step", "complete", id, "review")
	want(t, "declared artifact", get(res, "artifacts.0.name"), "review.md")
	want(t, "undeclared artifact", strings.TrimSpace(p.read(p.run(id)+"/attempts/review/1/artifacts/extra.txt")), "EXTRA")
	want(t, "ignored files have no discard warning", get(res, "warning"), "")
	patch := p.read(p.run(id) + "/attempts/review/1/changes.patch")
	if strings.Contains(patch, "ignored.txt") {
		t.Fatalf("ignored file is in the patch:\n%s", patch)
	}
}

func TestReadOnlyCopyWithNestedWorkIsKeptWithWarning(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
git init -q nested
echo precious > nested/work.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "review")
	res := p.ok("step", "complete", id, "review")
	contains(t, "warning", get(res, "execution.warnings"), "kept", "nested")
	want(t, "kept copy has no discard warning", get(res, "warning"), "")
	copyDir := readOnlyCopy(wt, id, "review")
	want(t, "copy kept", strings.TrimSpace(p.read(filepath.Join(copyDir, "nested/work.txt"))), "precious")
}

func TestReadOnlyContinuationLostCopyStartsFreshSession(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	ext := p.folder("ext")
	p.agent("review", `echo first > progress.txt
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	id, wt, _ := p.start()
	p.step("awaiting_approval", id, "review")
	p.ok("step", "allow", id, "review")
	if err := os.RemoveAll(readOnlyCopy(wt, id, "review")); err != nil {
		t.Fatal(err)
	}
	p.agent("review", `test ! -f progress.txt || exit 1
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	if strings.Contains(p.args("01-claude-review"), "--resume") {
		t.Fatal("a new copy must start a new session")
	}
	contains(t, "full prompt", p.prompt("review"), "REVIEW")
}

func TestReadOnlyItemsWorkInTheirOwnCopies(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: steps/design.md, produces: [tasks.json]}
  - id: task
    depends_on: [list]
    for_each: tasks.json
    steps:
      - {id: check, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [notes.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review")
	p.agent("list", `mkdir -p .haro/artifacts; printf '%s' '`+items("t0", "t1")+`' > .haro/artifacts/tasks.json`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "list")
	p.ok("step", "complete", id, "list")
	for _, item := range []string{"t0", "t1"} {
		step := "check@" + item
		p.agent(step, `mkdir -p .haro/artifacts/task/$HARO_ITEM; echo N-$HARO_ITEM > .haro/artifacts/task/$HARO_ITEM/notes.md; echo $HARO_ITEM > item.txt`)
		p.step("awaiting_close", id, step)
		res := p.ok("step", "complete", id, step)
		contains(t, "discarded", get(res, "discarded_changes"), "item.txt")
		if isThere(readOnlyCopy(wt, id, step)) {
			t.Fatalf("copy of %s was not removed", step)
		}
	}
	contains(t, "no work on main branch", p.git("ls-tree", "-r", "--name-only", "main"), "")
	if strings.Contains(p.git("ls-tree", "-r", "--name-only", "main"), "item.txt") {
		t.Fatal("the item copy changed the branch")
	}
}

func TestReadOnlyReviewsDoNotSeeEachOther(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: first, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/one.md, produces: [one.md]}
  - {id: second, type: agent, read_only: true, depends_on: [first], agents: [{harness: claude}], instructions: steps/two.md, produces: [two.md]}
`)
	p.write(".haro/workflows/flow/steps/one.md", "ONE")
	p.write(".haro/workflows/flow/steps/two.md", "TWO")
	p.commit("review instructions")
	p.agent("first", `echo FIRST-SECRET > .haro/artifacts/one.md
echo PRIVATE > left-by-first.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "first")
	p.ok("step", "complete", id, "first")
	p.agent("second", `test ! -f left-by-first.txt || exit 1
test ! -f .haro/artifacts/one.md || exit 1
echo TWO-REPORT > .haro/artifacts/two.md`)
	p.step("awaiting_close", id, "second")
	contains(t, "second prompt", p.prompt("second"), "TWO")
	if got := p.prompt("second"); strings.Contains(got, "FIRST-SECRET") || strings.Contains(got, "left-by-first") {
		t.Fatalf("the second review saw the first one:\n%s", got)
	}
	if isThere(readOnlyCopy(wt, id, "first")) {
		t.Fatal("the first copy must be gone")
	}
	p.ok("step", "complete", id, "second")
}

func TestReadOnlyUnfinishedCopyIsMadeAgain(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	id, wt, _ := p.start()
	copyDir := readOnlyCopy(wt, id, "review")
	p.git("worktree", "add", "--quiet", "--detach", copyDir, "HEAD")
	p.write(filepath.Join(copyDir, "stale.txt"), "stale")
	p.agent("review", `test ! -f stale.txt || exit 1
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
}

func TestReadOnlySkipWorksWithoutMainWorktree(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
echo draft > draft.txt
FAIL=no`)
	id, wt, _ := p.start()
	p.step("failed", id, "review")
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	s := p.ok("step", "skip", id, "review", "--reason", "not needed")
	want(t, "skipped", get(s, "steps.0.status"), "skipped")
	contains(t, "patch", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "draft.txt")
	if isThere(readOnlyCopy(wt, id, "review")) {
		t.Fatal("the copy must be removed after skipping")
	}
}

func TestReadOnlySkipUsesTheCopyNotTheMainFolder(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: later, type: command, run: "echo later"}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("review", `echo COPY > .haro/artifacts/review.md
FAIL=no`)
	id, wt, _ := p.start()
	p.step("failed", id, "review")
	p.write(filepath.Join(wt, ".haro/artifacts/review.md"), "MAIN")
	p.ok("step", "skip", id, "review", "--reason", "not needed")
	want(t, "main artifact", p.read(filepath.Join(wt, ".haro/artifacts/review.md")), "MAIN")
	want(t, "copy artifact", strings.TrimSpace(p.read(p.run(id)+"/attempts/review/1/produced/review.md")), "COPY")
}

func TestReadOnlyPendingStepCannotBeSkippedOnceCancelled(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	id, _, _ := p.start()
	want(t, "cancelled", get(p.ok("cancel", id), "status"), "cancelled")
	p.fails("execution_cancelled", "step", "skip", id, "review", "--reason", "not needed")
}

func TestReadOnlyApprovalAfterBranchAdvancedKeepsTheCopy(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	ext := p.folder("ext")
	p.agent("review", `echo first > app.txt
echo first >> progress.txt
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	id, wt, _ := p.start()
	p.step("awaiting_approval", id, "review")
	p.agent("implement", `echo branch > app.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.ok("step", "allow", id, "review")
	p.agent("review", `test "$(cat app.txt)" = first || exit 1
echo second >> progress.txt
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	contains(t, "resumed", p.args("02-claude-review"), "--resume\nc-1")
	contains(t, "continuation", p.prompt("review"), "still in this copy")
	contains(t, "same copy", p.read(filepath.Join(readOnlyCopy(wt, id, "review"), "progress.txt")), "first", "second")
	p.ok("step", "complete", id, "review")
	contains(t, "patch from the original commit", p.read(p.run(id)+"/attempts/review/2/changes.patch"), "-base", "+first")
}

func TestReadOnlyOldCopyChangesGoToTheAttemptThatMadeThem(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("review", `echo draft > draft.txt
FAIL=no`)
	id, _, _ := p.start()
	p.step("failed", id, "review")
	p.agent("implement", `echo branch > branch.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
	contains(t, "first attempt patch", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "draft.txt")
	if strings.Contains(p.read(p.run(id)+"/attempts/review/2/changes.patch"), "draft.txt") {
		t.Fatal("the old copy changes belong to attempt 1")
	}
}

func TestReadOnlyKeptCopyErrorExplainsHowToRemoveIt(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
git init -q nested
echo precious > nested/work.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "review")
	res := p.ok("step", "complete", id, "review")
	contains(t, "warning", get(res, "execution.warnings"), "kept", "nested")
	copyDir := readOnlyCopy(wt, id, "review")
	p.ok("step", "reopen", id, "review", "--feedback", "again")
	v := p.step("failed", id, "review")
	want(t, "reason", get(v, "reason"), "setup_failed")
	contains(t, "message", get(v, "attempts.0.message"), copyDir, "move or delete", "repeat")
	want(t, "kept copy", strings.TrimSpace(p.read(filepath.Join(copyDir, "nested/work.txt"))), "precious")
}

func TestReadOnlySignalDuringCopySetupIsInterrupted(t *testing.T) {
	t.Parallel()
	p := newReviewProject(t, reviewFlow)
	p.write(".haro/config.yaml", "version: 1\nworktree:\n  setup: ['touch setup-started; sleep 60']\n")
	p.commit("copy setup")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md`)
	id, wt, _ := p.start()
	copyDir := readOnlyCopy(wt, id, "review")
	cmd := p.cmd("step", "run", id, "review")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "copy setup", func() bool { return isThere(filepath.Join(copyDir, "setup-started")) })
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	v := p.ok("status", id)
	want(t, "step", get(v, "steps.0.status")+" "+get(v, "steps.0.reason"), "failed interrupted")
	out := p.ok("step", "output", id, "review")
	want(t, "attempt", get(out, "attempts.0.status")+" "+get(out, "attempts.0.reason"), "interrupted interrupted")
	if isThere(copyDir) {
		t.Fatal("the copy must be removed after interruption")
	}
}

func TestReadOnlyPatchAddsFilesWithoutListingThemInArguments(t *testing.T) {
	t.Parallel()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	p := newReviewProject(t, reviewFlow)
	wrapper := `#!/bin/sh
is_add=0; intent=0; from=0; nul=0
for a in "$@"; do
  [ "$a" = "add" ] && is_add=1
  [ "$a" = "--intent-to-add" ] && intent=1
  [ "$a" = "--pathspec-from-file=-" ] && from=1
  [ "$a" = "--pathspec-file-nul" ] && nul=1
done
if [ "$is_add" = 1 ] && [ "$intent" = 1 ]; then
  if [ "$from" = 0 ] || [ "$nul" = 0 ]; then
    echo "intent-to-add needs --pathspec-from-file=- and --pathspec-file-nul" >&2
    exit 128
  fi
fi
exec "` + realGit + `" "$@"
`
	if err := os.WriteFile(filepath.Join(p.bins, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
echo EXTRA > made.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "review")
	res := p.ok("step", "complete", id, "review")
	contains(t, "discarded", get(res, "discarded_changes"), "made.txt")
	if isThere(readOnlyCopy(wt, id, "review")) {
		t.Fatal("the copy must be removed after closing")
	}
	contains(t, "patch", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "made.txt")
}

func TestReadOnlyReportReachesLaterWritingStepThroughUses(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: fix, type: agent, depends_on: [review], agents: [{harness: claude}], instructions: steps/fix.md, uses: [review.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.write(".haro/workflows/flow/steps/fix.md", "FIX")
	p.commit("instructions")
	p.agent("review", `echo READONLY-REPORT > .haro/artifacts/review.md`)
	id, wt, branch := p.start()
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
	p.agent("fix", `test "$(cat .haro/artifacts/review.md)" = READONLY-REPORT || exit 1
echo FIX > fix.txt`)
	p.step("awaiting_close", id, "fix")
	contains(t, "report in the folder", p.read(filepath.Join(wt, ".haro/artifacts/review.md")), "READONLY-REPORT")
	contains(t, "prompt", p.prompt("fix"), "# Artifact: review.md", "READONLY-REPORT")
	p.ok("step", "complete", id, "fix")
	want(t, "commit", p.git("show", branch+":fix.txt"), "FIX")
}

func TestReadOnlyReopenCascadeAfterBranchAdvancedUsesNewCommit(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: fix, type: agent, depends_on: [review], agents: [{harness: claude}], instructions: steps/fix.md, uses: [review.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.write(".haro/workflows/flow/steps/fix.md", "FIX")
	p.commit("instructions")
	p.agent("review", `echo FIRST > .haro/artifacts/review.md`)
	id, wt, branch := p.start()
	p.step("awaiting_close", id, "review")
	p.ok("step", "complete", id, "review")
	p.agent("fix", `echo BRANCH > newfile.txt`)
	p.step("awaiting_close", id, "fix")
	p.ok("step", "complete", id, "fix")
	want(t, "branch", p.git("show", branch+":newfile.txt"), "BRANCH")
	r := p.ok("step", "reopen", id, "review", "--feedback", "again", "--cascade")
	want(t, "reset", get(r, "reset"), "[fix]")
	p.agent("review", `test "$(cat newfile.txt)" = BRANCH || exit 1
echo SECOND > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	contains(t, "new commit in copy", p.read(filepath.Join(readOnlyCopy(wt, id, "review"), "newfile.txt")), "BRANCH")
	p.ok("step", "complete", id, "review")
}

func TestReadOnlyCopyStartsAtTheBranchTip(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: review, type: agent, read_only: true, depends_on: [implement], agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: probe, type: command, read_only: true, depends_on: [review], run: "test -f manual.txt"}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("implement", `echo impl > impl.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	// a commit made by hand in the execution's worktree, after the last closed step
	p.write(filepath.Join(wt, "manual.txt"), "manual\n")
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "manual fix")
	p.agent("review", `test -f manual.txt || exit 1
test -f impl.txt || exit 1
FAIL=no`)
	v := p.step("failed", id, "review")
	want(t, "no warning", get(v, "attempts.0.warning"), "")
	// a second manual commit before the review is repeated
	p.write(filepath.Join(wt, "manual2.txt"), "second\n")
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "second manual fix")
	p.agent("review", `test -f manual.txt || exit 1
test -f manual2.txt || exit 1
grep -q manual.txt .haro/artifacts/changes.diff || exit 1
grep -q manual2.txt .haro/artifacts/changes.diff || exit 1
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	contains(t, "diff of the new copy", p.read(filepath.Join(readOnlyCopy(wt, id, "review"), ".haro/artifacts/changes.diff")), "manual.txt", "manual2.txt")
	p.ok("step", "complete", id, "review")
	p.step("completed", id, "probe") // a command step works on the same commit
}

func TestReadOnlyWarnsAboutUncommittedChanges(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}, {harness: opencode}], instructions: steps/review.md, produces: [review.md]}
  - {id: probe, type: command, read_only: true, depends_on: [review], run: "test -f uncommitted.txt"}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	id, wt, branch := p.start()
	p.write(filepath.Join(wt, "uncommitted.txt"), "draft\n")
	p.agent("review", `echo REPORT > .haro/artifacts/review.md
sleep 2
NAME_FAIL=claude`) // the first agent fails after a while; the second takes over
	v := p.ok("step", "run", id, "review", "--detach")
	contains(t, "warning at start", get(v, "attempt.warning"), "uncommitted changes", wt, "uncommitted.txt", "not in the copy of review", "commit them on "+branch)
	w := p.ok("step", "wait", id, "review")
	contains(t, "warning after a second agent took over", get(w, "last_attempt.warning"), "uncommitted.txt")
	out := p.ok("step", "output", id, "review")
	contains(t, "first attempt", get(out, "attempts.0.warning"), "uncommitted.txt")
	contains(t, "second attempt", get(out, "attempts.1.warning"), "uncommitted.txt")
	p.ok("step", "complete", id, "review")
	r := p.ok("report", id)
	contains(t, "report", get(r, "steps.0.history.1.warning"), "uncommitted.txt")
	// once the changes are committed, the warning is gone
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "commit the draft")
	res := p.step("completed", id, "probe")
	want(t, "no warning", get(res, "attempts.0.warning"), "")
}

func TestReadOnlyCommandWarnsBesideAStepWaitingToBeClosed(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: probe, type: command, read_only: true, run: "true"}
`)
	p.agent("implement", `echo w > w.txt`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "implement")
	res := p.step("completed", id, "probe")
	contains(t, "warning", get(res, "attempts.0.warning"), "uncommitted changes", "w.txt", "not in the copy of probe")
	p.ok("step", "complete", id, "implement")
}

func TestReadOnlyRewrittenHistoryWorksOnTheRecordedCommit(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: review, type: agent, read_only: true, depends_on: [implement], agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("implement", `echo original > impl.txt`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	// the closed commit is amended by hand in the execution's worktree
	p.write(filepath.Join(wt, "impl.txt"), "amended\n")
	p.git("-C", wt, "commit", "--amend", "-aqm", "amended")
	p.agent("review", `test "$(cat impl.txt)" = original || exit 1
echo REPORT > .haro/artifacts/review.md`)
	v := p.step("awaiting_close", id, "review")
	contains(t, "warning", get(v, "attempts.0.warning"), "no longer in the history", "works on that commit", "repeat review")
	p.ok("step", "complete", id, "review")
}

func TestReadOnlyFailoverInKeptCopyGetsTheDiffOfThatCopy(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}, {harness: opencode}], instructions: steps/review.md, produces: [review.md]}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	ext := p.folder("ext")
	p.agent("review", `DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	id, wt, _ := p.start()
	p.step("awaiting_approval", id, "review")
	p.agent("implement", `echo later > impl.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement") // the branch advanced while the review waits
	p.ok("step", "allow", id, "review")
	p.agent("review", `NAME_FAIL=claude # the session that continued cannot finish
test ! -f impl.txt || exit 1
grep -q impl.txt .haro/artifacts/changes.diff && exit 1
echo REPORT > .haro/artifacts/review.md`)
	p.step("awaiting_close", id, "review")
	if diff, err := os.ReadFile(filepath.Join(readOnlyCopy(wt, id, "review"), ".haro/artifacts/changes.diff")); err == nil && strings.Contains(string(diff), "impl.txt") {
		t.Fatalf("the diff is not the one of the copy:\n%s", diff)
	}
	p.ok("step", "complete", id, "review")
}

func TestReadOnlyUnmarkedCopyPatchSkipsManualCommits(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: review, type: agent, read_only: true, depends_on: [implement], agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("implement", `echo impl > impl.txt`)
	id, wt, branch := p.start()
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.write(filepath.Join(wt, "manual.txt"), "manual\n")
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "manual fix")
	// a copy left without its marker, as when Haro was killed while preparing it
	copyDir := readOnlyCopy(wt, id, "review")
	p.git("worktree", "add", "--quiet", "--detach", copyDir, branch)
	p.write(filepath.Join(copyDir, "stale.txt"), "stale")
	p.ok("step", "skip", id, "review", "--reason", "not needed")
	patch := p.read(p.run(id) + "/attempts/review/0/changes.patch")
	contains(t, "patch", patch, "stale.txt")
	lacks(t, "manual commit in the patch", patch, "manual.txt")
}

func TestReadOnlyItemCopyIncludesManualCommits(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: steps/design.md, produces: [tasks.json]}
  - id: task
    depends_on: [list]
    for_each: tasks.json
    steps:
      - {id: check, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [notes.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.commit("review instructions")
	p.agent("list", `mkdir -p .haro/artifacts; printf '%s' '`+items("t0")+`' > .haro/artifacts/tasks.json`)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "list")
	p.ok("step", "complete", id, "list")
	p.write(filepath.Join(wt, "manual.txt"), "manual\n")
	p.git("-C", wt, "add", "-A")
	p.git("-C", wt, "commit", "-qm", "manual fix")
	p.agent("check@t0", `test -f manual.txt || exit 1
mkdir -p .haro/artifacts/task/$HARO_ITEM
echo N-$HARO_ITEM > .haro/artifacts/task/$HARO_ITEM/notes.md`)
	p.step("awaiting_close", id, "check@t0")
	p.ok("step", "complete", id, "check@t0")
}

func TestReadOnlyRefusedApprovalSkipRemovesCopyAndUnblocksNextStep(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/review.md, produces: [review.md]}
  - {id: later, type: agent, depends_on: [review], agents: [{harness: claude}], instructions: steps/later.md, uses: [review.md], produces: [later.md]}
`)
	p.write(".haro/workflows/flow/steps/review.md", "REVIEW")
	p.write(".haro/workflows/flow/steps/later.md", "LATER")
	p.commit("instructions")
	ext := p.folder("ext")
	p.agent("review", `echo draft > draft.txt
DENY_READ="`+ext+`/note.txt"; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`)
	id, wt, branch := p.start()
	p.step("awaiting_approval", id, "review")
	s := p.ok("step", "skip", id, "review", "--reason", "not approved")
	want(t, "skipped", get(s, "steps.0.status"), "skipped")
	if isThere(readOnlyCopy(wt, id, "review")) {
		t.Fatal("the copy must be removed after skipping")
	}
	contains(t, "patch kept", p.read(p.run(id)+"/attempts/review/1/changes.patch"), "draft.txt")
	if strings.Contains(p.git("ls-tree", "-r", "--name-only", branch), "draft.txt") {
		t.Fatal("the skipped copy changed the branch")
	}
	p.agent("later", `echo LATER-REPORT > .haro/artifacts/later.md`)
	p.step("awaiting_close", id, "later")
	contains(t, "next step prompt", p.prompt("later"), "not approved")
	p.ok("step", "complete", id, "later")
	contains(t, "next step artifact", strings.TrimSpace(p.read(p.run(id)+"/artifacts/later/1/later.md")), "LATER-REPORT")
}
