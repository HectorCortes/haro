# Apply Progress: Supervised Managed Sessions through ACP

**Change**: `2026-09-19-v2-supervised-acp`  
**Work unit**: U1 — supervised discovery and manager wiring  
**Mode**: Standard RED/GREEN discipline; strict TDD was not active for this apply attempt.  
**Delivery**: `single-pr` with maintainer-approved `size:exception`; no commit, branch, push, or PR was created.  
**Attempt binding**: `sha256:755db01078bb919f7aa70e5a975e3c5c60c11d34158841f3a82780afba823418`  
**Slice boundary**: U1 only; U2–U6 were not started.

**Changed-line accounting**: 600 authored changed lines for this slice after removing the invalid ACP client test (tracked source/test diff 494, this progress artifact 104, and two task-checklist delta lines), within the 900-line attempt limit. The pre-existing 58-line untracked planning snapshot of `tasks.md` is not counted as newly authored work.

## Status

3/11 change tasks are checked off. U1 discovery, CLI wiring, strict project configuration, and retained ACP translation coverage are green. ACP client/session tests are deferred to U2; this U1 slice is ready for the next apply work unit.

## Completed U1 Tasks

- [x] 1.1 Structured discovery diagnostics and supervised validation.
- [x] 1.2 Agent-manager wiring coverage and report-path unwiring coverage.
- [x] 1.3 Strict project launch configuration and retained ACP translation coverage; ACP client/session GREEN work remains in U2.

## Per-Task Evidence

### 1.1 — Discovery diagnostics and supervised validation

**Files**:

- `internal/workflow/discover.go` — returns deterministic records with `valid`, structured `errors`, and JSON-safe `steps`; accumulates malformed, invalid, and duplicate workflow diagnostics without hiding valid siblings.
- `internal/workflow/parse.go` — adds JSON tags to discovery step projections while preserving YAML parsing.
- `internal/workflow/discover_test.go` — covers malformed YAML, invalid graph diagnostics, duplicate workflow names, valid supervised records, and sibling retention.
- `internal/execution/engine.go` — safely rejects a selected invalid discovery record without dereferencing a missing parsed workflow.
- `internal/cmd/execute.go` — exposes the same record shape from `workflows list/describe` and fails closed for an invalid broker-selected workflow.

**RED evidence before production change**:

- Command: `systemd-run --user --scope -q -u haro-u1-red-workflow -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/workflow -run "TestDiscover_(ReturnsDiagnosticsWithoutHidingValidSiblings|DuplicateWorkflowNamesAreDiagnosed)" -count=1'`
- Result: exit 1. The new tests failed to compile because `Discovered` had no `Valid`, `Errors`, or `Steps` fields.

**GREEN evidence after production change**:

- Command: `systemd-run --user --scope -q -u haro-u1-green-workflow-1 -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/workflow -count=1'`
- Result: exit 0 — `github.com/HectorCortes/haro/internal/workflow` passed.

### 1.2 — Manager injection and report-path unwiring

**Files**:

- `internal/cmd/execute.go` — preserves manager injection at `run`, `step run`, `step reopen`, and `step skip`; discovery JSON now uses the shared structured record and report remains a direct engine path without manager construction.
- `internal/cmd/agent_wiring_test.go` — covers the CLI discovery record and supervised workflow representation alongside the existing real fixture manager-injection lifecycle.
- `internal/cmd/report_test.go` — proves a malformed harness configuration does not affect the report-only path.

**RED evidence**:

- The manager-injection implementation and its prior lifecycle test were already present from the archived adapter-wiring foundation. The baseline command was green before this U1 test extension, so no new failing 1.2 production test can be honestly reported. The new report-path assertion is approval coverage of the retained design boundary.

**GREEN evidence after U1 changes**:

- Command: `systemd-run --user --scope -q -u haro-u1-green-cmd-2 -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/cmd -count=1'`
- Result: exit 0 — `github.com/HectorCortes/haro/internal/cmd` passed, including real shell-fixture manager lifecycle and report unwiring coverage.

### 1.3 — Strict project launch configuration and retained ACP translation coverage

**Files**:

