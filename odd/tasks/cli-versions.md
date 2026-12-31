# Agent CLI versions

State stays at format 10. The version probe shares the attempt's binary, environment and working directory. It runs in parallel and its numeric result goes in the attempt's final event. v0.7.0 continues executions and preserves the field inside report events. Attempts it creates have no version.

Doctor's tested versions come from the v0.6.0 and v0.7.0 release notes. Codex retains its CLI minimum. Claude Code's sign-in check and Antigravity's quota check retain their feature minimums.

`RealCheck` reuses command approval and cancellation from `RealCommandApproval` and `RealCancellation`, plus result and accounting checks from `RealCodex`, `RealAntigravity` and the OpenCode mock. Outside-write and checkout-read cases extend the mock's coverage to the other CLIs. The short check adds Codex and mock OpenCode cancellation and requires a recorded denial in each file case. The real CLI check is manual and its results determine when to update `Tested`.
