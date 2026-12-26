# Contributing to Haro

Thank you for wanting to contribute. This document describes the workflow and the criteria that every change must meet to be integrated.

## Workflow

1. **Fork** the repository and clone it locally.
2. Create a **branch** with a descriptive name (`feat/broker-ipc`, `fix/race-store`, `docs/constitution`).
3. Implement the change in **small work units** (small PRs and commits, focused on a single thing).
4. Open a **pull request** against `main` describing the change (use the included template).
5. Wait for **review**. **1 approval** is required to merge.
6. The merge is **squash only**: each PR is integrated as a single commit with the branch's message.

**No** commit signing or DCO is required: unsigned commits are welcome.

## Commit convention

Conventional commits (`type(scope): description`), in English following the repository language convention:

- `feat(broker): persist executions per project`
- `fix(ipc): fix event replay after reconnection`
- `docs(constitution): clarify capability rule`
- `refactor(store): extract repository interface`
- `test(adapter): cover capability negotiation`
- `chore(ci): add govulncheck job`

Types used: `feat`, `fix`, `docs`, `refactor`, `test`, `perf`, `chore`.

## Integration gates

A PR is only integrated if all of the following are met:

- **Green CI**: `go build ./...`, `go vet ./...`, `go test ./... -race`, golangci-lint and govulncheck pass on the PR.
- **Within the product definition**: the change fits [docs/product/first-version.md](docs/product/first-version.md), or updates it with the maintainer's agreement.
- **Bounded scope**: small, reviewable changes. If the PR does several things, split it into several PRs.
- **Consistent documentation**: if the change alters behavior, it updates the README and the guide that agents read (`internal/project/guide.md`).

## Where things are defined

- [docs/product/first-version.md](docs/product/first-version.md) defines what the first version does. Propose a change to it in an issue before implementing something it does not include.
- [odd/tasks/first-version.md](odd/tasks/first-version.md) records the decisions, measurements and evidence behind the current code.
- `deltas-acceptance.md`, `docs/v2/` and `docs/reference/` describe a wider, later design. `openspec/` holds the history of the earlier core.

## Reporting bugs and requesting features

- Bugs and features: open an issue using the templates in `.github/ISSUE_TEMPLATE/`.
- Security vulnerabilities: **do not** open a public issue; follow [SECURITY.md](SECURITY.md).