- `internal/project/config.go` — adds the direct `executable` plus ordered `argv` shape and rejects NULs, interpolation, and shell-shaped executable values without inheriting ambient environment values.
- `internal/project/config_test.go` — covers ordered argv, configured-only environment, shell strings, interpolation, NUL, and legacy shell-shaped binary rejection.
- `internal/adapter/acp/acp_test.go` — existing translation coverage retained unchanged and remains the only ACP test in U1.

**RED evidence before production change**:

- The strict configuration test was written against the missing `Executable`/`Argv` production shape and produced a compile RED before the minimal configuration shape was added. Existing ACP translation tests remained compiling approval coverage.

**GREEN evidence after production change**:

- Command: `systemd-run --user --scope -q -u haro-u1-corrective-focused-project-acp -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/project ./internal/adapter/acp'`
- Result: exit 0 — project strict-launch tests and existing ACP translation tests passed. ACP client/session RED tests are authored in U2 with `NewAdapter` and the client/session production shape.

## Work Unit Evidence

| Evidence | Exact result |
|---|---|
| Focused test command | `systemd-run --user --scope -q -u haro-u1-corrective-evidence-workflow -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/workflow -run "TestDiscover|TestParse" -count=1 -v'` → exit 0; 8 top-level workflow tests passed (including subtests). `systemd-run --user --scope -q -u haro-u1-corrective-evidence-cmd -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/cmd -run "TestAgentManagerCLIInjection|TestAgentManagerCLIInjectionStepReopen|TestAgentStepRunUsesDirectEngineWithoutRunnerOverride|TestWorkflowDiscoveryJSONIncludesValidationDiagnostics|TestReportCLI" -count=1 -v'` → exit 0; 5 command tests passed. The prescribed legacy selector `TestAgentManagerInjection|TestWorkflowJSONOutput|TestExecuteReportPathIsUnwired` also exited 0 but matched no tests, so the actual current test names were used for proof. `systemd-run --user --scope -q -u haro-u1-corrective-evidence-project-acp -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./internal/project ./internal/adapter/acp -count=1 -v'` → exit 0; 5 project tests and 3 ACP tests passed. |
| Runtime harness | The command package test runs the CLI against a real executable shell fixture and checks manager lifecycle, ordered headless invocation, persisted identity, and report-path isolation; exit 0. No PTY or terminal path was used. |
| Rollback boundary | Revert only the U1 behavior and tests in `internal/workflow/discover.go`, `internal/workflow/parse.go`, `internal/workflow/discover_test.go`, `internal/execution/engine.go`, `internal/cmd/execute.go`, `internal/cmd/agent_wiring_test.go`, `internal/cmd/report_test.go`, `internal/project/config.go`, and `internal/project/config_test.go`, plus the U1 task/progress artifacts. No ACP client test file belongs to this slice. |

## Corrective Verification

- `systemd-run --user --scope -q -u haro-u1-corrective-build -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go build -p=1 ./...'` → exit 0.
- `systemd-run --user --scope -q -u haro-u1-corrective-vet -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go vet -p=1 ./...'` → exit 0.
- `systemd-run --user --scope -q -u haro-u1-corrective-test -p MemoryMax=2560M -- bash -lc 'cd /home/dev/repos/personal/haro && go test -p=1 ./...'` → exit 0; all packages passed, with no test files only in the root, limits, process, and store/contract packages.
- `git diff --check` → exit 0.

## Deviations and Risks

- ACP client/session tests are intentionally deferred to U2, where `NewAdapter`, framing, session lifecycle, and uncertain-death behavior will land together.
- Manager-injection production code was inherited from the archived adapter-wiring foundation and was revalidated rather than duplicated; report-only unwiring received new regression coverage.
- No terminal/PTY code, provider-specific core literals, broker/IPC lifecycle, bundle/persistence, supervisor, timer, or recovery code was changed.

## Remaining Work

- [ ] U2 — ACP launch/protocol GREEN implementation and client/session tests.
- [ ] U3–U6 — bundles, supervision/IPC, persistence/output/recovery, and regression gates.

**Next recommended phase**: `apply` for U2.
