# Any command except the forbidden ones

Objective: a project can let its agents run any command, and the user is asked only about what is expressly forbidden.
Branch: `feat/any-command`, on top of `feat/approve-command`. Tests: `go test ./...`; real CLIs: `HARO_REAL=1 ... -run RealAnyCommand`.

## Specs

- S1: "falta una config que permita bypassear cualquier comando. Sólo debería preguntar en caso que quiera realizar algo expresamente prohibido"
- S2: It works the same for `gh` and any other program.

## Tasks

- [x] T1 `commands.allow` and `commands.forbid`, both CLIs, prompt and documents. Inline.
- [x] T2 Cause of the runs of OpenCode that hang. Subagent, at the user's request.

## Log

- L1 (user): the text in S1; "cómo funcionará con gh u otros comandos?"; and about OpenCode hanging: "lanza un subagente que revise la causa. Es probable que tengamos procesos zombie"
- Decided by the assistant: the option is off unless the project sets it. "Expressly forbidden" is `commands.forbid`, the git commands that `git` leaves out and what the configuration of OpenCode names, also with `ask`, because naming a command there is a request to be asked. The general rule for the rest is what the option lifts.
- Claude Code: the hook denies what is forbidden, and the denial is listed as any other. `git: none` moved from a rule to the hook, so that the user can approve one. The deny rules of the user's settings prevail over the hook and cannot be lifted.
- OpenCode: its resolved rules are read with `opencode debug agent <name>`, 2 to 4 seconds for each attempt, only with this option. They are repeated after the user's, with `deny` turned into `ask`: OpenCode only says which parts it asked for, not which it denied.
- Real agents, first try: Haiku got `gh completion -s bash` approved, and then its redirection to a file was refused as another text. With this option, an approved command can be part of a longer line. Second try: Haiku and DeepSeek Flash finished (0.20 and 0.01 USD). OpenCode refuses a whole line if one part needs approval.
- Hangs: no zombie or leftover processes were found. In a new configuration folder, OpenCode 1.18.31 installs a package inside its own process; the stalled ones were busy, with 1.06 to 1.35 GB. With that folder read-only, 2 of 2 runs finished. It is strong evidence, not proof. The user's own folders are already installed.
- The mock model tests now use a read-only folder. On 2026-12-27 at 14:01 the investigation exhausted the memory of the server and stopped services of the user. Do not run OpenCode there with a new configuration folder and no memory limit.
- Pending: each run of OpenCode leaves a file of 5.6 MB in the temporary folder.
- Review of the change by its author, reading the code (user: "Revisar el PR 42 / Leo el código en busca de fallos, sin ejecutar OpenCode; no integro nada"). Confirmed with tests that failed first, and corrected: with Claude Code, a forbidden command was not seen after an apostrophe in a comment or in text given to `cat`, inside quotes with `$(...)` or backquotes, after `timeout`, `sudo`, `env` or `eval`, with `git -c`, or with the full path of the program; text given to `cat` was taken for commands; the freedom to use git in the scratch folder reached other repositories; and an approved command could run in another folder, or with an option glued to a redirection. With OpenCode, `forbid` was ignored if its configuration denies everything with exceptions. The line is now read by a function of its own, in `forbid.go`, and the one that approves git commands is as it was. Random lines for 20 seconds found no failure.
- Independent review by a subagent (user: "hhazlo", about the three pending checks). It ran the hook with ordinary lines and found, with Claude Code: approvals that also covered another folder, repository, input or variable; `~` not expanded; needless questions after `timeout` or `sudo`, and in the scratch folder; and commands not seen after `>log&&` or inside text given without quotes. With OpenCode: invalid configuration when there is no scratch folder, and subagents that could get commands the project denies and only the main agent is allowed. All corrected, with 40 lines that were decided wrongly now in tests.
- Checked after that: `go test ./...`; Haiku with the real CLI (0.21 USD); the mock model cases of commands and subagents. All the mock model cases passed before that correction, with the read-only configuration folder, a limit of 1.2 GB and a peak of 732 MB: none stalled.
- Known limits: a forbidden command is not seen with some options before its subcommand (`npm -w pkg publish`) nor in `find -exec`.
- Risk: items 2 (permissions) and 3 (`git: none`). Reviewed independently; the corrections after it were not.

### Less friction

The scratch exception keeps the existing Git rules and approvals. Global and system configuration reads are allowed with a single key and no value, or with `--get`, `--get-all`, `--get-regexp`, `--list`, `-l`, `get` or `list`. The Claude hook table also covers requests for approval to write or unset a global setting or use an explicit external configuration file.

- The default read mode now has its own representation before the adapters expand it. An explicit list keeps its previous meaning. The Claude Code and Codex hooks check options on the additional commands. Archive output must be a `.tar` or `.zip` in scratch or an editable worktree and outside `.git`. With restricted commands, querying the effective configuration for a smudge or process filter needs to succeed before archive is allowed. Antigravity adds only the five commands it can cover with word rules and applies its existing output-option check to `rev-list`. The larger rules remain under the checked argument budget.
- The new hook regression cases reproduced refusals of `git rev-parse --show-toplevel`, `git branch --show-current`, and `git archive --format=zip -o <scratch>/a.zip HEAD` before implementation. They now pass. Real Git in a disposable linked worktree exercises each additional command, checks its refs and tests the decision with a filter configured. The Antigravity and Codex end-to-end tests exercise their actual generated rules and hooks using the simulated CLIs.
- The existing policy and adapter tests passed at baseline and after the change. The comparisons found no changes to the expected allow, deny or ask decisions for their existing commands. Scratch refusals now identify the location, repository or destination check that stopped them. The new read-command cases and the scratch cases in the scratch-folder logbook cover the intended decision changes.
- In the follow-up, `--sort` uses the same signature check as `--format`. The new `git for-each-ref --sort=signature` and `git branch --sort=-signature:grade --list` cases changed from allow to ask. The existing Claude and Codex hook tables kept their decisions when run against both versions. The 21 newly allowed scratch scripts are listed in [scratch-folder.md](scratch-folder.md).
- The positive-evidence follow-up changed five rows in Claude's existing `TestForbiddenInsideALine` from deny to allow. They are `--git-dir=$W/.git` when the Git directory does not exist, `cd "$REPO"`, `git -C "$REPO"`, `cd ~other`, and the fallback after `cd $S/nope ||`. Literal inline and exported `GIT_DIR`, `GIT_WORK_TREE` and `GIT_COMMON_DIR` overrides pointing outside scratch require approval again, with an exception for the existing read-only commands. The known outside folders and forbidden or approved command cases keep their decisions. In the restricted read-mode test, bare `git describe --always --abbrev` changed from ask to allow, and `--abbrev=12` is still allowed.
