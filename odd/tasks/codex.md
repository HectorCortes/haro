# Codex CLI

Objective: add Codex CLI (`codex`, by OpenAI) as a fourth agent CLI of Haro, with every feature the other three have. The name in workflows and configuration is `codex`.
Branch: `feat/codex`. Tests: `go test ./...`; the real CLIs are opt-in with `HARO_REAL=1`.

## Specs

- S1: model and effort, artifacts, scratch folder, declared and approved folders, commands that need approval and continue in the same session, `commands: allow/forbid`, git modes, usage and estimated cost, time limit, cancellation, `haro compare` and its judge, template of `haro init`, documents, simulated CLI in the tests.
- S2: Haro never passes `--dangerously-bypass-approvals-and-sandbox`, `--dangerously-bypass-hook-trust` nor `danger-full-access`. It never reads `~/.codex/auth.json`. The prompt goes on standard input.
- S3: the code that decides on commands for Claude Code is reused, and Claude Code keeps its exact behavior.

## Tasks

- [x] T1 (S3) Move the command policy to `internal/agent/policy`. Inline.
- [x] T2 (S1) Core: notes of the hook, asking the CLI on standard input, usage of a whole session, cache-write price and long requests. Inline.
- [x] T3 (S1, S2) `internal/agent/codex`, simulated `codex`, end-to-end tests. Inline.
- [x] T4 (S1) Template, `README.md`, guide, product definition, this logbook, opt-in real tests. Inline.

## Decisions

Accepted with the design:

1. Haro vouches for its own two hooks, for one run, in `trust.go` only. Without it Codex skips a hook in silence.
2. A command that Haro allows may also run outside Codex's sandbox when the agent asks.
3. Codex 0.180.0 or later: `onFailure` does not exist before, and `exec` before 0.174.0 rejects every request without running the hook.
4. Without `commands: {allow: all}`, a short list of commands that only read is allowed inside the folders of the step, because Codex has no tool to read files.
5. With `commands: {allow: all}`, reading outside the worktree is not asked about.
6. An attempt with more than 272,000 input tokens is priced at the standard rate and its cost marked incomplete.

Taken while writing it:

- A shell that reads from a heredoc or a pipe counts as a shell alone, and is asked about.
- A patch written in a shell (`apply_patch <<EOF`) is judged as a command too, so without `commands: {allow: all}` it is refused. The note to the agent says to edit with `apply_patch`.
- The policy files were copied and the originals removed, without `git mv`.

## Log

- L1: "Add Codex CLI (`codex`, by OpenAI) as a fourth agent CLI of Haro. [...] `codex` must have every feature the others have [...]. Reuse the code that decides on commands for Claude Code instead of writing it again; moving it to a shared package is fine if Claude Code keeps its exact behavior."

Observed with Codex 0.180.0 and a mock model (before the implementation):

- `codex exec --json [options] -` and `codex exec resume --json [options] SESSION -`. The events name neither the refused command, the model nor a cost. On resume, `turn.completed` reports the usage of the whole session; its input includes the cached tokens and its output the reasoning. Stopping with SIGINT loses the usage.
- `onFailure="block"` in a `-c` option works: with a hook that fails, takes too long or does not exist, neither a command nor a patch ran. Standard error says `Command blocked by PreToolUse hook: PreToolUse hook failed. This hook is configured to block continuation on failure`. The hash of the hook covers it.
- `codex -c ... app-server`, with `-c` before the subcommand, works without a valid sign-in and answers in less than a second.
- The `cwd` of both hooks is the folder of the command, also when the agent chooses another (`workdir`).
- A patch written in a shell runs the hooks twice, as `Bash` and as `apply_patch`, and appears as one `file_change` item without a `command_execution`. The count that proves the hooks ran takes it into account.
- The sandbox, where it works: it writes in the worktree and `/tmp`; elsewhere "read-only file system"; `.git` is read-only; no network; it reads the whole disk. A command it stops is an ordinary failed command, with no request. `~/.cache` is not writable, so `go build` and similar fail until run again outside the sandbox.
- A patch outside the writable folders runs `PermissionRequest`; one inside does so only when the sandbox does not work.
- On Ubuntu 24.04 the sandbox needs an AppArmor profile for bubblewrap; without it every command fails with "Command denied by sandbox".

Limit of the design found while implementing:

- With a hash that does not match, Haro cannot know before Codex starts: Codex skips the hook in silence, and only the second barrier stops the attempt, after a first action may have begun. The design's test list says "No command runs" for this case; the test asserts that the attempt ends with `agent_failed`. The other trust failures (old version, no answer, missing or disabled hook) start no command.

## Observed with the real Codex and a ChatGPT account

After the implementation, with Codex 0.180.0 and `gpt-6.2-sol`:

- **Without `approvals_reviewer="user"`, an automatic reviewer of Codex approved a command outside the sandbox that no hook had answered.** The mock model never showed it. Haro now always passes that option, in new and resumed sessions.
- A refused request appears as a `command_execution` item with `"exit_code":null` and an empty output. The models run commands through a tool named `exec`.
- With `commands: {allow: all}` and no `codex` section, the agent could write files with a command but not with `apply_patch`, so it could not leave its result. Both are allowed now.
- `TestReal`, `TestRealCommandApproval`, `TestRealAnyCommand` and `TestRealInterruption` pass with the `codex` case. The hooks run outside the sandbox and write their notes.

