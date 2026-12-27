# Scratch folder

Objective: give each agent step a folder where it can create files, folders and sample projects without asking.
Branch: `feat/scratch-folder`. Delivery: one unit of work, made with Haro's own workflow. Tests: `go test ./...`; real CLIs: `HARO_REAL_LOCAL=1` and `HARO_REAL=1`.

## Specs

- S1: Before an agent step runs, Haro prepares a folder for that execution and step, outside the worktree and the user's checkout. Both CLIs can read and write in it without approval or settings, and the prompt explains it.
- S2: It is on disk with the worktrees, not in the system's temporary folder.
- S3: It is kept while the step may continue or repeat, and deleted when it is no longer useful. Nothing that Haro did not create is deleted.
- S4: Two steps never share a folder, and nothing depends on a single step running at a time.
- S5: It is not an approval: it is not in the report or the answers as one, and allows nothing anywhere else.
- S6: With Claude Code, `mkdir` in the scratch folder, or in the worktree when the project lets the agent write there, does not make a step fail. Other commands depend on the project's rules.
- S7: Every agent is told that ending its turn ends the step.

## Tasks

- [x] T1 Folder, permissions, `mkdir`, prompt, tests and documents (S1-S7). Inline.
- [x] T2 Measure with the real CLIs what is listed below.

## Log

- L1 (user): "quizás no deberíamos ser tan estrictos en cuanto a creación de nuevas carpetas, ya que podríamos estar coartando la creatividad de los modelos..."
- Motive: in a comparison of verifiers, five of six runs of one model through OpenCode ended without a result because they wanted a folder outside the worktree.
- Place: `<state>/haro/scratch/<project>/<execution>/<step>`. Not next to the worktree, because `checkoutOf` makes any `haro` command run there act on the user's project. `GIT_CEILING_DIRECTORIES` keeps git from finding a repository above it, such as the user's home.
- Life: deleted on closing or skipping the step. Otherwise, when an agent step of the same project runs, 30 days after the last use. The sweep covers only the same project: deleting files of other projects as a side effect would be a surprise. The folders of a checkout that no longer exists stay, and the README says so.
- Deletion: Haro writes `<step>.haro` beside each folder, and only deletes the ones that have it. Its date includes the time limit of every attempt, so a folder in use is never old. The way to a folder is opened level by level and refuses links; `os.Root` alone follows the ones that stay inside, such as `scratch/<project>` pointing to `../worktrees/<project>`. A failure is a warning, and later commands of the execution try again.
- One lock per project, `.haro/state/scratch.lock`, covers creating and deleting, because steps that run at the same time share the folders above theirs. It is not held while agents work.
- `TMPDIR` is not changed: in this project the folder takes 68 bytes of the about 100 that a socket path can have, so tests that open one would fail; and the CLIs keep files of their own there. The quota that made a step fail on 2026-12-27 is solved with `TMPDIR` in the environment of Haro or in `harnesses.<name>.env`; the README explains it.
- Git in the scratch folder stays denied to Claude Code with `git: read` or a list: a repository there can make git run any program, there is no complete list of settings to switch off, and checking them first is not safe because they can change before git reads them. The agent is told.
- `mkdir` is decided by the hook that already decides on git, which runs exactly when it did: with `git: read` or a list. With `all` or `none` nothing changes and the agent is not offered `mkdir` (decided when the design was reviewed). A path with `..` is refused although it ends inside: `mkdir -p` also creates what comes before the `..`.
- Difference from the design, found while implementing: a file that a rule denies for reading in the scratch folder does not fail a step that finishes, as in the worktree.
- Risk: items 1 (deletes files), 2 (permissions) and 3 (prompt and adapters). An independent verification of the deletion and of `mkdir` is advisable.
- Evidence: every new scenario of `e2e/scratch_test.go` failed before the change, except the one that checks that an OpenCode configuration with comments is left alone, which pins what already worked.
- Checks, 2026-12-27: `go build ./...`, `go vet ./...` and `go test ./... -race` pass on Linux. golangci-lint, govulncheck and the Windows build were not run: the step was not allowed to.

### Measured with the real CLIs, 2026-12-27

OpenCode 1.18.31 with the scripted local model (`HARO_REAL_LOCAL=1`), and Claude Code 2.1.245 and 2.1.358 with Haiku 5.5.

| What | Result |
|---|---|
| Claude Code, both versions: create, edit, read and search in the folder | Works |
| Claude Code: `mkdir` approved by the hook in the scratch folder, also after `cd`, and in the worktree | Works. A user's rule that denies it prevails, and the step fails and says which command |
| Claude Code uses this folder and not its own when told to use any throwaway folder | Yes, in the one run made (2.1.245) |
| Claude Code waits for a command that takes longer than the two minutes its shell allows by default | Yes: it set a longer limit by itself |
| Claude Code, both versions: `git status` in a repository of the folder whose configuration makes git run a program, normal or bare, with `cd` and with `-C` | Denied by Claude Code, and the program did not run |
| `TMPDIR` in `harnesses.<name>.env` reaches the commands | Yes, with both CLIs |
| OpenCode: file tools, `git init` and a commit in the folder | Works |
| OpenCode: after an approval, the continued session uses the folder | Works |
| OpenCode: `edit` rules of the project also apply to the folder and are not replaced | Yes |
| OpenCode: with `"external_directory": "deny"` the folder can be used | Yes |
| OpenCode: with `"external_directory": "allow"`, any other folder can still be used | It could not in the first version: the added object replaced the word. The rule now goes with the agent that Haro names |
| OpenCode: subagents inherit the rule of the agent | They do not, so Haro also adds it to `general` and `explore`. The ones a project defines are not covered, and the README says so |

Not measured: how Claude Code refuses a `.git/config` or `.claude` in the folder, a session of Claude Code that continues after an approval, and OpenCode with a command longer than its shell's limit.

Verified by another model (DeepSeek Flash) without failures. Two of its notes stay open, on purpose: `.haro/state` and the data folder belong to the user, so a link in place of `scratch/` stops the step but its `.gitignore` is written first, as already happens with `worktrees/`; and the comparison of verifiers has not been repeated with the new text.
