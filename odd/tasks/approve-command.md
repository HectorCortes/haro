# Approve a command during a run

Objective: a command that is not allowed stops being a failure: the user decides, and the agent continues.
Branch: `feat/approve-command`, on top of `feat/whole-process`. Tests: `go test ./...`; real CLIs: `HARO_MOCK_MODEL=1` and `HARO_REAL=1 ... -run RealCommand`.

## Specs

- S1: When a step cannot go on without a command that is not allowed, it stops as `awaiting_approval` and shows the exact command. "SI el usuario acepta el comando deberíamos continuar sin problemas, si no detener la ejecución..."
- S2: If the user accepts, the agent continues in the same session and can run that exact text for the rest of the execution. With both CLIs.
- S3: A refused command never runs, but does not fail a step whose agent went on and reported `pass`. The answer always shows it.
- S4: What the user's own settings forbid is not asked for and an approval does not change it. Nor does it replace other rules.
- S5: The tests that use a model that follows a script call it a mock model, not a local one.

## Tasks

- [x] T1 Approval, both CLIs, prompt, state, command line and documents (S1-S4). Inline.
- [x] T2 Rename to mock model (S5). Inline.

## Log

- L1 (user): "estos fallos no me están agradando. Lo que deberíamos hacer es preguntarle al usuario si acepta ejecutar el comando. No quiero que Haro sea restrictivo. SI el usuario acepta el comando deberíamos continuar sin problemas, si no detener la ejecución..."
- L2 (user), about a refused command that the agent did without, and the design of the repetition: "de acuerdo con esto. Buen criterio"
- L3 (user): "me confundes cuando dices "modelo local" prefiero que le digas ""modelo mock""
- Claude Code 2.1.245 and 2.1.358, Haiku: a hook that answers `allow` lets an exact command run in `dontAsk`; the `deny` and `ask` rules of the settings prevail over it. The answer to a denied command has its text only when a rule caused it, which is how both cases are told apart. An `ask` rule is therefore asked about once in vain, and then reported as "already approved, but the settings do not allow it".
- Claude Code: approved commands travel to the hook as digests, never as rules, where characters such as `)` or `*` would allow others.
- OpenCode 1.18.31, mock model: it asks for each simple command of a line, without redirections, and prints them separated by commas. A rule under the permission `b?sh` applies to `bash` without replacing a project rule written as a single word. `experimental.continue_loop_on_deny` lets the agent go on after a refusal; without it OpenCode ends the run. Haro sets it unless `OPENCODE_CONFIG_CONTENT` says otherwise.
- An earlier design, made with Haro on 2026-12-26, left OpenCode out and never let the user approve git commands. Both were dropped after L1: the user sees the exact text and decides.
- Decided by the assistant: an approval lasts for the execution, as with folders; a command that seems to hold a credential, has invisible characters or exceeds 16 KiB cannot be approved; a step that reports `fail` stays failed, with its findings, although it was refused something; an agent that tried to write in an outside folder is still asked about, as before.
- Found while reviewing with DeepSeek Flash: a command approved in a Claude Code step was also allowed in OpenCode, over a rule of its configuration that denies it. A command is now only given to OpenCode if OpenCode asked for it. The test failed before the change. Known limit: the approval also reaches its subagents `general` and `explore`, even if the user denied that command only to them.
- A second review by DeepSeek Flash, reading only (0.05 USD), found that a command was not shown when it named a folder that was also asked for, so the user was asked twice. Fixed: both are shown. It also pointed out two limits of the rules of OpenCode, now in the README. The first review ended at its time limit without a result.
- State version 7 only adds the table `approved_commands`.
- Evidence: real Haiku and DeepSeek Flash asked for the command, did not run it before, and finished after the approval (0.22 and 0.01 USD, one run each). Every mock case passed. Some runs of OpenCode hang on this machine until their time limit; a direct comparison showed it also without the new setting.

### Less friction

- A missing external folder requested for reading produces `folder_missing` if the step stops on it. The request never becomes an approval. Run the step again to continue the same session with the missing path in the prompt. The user can skip it, and it uses no consolidation attempt. A successful result keeps the denial in `denied_permissions`. A write request asks as before, with a message explaining that the folder would be created. OpenCode asks for read and write together, so it takes the write path.
- The end-to-end cases cover repeating a missing path, creating it between attempts, combining a missing read with an approvable write, reporting success despite the denial, skipping the step, and creating a folder in scratch. The pre-change Claude simulation produced `awaiting_approval` for the missing read. Existing relative-path and comparison fixtures now request a file in a real folder. The approvals and attempt schema are unchanged.
- The follow-up distinguishes literal Claude Glob file names from wildcard search folders. The Codex hook checks whether a path ending in a separator is actually missing. `ls /` now names the existing root in its approval reason, and a command with both a missing and an existing location names both. The write approval explains creation only when it asks for a missing folder. This wording uses attempt-local information and keeps the stored approval format.
- Claude's explicit search path is now checked against the step's working directory before a denial becomes an approval request. The end-to-end test reproduced an approval for a missing Glob path with a literal pattern. Both literal and wildcard Glob patterns and a Grep search now produce `folder_missing` with a missing base. A literal missing file in an existing base still asks. The search path is transient and has no effect on stored approvals.
- The focused policy, adapter, configuration and engine tests passed, as did an uncached run of the selected end-to-end tests, `go vet ./...` and golangci-lint on the changed packages. The end-to-end tests used simulated CLIs. The full suite belongs to the workflow's test step.
- The tests of `e2e/uses_test.go` and `e2e/example_test.go` did not compile on Windows, for lack of a build tag. Fixed here.
- Risk: item 2 (permissions) and item 1 (state format, only an addition).
