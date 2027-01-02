# Claude Code accounts

The owner approved local registration and doctor checks as the first change. The next change covers account selection, fresh sessions, quota and notices, usage, and reports. Codex CLI, OpenCode, and Antigravity are outside this change. This change requires no project configuration or database migration, and v0.8.0 ignores the user-local registry.

**Read.** The approved design, the existing CLI status queries, the worktree state location, and the cross-process lock. Account commands use the Claude Code binary on the user's PATH and run outside the project configuration. The registry uses an atomic replacement under the same lock for add and remove. Claude Code handles authentication. Haro links the main settings file and discards the identities it compares in memory. It removes inherited Claude and Anthropic email variables from additional-account probes.

**Tried.** The account command tests failed with `unknown_command` before implementation. The simulated Claude CLI uses a separate sign-in per folder, and the tests execute the exact command Haro returns. They cover permissions, a path with an apostrophe, expired sign-in, folder recreation, same-account and organization warnings, shared sign-in methods, removal, doctor checks and concurrent add commands.

The engine, agent, and CLI package tests and golangci-lint passed on Linux. The first doctor test also ran diagnostics for installed Codex and OpenCode with a fresh test home. The final test isolates PATH to the simulated Claude CLI.

**Review fixes.** The simulated regressions reproduced the wrong main sign-in through an additional account's config directory, rejection of account-local settings when the main file is absent, and unusable doctor advice. The engine, agent, CLI and statefile package tests passed after the fixes. The registry now uses the shared statefile read and rename functions for Windows. The command response identifies PowerShell on Windows.

**Still to confirm.** A real sign-in must confirm the value of `authMethod` from `claude auth status --json`. Real accounts are also needed to confirm separate quotas, the first agent run in an additional folder, deny rules through the settings link and the CLI's response to expired sign-in. Registration was exercised with simulated Claude Code on Linux.
