# Agent CLI versions

State stays at format 10. The version probe shares the attempt's binary, environment and working directory. It runs in parallel and its numeric result goes in the attempt's final event. v0.7.0 continues executions and preserves the field inside report events. Attempts it creates have no version.

Doctor's tested versions come from the v0.6.0 and v0.7.0 release notes. Codex retains its CLI minimum. Claude Code's sign-in check and Antigravity's quota check retain their feature minimums.

`RealCheck` reuses command approval and cancellation from `RealCommandApproval` and `RealCancellation`, plus result and accounting checks from `RealCodex`, `RealAntigravity` and the OpenCode mock. Outside-write and checkout-read cases extend the mock's coverage to the other CLIs. The short check adds Codex and mock OpenCode cancellation and requires a recorded denial in each file case. The real CLI check is manual and its results determine when to update `Tested`.

The version probe starts after rule inspection, so OpenCode receives the inspected command rules in its environment. It also runs when preflight rejects an older Codex. The agent keeps its normal grace period to report usage on cancellation. The hanging-probe test trims the newline from the simulated CLI's PID file before checking that the process was reaped. Both directions of state compatibility and the transcript comparison passed against `f886ec6`.

RealCheck now cancels during a permitted command and checks that its PID is gone, retries an outside write once when no access or denial is observed, and prints attempt details and log tails on failure. Build, vet, the full simulated suite, OpenCode 1.19.6 with the mock model, and compatibility with both `f886ec6` and a build that records `cli_version` passed. The real-model checks are pending the manual run.