Found by the review and corrected: a shell whose option takes a value (`bash -o pipefail`) did not count as a shell alone; `wc --f=` avoided the check of `--files0-from`; a configuration of `rg` could name a program; the user's configuration could give the sandbox a network; a usage without cache writes looked complete. If only the hook of requests is skipped, a request is rejected and recorded.

## Not tried

- The items of MCP, web search, plan and subagents with a real model, and whether the usage includes subagents.
- Tokens written to the cache: the real runs reported 0.
- A hook of the user that allows what Haro refuses.
- Windows and macOS (only `go vet` for both).

Left for later: the documented `PostModelRequest` hook, which would give the usage of stopped attempts.

## Evidence

- `go build ./...`, `go vet ./...` (also with `GOOS=windows` and `GOOS=darwin`), `gofmt -l .` and `golangci-lint run ./...`: clean.
- `go test ./... -race`: passed four times in a row. One earlier run failed in the existing `TestCompareJudgeLeftOut`, which checks that the judge's prompt lacks `m3`; that run's random execution id was `hbaqmm3s`. It was not changed.
- `TestSameAnswersAsAnotherBuild` (58 answers and prompts) and `TestExecutionOfAnotherBuildContinues` against a build of `c42c2f5`: passed.
- `govulncheck ./...` reports GO-2026-7038 and GO-2026-6604, both in the standard library of the local Go 1.27 (fixed in 1.27.5 and 1.27.2).
- The tests were written after the code they cover, not before it.

## How it was made

With `haro run feature` (execution `5ljww6cj`), 15 attempts and at least 16.82 USD at list price, part of it covered by plans: design with Opus 5.6 (8.06), implementation with Sonnet 5.6 (3.86) after GLM-5.3 reached the length limit of an answer and DeepSeek ran out of balance, verification with DeepSeek V4.1 Flash, review with Kimi K3.1 Pro. The reviews found the five defects listed above. In the last round the plan of OpenCode Go reached its 5-hour limit, and Muse Ember and Antigravity took over: both passed.

A read-only step reviews the last commit that Haro recorded, so one review repeated defects that a manual commit had already corrected. It is not part of this change.

## Rehearsal of v0.5.0 on 2026-12-29

A static binary built from a clone of `503db32` with a tag reports its version. The project was a small Go package.

- Update: an execution started with v0.4.0 was continued with this version, and v0.4.0 could still open its state. After adding the `codex` section to the configuration, v0.4.0 answers `invalid_config`.
- **A project configured by v0.4.0 has no `codex` section, so Codex could not edit** (`permission_denied`). The notes say what to add.
- Codex (`gpt-5.6-luna`) implemented the function and its test. In that attempt it wrote its result once in the wrong folder, outside the worktree, although the prompt has the exact path. Haro refused it and asked, as with any CLI; the step was repeated with feedback and without approving the folder.
- After a commit made by hand, Codex and Claude Haiku reviewed at the same time: both quoted the corrected line, and both attempts warned about an uncommitted file.
- Comparison of the step that writes code: Codex and Claude Haiku, judged by `gpt-6.2-sol`. Tests passed in both and the two readings agreed. A judge that was also a candidate was refused. `haro stats` did not change.
- In a new project of `haro init`, without changing its configuration, Codex designed and implemented a small task.
- The two executions cost 0.05 and 0.14 USD, 0.13 of the total estimated at list price.
- All 247 end-to-end tests, the unit tests, `go vet` for the three systems and `golangci-lint` pass.
- The real tests of approvals, any command, interruption and the short runs pass with their CLIs, and the whole flow with Claude Code, OpenCode and both mixed.

Two real tests failed and were corrected; the product did not change:

- `TestReal/codex` failed in 3 of 6 runs because its verifier answered `fail`. The step said "Do not use the shell", which is the only way Codex has to read a file, and did not say whether the file mode mattered. In the two failures that could be read, Codex had the current code and rejected a script that was not executable, as the design asked. The first failure said that a line was missing; its evidence was deleted with the test, so its cause is not known. The five later runs were checked and all read the current code. With a clearer instruction it passed 3 of 3.
- `TestRealCancellation/opencode` asked for a cost above 0 also with a free model, which is the default. It passes with a paid model, and now accepts a free one if it reports tokens.

### v0.5.0 was not released

The tag `v0.5.0` was pushed on 2026-12-30 and its release workflow failed in `TestParallelSixStartsOfOneStep`: of six processes that started one step at the same time, five answered that they had. The run was not repeated until it passed.

- Cause: `step run --detach` runs the step in another process and took any new attempt of the step as its own. Only one attempt ran. The fault is as old as parallel steps (v0.3.0); CI had not hit it.
- Fix: the process that runs the step writes the number of its attempt in a file, `--started-file`, which only `--detach` uses, and the one that waits reads only that.
- The test now holds the execution for a second, so the six compete. Without the fix it failed 5 of 5 times; with it, it passed 15 of 15.
- The tag stays where it is, because tags are public Go module versions. v0.5.1 replaces it.
