# Account quota

## Decisions

- Quota is optional on an adapter. The core runs account queries concurrently and reads Claude Code figures from existing attempt evidence. State stays at version 9.
- Step usage looks up quota after releasing the execution lock. Antigravity reports `slow` in this path and offers the separate quota command.
- OpenCode Go accepts only `HARO_KEY_OPENCODE_GO` from Haro's environment. The HTTPS request has a fixed address and cannot follow redirects. Haro strips its private keys from child environments except when starting a detached copy of itself.

## Verification

- Before implementation, the end-to-end tests failed on `unknown_command` and the absent `usage.quota` field.
- Simulated CLIs exercise quota without sending prompts, account data suppression, unknown and expired figures, cancellation, running and failed attempt evidence, the quick deadline and execution lock, and child environment filtering. The OpenCode Go test uses the production URL through a local HTTPS proxy.
- The approved design records the measured CLI responses used as fixtures. A live Antigravity 1.6.5 check confirmed the nested groups, the weekly window, the numeric remaining fraction and the string reset time.
- `go build ./...`, `go vet ./...` and `go test ./... -race` passed.
