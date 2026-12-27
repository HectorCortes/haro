# First version

Objective: build the first version defined in [docs/product/first-version.md](../../docs/product/first-version.md) on a new core.
Branch: `feat/first-version`. Delivery: ask on publish. Tests: `go test ./...`; real CLIs: `HARO_REAL=1 go test ./e2e -run Real`.

## Specs

The product definition is the specification. References below use its section names.

- S1: Included 1-2 (projects, workflows, command and agent steps).
- S2: Included 3-4 (OpenCode or Claude Code, model per step, alternatives, complete context).
- S3: Included 5 and Branches (worktree, branch, preparation).
- S4: Included 6 (explicit close, artifact validation, commit).
- S5: Included 7 (feedback, reopen, skip, cancel, resume).
- S6: Included 8 (status, evidence, report, structured responses).
- S7: Fixed rules.
- S8: Done when.

## Tasks

- [x] T0 Probe permissions of the real CLIs (S7). Inline.
- [x] T1 New core: workflow, state, git, agents, engine, CLI (S1-S7). Inline.
- [x] T2 End-to-end scenarios with simulated CLIs (S1-S7). Inline.
- [x] T3 End-to-end scenarios with real CLIs (S8). Inline.
- [x] T4 README and CI (S1). Inline.
- [x] T5 Try it in one of the user's repositories (S8): Haro itself.

## Log

