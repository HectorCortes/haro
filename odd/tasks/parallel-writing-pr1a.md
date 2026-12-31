# Parallel writing, PR 1a

The split and conflict retry were approved. Each writing agent in a parallel group gets a detached worktree. The execution lock serializes joins. Commands wait until their item has its turn and run against the joined work. Manual conflict resolution, the `consolidate` field, and warnings for unchecked joined code belong to PR 1b. The consolidation step and policies for included workflows remain later work.

Real Git trials verified the restoration sequence. After a conflicting `cherry-pick --no-commit`, resetting to the saved tree and then resetting the index and HEAD to the original base returned the part's tracked and new files as uncommitted work. A fast-forward preserved unrelated changes in the main worktree and refused overlapping changes without updating the ref.

## Engine review

| Location | Question answered |
| --- | --- |
| `run.go` run dispatch, attempt recording, fallback, and failure settlement | Own lock. |
| `run.go` preparation, start-commit evidence, and attribution of carried changes | Own folder. |
| `run.go` continuation changes and `waitDiscardWarnings` | Discard changes. `waitDiscardWarnings` uses the public `read_only` flag of a completed command to repeat its patch warning. |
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

## Review follow-up

- Part cleanup lists excluded paths from the part itself, saves small files and produced outputs in attempt evidence, and keeps folders with modified copied files or nested repositories with local work. Replacing a kept worktree moves it aside without removing its Git registration.
- Recovery drops an unfinished join journal when its folder is gone. Other recovery errors remain local to the affected part. A recorded join clears its journal independently of folder cleanup. Recovery after a ref update uses the artifacts saved before the update.
- A prior close controls the reopened agent's prompt. An earlier item commit prevents leaving the item out even if a later close made no commit. Parallel steps with approval or reported failure get detached retry commands in `next`.
- A real Git regression test found that `reset --hard` discarded edits to tracked files excluded by `worktree.ignore`. Rollback now uses `reset --merge` before resetting the index to the original base. The test verifies both the saved part and the excluded edits survive a conflict.
- After the review fixes, the full simulated suite, the targeted race suite, and both comparisons against v0.7.0 passed. The state version refusal also passed.

## Hook and evidence follow-up

- `reset --merge` refused to restore files a hook edited after applying an earlier part. The journal now records a full snapshot through a temporary Git index before the join changes the part. This includes tracked paths excluded from the branch commit. Rollback saves the hook's diff and resets hard to the snapshot, then mixed to the original base. The join checks for untracked paths in the way before changing the part.
- If a hook changes files and the first commit fails or leaves work uncommitted, the join makes one retry with those edits. Both attempts stay on the detached worktree until a single successful commit can advance the branch.
- Evidence lists symlinks without following them. If a path cannot be saved, closure, reopen and skip retain the folder and warn. The regressions exercise both hook outcomes, staging, creation and deletion, a kill during the hook, a blocked join, setup and agent links, and evidence failures across all three operations.
- The full simulated suite, the parallel-writing and state-migration race tests, both v0.7.0 comparisons, and the state-version refusal passed.

## Scope follow-up

- A workflow with a parallel group refuses to start from a commit that has submodules, and closing a part that stages or commits one refuses with the same advice: gitlinks (mode 160000, with or without `.gitmodules`) cannot be joined yet. `workflows describe` and `doctor` repeat the advice while the checked commit has them. The e2e test adds a gitlink through the index alone, since a submodule needs no local clone.
- A part's folder is never reused once its work was joined or its step was reset: the close, a cascade reopen and a changed or removed list item record the folder's retirement beside its worktree commit marker, and a later attempt replaces a retired folder however many attempts failed or were killed before replacing it. Replacing a kept folder still moves it aside, and a failed replacement leaves the record in place. The regression covers a kept folder with an edited copied file, a replacement that fails on a locked worktree, and a retry that must see the newer joined code.
- Closing a part clears an earlier evidence-error marker once all its evidence is saved.
- `workflows describe` lists the writers of independent parallel groups as concurrent instead of leaving them out of both lists.
- The full simulated suite, the parallel-writing, workflow, Git-operation and state-migration tests under `-race`, and both comparisons against a build of the v0.7.0 tag, including the state version refusal, passed.
