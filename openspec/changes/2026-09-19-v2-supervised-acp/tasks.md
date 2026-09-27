# Tasks: Supervised Managed Sessions through ACP

## Review Workload Forecast

| Field | Value |
|---|---|
| Estimated changed lines | 6800; maintainer-approved `size:exception` required before apply |
| 400-line budget risk | High |
| Chained PRs recommended | No |
| Suggested split | Single PR |
| Delivery strategy | single-pr |

Decision needed before apply: Yes
Chained PRs recommended: No
400-line budget risk: High

### Suggested Work Units

| Unit | Goal | PR | Focused test command | Runtime harness | Rollback boundary |
|---|---|---|---|---|---|
| U1 | Discovery/wiring | 1 | `go test ./internal/workflow ./internal/cmd` | CLI/fake manager | workflow/cmd only |
| U2 | ACP launch/protocol | 1 | `go test ./internal/project ./internal/adapter/...` | ACP fixtures | project/adapter only |
| U3 | Bundles/persistence | 1 | `go test ./internal/store ./internal/execution` | drift/escape pre-launch | store/bundle only |
| U4 | Fenced supervisor/IPC | 1 | `go test ./internal/broker ./internal/execution` | `step.run` after ready | supervisor/IPC only |
| U5 | CAS, output, timers, recovery | 1 | `go test ./internal/broker ./internal/store` | approval, timeout, restart | interaction/output/recovery |
| U6 | Regression | 1 | `go test ./... -race` | ACP subprocess; no PTY | guard/E2E tests |

## Phase 1

- [x] 1.1 RED/GREEN `internal/workflow/{discover.go,validate.go,discover_test.go,validate_file_test.go}`: structured diagnostics/supervised validation (`v2-no-regresion/F-02,F-08,F-09,F-11`; `go test ./internal/workflow`).
- [x] 1.2 RED/GREEN `internal/cmd/{execute.go,agent_wiring_test.go}`: manager injected; report paths unwired (`v2-adapter/F-01`; `go test ./internal/cmd`).
- [x] 1.3 RED/GREEN `internal/project/{config.go,config_test.go}` strict launch configuration plus retained `internal/adapter/acp/acp_test.go` translation coverage: shell/NUL/interpolation and configured-only environment checks (`v2-adapter/F-04,U-03`). ACP client/session RED tests are authored in U2 alongside their production shape.

## Phase 2

- [x] 2.1 GREEN `internal/project/config.go`, `internal/adapter/factory/factory.go`, `internal/adapter/acp/{adapter.go,client.go,session.go}`: executable+ordered argv+allowed env; no shell/PTY; initialize once, ACP cycle, fail-closed payloads (`v2-adapter/F-01,F-04,U-03,v2-ipc/U-04`; `go test ./internal/project ./internal/adapter/...`).
- [x] 2.2 RED→GREEN `internal/store/{store.go,migrations.go,bundles.go,managed_sessions.go,fake.go,bundles_test.go,managed_sessions_test.go}` and `internal/execution/bundle.go`: contained order, SHA-256 receipt, identities/states/leases, orphan-protected configurable retention defaults 30 days/256 MiB (`v2-no-regresion/F-08,F-09`; `go test ./internal/store ./internal/execution`).

## Phase 3

- [x] 3.1 RED→GREEN `internal/execution/{async.go,engine.go,supervised.go,supervised_test.go}` and `internal/broker/{supervisor.go,steps.go,runtime.go,daemon.go}`: ready-only run, fencing/heartbeat, states starting/ready/running/awaiting_interaction/cancelling/completed|failed|cancelled|orphaned, configurable 300s independent timers, no fallback (`v2-ipc/F-03,F-06`; `v2-no-regresion/F-09`; `go test ./internal/execution ./internal/broker`).
- [x] 3.2 RED→GREEN `internal/store/{interactions.go,fake.go,interactions_test.go}`, `internal/broker/{steps.go,interactions_test.go}`: pending→resolving→resolved|resolution_failed, announced-decision CAS, crash orphan (`v2-ipc/F-05,U-02`; `v2-no-regresion/F-09,F-11`; `go test ./internal/store ./internal/broker`).
- [x] 3.3 RED→GREEN `internal/store/{output.go,output_test.go}`, `internal/broker/{event_sink.go,output.go}`, `internal/cmd/{output.go,execute.go}`: committed cursors, `step output --tail`, path-free output, terminal-only `--full` (`v2-ipc/F-04,U-01,U-03`; `go test ./internal/store ./internal/broker ./internal/cmd`).

## Phase 4

- [x] 4.1 RED→GREEN `internal/broker/{recovery.go,recovery_test.go,broker_e2e_test.go}`: restart fencing, negotiated identity-checked resume, guided orphan actions, uncertain cancel/death (`v2-broker/F-06,F-07`; `v2-supervised-acp` recovery; `go test ./internal/broker`).
- [ ] 4.2 RED→GREEN `internal/cmd/{execute.go,e2e_test.go}`, `internal/adapter/contract/{suite_test.go,claude_suite_test.go}`, `internal/broker/broker_e2e_test.go`: prove F-08/F-09 and IPC F-03/F-05/F-06/U-01/U-02/U-04, preserve guards; remove supervised guard (`go test ./... -race`).
- [ ] 4.3 Gate (`v2-supervised-acp/*`): require `go build ./...`, `go vet ./...`, `go test ./... -race`, and `govulncheck ./...`; lint is non-blocking pre-existing debt (21 findings: 16 errcheck, 1 govet, 3 staticcheck, 1 unused); preserve `terminal/*`/PTY exclusion and no provider literals in core.

## Work-Unit Commit Plan

1. `feat(workflow): supervised discovery and manager wiring` (U1).
2. `feat(adapter): strict generic ACP sessions` (U2).
3. `feat(store): supervised bundles and managed sessions` (U3).
4. `feat(broker): fenced ready ACP supervision` (U4).
5. `feat(broker): CAS output timers and orphan recovery` (U5).
6. `test(supervised): ACP lifecycle and preserved guards` (U6); tests co-located, revert last-first.
