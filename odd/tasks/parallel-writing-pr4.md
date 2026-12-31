# Parallel writing PR 4

`consolidate: author` uses the harness, model, effort and session recorded by the writer attempt that produced the conflict. The writer's other candidates remain available. Session selection is separate from `decideConsolidation`, which continues to derive consolidation state. The normal attempt budget applies. A failed continuation first tries a new session with the same agent. A timeout uses an attempt and skips that restart.

Haro records the worktree identity with the attempt evidence. It checks the identity of the directory and its Git link before continuing the session, including after approval. The same path can therefore hold a different worktree and require a fresh session. Missing folder evidence also requires a fresh session. An attempt warning explains why a new session started, including when the CLI reports a different session ID. Approval continuations use the short approval prompt. A repair after a failed check starts a new session with the writer's agent in the repair worktree. State stays at version 11.

For cumulative usage, Haro subtracts matching earlier attempts from the consolidator and the conflict writer before persisting the new attempt's usage. `usage`, `report` and `stats` read those deltas. `status` uses the same calculation when it recovers usage from a dead process.

## Verification

- Before implementation, the focused end-to-end tests failed because the loader rejected `consolidate: author`.
- The focused decision and workflow tests passed. The end-to-end selection passed in 41.659 seconds, including the existing list and included-workflow walks, existing default and `ask` regressions, and the Codex usage regression. Author cases cover four simulated CLIs, Git worktree replacement, alternatives, repeated failures and budget grants, approvals, repair, cancellation, interruption and timeout.
- The isolated `TestAuthorConsolidation` selection passed in 14.033 seconds, including the end-to-end test setup builds.
- The Codex test kills Haro after a resumed turn reports cumulative usage. It runs `status` to recover that attempt, then checks the execution usage, report cost and statistics for the closed steps. The seeded walks check that a conflict attempt continues its own writer or reports a warning, and that the last invocation never resumes another part's session.
- The rehearsal with real agents and the release notes remain for later. The implementation step ran only the focused tests.
