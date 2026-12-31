# Parallel writing PR 2

The generated consolidation step waits for a conflict and uses the writer's detached worktree. Haro records an attempt before launching an agent and records whether it counted when it ends. The budget follows the item across retries and repairs. `consolidate: ask` starts at zero. `step allow` grants additional attempts and handles access approvals.

The writer's join journal carries the consolidator identity and the file comparison. Closure and recovery use that journal to record both completed steps in one transaction. The original writer patch and declared outputs come from the saved conflict attempt. A repair after a downstream check uses its own detached worktree and closes as an ordinary part.

The same join records an accepted consolidation even when its tree matches the branch. Snapshot checks compare changed paths because Git can give identical trees different snapshot commit IDs. If the branch moves while a conflict is untouched, the journal applies the saved part again and retains the marked folder for rollback.

An automatic repair uses the conflicting writer's timeout. Reopening the writer keeps the item's attempt count, and a cleanly skipped consolidator leaves its writer available to dependent items.

The included-workflow `parallel` setting and `consolidate: author` remain later work. A real-agent rehearsal remains required before release.

## Verification

- The full `go test ./...` suite passed with simulated CLIs and real Git. The consolidation and parallel-writing tests also passed under `-race` with the Haro test binary race-instrumented.
- `golangci-lint run ./...` reported zero issues. `GOOS=windows go vet ./...` passed.
- Against `/home/dev/go/bin/haro` (v0.7.0), the response and prompt comparison, continuation of an existing execution, and refusal to open state version 11 all passed.
