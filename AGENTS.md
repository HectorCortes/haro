# AGENTS.md — Conventions for AI agents

This repository is about AI coding agents and is worked on with agents. These conventions apply to any agent (or human) editing the repo.

## Language

- The repository's written language is **English**: documentation, technical artifacts (including openspec/SDD artifacts), commit messages, PRs and issues are written in English.
- Conversation with the user may be in any language.
- Follow the existing document convention: professional tone, no emojis, no filler.

## Sources of truth

1. **`docs/product/first-version.md`** — what the first version does. It prevails for that version.
2. **`odd/tasks/first-version.md`** — logbook: decisions, measurements and evidence behind the current code.

Written for a wider, later design:

3. **`deltas-acceptance.md`** — the contract: 92 acceptance criteria organized in specs, with IDs like `v2-no-regresion/F-01` (`F-<n>` functional, `U-<n>` unit). A criterion is met only when its verification passes reproducibly.
4. **`docs/v2/haro-constitucion.md`** — project regulations (traceability, fail-closed, methodological neutrality, core without provider literals, stability rules).
5. **`docs/v2/haro-especificacion-tecnica.md`** — v2 technical specification (YAML schema, SQLite DDL, interfaces, JSON-RPC/ACP protocols).
6. **`docs/reference/`** — v1 behavior (migration oracle; v1 contracts are preserved unless v2 regulations say otherwise).

For anything the first version does not define, the constitution and the contract prevail. Do not modify existing documents without a change that justifies it.

## Stack

- **Pure Go, no cgo** (SQLite via `modernc.org/sqlite`), CLI with JSON output, YAML. There is no background service.
- **Security posture**: no third-party installation scripts or hooks that execute external code are incorporated into the repo (project policy; dependency installation goes through the standard package manager).

## Out of scope

- **Embedded terminal / PTY**: deferred. Do not design or implement anything on that surface.

## Development flow

- Record decisions and evidence of a change in its logbook under `odd/tasks/`. `openspec/` holds the history of the earlier core and is not updated.
- Small changes agreed for later are in `odd/tasks/pending.md`. Remove an entry in the change that makes it.
- Haro is developed with Haro: `.haro/workflows/feature` for small changes and `.haro/workflows/complete` for large ones.
- A change of behavior updates `README.md`, `internal/project/guide.md` and, if it changes what the product does, `docs/product/first-version.md`.
- Hook policies are passed to the Haro executable by running steps. Keep their encoding and security decisions compatible with policies emitted by released builds, including when a field is missing or unknown.
- Each release needs `docs/releases/<tag>.md`; the release workflow publishes it as the notes.
- Run the README's `RealCheck` before releases and after CLI updates. Raise an adapter's `Tested` only after all its cases pass at the newer version. When raising a minimum, delete the code needed only by older versions.
- **Gate**: green CI (`go build ./...`, `go vet ./...`, `go test ./... -race`, golangci-lint, govulncheck). Locally, at least `go test ./...`.
- **Conventional commits** (`feat(...)`, `fix(...)`, `docs(...)`, `refactor(...)`, `test(...)`, `chore(...)`) and small PRs as work units.
- When adding build or coverage artifacts, add the corresponding entries to `.gitignore` without deleting existing ones.
