# Project readiness with `haro doctor`

## Decisions

- Doctor uses the same configuration and workflow loaders as normal commands and leaves the state database unopened. The report puts errors before warnings and groups step problems by workflow. A broken workflow or a step without any usable agent blocks work. A missing alternative or Git older than 2.36 produces a warning when applicable.
- CLI adapters supply version and sign-in checks. Doctor and quota share the runner, including project-relative binaries and private environment filtering. Doctor runs probes from the project root or the current directory when it cannot locate a project.
- Claude Code 2.1.317 and later gets a local auth check with nonessential traffic disabled. Codex uses login status and, when needed, confirms sign-out with `account/read` and token refresh disabled. Antigravity and OpenCode report sign-in as unknown. A successful version probe survives an unsuccessful sign-in query.
- Project checks share a five-second deadline. CLI probes run concurrently with ten seconds each and the existing allowance for closing subprocess pipes.
- Doctor and quota both use the `HARO_CLI_CHECK` process tag for subprocess cleanup.

## Evidence

- The initial end-to-end tests failed with `unknown_command` before implementation. The same tests passed after wiring Doctor and the simulated CLIs.
- Adapter unit tests, focused Doctor and OpenCode quota tests, the build, vet, golangci-lint, and `go test ./... -race` passed.
- The included-workflow test waits for each review separately because a single `step wait` for both can return as soon as either review stops. The existing assertions passed all ten repetitions with `go test ./e2e -run '^TestCompleteIncludedWorkflow$' -count=10 -race`. The full `go test ./...` suite also passed.
- `govulncheck ./...` reported 15 reachable advisories in the installed Go 1.27.0 standard library and exited with code 3. These are known local toolchain findings, and CI uses the current Go release.
- The approved design records measurements with Git 2.53.0, Claude Code 2.1.358, Codex 0.180.0, Antigravity 1.6.5 and OpenCode 1.19.6. This implementation step uses simulated CLIs. The real-CLI file and network checks remain manual. A Claude session near expiration may renew itself. The Codex app server can open its own connections on startup. Either CLI can use its own logs or caches.
- With the four real CLIs of this computer it answered in 0.8 seconds, with the versions above and Claude Code and Codex signed in. In an empty folder and in a repository without commits it named what was missing, and created nothing.
- The review found that a CLI which no valid workflow names was reported as needed by no step although another workflow was invalid, and that a warning of Claude Code could hide that it was signed out. Both are corrected, with tests.
