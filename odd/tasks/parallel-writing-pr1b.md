# Parallel writing PR 1b

Conflicting parts keep Git's marked files in their detached worktree. The conflict record commits the transition after the agent patch is saved. A later manual close uses the same join journal to restore the user's snapshot on failure or recover a join that reached the branch.

The Git test exercises diff3 markers, a custom marker size, literal marker-like text, and both directions of a delete/modify conflict. Git leaves the present side in the worktree in both delete/modify cases. A snapshot limited to staged additions loses the ignored path deleted by the branch. Including unmerged paths preserves it through the mixed and soft resets. Recovery of a manual close also keeps those paths indexed so a later close can still see them.

The workflow parser already supports included workflows. This change leaves that feature intact and adds only `consolidate: ask` to parallel groups. Automated consolidation and `consolidate: author` remain outside this pull request.

The recovery tests interrupt the cherry-pick, both conflict resets, and the branch fast-forward. They also restore a journal left after the conflict was recorded and verify that status leaves the user's edits alone. Real Git tests cover hook refusal, a second conflict after the branch moves, both patches when a part is retired, and the audit events for repeated conflicts.

The full suite and the parallel race checks passed locally. Both compatibility checks passed against a build of the `v0.7.0` tag. The comparison matched 58 answers and prompts, and the current build continued an execution started by v0.7.0.

The review fixes apply the part's commit exclusions before and after hooks when looking for nested repositories. Leaving a conflict uses the attempt stored in the conflict record and reports `by-hand.patch` when it saves the user's edits. Retrying a resolved join clears the old reason. Closing or recovering a recorded join removes the conflict record before the journal, including when the folder is kept. If a replacement cannot write its ready marker, it restores the retired-folder record.

Regression tests cover an ignored nested repository created by an agent and another created by a hook, leaving a conflict after an interrupted replacement, hook refusal during both kinds of retry, and recovery with the journal and conflict record still present after the close was recorded.

After the review fixes, `go test ./...` and the parallel tests under `-race` passed. The installed v0.7.0 build matched 58 answers and prompts, the current build continued an execution started by v0.7.0, and v0.7.0 refused the newer state version.

Part patches now publish atomically under an unused name and reuse an existing file when its contents match. Conflict records retain the agent patch's filename and are cleared before preparing a new folder. The regression reconstructs a stale conflict record next to the replacement and verifies that rerunning saves a separate patch while preserving the user's resolution.

The index checks share the gitlink list after commit exclusions. The join checks the filtered snapshot before applying it, and names any excluded gitlink a hook adds to the resulting commit. Regression tests cover a staged repository under `worktree.ignore`, a hook that stages it again, and recovery after removing that hook.

The full Go suite and the parallel tests under `-race` passed after both corrections. The installed v0.7.0 build matched all 58 answers and prompts. The current build continued a v0.7.0 execution, and v0.7.0 refused the newer state version.
