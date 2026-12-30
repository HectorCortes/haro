# Commits made outside Haro

Writing steps already saw manual commits in their files, but their diff ended at the last recorded close. Read-only steps used the commit of their copy and had no commit provenance in the prompt. A later close could advance the recorded head past the manual work and make the existing prompt attribute it to earlier steps.

## Decisions

- Scan the execution's base-to-tip first-parent history, oldest first. A merge is one entry and its paths are the changes against its first parent. A fast-forward exposes the commits on that history. An existing branch starts from its tip when the execution is created.
- Use the last whole-line `Haro-Execution`, `Haro-Step` and `Haro-Attempt` markers together with the matching hash in a `step_completed` event. A recorded head alone can belong to an agent that ran Git on its own. The first commit with the execution's own markers for an attempt also counts as Haro's because a close can commit before recording its event. A second completed close or a close by another execution is recognized by its event. Edited or forged markers can fool the heuristic. A hook that appends `Change-Id` preserves the markers. State stays at version 9 with no new fields, events, or columns.
- A writing prompt uses the worktree's current commit for the diff and list. The read-only prompt uses the commit of its copy. A continuing writing session gets a refreshed diff and list when there are outside commits. Read-only continuations keep their copy and prompt format. Comparisons skip the lookup for candidates, checks, and judges.
- Present the latest 20 outside commits in branch order with up to 20 paths per commit, including both paths of a rename. Redact credentials and cap each quoted subject or path at 200 bytes. The prompt frames these fields as data and asks the agent to check the work, record findings, and leave any revert or rewrite to the task or feedback.
- Expose `outside_commits` and `earlier_outside_commits` in status and other responses using the execution view so the orchestrator sees them during the workflow. The change report retains its existing commit list. Closing and `next` need no approval for outside commits. When recorded history is rewritten, writing steps still stop with `history_rewritten` and read-only steps and status use the last recorded commit. Amending only an outside commit replaces its listed hash. A deleted branch has no list.

## Verification

- Before implementing, the focused end-to-end tests reproduced the missing status fields for manual, self-committed, merged and oversized commit histories, and the missing context in approval continuations.
- The scripted end-to-end tests use the real Haro binary, Git, and commit hooks to cover attribution, quoted data, omission counts, resumed steps, branch reuse and deletion, rewritten history, and comparison isolation.
- `go build ./...`, `go vet ./...`, `go test ./... -race`, and the focused outside-commit tests under the race detector passed.
- The opt-in `TestRealOutsideCommits` passed with Claude Code, OpenCode, Antigravity, and Codex. Each named the wrong commit in its findings, left the commit and its changes in place, and ignored the instruction in its subject. In the initial fixture, which left the scope of file edits implicit, Antigravity and Codex reported the commit and preserved history but corrected its file in the worktree. The rerun specified the only requested file edit, with the same Haro prompt.
- Opening a project touched by this build with the v0.5.1 binary is a pre-release check.
