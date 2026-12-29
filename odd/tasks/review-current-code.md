# Read-only steps review the current code

Objective: a read-only step works on the code as it is when the step starts, not on the code as it was when the last step closed, and never ignores uncommitted changes in silence. Branch: `fix/review-current-code`. Tests: `go test ./e2e -run '^TestReadOnly'`, `go test ./e2e -run '^TestCompare'` and `go test ./...`.

## Cause (read in the code)

- `ensureCopy` (`internal/engine/copy.go`) created, compared and marked the copy with `s.exec.HeadCommit`, which only `closeStep` moves. A commit made by hand in the execution's worktree was not in the copy of a review that started after it, and nothing warned about it. This happened while developing the Codex support: a review reported again defects that a manual commit had fixed.
- `changesSoFar` diffed `BaseCommit..HeadCommit`, not up to the commit of the copy. Wrong without manual commits too: when a step closed while a review waited for an approval and the review's continuing session failed over to its second agent, that agent worked in the kept (old) copy with the diff of the new commit.
- `runReadOnly` never looked at the main worktree; `carriedChanges` runs only for writing steps.
- `compareStart` took the last closed commit as the start of a compared step, so comparing a review that had started from a manual commit would use other code than its first attempt.
- `saveCopyChanges` used `HeadCommit` as the base of a copy left without its marker (killed while it was prepared), so the manual commit the copy was started at would be saved as a change of the step.

## Decisions

- The copy starts from the tip of the branch, taken once when the step starts with the execution's lock held, after reading the uncommitted changes of the main worktree (in that order, a commit made in between is in the copy). `HeadCommit` keeps its meaning, last closed commit, and is not moved: moving it would take the commit away from a writing step that waits to be closed, change what the report covers, and turn a later `--amend` into `history_rewritten`. A comparison keeps starting at its own commit.
- The uncommitted changes of the main worktree are read with the same exclusions as `uncommitted_changes` (`worktree.ignore` never warns) and **warned about, not refused**: refusing would stop reviews that can run today beside a writing step that waits to be closed. The warning is in `warning` of every attempt of the run, also when a second agent takes over, and is calculated again at each start.
- Rewritten history (the tip does not descend from `HeadCommit`) is warned about and keeps today's behavior, copy on `HeadCommit`: branch checks are documented as not applying to these steps, and refusing would block every review until the history is restored. Writing steps still answer `history_rewritten`.
- The warning and the start commit are kept in the detail of the existing `attempt_started` event: no schema change, and an earlier Haro can still open the state. `store.Attempt.Warning` is filled from the events by `StepOutput`, so `step run`, `step run --detach`, `step wait` (`last_attempt`), `step output` and `report` all show it; a foreground `step run` also has it in memory. The event carries `commit` only when the attempt does not continue a session, because a kept copy can be on an older commit.
- The diff the agent receives ends at the marker of its copy, also when the copy was kept. `compareStart` uses the `commit` of the first `attempt_started` of the compared step when it has one; writing steps and executions of earlier versions work as before.

## What each state does

| Situation | Result |
|---|---|
| Manual commit, then the step starts | The copy and the diff have it |
| Manual commit while the review waits, then it is repeated | The commit differs from the marker: new copy |
| Uncommitted changes, nobody acts | The step runs and can be closed; the warning stays in the attempt and in the report |
| Uncommitted changes, then committed, step repeated | New copy with them, no warning |
| A writing step waits to be closed | The review still starts, with the warning |
| Session continues after an approval | Same copy and session, even if the branch advanced; uncommitted changes are warned about |
| That session fails over to the next agent | Same copy, and the diff of that copy |
| Rewritten history | Copy on the recorded commit, with the warning at each start |
| Parallel reviews, steps of an item | Each one takes the tip when it starts |

Left out, as in the design: the diff a writing step receives does not have manual commits (its worktree does); commits made in the main worktree while it sits on another branch or a detached commit are not on the execution's branch, so they are neither in the copy nor warned about (closing or starting a writing step answers `branch_changed`); a commit made by the agent of a step that is not closed yet is on the branch, so it is in the copy, and Haro cannot tell it from a manual one.

## Files

- `internal/engine/copy.go`: `copyStart` (new), `ensureCopy` receives the start commit, `saveCopyChanges` bases an unmarked copy on its own `HEAD`.
- `internal/engine/run.go`: `runReadOnly` calls `copyStart` before `beginAttempt` under the lock; `beginAttempt` and `attempt` record `warning` and `commit` in `attempt_started` and in the attempt; `StepOutput` fills `warning` from the events.
- `internal/engine/engine.go`: the session keeps the warning of the run.
- `internal/engine/changes.go`, `prompt.go`: `changesSoFar` ends the diff at the commit of the copy.
- `internal/engine/compare.go`: `compareStart` uses the commit of the first attempt.
- `internal/store/store.go`: `Attempt.Warning` (JSON only; not a column).
- `e2e/read_only_test.go`, `e2e/compare_test.go`: the tests below.
- Documents: `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`, `docs/examples/complete/instructions.md`.

## Evidence

- Seen failing before the change, one by one: `TestReadOnlyCopyStartsAtTheBranchTip` (manual commits in the copy, the diff and a read-only command step; a second commit before repeating), `TestReadOnlyWarnsAboutUncommittedChanges` (warning with `--detach`, in `step wait` after a second agent took over, in `step output` and in the report; gone after committing), `TestReadOnlyCommandWarnsBesideAStepWaitingToBeClosed`, `TestReadOnlyRewrittenHistoryWorksOnTheRecordedCommit`, `TestReadOnlyFailoverInKeptCopyGetsTheDiffOfThatCopy` (kept copy after an approval, session lost, branch advanced: the diff is the one of the copy), `TestReadOnlyUnmarkedCopyPatchSkipsManualCommits` (killed while preparing, then skipped: the patch has no manual commit), `TestReadOnlyItemCopyIncludesManualCommits`, `TestCompareReviewAfterAManualCommitStartsThere` (the comparison starts at the manual commit, with no warning).
- After the change, all of them pass, and the whole suite passes: `go test ./...` (e2e included, without `-race`), `go build ./...` and `go vet ./...` clean. `golangci-lint` and `govulncheck` were not run. `TestSameAnswersAsAnotherBuild` needs `-base` and was not run; the answers of workflows that use nothing new change only by the added `warning`/`commit` event detail and attempt field.
- Not checked by hand: the race between reading the uncommitted changes and the tip (resolved in favor of the copy by their order); real agent CLIs, whose arguments, sessions and copy folders do not change.
