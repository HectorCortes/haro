# What is left of the earlier documents

Review of 2026-12-30, requested by the project owner. It compares `docs/reference/`, `docs/v2/` and `deltas-acceptance.md` with what Haro does today, and says what is still worth doing.

## Worth doing

| Idea | Where it comes from | Why |
|---|---|---|
| `haro doctor` | Roadmap in `PROJECT_CONTEXT.md` | Today a person learns that a CLI is missing or too old when a step fails. It is the first friction of a new user. |
| Nested workflows | Constitution X, `v2-composicion` | To write a review once and use it in several workflows. See [the approved design and implementation progress](nested-workflows.md). |
| Stop an agent that shows no activity | RN-030 in `CONTEXTO_NEGOCIO.md` | A step has only a total time limit. An agent that hangs holds its step until then. It has to be measured with each CLI first: some are silent while they think. |
| Rebuild a lost artifact with what the agent answered | RN-052 | Not checked against the current `resume`. Low value: artifacts are now kept as evidence. |

## Already covered in another way

- Several executions at the same time: each has its own worktree and branch. `path_claims` coordinated writers that shared a folder, which no longer happens.
- Approvals during a run: `haro step allow`, without the supervised mode.
- Changing the model of one step (Spec 10): `--harness`, `--model` and `--effort`.
- Following a running step: `--detach` and `haro step wait`, without event cursors.
- A second agent CLI: there are four.

## Not worth it now

- **A background service with its own protocol** (`v2-broker`, `v2-ipc`). It solved several clients and live events. Without it there is nothing to install, start or recover, and nothing asked for has needed it.
- **A generic ACP adapter.** Haro needs from each CLI its permissions, cost and session, and a generic protocol does not give them all. To review if a CLI without its own adapter is requested.
- **Reading and validating the workflow again in every operation** (RN-003). An execution now keeps the definition it started with, which is safer.
- **Terminal for a person** (Spec 9c): out of scope by decision.
