# Scratch folder

Objective: give each agent step a folder where it can create files, folders and sample projects without asking.
Branch: `feat/scratch-folder`. Delivery: one unit of work, made with Haro's own workflow. Tests: `go test ./...`; real CLIs: `HARO_MOCK_MODEL=1` and `HARO_REAL=1`.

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

OpenCode 1.18.31 with the mock model (`HARO_MOCK_MODEL=1`), and Claude Code 2.1.245 and 2.1.358 with Haiku 5.5.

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

### Less friction implementation stopped

- A focused Go test used three disposable repositories to check section 1 of the approved design. The source and the literal destination path were inside the simulated scratch folder. The Git directory, common directory and worktree probes all returned paths inside it, and `git remote -v` returned no named remote from the source.
- With `url.<outside-repository>.insteadOf` set to the literal destination, `git ls-remote --get-url <literal-destination>` returned the outside repository. A separate fixture with a named remote confirmed the same rewrite via `git remote get-url --push`. The test passed and issued no push. This configuration changes URL resolution without running a program. The approved checks would miss the effective destination of a direct `git push <literal-destination>` when `commands.forbid` leaves it out.
- Implementation stopped for design review. The proposed exception needs to account for Git's effective push destination. The hook and stored approvals were left untouched, so there are no changed decisions in the existing hook cases. The three pending entries remain open. The baseline policy tests passed, but the adapter test run was blocked by the read-only Go build cache.

### Initial less-friction implementation

- The owner accepted the risk of deliberately prepared configuration. For a direct push address, the hook checks the address as written and does not follow rewrites. Named remotes come from Git's `remote -v`, which already applies them. The hook checks Git's directory, common directory and worktree. The owner dropped the separate scan for links under the Git directory and refs. Alternates, hard links, hooks and aliases remain usable for scratch work.
- The hook requires a literal scratch location and bounds Git's repository probe to two seconds. Ordinary empty folders produce either Git's no-repository diagnostic or its filesystem-boundary variant. A potentially skipped or failed `cd` needs a guarded command or an absolute `git -C` path. A prior transfer of a linked worktree makes a not-yet-present copy uncertain. Global configuration, external init locations, maintenance, local destinations outside scratch and an explicit push from submodules require approval. What a prepared alias, config include, script or subsequent command does is beyond the check.
- The Claude hook tests cover a linked worktree, a copied Git file, an external `core.worktree`, a bare repo, an alternate, explicit location options, environment overrides, working-directory failures, configuration writes and local remotes. The direct rewrite case checks the hook's decision without pushing. A local scratch commit and the simulated Codex run checked that the other repository's refs stayed fixed.
- The first regression run showed two existing refusals that became allowances in the new cases (`--git-dir=.git --work-tree=.` and `GIT_CONFIG_GLOBAL=/dev/null`) and five unsafe allowances that became refusals. The latter were an unguarded missing `cd`, global config, an external separate Git directory, maintenance and a send to a local repository outside scratch. Copying a linked worktree and then committing in the not-yet-present copy was also allowed before and now asks. An existing parent repository is checked even when a line creates the Git working directory first.

### Follow-up verification before the positive-evidence rule

- The shell pass records directories created by ordinary `mkdir`, `git init` and `git clone` commands, and follows them across separators and for later Git calls. It tracks literal path assignments separately from the text and working directories used for stored approvals. A continued line after `&&` keeps its guard. `false &&` followed on separate lines by `cd <scratch-repo>` and `git commit` now asks, because the `cd` is skipped. An unguarded `cd` also asks if its preceding `mkdir` lacks a parent or its preceding `git init` uses an absent `-C` folder.
- The hook expands copy patterns against the filesystem and checks the matches for linked Git metadata. An unresolved source falls back to checking the repository Git would use. Only environment overrides in the command are rejected outright. `CleanEnv` already removes `GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`, `GIT_COMMON_DIR`, `GIT_PREFIX` and `GIT_OBJECT_DIRECTORY` before launching the agent. The Git probe still reads inherited configuration.
- `TestScratchScripts` runs 50 scripts through the Claude hook and then executes each with Bash and Git 2.53.0, checking the source repository's refs. 29 were already allowed. The following 21 changed from deny to allow. All 50 ran successfully with both hook snapshots and all 50 were allowed by the updated hook.

