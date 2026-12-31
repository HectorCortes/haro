# Parallel writing, PR 1a

The split and conflict retry were approved. Each writing agent in a parallel group gets a detached worktree. The execution lock serializes joins. Commands wait until their item has its turn and run against the joined work. Manual conflict resolution, the `consolidate` field, and warnings for unchecked joined code belong to PR 1b. The consolidation step and policies for included workflows remain later work.

Real Git trials verified the restoration sequence. After a conflicting `cherry-pick --no-commit`, resetting to the saved tree and then resetting the index and HEAD to the original base returned the part's tracked and new files as uncommitted work. A fast-forward preserved unrelated changes in the main worktree and refused overlapping changes without updating the ref.

## Engine review

| Location | Question answered |
| --- | --- |
| `run.go` run dispatch, attempt recording, fallback, and failure settlement | Own lock. |
| `run.go` preparation, start-commit evidence, and attribution of carried changes | Own folder. |
| `run.go` continuation changes and detached discard warnings | Discard changes. |
| `engine.go` busy waits, interruption recovery, cancel routing and detached starts | Own lock. |
| `engine.go` main-worktree occupancy, warnings, slot accounting and folder status | Own folder. Parallel commands do not use a slot. |
| `engine.go` legacy skip rules | Discard changes. Parts have separate skip rules that preserve their patch. |
| `engine.go` public `read_only` flag | Discard changes. The flag preserves its declared value. |
| `close.go` selection of the worktree when completing | Own folder. |
| `close.go` closing without committing, and warnings in reports | Discard changes. |
| `copy.go` preparation, reuse and cleanup | Own folder. Cleanup discards a read-only copy, removes a joined part, or saves a skipped part as a patch. |
| `changes.go` the commit visible to the agent | Own folder. |
| `prompt.go` worktree directions, result paths and prior-attempt wording | Discard changes for read-only text. Writing parts get detached-worktree instructions. |
| `start.go` recovery of a missing execution branch | Discard changes. Once a writer has attempted work, the branch cannot be silently recreated. |
| `compare.go` review mode and synthetic comparison steps | Discard changes. Comparison steps retain their explicit read-only flags. |

## Verification

- The initial end-to-end test failed because the workflow rejected `parallel`.
- The full `go test ./...` suite passed with simulated CLIs. The parallel writing, Git operation, workflow parsing, concurrency description and state migration tests also passed under `-race`.
- The reply and prompt comparison, continuation of an older execution, and refusal to open state version 11 passed with a build from the v0.7.0 tag as `-base`.
