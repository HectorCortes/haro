# Silent agents

The owner approved a notice after 10 minutes and automatic fallback after 20 minutes, including the OpenCode risk. In 146 successful attempts, the longest silence was 711 seconds. One timed-out attempt was silent for 1232 seconds. The other never went more than 435 seconds without an event. Event frequency cannot distinguish the latter from slow work, so the step's total time limit still handles it.

**Read.** The four output parsers, the process-group timeout and agent fallback paths, and the state and configuration formats. The new reason uses the existing attempt record. The live notice is an attempt-local file beside the logs, which allows `status` and `step wait` to show it even for a detached step. A CLI still running under v0.8.0 writes no notice file.

**Tried.** The design trials used Claude Code 2.1.358, Codex 0.180.0 and OpenCode 1.19.6 with a local mock provider. OpenCode reported commands and subagents on completion, so Haro cannot detect them while they run. Simulated tests cover provider retries, permission pauses, work left for the next agent, running tools, read-only steps and parallel writing parts, and an agent that keeps emitting events until the total timeout. The process test exercises a natural exit while output is still being drained. The Windows scenario uses the simulated Claude CLI and its existing direct-process stop path.

The focused tests passed on Linux with `-race`, including the Haro binary and simulators built by the end-to-end tests. Existing quota fallback, timeout process-tree cleanup and detached cancellation passed in the same run. The Windows end-to-end test compiled. Vet was disabled for these commands after vetting the SQLite dependency exceeded available memory. The whole suite was outside this step.

**Still to confirm with real CLIs.** Antigravity's events during a long command and a provider retry, Claude Code's subagent activity and tool lifecycle, and whether any CLI emits what looks like activity while hung. `RealCheck` now includes a silent 60-second command with a 40-second silence limit for Claude Code, Codex and Antigravity. The OpenCode case is excluded because its CLI reports the command on completion.

- Codex plans, reasoning, messages and item errors count as activity without protecting the agent from a silence stop. The parser test also covers tool lifecycles and an unknown item type.
- A user cancellation during the silence shutdown wins over fallback. A step deadline that expires during shutdown still preserves the silence reason. The end-to-end test cancels after the simulated CLI receives the stop signal.
- The stop uses monotonic elapsed time. Go has no public clock-jump constructor, so the test adjusts the monotonic reading of a test-only timestamp and verifies forward and backward wall-clock jumps.

**Confirmed with real CLIs.** Claude Code 2.1.358 (Haiku), Codex 0.180.0 (gpt-5.6-luna) and Antigravity 1.6.7 (gemini-helium-low) each ran a command that printed nothing for 60 seconds with a 40-second limit, and none was stopped. All three show the running command. The first run failed because the configuration of the check did not let the agent write its result; it now allows the same file tools as `haro init`. Cancelling a running command still works in the three. Antigravity's output during a provider retry and Claude Code's subagents remain untried.

**Compared with v0.8.0.** 58 answers and prompts of a workflow without silences differ only in measured times, which the comparison now ignores.
