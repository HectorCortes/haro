# Model performance report

Objective: let the user decide which model to use in each step, from what stored executions say, without running agents or changing executions.
Branch: `feat/stats`. Test: `go test ./...`; new e2e tests: `go test ./e2e -run '^TestStats'`.

## Decisions

- `haro stats [--workflow <name>]` is read-only and reads stored executions, steps, attempts and events, including unfinished, failed, cancelled and earlier-version ones. It changes no execution, asks nothing, runs no agent and keeps state version 8.
- Output groups by stored workflow and base step name (`implement@t1` is `implement`), and orders workflows and steps alphabetically and models by harness, chosen id and effort. No score, ranking or recommendation; models in a step did not do the same tasks.
- Model identity is `(harness, requested or answered model id, effort)`. The requested id is used when answered or when the CLI is silent; otherwise a single reported answer is used. Without a requested or single reported model the row is unnamed. Whole-attempt usage stays in one row, keeping subagents from splitting a model.
- A round is one piece of work of a concrete step, closed by an attempt. `first_try` if the closing attempt is the first of that model in the round; `after_repeats` if it is a later attempt (including a repeat on `awaiting_close`); `redone` if a closed round's step is reopened because a dependent failed with `reported_failure` or `command_failed`. A reset is not rework; quota, timeout, permission, cancellation and other failures are not verdicts.
- A dependent that failed with `reported_failure` and caused a verdict reopen adds one `corrections` for its model, once per round. Reviewers that find defects therefore count as work. A `command_failed` dependent has no model and adds no correction.
- `usage` reuses `haro usage` calculations (`attemptUsage`, `UsageView.add`, `Incomplete`) for attempts of concrete steps closed at least once, skipped, or corrected. `per_work` divides by `first_try + after_repeats + corrections`; redone attempts stay in the numerator, not the divisor. Attempts of steps never closed, skipped or corrected are counted in `open` and left out of `usage` and `per_work`.
- Unknown figures are omitted, `estimated_cost_usd` stays apart, and `incomplete` is copied to per-work averages. `ended` only lists stored outcome names, including `reported_failure` as its own outcome.
- Reopen causes are inferred from event order (`step_reopened` before `step_reset`); no new question, stored field or state version. The README lists what the report cannot tell (after-merge defects, false verifiers, hand edits, repeat cause, `agent_failed` cause, undeclared or reset dependencies, approval wait, open work and no backfill).

## What changed

- `internal/engine/stats.go` (new): stats view, replay of events into rounds/corrections, identity selection, inclusion/open and per-work averages, reusing workflow `Repeat`/`Ancestors` and usage helpers.
- `internal/cli/cli.go`: `stats [--workflow]` command (`reads: true`) and usage line.
- `e2e/stats_test.go` (new): one scenario per rule through real Haro commands and existing fake CLIs.
- Documents: `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`.

## Evidence

- Before the change every new test failed with `unknown_command`. After it, `go test ./e2e -run '^TestStats'` passes; it covers quota fallback first-try and after-repeats, reported-failure and command-failed redone, failed dependent reset by the same reopen, reset and planned reopen not rework, reviewer corrections and per-work divisor, per-work tokens by kind and rounding, unknown omission and incomplete minimum, cancel/timeout/permission not rework, open/skipped/closed inclusion and zero-works total, model identity with subagent/requested/answered/unnamed, item base names with concrete dependencies, restored item rounds, `--workflow` filter and empty results, read-only use inside a step, and an earlier-version state.
- Real CLI shapes (`models_used`, `usage` models, requested model with and without `--model`/`--effort`, quota message) were not measured again in this step; existing measurements are in `odd/tasks/usage.md` and `odd/tasks/estimated-cost.md`. The command never runs an agent.
- Skipping the step that makes a list restores its closed item steps in replay, so a later verdict reopen marks those rounds `redone`; `TestStatsItemStepRestoredWhenListStepIsSkippedCanBeRedone` covers it.
