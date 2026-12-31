# Parallel writing PR 2

The generated consolidation step waits for a conflict and uses the writer's detached worktree. Haro records an attempt before launching an agent and records whether it counted when it ends. The budget follows the item across retries and repairs. `consolidate: ask` starts at zero. `step allow` grants additional attempts and handles access approvals.

The writer's join journal carries the consolidator identity and the file comparison. Closure and recovery use that journal to record both completed steps in one transaction. The original writer patch and declared outputs come from the saved conflict attempt. A repair after a downstream check uses its own detached worktree and closes as an ordinary part.

The same join records an accepted consolidation even when its tree matches the branch. Snapshot checks compare changed paths because Git can give identical trees different snapshot commit IDs. If the branch moves while a conflict is untouched, the journal applies the saved part again and retains the marked folder for rollback.

An automatic repair uses the conflicting writer's timeout. Reopening the writer keeps the item's attempt count, and a cleanly skipped consolidator leaves its writer available to dependent items.

Review follow-up. Once all the writers are closed, Haro restores a waiting consolidator from its close and reopen events. A list remake can return an interrupted repair to pending with the original check feedback and the same attempt budget. Interrupted joins and conflict records retain their snapshots through per-worktree Git refs. The refs include the object name so replacing a record never drops the previous record's snapshot before the replacement is published. A retry against an advanced branch carries the earlier solution's attribution through the same join journal. Consolidation agent configuration uses strict field validation.

Regression tests reproduced all four stuck repair states, a fresh conflict left behind by an unchanged relist, missing snapshot refs and status errors, lost attribution, and acceptance of an unknown agent field. Additional scenarios exercise stored workflows without a consolidator, a changed item during a conflict, a consolidation waiting after an earlier item reopens while a third item writes, and branch movement during the agent run.

Final review follow-up. Shared `refs/haro/<execution>/<step>/<role>` replace the per-worktree refs so garbage collection can run from any checkout. The previous value of a role stays pinned until the new record is published. Haro clears the refs after close or folder cleanup and checks for leftover refs when the execution finishes. Cancellation preserves the records and refs for `resume`, since `cancel` is resumable.

Writer closure now records the consolidation decision in the same transaction. The last clean or manual close skips consolidation, and accepting a consolidator's solution completes it. A relist of unchanged work preserves the consolidation state, including awaiting close and awaiting approval. Rewriting the writer or changing the item clears repair feedback for the previous work and keeps the item-wide attempt budget.

The included-workflow `parallel` setting and `consolidate: author` remain later work. A real-agent rehearsal remains required before release.

## Verification

- The full `go test ./...` suite passed with simulated CLIs and real Git. The consolidation and parallel-writing tests also passed under `-race` with the Haro test binary race-instrumented.
- `golangci-lint run ./...` reported zero issues. `GOOS=windows go vet ./...` passed.
- Against `/home/dev/go/bin/haro` (v0.7.0), the response and prompt comparison, continuation of an existing execution, and refusal to open state version 11 all passed.
- Repeated all verification after the review fixes. The compatibility check compared 58 answers and prompts. The recovery tests also ran `git gc --prune=now` before Haro resumed the interrupted join.
