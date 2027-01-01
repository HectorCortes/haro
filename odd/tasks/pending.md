# Pending

Small changes agreed for a coming version. Remove an entry in the change that makes it.

## Asked by the owner

- **`haro usage` says how long things took.** For the execution: `started_at`, `ended_at` when it finished, `elapsed_seconds`, `active_seconds` (at least one attempt running, overlaps counted once) and `idle_seconds` (waiting for the orchestrator, the user or a quota). For each step: `started_at`, `ended_at` and `elapsed_seconds`, from its first attempt to its close. `duration_seconds` stays as it is. An interrupted attempt has no reliable end: it is listed in `incomplete`. The answer that finishes an execution carries the short version, and the guide tells the orchestrator to give the total time and the time, model, effort, CLI and cost of each step. `haro stats` keeps averages of the time that attempts ran. Tests: overlapping steps, a reopened step, an open and a cancelled execution, an interrupted attempt, an execution of v0.7.0.

## Less friction

- Git works without asking in repositories inside a step's scratch folder, at least with `commands.allow: all`: any program can already run there.
- `git: read` also allows commands that only read, such as `git archive <tag>` and `git rev-parse`, if they cannot write outside the agent's folders.
- A request for access to a folder that does not exist is refused without asking the user.

## Workflows of this repository

- Speed up the `e2e` package on macOS CI runners, where it takes 10 to 12 minutes.
- The `test` step of `feature` and `complete` runs golangci-lint, if it is installed.
- `verify.md` does not repeat the whole suite that the `test` step ran.
- The four reviews of `complete` move to an included workflow.

## Details

- Entries of `worktree.ignore` such as `./tools` are normalized for the parts of a list.
- Patches of a part are saved without hard links where the file system has none.
- Haro was not tried on Windows beyond its unit tests in CI. The end-to-end tests of parallel parts ran once on Linux with `core.autocrlf=true` and showed no defect.
- Edits made between the death of an agent's process and the next command of Haro are taken as the agent's: they cannot be told apart.
- Authors of a solution follow the path of a file. If the branch renames a file of an earlier solution and another file conflicts again, the renamed file loses its author in the commit and the report. No work is lost.