- L1 (2026-12-24, user): "Núcleo nuevo. Rehago el núcleo, rescato piezas sueltas y empiezo probando permisos en los CLIs reales"
- T0 evidence, Claude Code 2.1.245: with `dontAsk` and no allow list every tool is denied, yet the process exits 0 with `is_error: false`; denials are listed in `result.permission_denials`. With `--allowedTools` the work succeeds. Events can follow the `result` event.
- T0 evidence, OpenCode 1.18.31: errors are objects, not strings. "ask" is auto-rejected in `run`, and "deny" is enforced, only when the active agent does not override it: a default agent with legacy `tools: {bash: true, edit: true}` ran denied tools. Haro therefore selects the `build` agent explicitly.
- T0 evidence: user-level hooks can create files in every worktree (`.atl/`), so commits need a configurable ignore list.
- T1/T2 exception to test-first: the core was written before its scenarios. The first scenario run then failed on real defects (exclusions rejected by `git add`, staged deletions, folder rules in `worktree.copy`), which were fixed and pinned.
- The deferred code (background service, ACP, supervised mode, composition, path claims) was removed from this branch; it remains in `main` and in history.
- T3 evidence (2026-12-24): `TestReal/claude`, `/opencode`, `/mixed` and `TestRealInterruption` pass with Claude Code (haiku) and OpenCode (deepseek-v4.1-flash-free). Each full flow includes a failed check, a reopen with feedback and a completed run. They found that OpenCode trusts `PWD` over its directory (fixed), and that a denied personal tool failed finished work (new `optional` setting).
- Checks: `go test ./... -race`, golangci-lint and the Windows build pass. govulncheck reports GO-2026-7038 and GO-2026-6604 in the local Go 1.27.0; both are fixed in later Go patches.
- Risk: items 2 (permissions), 3 (previous commands removed) and 4 (locks, cancellation). Independent verification requested.
- Known limit: if Haro itself is killed with SIGKILL, commands started by the agent may outlive it.
- Independent verification (2026-12-24) reproduced 12 defects: losses of work (shared branch, nested repositories, hidden or copied files, undeclared artifacts, unaccepted changes committed by another step), interference with the user's worktrees and rebases, descendants surviving a timeout, cancellation ignored during preparation, stale artifacts accepted, an unterminated last line ignored, and a database race. Each is pinned in `e2e/safety_test.go`; the reviewer's own probes were rerun against the fixes.
- Decision: a step cannot build on uncommitted changes of another unfinished step unless the orchestrator passes `--accept-changes`.
- T0 addition: OpenCode reports the rejections of subagents only on standard error; the adapter reads them there.
- Known limit: new files that git ignores are removed with a finished worktree and listed when the step is closed.
- Real-CLI repeats (2026-12-24): Claude sometimes tried a tool outside its allow list, or wrote artifacts to its own scratch folder. The prompt now names the allowed tools and absolute paths; five of five repeats of the Claude flow then passed (before: failures in most repeats).
- Recheck by the verifier: the 12 defects are fixed at `219d349`. It found three regressions introduced by those fixes (build files in submodules, cancelling another step, a false `execution_busy`) and an unrecoverable interrupted start. All four are fixed and pinned; no further independent sweep was run.
- An agent that times out now gives way to the declared alternative, and the message says why. Found when the free OpenCode model reached its usage limit and OpenCode kept retrying in silence.
- Pending: repeat `TestReal/opencode` and `TestRealInterruption/opencode` on the final code once that limit resets. They last passed at `219d349`; `mixed` last passed at `b54f10c`.
- Known limit: a background process that an agent detaches and that outlives a successful step is not stopped.
- Latest CLI versions (2026-12-24, user request): Claude Code 2.1.358 and OpenCode 1.19.6, installed in a temporary folder without install scripts; the user's installations were not changed. Claude Code passes the full flow and the interruption (twice each) with a real model. OpenCode passes flow, interruption, permissions, subagent, provider error and usage limit against a scripted local model (`e2e/local_model_test.go`), because the free quota was still exhausted; the mixed flow passes with real Claude Code. OpenCode 1.18.31 passes the same local suite.
- Found and fixed: a rule that denies an OpenCode tool for every input removes the tool, and the attempt appears as an unavailable tool. Haro took the step as successful. It affected both versions.
- Seen once, not reproduced: OpenCode 1.18.31 kept running until the timeout in two local cases while 1.19.6 ran at the same time. Haro stopped it as expected.
- Pending: OpenCode 1.19.6 with a real model through Haro.
- Trial in a public repository (2026-12-24, `dustin/go-humanize`, temporary clone): an orchestrator agent drove Haro using only `haro guide`. It stopped for design approval, repeated the design with the user's feedback, implemented, tested, fell back from OpenCode (real quota exhausted) to Claude for verification, and reported. The result passed acceptance tests the agents never saw; the base branch was untouched.
- Friction found and fixed: an exhausted quota now gives way to the next agent at once instead of at the timeout, and `step complete --message` sets the commit message.
- T5 remains open: the trial used a public repository, not one of the user's.
- Standard result (2026-12-24, design agreed by the user in a side chat and relayed by that session): every agent step must leave `.haro/artifacts/result.json` with `outcome`, `summary` and `findings`. Haro asks for it in the prompt, validates it, stores it with the attempt and shows it in `status` and `report`. There is no workflow setting. A `fail` (`reported_failure`) or a missing or invalid file (`invalid_result`) leaves the step failed, so it cannot be closed; neither tries another agent. State version 2 adds the column and upgrades version 1.
- `step skip` now also accepts a step whose agent reported a failure, with a reason and no uncommitted changes. The report shows it as skipped and keeps its result and files.
- Found by the real flow: a verifier did not receive the feedback given to earlier steps, so it rejected work that followed changed requirements. Later steps now receive it.
- Evidence: real verifiers on correct and broken code gave a valid result and the right verdict in 17 of 17 runs (Claude Code 2.1.358; 11 haiku, 6 sonnet). The full flow passed twice and the interruption once with haiku. OpenCode 1.19.6 passes against the scripted local model only; its real quota was still exhausted.
- Risk: the persisted format changes, but no released version uses it; the upgrade is pinned in `internal/store/store_test.go`. No independent verification was run.
- Model that answered (2026-12-24, approved by the user): attempts record `models_used` next to the requested `model`. Claude Code reports it in each message; messages of subagents and messages it writes itself are left out. OpenCode's events do not include the model, so the field is absent. State version 3, upgraded from 1 and 2. Checked with real Claude Code (`haiku` recorded as `claude-haiku-5-5`).
- Suggested test step (2026-12-24, approved by the user): the initial workflow includes a commented `test` step before `verify`; a test uncomments it and checks that the workflow is valid.
- T5 evidence (2026-12-24): Haro corrected the CI check names in its own repository (`fix/ci-check-names`, commit `0272859`), with Claude Code 2.1.245 on every agent step. Each step succeeded on the first attempt and the checkout was untouched. An independent comparison of both YAML files found no difference other than the three job names. OpenCode was not used: its free quota was still exhausted.
- Friction found: closing a step lists an ignored folder twice (`.atl/` and `.atl`) when git and `worktree.ignore` both ignore it. The verifier could not compare the change with its base because it lacked `git diff`; this repository's configuration now allows it.
- Both frictions fixed (2026-12-25, user: "corregir", "Haro debería evitar estas fricciones"). `not_in_branch` lists each path once. Haro leaves the diff of what earlier steps changed in `.haro/artifacts/changes.diff` and names uncommitted files in the prompt, so agents need no git permission; the `git diff` rule was removed from this repository's configuration. A rule was not added to the initial configuration because `git diff --output` can write anywhere and OpenCode does not use that list.
- Evidence: a command step made the requested change and also removed an unrelated line. Real verifiers (Claude Code 2.1.245, haiku, file tools only) reported it in 5 of 5 runs; with the previous build, in 0 of 3, two of which approved the change. The full real Claude Code flow passes, and OpenCode 1.19.6 reads the file with its shell denied, against the scripted local model.
- Risk: none. The name `changes.diff` is now reserved in `produces`.
- DeepSeek Flash verifies in this repository's workflow (2026-12-26). Without a key, or with an invalid one, OpenCode 1.18.31 and 1.19.6 fail at once and Haro continues with Claude Code (4 of 4 runs).
- When OpenCode only reports "Unexpected server error", Haro now shows the cause from its log, matched by reference. For a model that is not offered it says so and names the likely reasons. Checked with both real versions without a key.
- Open, found in that check: an agent sometimes reads a file from the user's checkout instead of the worktree, which is inside it. A real verifier (haiku) judged the old content and reported a false failure.
- Checkout isolation (2026-12-26, user: "Aislar y bloquear"). With the worktree inside the checkout and rules without a path, a real agent could write in the user's folder, and in 2 of 14 inspected runs it read there by mistake. Worktrees now live in the user's data folder; `Edit` and `Write` cover only the worktree; the checkout is denied to Claude Code. OpenCode already rejects paths outside its folder. A blocked attempt to reach the checkout is recorded and does not fail a step that finishes. Known limit: commands that the project allows can still reach any file.
- Measured with Claude Code 2.1.245 and 2.1.358: `Edit(//path/**)` also covers creating files, `Write(//path/**)` has no effect, and special characters cannot be escaped but `?` matches them.
- Independent verification found no loss of work and six defects: a denied command that named the checkout passed as finished, `NotebookEdit` denials were not recognized, an interrupted copy between file systems blocked the step, a data folder inside a repository appeared as changes, commands from a nested repository failed, and a lost owner file was not restored. All are fixed and pinned.
- Risk: item 2 (permissions).
- Recheck: the six defects are fixed. It found two more cases in the fixes, corrected and pinned afterwards: a search whose pattern is a path in the checkout, and a checkout named only with emoji. Real Claude Code (both versions) blocks that checkout and works in its own folder. A denial still fails an OpenCode step, on purpose: OpenCode stops there.
- Git permissions (2026-12-26, user: "Que se pueda permitir comandos git en general o específicos"; `read` as the default was accepted). `git` in a harness is `read`, a list, `none` or `all`. Measured with Claude Code 2.1.245 and 2.1.358 in the mode Haro uses: it allows `git log` by itself but denies `git -C <worktree> log` and `git --no-pager log`, which made steps fail. `read` allows those forms and blocks `--output`, and `git diff` on files outside the worktree, which 2.1.245 let read the user's checkout. The prompt lists the git commands with the other tools: otherwise the newest version refused to use them. Not supported for OpenCode, whose permissions are its own.
- Risk: item 2 (permissions).
- Independent verification of the git rules failed them: quotes (`--"ou"tput`), other spellings of a path and `git blame --contents` avoided them in 2.1.245, letting an agent write in or read the user's checkout, and they stopped commit messages that mentioned a rule. Rules compare text, so they were replaced: Claude Code asks Haro before each command (`haro hook`, a PreToolUse hook passed with `--settings`), and Haro approves only the lines it can parse in full and denies `git diff` and `git blame` on the checkout. Every reported case is pinned in `internal/agent/claude/git_test.go`.
- Recheck: the seven reported defects were fixed except for two new ways around them, and the parser had four gaps: braces, `..` after a link, a path attached to grouped short options, and a nested repository whose configuration makes git run programs. All corrected and pinned. `TestParseAgreesWithShells` builds odd lines and compares the words Haro sees with the ones bash and zsh pass; it found one more case, also fixed. Afterwards, 0 differences in about 50,000 lines per shell, and real Claude Code (both versions) blocks every reported attack that was repeated. These last corrections were not independently checked again.
- Measured for a later change, approval to use other folders: both CLIs stop at the denial and can continue the same session once the folder is allowed (Claude Code 2.1.245 and 2.1.358, OpenCode 1.18.31). With `allow: [Read]`, Claude Code already reads any folder except the checkout without asking.
- Access outside the worktree (2026-12-26, user: "si algún agente necesitara acceder o escribir en un directorio fuera de su directorio de trabajo, en lugar de bloquearlo lo correcto sería pedir aprobación al usuario"; about the user's own repository: "no podemos bloquearlo, ya que los usuarios podrían configurar steps que realicen comprobaciones en el repo"). A step declares `folders`, or stops as `awaiting_approval` and continues in the same session after `haro step allow`. An approval lasts for the execution and is in the report. State version 4.
- Reading is now limited too: before, Claude Code read any folder except the checkout without asking. Measured with 2.1.245 and 2.1.358: rules with absolute paths limit `Read`, `Glob`, `Grep` and `Edit`; both the written path and its real one must be allowed; links out of an allowed folder are not followed; long outputs that Claude Code saves in its own folder can still be read.
- If an agent finishes, a read it was denied outside the worktree does not stop the step; a denied change does, except in the user's checkout, which agents reach by mistake.
- Found with real agents: 2.1.245 does not list what a rule denied, so Haro reads it from the answers of the tools; and an agent may try a command after the denial, which no longer hides the request.
- Evidence: real agents asked, received the approval and finished: Claude Code 2.1.245 and 2.1.358 (haiku; external folder through a link, change in the checkout, declared checkout with `git -C`) and OpenCode 1.18.31.
- Risk: items 1 (state format) and 2 (permissions).
- Independent verification found thirteen defects, all corrected and pinned except as noted: endless requests when the CLI refuses an approved place (`.git/config`, `.claude`, MCP tools), an agent failure hidden by a request, OpenCode rules reordered when merged, a harmless read denied by a rule, sibling folders covered by special characters, relative paths, a session resumed after its dependency changed, skipping after an approval, dangling links, narrowing an approval, a declared path that reaches the root, and an empty OpenCode configuration. Kept and documented: an approval prevails over the `external_directory` rules of the OpenCode configuration.
- Recheck: twelve of the thirteen were fixed. The correction for special characters let a folder name with parentheses and commas add permission rules (`x),Bash,Read(y`); now only characters measured as literal are kept and the rest are replaced by `?`, and a folder is refused if its rule would also cover an existing sibling. Two more regressions fixed: `--harness` and `--model` were ignored after an approval, and a place requested by two names could be stored as read when write was approved.
- A denied change outside the worktree asks for approval even if the agent reports `fail`.
- v0.1.0 preparation (2026-12-26, user: "Ensayo final con ambos CLI, documentos al día y notas; no publico la versión"). A simulated tagged build reports `v0.1.0` and works offline. The published checksum named `dist/haro`, so it could not be verified after a download: fixed.
- Rehearsal: the Claude Code flow failed twice because the test's feedback was ambiguous and then contradicted the task ("exactly one line"); the verifier reported it and Haro stopped, as intended. With explicit feedback it passes 3 of 3 with 2.1.245 and 3 of 3 with 2.1.358. OpenCode 1.18.31 (DeepSeek Flash) and 1.19.6 (free model) pass the flow, the mixed one and the interruption.
- Two tests with the scripted local model still expected a blocked checkout; the observed behavior is the approved one, `awaiting_approval`. Updated; both pass with OpenCode 1.18.31 and 1.19.6. Running several real suites at once exhausted the machine's memory: run them one at a time, with a memory limit.
- First-user trial (2026-12-26): a real orchestrator (Claude Code, sonnet) that only received "run `haro guide` and use Haro to do this task" finished the task correctly, but approved the design itself although the workflow asks for the user's approval, and committed files that another tool of the user creates (`.atl/`). The guide and the initial workflow now say that only the user can approve and that the orchestrator must end its turn and wait. In a second trial the orchestrator asked and waited, but read a warning about those files and committed them anyway, so an agent step is now not closed (`unexpected_files`) while it holds new files that are also uncommitted in the checkout, unless their path is ignored or `--accept-changes` is given. Files are not excluded automatically: Haro does not guess. In a third trial it asked for access to the folder outside the project and waited, ignored the files in the configuration, and left only the code and its tests on the branch.
- Risk: none.
- This repository's workflow (2026-12-26, user: "por qué no lo tenemos configurado? deberíamos...", "deberíamos mejorar el flujo"). The first design of command approval, made with Haro, needed nine corrections. The workflow named no model, so Claude Code used its default, Sonnet 5 with high effort. The same task was repeated from the same commit, changing one thing each time, and each design was compared with those nine points:

  | Design | Points right | Time | Cost (USD) |
  |---|---|---|---|
  | Opus 5.6, same instructions | 9 | 5.5 min | 3.80 |
  | Sonnet 5, told to look for errors in its own design | 2, and 2 in part | 34.5 min | 3.90 |
  | Sonnet 5, original | 0, by definition | 18 min | 2.95 |

  One run each, judged by the orchestrator, and the nine points come from the errors of the original: it is a strong hint, not a measurement of the models. `design` and `implement` now use Opus 5.6, and `verify` a different model, Sonnet 5.6. Neither choice for `implement` and `verify` was measured.
- Claude Code reads `CLAUDE.md`, not `AGENTS.md`, so agents were working without this project's conventions. `CLAUDE.md` now includes it; checked with 2.1.245.
- Measured for a later change, with 2.1.245 and Sonnet 5: a step starts with about 79,000 tokens on this computer, of which 31,000 are the user's personal instructions, 15,000 MCP servers and 15,000 tools that Haro does not allow. Without them, 18,000.
- Risk: none.
- DeepSeek Flash is again the first verifier (2026-12-27, approved by the user). The previous change had made it the alternative to Sonnet 5.6 without measuring either. They were then compared: a past change (#23) with six planted defects that the test suite does not detect, verified with this workflow's instructions and permissions.

  | Verifier | Defects found, terse design | Time | Cost (USD) |
  |---|---|---|---|
  | DeepSeek Flash, 4 runs | 6, 6, 5, 5 | 4 to 11 min | 0.03 to 0.04 |
  | Sonnet 5.6, 1 run | 6 | 2.2 min | 0.76 |
  | Haiku 5.5, 2 runs | 3, 3 | 2.6 min | 0.04 |
  | GPT-6 Luna, 2 runs | 1, and one without a result | 4.5 min | not reported |
  | DeepSeek V4 Pro, 1 run | no result: asked for access to `/tmp` | 3.1 min | 0.12 |
  | MiMo 2.6 Flash (free), 1 run | no result in 25 min | 25 min | 0 |
  | Muse Ember 1.1 (free), 2 runs | 6, 6 | 3.4 and 6.2 min | 0 |
  | DeepSeek V4.1 Flash (free), 1 run | 4 | 4.8 min | 0 |
  | Hy4 Flash (free), 1 run | 3 | 6.7 min | 0 |
  | Big Pickle (free), 1 run | 3 | 7.7 min | 0 |
  | Nemotron 3.5 Super (free), 1 run | 0, and it approved the change | 3.9 min | 0 |
  | Iceman (free), 1 run | no result: asked for access to `/tmp` | 5.6 min | 0 |

  With a design that spelled out the requirements, DeepSeek Flash, Haiku and Sonnet found all six, so that round does not tell them apart. One change, few runs, judged by the orchestrator. GLM, Kimi, Qwen and MiniMax were not measured: the account's key had expired.
- The free models were measured later the same day, and Muse Ember 1.1 goes first in `verify`: it found as much as the best ones, and the user asked for the cheapest among equals. Its free quota ran out in the third and fourth runs; Haro then used DeepSeek Flash by itself, which found 5 in one and asked for access to `/tmp` in the other. These two runs are not in the row of DeepSeek. OpenCode can withdraw a free model at any time, and its provider may keep what it receives; this repository is public.
- Before, five of six DeepSeek Flash runs ended without a result, stopped by a permission, mostly for creating test repositories. `verify.md` now says what the agent can do with git; with it, four of four finished. The design was also changed between both rounds. Haiku was marked as failed in all three runs, after writing its result, for joining an unlisted command to an allowed one.
- Risk: none.
- `git: read` includes `ls-files` (2026-12-27). A real agent (`claude-haiku-5-5`) asked for the files of the project with it in two of two runs, and the step failed with `permission_denied` although the command only reads. It has the same limits as the others: its own worktree and the approved folders. Risk: permissions; tests cover lists of patterns read from the user's checkout.
- v0.2.0 preparation (2026-12-27, user: "Escribo las notas y hago el ensayo final; no publico la versión"). A clone with the tag `v0.2.0` builds a static binary that reports `v0.2.0`, its checksum can be verified, and it builds for macOS and Windows. `go install` of the tag can only be tried once the tag is published; the release workflow does it before it creates the release.
- Update rehearsal, with the published v0.1.0 binary: an execution started with it, with a real agent step waiting to be closed, was closed and finished by v0.2.0, without repeating anything. Then v0.1.0 refuses to open the state, and opens the copy made before. v0.1.0 rejects `show_usage` and `commands`.
- The rehearsal found that `step wait` and `status` could report a detached command step as `awaiting_close` while its work was being committed; v0.1.0 has the same defect. Fixed, with a test that failed first. If the process dies at that moment, the step does stay `awaiting_close`, and can be closed by hand, as before.
- The real test of any command failed 3 of 3 with Haiku 4.5: its configuration had no `Edit` or `Write`, unlike the one of `haro init`, so the agent improvised other places for its files, and the test expected an order that agents do not have to follow. Corrected, it passes with Haiku 4.5 (3 of 3), Haiku 5.5 and DeepSeek Flash.
- Rehearsal with real models: Claude Code 2.1.245 and 2.1.358 (Haiku) and OpenCode 1.18.31 and 1.19.6 (DeepSeek Flash) pass the complete flow, the interruption, the approval of a command and a project that allows any command; the mixed flow passes with 2.1.245 and 1.18.31. All the cases with the mock model pass with both versions of OpenCode, except the mixed one, which was skipped.
