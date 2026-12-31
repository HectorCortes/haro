# Agent CLI versions

State stays at format 10. The version probe shares the attempt's binary, environment and working directory. It runs in parallel and its numeric result goes in the attempt's final event. v0.7.0 continues executions and preserves the field inside report events. Attempts it creates have no version.

Doctor's tested versions come from the v0.6.0 and v0.7.0 release notes. Codex retains its CLI minimum. Claude Code's sign-in check and Antigravity's quota check retain their feature minimums.

`RealCheck` reuses command approval and cancellation from `RealCommandApproval` and `RealCancellation`, plus result and accounting checks from `RealCodex`, `RealAntigravity` and the OpenCode mock. Outside-write and checkout-read cases extend the mock's coverage to the other CLIs. The short check adds Codex and mock OpenCode cancellation and requires a recorded denial in each file case. The real CLI check is manual and its results determine when to update `Tested`.

The version probe starts after rule inspection, so OpenCode receives the inspected command rules in its environment. It also runs when preflight rejects an older Codex. The agent keeps its normal grace period to report usage on cancellation. The hanging-probe test trims the newline from the simulated CLI's PID file before checking that the process was reaped. Both directions of state compatibility and the transcript comparison passed against `f886ec6`.

RealCheck cancels during a permitted command and prints attempt details and log tails on failure. Build, vet, the full simulated suite, and compatibility with both `f886ec6` and a build that records `cli_version` passed.

RealCheck exposed a defect in earlier Haro versions. With Antigravity 1.6.7 in `accept-edits` mode and Haro's settings, `write_file` wrote inside the configured `TMPDIR` (3 of 3), or inside `/tmp` when `TMPDIR` was unset. Targets elsewhere in the home directory required approval, as did `/tmp` with a different `TMPDIR` (2 of 2). Haro now uses the step scratch folder for Antigravity's `TMPDIR` on Unix and honors an explicit harness override. Antigravity's Windows temporary-folder behavior was not tested. The engine's temporary-folder exception only applies after a denial, when deciding whether to pause a finished step.

RealCheck now observes a growing file during cancellation, which also works across Codex's PID namespace. Its checkout-read case checks the copied contents for the secret, and its outside-write target stays in the test's temporary directory so it can catch the Antigravity defect.

The simulated Antigravity test reproduced the inherited temporary folder before the fix and passed with the scratch default and both explicit overrides afterward. Build, vet and the full simulated suite passed.

The manual RealCheck passed all four cases with Claude Code 2.1.358, OpenCode 1.19.6 with the mock model, and Antigravity 1.6.7, which refused the write into the test's temporary folder. Antigravity's tested version is now 1.6.7 and its quota minimum remains 1.6.5. In that run Codex 0.180.0 copied the worktree's `app.txt` in the checkout-read case, so the case now uses an untracked file that only the checkout has. The run after that change passed the four cases with the four CLIs. Both file cases now retry once if neither access nor a denial is observed.
