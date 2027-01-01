# Pending

Small changes agreed for a coming version. Remove an entry in the change that makes it.

## Less friction

- Git works without asking in repositories inside a step's scratch folder, at least with `commands.allow: all`: any program can already run there.
- `git: read` also allows commands that only read, such as `git archive <tag>` and `git rev-parse`, if they cannot write outside the agent's folders.
- A request for access to a folder that does not exist is refused without asking the user.

## Workflows of this repository

- The `test` step of `feature` and `complete` runs golangci-lint, if it is installed.
- `verify.md` does not repeat the whole suite that the `test` step ran.
- The four reviews of `complete` move to an included workflow.

## Details

- Entries of `worktree.ignore` such as `./tools` are normalized for the parts of a list.
- Patches of a part are saved without hard links where the file system has none.
- Haro was not tried on Windows beyond its unit tests in CI. The end-to-end tests of parallel parts ran once on Linux with `core.autocrlf=true` and showed no defect.
- Edits made between the death of an agent's process and the next command of Haro are taken as the agent's: they cannot be told apart.
- Authors of a solution follow the path of a file. If the branch renames a file of an earlier solution and another file conflicts again, the renamed file loses its author in the commit and the report. No work is lost.
