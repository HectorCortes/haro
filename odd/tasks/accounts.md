# Claude Code accounts

The first delivery added local registration and doctor checks. The second adds account selection, session ownership, quota notices, usage and reports. Support is limited to Claude Code. This change requires no project configuration or database migration, and v0.8.0 ignores the user-local registry.

**Read.** The approved design, the existing CLI status queries, the worktree state location, and the cross-process lock. Account commands use the Claude Code binary on the user's PATH and run outside the project configuration. The registry uses an atomic replacement under the same lock for add and remove. Claude Code handles authentication. Haro links the main settings file and discards the identities it compares in memory. It removes inherited Claude and Anthropic email variables from additional-account probes.

**Tried.** The account command tests failed with `unknown_command` before implementation. The simulated Claude CLI uses a separate sign-in per folder, and the tests execute the exact command Haro returns. They cover permissions, a path with an apostrophe, expired sign-in, folder recreation, same-account and organization warnings, shared sign-in methods, removal, doctor checks and concurrent add commands.

The engine, agent, and CLI package tests and golangci-lint passed on Linux. The first doctor test also ran diagnostics for installed Codex and OpenCode with a fresh test home. The final test isolates PATH to the simulated Claude CLI.

**Review fixes.** The simulated regressions reproduced the wrong main sign-in through an additional account's config directory, rejection of account-local settings when the main file is absent, and unusable doctor advice. The engine, agent, CLI and statefile package tests passed after the fixes. The registry now uses the shared statefile read and rename functions for Windows. The command response identifies PowerShell on Windows.

**Still to confirm.** A real sign-in must confirm the value of `authMethod` from `claude auth status --json`. Real accounts are also needed to confirm separate quotas, the first agent run in an additional folder, deny rules through the settings link and the CLI's response to expired sign-in. Registration was exercised with simulated Claude Code on Linux.

**Second delivery.** The simulated regressions initially failed because automatic fallback did not try the added account and the ask case did not offer it. The tests exercise the sign-in command from the registration response, account-scoped quota figures, detached runs, approval and author sessions, parallel copies, comparison retries, silence, and retrying a step after adding an account. The simulator checks that the linked settings include the main deny rules and that the inherited Claude email variable is absent when using an additional account.

An account is its alias and folder. Signing in there again or removing and re-adding the alias can keep its sessions. Execution checks do not compare personal identities.

Account choice comes from attempt events in the current execution under its lock. Each running step retains its own account, and a runner checks the registry again before trying an additional account. If an explicitly chosen additional account runs out while main is available, main can take over. A fresh author repair follows the usual account policy, and a comparison candidate can switch accounts when repeated. The registry still uses the shared statefile functions. Attempt events record aliases and warning statuses so a detached wait can reconstruct advice from local account paths.

**Verification.** The engine, agent, CLI, store and workflow package tests passed. The targeted end-to-end account, quota, silence, consolidation, comparison and approval tests passed with simulated CLIs. Golangci-lint reported zero issues for `./internal/... ./e2e/...`.

**Fixes after review of the second delivery.** Simulated regressions reproduced three defects: with `personal_setup: false` the instruction exclusions named the folder from before the account was applied; a paused session was dropped when its account ran out although nothing else would take the step; and `still_without_quota` named main when the run would start with another account. The invocation now carries the environment of the attempt, and `status` selects accounts as a run does without asking the CLI about sign-ins, so it can miss an expired one. Also fixed: a cancellation or time limit during the account check keeps its reason, `--account` picks the first Claude Code agent of the step, and who has a registered account is not asked for another.

An alias with `--harness`, `--model` or `--effort` and a first agent of another CLI is refused instead of reordering the agents: the user chose how the first one runs.

**Model fallback and resumption.** Simulated regressions reproduced the missing turn for the next declared Claude model with an `ask` or exhausted `automatic` account, and the loss of a paused main session when Codex was declared first. Remaining models run on main if there is no usable replacement. An attempt that ran out of quota is tracked by candidate and account for the duration of the run so a reset cannot cycle between accounts. Author consolidation names quota in its new-session warning when quota caused the account switch.