| Setup | Changed rows in `TestScratchScripts` |
| --- | --- |
| Create or enter directories | `mkdir-newlines`, `mkdir-semicolons`, `mkdir-chain-then-line`, `mkdir-parents`, `cd-continuation` |
| Initialize or clone | `init-then-enter`, `init-bare`, `clone-then-enter`, `clone-default-directory`, `clone-reference`, `clone-no-local`, `clone-then-commit` |
| Use path assignments | `variable-cd`, `variable-globals`, `variable-nested`, `exported-path`, `mktemp-assignment`, `mktemp-with-variable`, `mktemp-in-scratch` |
| Copy sample files | `copy-glob`, `copy-unknown-source` |

- The `mktemp` cases use a template inside scratch and an `&&` chain. An unguarded use of an unknown result still asks because a failed substitution can leave Git in the user's worktree. The checks assume ordinary setup commands succeed and leave deliberately prepared configuration and arbitrary scripts to the existing command policy.
- The simulated Codex CLI exercised a single command that created, entered and committed in a scratch repository. Its execution branch stayed on the original commit. The focused package and end-to-end tests, `go vet ./...`, and golangci-lint on the changed packages passed. The full suite belongs to the test step.

### Positive evidence for scratch Git

- The owner replaced the scratch shell pass with a guide against accidents. It is a guide, not a barrier. The existing splitter still finds simple commands and identifies stored approvals. The hook no longer follows variable assignments, directory creation or shell control flow. An unknown location, failed `cd`, failed repository probe or unreadable remote does not itself ask. The extra timeout, maintenance rule and init, clone and read-option checks for scratch were removed. Direct push addresses are checked as written, without following rewrites. The user's branch is still checked for outside commits.
- The hook checks the real Git directory, common directory and worktree for a known mutating command in an existing folder. It recognizes a plain recursive copy of a directory with a `.git` file or link and checks later Git changes in the destination. It also checks literal external configuration files, global and system configuration, and local push destinations. Each check has a refusal with a concrete alternative in `TestScratchGitDenialAdvice`.
- The remaining allowances that changed in `TestScratchGitLocations` are the inline external index variable, missing or potentially skipped `cd` cases (including the shell wrapper, `false &&` and continued line, background and pipe), an unsuccessful setup or absent `-C` folder, a non-dot copy wildcard, arguments supplied by `xargs`, changing `core.worktree`, an external `init --separate-git-dir`, `maintenance start` and `send-pack` with either a path or a remote name. The inline config environment case in `TestScratchGitInheritedConfig` also changed to allow. A missing child under a repository can be initialized, while a mutation in an existing scratch folder that discovers a parent repository still asks.
- The baseline run allowed 51 of the 61 ordinary script rows. It refused `for-loop`, `while-loop`, `conditional`, `brace-group`, `function`, `xargs`, `copy-visible-files`, `init-inline-config`, `clone-recurse-submodules` and the nested-scratch setup. The final nested-scratch row initializes a new child inside scratch. The previous rule probed that child's existing parent and still found the outside repository. The updated hook allows all 61 rows. Each script runs with real Bash and Git, and checks the source repository's refs and local Git configuration.
- The focused adapter, policy, access and end-to-end cases passed. `go vet ./...` passed, and golangci-lint reported zero issues on the changed packages. The full suite belongs to the test step.

### Scratch Git follow-up

- The two existing `TestForbiddenInsideALine` rows for inline and exported external `GIT_DIR` ask again. The new rows also ask for inline external `GIT_WORK_TREE`, exported external `GIT_COMMON_DIR` and an external `GIT_DIR` passed through `env`. Literal scratch paths, unresolved values and inherited configuration retain their allowance.
- The transfer rows that changed to ask cover `cp -rT`, `cp --archive --no-target-directory`, both spellings of `"$PWD/."`, `rsync -a` with a trailing slash and `mv -f`. The two rows that remove the copied `.git` by its literal path now allow the later Git command. All 61 ordinary scripts still pass through the hook and run with Bash and Git. The tests check the source refs and local configuration after each script.
- The focused Claude, Codex, engine and simulated CLI tests passed. `go vet ./...` passed and golangci-lint reported zero issues in the Claude and policy packages.
