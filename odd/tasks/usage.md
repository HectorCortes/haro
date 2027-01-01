# Usage

Objective: let the user see how much each execution used, on demand and as each step ends.
Branch: `feat/usage`. Delivery: one unit of work, made with Haro's own workflow. Tests: `go test ./...`; real CLIs: `HARO_MOCK_MODEL=1` and `HARO_REAL=1`.

## Specs

- S1: `haro usage <execution>` shows cost, tokens and duration, per step and per model, and the totals.
- S2: A setting in `.haro/config.yaml` adds that summary when each step ends. Without it, the output of every command stays as it was.
- S3: Failed, cancelled and repeated attempts count.
- S4: What was not reported can be told from zero: earlier executions, a CLI that does not say it, an attempt interrupted before its last line.
- S5: Existing executions still open.
- S6: Nothing depends on a single step running at a time (added after the design).

## Tasks

- [x] T1 Read, store and show the usage, with tests and documents (S1-S6). Inline.
- [x] T2 Check the assumptions that need the real CLIs (S1, S4). Inline; measured on 2026-12-27, see the table below.

## Log

- L1 (user): "Me gustaría que haro pueda reportar el uso, ya sea bajo demanda (a través de un comando), o predefinidamente a través de una config"
- Decisions (accepted by the user): the answer shows the step with its models and the total of the execution, not the whole table; it appears when a step stops running, not again when it is closed; this repository's configuration does not use the setting until the installed Haro is updated, because v0.1.0 rejects it.
- State version 5 adds a column to the attempts. Once it opens a project's state, v0.1.0 can no longer open it: the notes of the next release must say so, and also that v0.1.0 rejects `show_usage`.
- Usage is stored in each attempt and always added from the attempts; there are no stored totals. `duration_seconds` is a sum of attempts, not elapsed time.
- `haro cancel` answers with a list, `usage.steps`, where the design had one `step`: with steps in parallel it can stop several (S6). The other commands name their step and answer with `usage.step`.
- Two signs that an attempt used more than it said were added to the ones in the design: in OpenCode, a `step_start` without its `step_finish`; in Claude Code, an answer after the last result.
- An attempt whose process died has no known duration: Haro records as its end the moment it noticed, which can be days later.
- Attempts of earlier versions stored 0 for a cost that was not reported, so a cost of 0 in them is shown as unknown.
- What is known about the CLIs, as measured up to 2026-12-27 with Claude Code 2.1.245 and OpenCode 1.18.31:

  | Assumption | State |
  |---|---|
  | Claude Code: the cost of the models adds up to the total | Confirmed in 12 saved runs with one model each, and in a run whose subagent used another model: the two costs added up to `total_cost_usd` |
  | Claude Code: `modelUsage` has the shape Haro reads, and `input` leaves out the cached tokens | Given with the task. Another shape only loses the tokens |
  | Claude Code: after `--resume`, the figures are only those of the new run | Confirmed: the `result` line of the new run has only its own cost and tokens, so an approved step is not counted twice |
  | Claude Code: `modelUsage` includes subagents | Confirmed, also when they use another model |
  | Claude Code: with several `result` lines, the last one is the one to take | Confirmed: in a run that printed two, the second included the first |
  | OpenCode: figures are per turn, `input` leaves out the cached tokens and `reasoning` is not part of `output` | Confirmed in saved runs: `total` is the sum of the five in every turn |
  | OpenCode: turns of subagents are not printed | Confirmed: they are not among the ones it prints |

- Real CLIs, 2026-12-27: the two new OpenCode cases of `e2e/local_model_test.go` (known tokens and prices, and a subagent) were run and pass. `TestReal` was run with each CLI and with both mixed, with tokens from both, and passes.
- Checks, 2026-12-27: `go vet ./...` and `go test ./... -race` pass.
- Evidence: every new scenario failed before the change. The answers of 38 commands, without the setting, were compared with a build of the base commit: only `haro help` (the new line) and the build stamp of `haro version` differ. The guide was compared before editing it.
- Risk: items 1 (state format; the upgrade only adds a column) and 3 (answers and parsers that others use).
- Usage of what is stopped (2026-12-27, user: "deberíamos mostrar el coste de las interrupciones también"). Haro killed the agents at once, and Claude Code only says what it used at the end. Measured with 2.1.245: after an interrupt signal it prints its `result` line, with the cost of the finished turns, and exits in 0.8 to 0.9 s, also while it runs a command. Haro now asks it to stop, and kills it 3 seconds later if it goes on. OpenCode needs nothing: it prints the cost of each turn.
- If Haro itself dies, the agent dies with it, and nobody had recorded its usage. It is now read from what the CLI had printed. Claude Code has no cost there, and Haro does not estimate one from the tokens: it would need a table of prices, which change. The output tokens are left out, because Claude Code prints them before the answer ends.
- Evidence: the new tests failed before the change. Risk: concurrency (how agents are stopped); tests cover an agent that ignores the signal, for a cancellation, a time limit and an interrupted Haro.

## Execution and step timing (2027-01-01)

- Execution creation, the ordered close and cancellation events, and attempt timestamps supply wall-clock timing for current and earlier executions. The state format stays at version 11. Resuming or reopening keeps the original start. A step with no attempt has no timing fields. A step settled without a close or skip after its last attempt uses only its first start.
- Active time is the union of attempt intervals within the execution. Idle is the difference between rounded elapsed and active milliseconds. A lost attempt end is excluded from the union and counted in `incomplete.duration`, which makes active a minimum and idle a maximum.
- The finishing answer includes just the execution's time totals and the unknown-end count when needed. The full usage answer groups models by requested effort within each step. Attempt-duration sums and existing usage summaries keep their prior meaning.
- Before implementation, the end-to-end timing tests failed on missing fields. The compatibility fixture uses the v0.7.0 state version and runs under the current binary.
- The interval union test, previous-state compatibility test, focused end-to-end tests for usage, stats, lists, parallel steps and consolidation, `go vet ./...`, and golangci-lint for the changed Go packages passed.
- The Antigravity pricing and crash recovery tests share a comparison of model rows and totals because elapsed time advances between reads of an open execution. Those tests and the timing tests passed, along with `go vet ./...` and golangci-lint for `e2e`.
