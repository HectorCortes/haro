# Parallel writing PR 1b

Conflicting parts keep Git's marked files in their detached worktree. The conflict record commits the transition after the agent patch is saved. A later manual close uses the same join journal to restore the user's snapshot on failure or recover a join that reached the branch.

The Git test exercises diff3 markers, a custom marker size, literal marker-like text, and both directions of a delete/modify conflict. Git leaves the present side in the worktree in both delete/modify cases. A snapshot limited to staged additions loses the ignored path deleted by the branch. Including unmerged paths preserves it through the mixed and soft resets. Recovery of a manual close also keeps those paths indexed so a later close can still see them.

The workflow parser already supports included workflows. This change leaves that feature intact and adds only `consolidate: ask` to parallel groups. Automated consolidation and `consolidate: author` remain outside this pull request.

The recovery tests interrupt the cherry-pick, both conflict resets, and the branch fast-forward. They also restore a journal left after the conflict was recorded and verify that status leaves the user's edits alone. Real Git tests cover hook refusal, a second conflict after the branch moves, both patches when a part is retired, and the audit events for repeated conflicts.

The full suite and the parallel race checks passed locally. Both compatibility checks passed against a build of the `v0.7.0` tag. The comparison matched 58 answers and prompts, and the current build continued an execution started by v0.7.0.
