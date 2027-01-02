# Haro

> **Harnesses Orchestrator** — orchestrator of AI coding agents through harnesses.

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

> Documentation is in English; issues/PRs may be in English or Spanish.

Haro takes a task through a workflow, such as design, implementation and verification, running each step with the agent CLI you choose. The result is left on a git branch, with evidence of every step. It is not an agent or an IDE: your agent drives it, and it runs others.

## Status

**Early version.** Commands and file formats may still change. [docs/product/first-version.md](docs/product/first-version.md) defines what it does. It supports **Claude Code**, **OpenCode**, **Antigravity CLI** (`agy`) and **Codex CLI** (`codex`, 0.180.0 or later), and is tested on Linux. It also builds for macOS and Windows, but has not been tested there.

## Installation

You need git and at least one of the supported agent CLIs, already signed in.

Install with the Go toolchain (Go 1.26+):

```sh
go install github.com/HectorCortes/haro@latest
```

Or, on Linux x86-64, download `haro` and `haro.sha256` from a [release](https://github.com/HectorCortes/haro/releases), put `haro` in your `PATH` as the agent that drives it needs to find it, and run it from your project root:

```sh
sha256sum -c haro.sha256
chmod +x haro
./haro init
```

`haro init` works offline inside a git repository. It creates missing configuration and skills files in `.haro/`. If `.haro/workflows/` is absent or empty, it installs `feature` for small changes and `complete` for large ones. It leaves existing files alone.

When a newer Haro first opens a project with an older state format, it saves a consistent copy in `.haro/state/haro.db.v<N>`, where `<N>` is the old format. It adapts the database only after saving the copy and removes superseded older copies after the change is committed. If saving fails, Haro reports `state_copy_failed` and leaves the original format available. New projects and projects already using the current format open without making a copy.

If an earlier Haro is still running a step in that project, commands wait up to two seconds before returning `state_in_use`. `haro step wait` uses its own `--timeout`. The answer names the step when available. Wait for the earlier process to finish and retry.

If you reinstall an earlier Haro and get `state_too_new`, the answer gives the usable copy, its date and a restore command for your system. Close all Haro commands for that project first. The restore preserves the database and any SQLite sidecars as `.newer` files, then copies the saved state into place. The restored state omits execution and step activity after the copy was taken. Git branches remain available. If Haro finds no usable copy, install a version that can open the project's state.

Older releases may only say that another Haro version wrote the state. With every Haro command for the project closed, find the copy matching the older release's format, for example `haro.db.v10` for v0.7.0. In `.haro/state/`, rename `haro.db`, `haro.db-wal` and `haro.db-shm` if present by appending `.newer`. Preserve any existing files with those names before renaming. Copy the matching saved database to `haro.db` and retry.

## Use

1. Run `haro init`, review the permissions in `.haro/config.yaml`, and commit `.haro/`.
2. Run `haro doctor` to check the project before starting.
3. Tell your agent to run `haro guide` and use Haro for your task.

The agent starts the workflow, asks for your approval where the workflow says so, and gives you a branch and a report. You decide whether to merge it. Name a branch in your request if you want a specific one.

To review committed work on your current branch, run `haro run <workflow> --since main`. You can stay on your branch while Haro creates a new one from your current commit. Use `--base feature/x --since main` to start a new branch from another branch, or `--branch feature/x --since main` to work directly on `feature/x` if no worktree has it checked out.

With `--since`, agents and comparison candidates see a `changes.diff` starting at the common ancestor chosen at execution start. Status and report show the ref and that commit in `since`. The report's changes and commits and the `outside_commits` list still start with the execution. Uncommitted changes in your checkout stay out of the diff.

Opening a project's state upgrades it to version 11. Haro v0.7.0 and earlier cannot open the upgraded state. Existing executions can continue with the new version.

### Doctor

`haro doctor` prints a JSON report on Git, the repository and commit identity, Haro configuration and workflows, and the agent CLIs available to each step. Each check reports `ok`, `warning`, or `error`. Fixes appear alongside warnings and errors. The report exits with code 1 when a check blocks work and 0 otherwise. An unavailable CLI blocks work only when a step has no usable alternative.

A CLI newer than the last version tested with Haro adds “not tested yet” to its check. This note is informational.

Doctor checks sign-in through Codex CLI and Claude Code 2.1.317 or later where they can confirm it. Other CLIs report sign-in as unknown. Doctor changes no Haro state or project files, makes no agent requests and uses no quota.

### Claude Code accounts

With Claude Code 2.1.317 or later, you can register an additional sign-in on this machine for agent steps.

1. Run `haro account add claude work`, replacing `work` with an alias of up to 30 lowercase letters, digits or hyphens. The alias `main` refers to your usual sign-in.
2. Run the printed `sign_in` command in your terminal and complete the Claude Code sign-in there. On Windows, run it in PowerShell.
3. Run `haro account add claude work` again to finish registration. Haro warns if the sign-in is the same as `main` or may share an organization quota. A shared sign-in method such as `ANTHROPIC_API_KEY` prevents registration.

`haro account` lists account aliases and sign-in status. `haro doctor` includes a check for each additional account and reports problems as warnings. If a folder is missing, run `haro account add` again to recreate it. If a sign-in expires, run the printed sign-in command. Use `haro account add claude work --use automatic` or `--use ask` to change your preference. A new account defaults to `ask`.

When Claude Code runs out of quota, approved accounts get a turn in registration order before the next declared agent. An `automatic` account is already approved. For an `ask` account, the orchestrator asks and the flow continues. After agreeing, start the next step that uses Claude Code with `haro step run <execution> <step> --account work`. It starts with the first Claude Code agent of the step, even if another CLI is declared before it; a step without one needs `--harness claude`. That choice also applies in the execution for the rest of the main account's exhausted window. Use `--account main` to start an individual run with the usual account. While the main account is known to be out, Haro can start with another approved account. It uses the main account again when quota resets, or if there is no usable replacement. For account selection, an unknown reset counts as one hour. A timeout, silence or ordinary error does not trigger another account. If no agent is left, the step fails and you can run it again after adding or choosing an account.

Switching aliases starts a fresh session on the same work. Haro treats an alias and its folder as the same account if you sign in there again or remove and re-add it. Resuming after approval or consolidating with `consolidate: author` can continue only in the session's own account. A session paused for approval whose account ran out is dropped only when another usable account takes the step, and never when `--account` names its own. Work already running continues under its original account.

Each remaining Claude Code model still gets a turn, on `main` if no approved replacement account is usable. After approval, `--account main` can resume a paused Claude Code session on `main` even when the workflow lists another CLI first. When quota forces author consolidation to change accounts, the warning gives that reason.

Claude Code keeps each sign-in in its own folder under `~/.local/state/haro/accounts` on Unix, or under Haro's state folder when `XDG_STATE_HOME` is set to an absolute path. On Windows, the default is under LocalAppData. On Unix, account folders have mode `0700` and `accounts.json` has mode `0600`. Haro keeps aliases, folders, use preferences and registration status in that file. Claude Code handles credentials. Haro compares sign-in identities in memory and keeps email addresses and organization IDs out of its output and files.

When your main `settings.json` exists, Haro links it so the same deny rules and hooks apply. With `personal_setup: false`, the same limits on personal setup still apply, and skills or MCP servers allowed by name need to be present in the additional folder. With `true` or the default in older projects, set up any personal instructions, skills, plugins, MCP servers and memory you need in that folder. `haro account remove claude work` removes the alias from Haro, keeps the folder, and prints Claude Code's sign-out command.

Check that the terms of your accounts allow this use. Additional accounts are supported for Claude Code.

### Workflows

| Included workflow | When to use it |
| --- | --- |
| `feature` | Small changes that need design, implementation and verification. |
| `complete` | Large changes that need a specification, implementation by task and targeted reviews. |

In a project with workflows, `haro init` adds no workflows and leaves existing ones alone. To install one explicitly, run `haro workflows add complete` or `haro workflows add feature`, then commit the new workflow folder. The command refuses to overwrite an existing path and accepts only included names.

A workflow is a folder in `.haro/workflows/<name>/`:

- `workflow.yaml`: the steps.
- `instructions.md`: guidance for the agent that drives the workflow (optional).
- One instructions file per agent step.

```yaml
version: 1
description: Implement and test a change.
steps:
  - id: implement
    type: agent
    agents: # tried in order if one fails
      - {harness: opencode, model: provider/model}
      - {harness: claude, model: sonnet, effort: high}
    instructions: steps/implement.md
    skills: [skills/style.md]
    produces: [notes.md]
  - id: test
    type: command
    depends_on: [implement]
    run: npm test
    timeout_seconds: 600
```

A step that works outside the execution's folder declares where. Relative paths start at your checkout, so `.` is the checkout itself:

```yaml
    folders:
      - {path: ., access: read}
      - {path: ~/docs, access: write} # also allows reading
```

Files in `produces` are written to `.haro/artifacts/` in the worktree. They are validated when the step is closed, passed to the steps that list them in `requires`, and never committed. A step that can do without some of them lists them in `uses` instead: if the step that produces one is skipped, the agent is told so, and a command does not find the file.

Every agent step also ends with a result that Haro asks for, checks and records: `outcome` (`pass` or `fail`), `summary` and `findings`. You do not configure it. A step whose result is `fail`, missing or invalid cannot be closed, so a failed verification stops the workflow until it is fixed, repeated, or skipped with a reason. See it with `haro status` and `haro report`. The agent writes it to `.haro/artifacts/result.json`, so it needs permission to write files.

Agents can review the work without git. Haro leaves `.haro/artifacts/changes.diff` from the execution's starting commit to the commit the agent works on, including commits made outside Haro. In “Changes so far,” Haro lists those commits as unchecked and asks the agent to check them against the task, report anything that looks wrong, and wait for the task or feedback to ask before reverting or rewriting one. The list includes commits made independently by an agent. A writing session continuing after an approval receives the list and a refreshed diff when there are outside commits. A read-only session continues in its existing copy. Comparisons keep their original diff behavior and omit the list.

### Workflow inputs and outputs

Declare external files in `inputs` at the top of `workflow.yaml`. Each must be used by a step, and no step in the workflow may produce it. An input used only in `uses` is optional. When the workflow runs on its own, Haro tells the agent that the file was not given and removes any stale copy before a step that uses it. Commands must check whether the file exists. To give a standalone review a specification, pass it as the task with `haro run reviews --task-file docs/spec.md`.

An input used in `requires` or `for_each` is mandatory, including when a step inside a group requires it. `haro workflows list` shows the first mandatory input in `needs`. An attempt to run that workflow on its own returns `workflow_needs_inputs` before creating an execution.

Declare files the workflow offers in `outputs`. Each must be produced by a step outside a group. Haro validates the list, and it has no effect on a standalone run. `haro workflows describe` shows both lists when declared and nonempty. Haro v0.6.0 rejects workflow files with either field.

### Including a workflow as a step

Use `type: workflow` and name a workflow folder under `.haro/workflows`. A node accepts `id`, `type`, `depends_on`, `workflow` and `with`. The included workflow supplies the agents, models and instructions.

```yaml
  - id: check
    type: workflow
    workflow: reviews
    depends_on: [implement]
    with: {spec.md: design.md}
  - id: publish
    type: command
    depends_on: [check]
    requires: [check/risk.md]
    run: cat "$HARO_ARTIFACTS/check/risk.md"
```

Here `reviews` declares `spec.md` in `inputs` and `risk.md` in `outputs`. Every input that crosses into a child needs an explicit `with` mapping, even when both names match. The source can be an artifact made by a dependency, an output of an earlier child, or an input of the parent. A mandatory input anywhere below makes the input it receives from the parent mandatory there too. A missing optional input reaches the child as absent. Steps that depend on `check` wait for all of its steps and can use the outputs it declares.

Run a child step by its full name, such as `check.risk`. If you name the node `check` in a step command, Haro lists its steps and asks you to name one. Each inclusion has its own artifact folder, such as `.haro/artifacts/check/` or `.haro/artifacts/release/security/`. Haro tells agents where the files are and gives commands the absolute folder in `HARO_ARTIFACTS`, which points into the copy for a read-only step. Commands in the main workflow receive the absolute `.haro/artifacts/` folder. A command can override this value in `env`. The child can still run on its own if it has no mandatory inputs.

Read-only children can run side by side within `max_parallel`. A child that changes code ordinarily runs as a unit relative to other children, groups and ordinary steps that change code. Haro follows `depends_on` first and uses file order among the nodes it can place. `haro workflows describe` shows the resulting order and joins the orchestrator instructions of included workflows. Reopening follows `depends_on`, and a later step awaiting close can be closed or repeated before the reopened work runs.

Set `parallel: true` on each of two or more included workflows whose steps can overlap. Each writing agent works in a detached worktree. Haro joins its changes only after the earlier included workflows finish. A read-only step without unfinished dependencies can start on the current branch tip. Commands that change code and consolidation steps wait for their child's turn, including inside ordered and parallel lists. Reopening an earlier child makes those later steps wait again. Within each child, a step that depends on a writer starts after that writer joins. Lists and nested includes keep their own ordering rules.

A child can contain a group. Its `for_each` list can come from a step in the child or through an input mapped with `with`, including across several levels. If the group is `task`, its step `implement` for item `t1` runs as `check.implement@t1` and writes `note.md` to `.haro/artifacts/check/task/t1/note.md`.

A child can include other workflows. Haro rejects cycles, expansions with more than 200 steps, and included step names longer than 80 characters. The name limit also applies to steps inside groups before adding the item suffix. A group cannot include a workflow.

### Repeating steps for each item of a list

A group repeats its steps for each item of a list that an earlier step produces, for example to implement and test the tasks of a specification one by one:

```yaml
  - id: specify
    type: agent
    agents: [{harness: claude}]
    instructions: steps/specify.md
    produces: [spec.md, tasks.json]
  - id: task
    depends_on: [specify]
    for_each: tasks.json
    steps:
      - id: implement
        type: agent
        agents: [{harness: claude}]
        instructions: steps/implement.md
        requires: [spec.md]
      - {id: test, type: command, depends_on: [implement], run: npm test}
  - id: verify
    type: agent
    depends_on: [task]
    agents: [{harness: opencode}]
    instructions: steps/verify.md
    requires: [spec.md]
```

The list is JSON, with 1 to 50 items and exactly these fields, all required. Haro explains the format to the agent that writes it, and does not accept another one:

```json
{"items": [{"id": "t1", "title": "Store the list", "details": "What to do and what it must satisfy."}]}
```

- When the step that makes the list is closed, Haro creates the steps of each item, such as `implement@t1` and `test@t1`. They are ordinary steps: each one is run, closed, repeated, reopened or skipped on its own, and its changes are committed when it is closed. An item that is corrected later has another commit.
- Items go one after another, in the order of the list: an item starts when the earlier ones are closed or skipped. Reopening an item does not reopen the others.
- Each agent receives the details of its item, and the title and state of the others. Commands have the id in `HARO_ITEM`.
- What a repeated step produces is kept for each item: `notes.md` is `.haro/artifacts/task/t1/notes.md`. Only the steps of the same item can require it.
- A group has only `id`, `depends_on`, `for_each` and `steps`. Its steps depend only on each other, and other steps depend on the group.
- If the list is made again, Haro compares the items by `id`. New and changed ones are pending, removed ones are skipped, and an identical one keeps its closed steps closed. The commits of a removed item stay in the branch.
- In a list made again, an item that stays as it was can have only its `id`: `{"id": "t1"}`. Haro takes its title and details from the last closed list, and completes the file when the step is closed. An `id` alone that is not in that list is an error.

The included `complete` workflow explores the project, asks the user to approve a specification, implements each task, verifies the result, runs up to four targeted reviews, and corrects and checks any defects. Its [workflow definition](internal/project/template/workflows/complete/workflow.yaml) includes two commented command steps. Enable them with your project's test command to run tests after each task and after the correction. Verification, reviews and the final check use `read_only: true`.

Haro v0.1.0 rejects a workflow with a group.

### Steps that work in a copy

An agent or command step can add `read_only: true`, also inside a group, to work in a copy of the last commit of the execution's branch, manual commits included, instead of the execution's folder:

```yaml
  - id: review
    type: agent
    read_only: true
    depends_on: [test]
    agents: [{harness: opencode}]
    instructions: steps/review.md
    produces: [review.md]
```

The copy is `<worktrees>/<project>/<execution>.<step>`, on no branch. `worktree.copy` and `worktree.setup` run in it, and it receives only the artifacts listed in `requires` or `uses`. Haro commits nothing from it: its declared artifacts and result leave the copy, and other changes are listed in `discarded_changes` and saved as `changes.patch` in the step's evidence. Closing or skipping removes the copy. A folder declared or approved with `write` outside the project still works.

Each run takes the start commit when the step starts: the tip of the branch, so a commit made by hand in the execution's worktree is in the copy and in the diff the agent receives, and repeating the step after one makes a new copy. The uncommitted changes of the execution's folder are never in the copy: every attempt of the step says so in `warning`, with what to do about them, and the warning is calculated again at each start. It also says so, and the copy stays on the last commit Haro recorded, when a recorded commit is no longer in the history of the branch. `worktree.ignore` files do not cause a warning.

The copy is kept while the step can continue or repeat, including after an approval. Reopening starts a new copy on the current commit with the previous produced files restored. If the patch cannot be saved, or the copy holds a git repository with local work, Haro keeps the copy with a warning. `status` marks the step with `read_only: true`; `--message`, `--accept-changes`, `unexpected_files` and branch checks do not apply to it.

Several read-only steps can run at the same time. Start each with `--detach` and wait for them with `haro step wait <execution> <step>...`, which returns as soon as one of them stops. The `max_parallel` limit defaults to 2. A start over the limit answers `too_many_running`. Writing steps outside parallel groups and parallel included workflows run alone. Reopening a step that a running step depends on answers `steps_running`. `haro steps next` shows the steps to close, the decisions, and as many starts as there are free places. `haro cancel` and `haro step cancel` stop the corresponding steps. Haro v0.2.0 rejects `read_only` and `max_parallel`.

When `haro steps next` offers at least two read-only starts, its `note` says to start them together and gives the wait command. When a read-only step closes and discards changes, its `warning` names the files and gives the patch path. For detached commands, `haro step wait` gives the warnings of every named command that has ended. `haro report` repeats the warning of each step. The step still completes. Apply and commit the patch on the execution branch if the changes belong there. To let the step commit future changes, remove `read_only` and start a new execution. Ignore the warning for incidental files left by tests or builds.

### Seeing which steps can run together

`haro workflows describe` shows `at_the_same_time` when steps can overlap or run alone despite having no dependency between them. It shows `max_parallel`, possible partners in `steps`, and exclusive steps in `alone`. Pairs follow dependencies and the normal `after` order. They use full names for included steps. For parallel groups, `items` lists the steps that can start across items.

A repeated group can set `parallel: true` alongside `for_each`. Writing agents then work in separate detached worktrees and can start before their item's turn. An item can declare `"after": ["t1"]` to wait for the listed earlier items. Only one writing step for an item runs at a time. Closures join the work in list order, and commands wait for their turn so they check the code already joined. `status` and `report` show a part's worktree, uncommitted files, and any join conflicts.

Git submodules require serial writing, so remove `parallel: true` if the starting commit contains a submodule or the work adds or updates one.

When closing reports `join_conflict`, Git leaves the conflict in the writer's folder and Haro saves its original work as `changes.patch`. Run `consolidate@<item>` in turn with `--detach`. It works in that folder, sees the conflicting parts' results, feedback and diffs, and uses the writer's agents by default. A group can set `consolidate: {agents: [...], instructions: steps/consolidate.md}` and supply either field on its own. `consolidate: ask` starts with zero attempts. The generated step is skipped when Git joins the work without conflict.

If both sides created a conflicting file that was absent when the part started, `join_conflict` reports it and gives the suggested `worktree.ignore` entries in `error.details.ignore_entries`. The suggestion is the exact path, or the top-level hidden folder if that folder was also absent. Use it for files a tool writes wherever an agent starts. Haro reads the updated `.haro/config.yaml` on the next command, including during an open execution. Finish consolidation to clear the conflict. Only if a tool wrote the file, you can instead commit its removal on the execution branch while the execution worktree is free, then close the writer again. If the consolidator has already worked, close it as usual. If the ignored file remains tracked after consolidation, later parts that generate it can stop with `unclosed_changes`. Removing the tracked tool-generated file lets those parts join without consolidation.

A parallel included workflow named `build` uses `build.consolidate` for its own writers. Its items and parallel nested includes have their own consolidation steps. Set `consolidate` on the include to configure the steps generated for that include. The instruction path is relative to the workflow containing the include. Doctor checks the configured agents under that workflow. The default budget is two attempts per consolidation step, shared across the writers it serves. An optional writer without an open conflict can be skipped individually only when another writer of that child is closed. Another writer's consolidation attempt stays available.

Set `consolidate: author` on a parallel group or include to continue the session that wrote the conflicting part, in the same worktree, with its recorded harness, model and effort. If the session fails to continue, Haro tries a new session with the same agent before trying the writer's other agents. Haro also starts a new session if no session was recorded, the author's CLI is unavailable, a different agent was chosen, or the worktree was recreated. A repair after a failed check starts a new session with the writer's agent in the repair folder. The attempt's `warning` explains why a new session started. An approval pause continues with the approval instructions.

Review `consolidation.other_files` for changes outside both parts and `consolidation.one_side` for conflicting files that match just one side. Completing the consolidator checks for remaining marks and closes both steps with one writer commit. The branch advances when that solution is accepted. If a later check fails, reopen the consolidator with `--cascade` and the check's output as feedback. It repairs the joined work in its own folder.

Skipping a repair saves its uncommitted changes as a patch and keeps the earlier join. If the repair itself conflicts, the user can resolve it in the repair folder and close it with `--accept-changes`, or grant another attempt when the budget is used. Feedback supplied when reopening an open consolidation conflict reaches the next attempt.

An open conflict takes priority over an item’s repair. When the conflict closes, Haro resumes any repair whose writer close is still current, with its original feedback. Remaking the list with the same item keeps that repair and any open attempt. Rewriting the part the repair was requested for discards the request and lists discarded consolidation work in the cascade. With no conflict or repair, the consolidator is completed if it solved any current writer close, skipped if all writers are closed, and pending otherwise. If a branch move makes an untouched conflict eligible for a retry, `next` offers to complete the writer again.

Closing a writer over the unchanged draft of a failed attempt reports `agent_draft`. Only unaccepted edits report `changed_by_hand`. An accepted solution that includes both the agent’s changes and the user’s edits reports `joined: by_hand` with `joined_by` naming the agent step. When the branch advances and Git finds another conflict, retained contributions keep their attribution in the eventual join. Shared `refs/haro/` protect snapshots from Git garbage collection until the part closes or its folder is cleaned. Status warns if a snapshot is missing.

The default budget is two attempts per item for the execution, including repairs. Once used, `haro step allow <id> <consolidator>` grants exactly one more. The user may also resolve the conflict in the writer's folder and close the writer with `--accept-changes`, reopen the writer, or skip the conflicting part if the item has no commit on the branch. If files change while the consolidator is stopped, accepting those edits requires `--accept-changes`. Reopening the writer keeps the consolidation budget and saves its unjoined work as a patch.

In `report`, `joined` can be `by_git`, `consolidated`, `by_hand`, `written_again`, or `left_out`. `joined_by` names the consolidating step, whose attempts and cost also appear in `usage` and `stats`. `workflows describe` and `doctor` warn about parallel writers with no dependent command or read-only check in or after the group. These executions require state version 11.

Closing, skipping, or replacing a part lists its ignored files and links in `not_in_branch` and gives the location of small files saved in the attempt evidence. Haro saves produced files from skipped or replaced attempts. If a conflicting part is skipped or replaced after the user edits it, the warning gives the paths to the user's and agent's patches. Haro publishes complete patches even on file systems without hard links, reuses a saved patch with identical content, and gives different content a numbered filename. Nested repositories under `worktree.ignore` or `.haro/artifacts` stay outside the join, including staged ones. If a hook stages such a repository and it reaches the attempted commit, Haro names the repository and stops the join. Haro keeps the part's worktree and reports its location if evidence cannot be saved, a file from `worktree.copy` was edited, or a nested repository has local work.

A join stops before touching a part if it would overwrite untracked files there. If a commit hook edits the joined code and refuses the commit or leaves changes uncommitted, Haro tries once more with those edits. A successful join adds at most one commit. If the join fails or is interrupted, Haro restores the part to its pre-join work and reports the path to any hook changes saved as a patch. An interrupted join that needs attention warns in `status` and leaves other steps and execution cancellation available.

This workflow has two roots, a join and two ends. The nodes are agents, commands and an included workflow.

```yaml
version: 1
steps:
  - {id: explore, type: agent, read_only: true, agents: [{harness: claude}], instructions: steps/explore.md, produces: [notes.md]}
  - {id: audit, type: command, read_only: true, run: npm audit}
  - {id: implement, type: agent, depends_on: [explore, audit], agents: [{harness: claude}], instructions: steps/implement.md}
  - {id: check, type: workflow, workflow: reviews, depends_on: [implement], with: {spec.md: notes.md}}
  - {id: docs, type: agent, depends_on: [implement], agents: [{harness: claude}], instructions: steps/docs.md}
  - {id: summary, type: command, read_only: true, depends_on: [check], requires: [check/risk.md], run: 'cat "$HARO_ARTIFACTS/check/risk.md"'}
```

```text
explore (agent) ---+                    +--> check (workflow) --> summary (command)
                   +--> implement ------+
audit (command) ---+      (agent)       +--> docs (agent)
```

The `reviews` workflow declares `spec.md` as an input and `risk.md` as an output. Its read-only steps `risk` and `tests` can overlap as `check.risk` and `check.tests`. The other pair is `explore` and `audit`. The `docs` step runs alone because it changes code. The `parallel` setting applies to repeated groups and included workflows. Haro uses `read_only` when declared for a step and discards changes made in its copy.

### How many run at once

```yaml
max_parallel: 2
```

This is how many read-only steps and writing agents of parallel groups or parallel included workflows one execution can run at the same time, including preparation. Commands inside those groups and workflows are exempt. It is a whole number from 1, and 2 by default. An agent CLI takes from 0.6 to 1.2 GB, so two take from 1.2 to 2.4 GB. Over the limit, `step run` answers `too_many_running` with the running steps and starts nothing. `haro steps next` offers the others when a place is free. Each execution has its own limit.

### Cost, tokens and time

`haro usage <execution>` shows what an execution used, per step and per model, and the total. It counts every attempt, also the failed, cancelled and repeated ones. If the workflow repeats steps, `items` adds the steps of each item, which are also in `steps`. To have your agent tell you as the work advances, add this to `.haro/config.yaml`:

```yaml
show_usage: true
```

The answer to the command that ends a step then has a `usage` field, with that step (`step`, or `steps` when a whole execution is cancelled) and the total so far. Haro v0.1.0 does not know this setting and rejects the configuration, so everyone who uses the project needs a later version.

- `cost_usd` is the known total: the cost the agent CLI reports plus, with Antigravity and Codex, an estimate at list price. Whenever an estimate contributes, `estimated_cost_usd` sits beside it with the estimated part, also in totals that mix both kinds; the rest of `cost_usd` was reported by the CLIs. With a subscription or the free quota, the reported or list cost may not be what you pay.
- A figure that is absent was not reported or could not be estimated, which is not the same as `0`. `incomplete` counts the attempts whose figure is unknown or may be larger, for example because they were stopped halfway: the figure shown is then a minimum. Executions from v0.1.0 have no tokens.
- When a step is cancelled, reaches its time limit or you interrupt Haro, Claude Code and Antigravity CLI have up to 3 seconds to say what they used, and then they are stopped; on Windows they are stopped at once. The answer that was under way may not be in the figure. If Haro itself is killed, or the computer goes off, Haro counts what the agent CLI had printed: with OpenCode, the cost and tokens of each finished turn; with Claude Code, only the tokens it read, because it says the cost at the end; with Antigravity, the tokens of each response it printed. With Antigravity, the estimate is calculated with the prices in effect when the attempt ends or when its usage is recovered; if the project changes a price after Haro dies and before the next command recovers it, that recovered attempt uses the later price.
- Codex CLI reports tokens but no cost, so Haro estimates it from the [list prices below](#codex-list-prices). It reports them only when its turn ends, so the usage of an attempt that was cancelled, reached its time limit or was interrupted is unknown. After an approval it reports what the whole session used; Haro subtracts what the earlier attempts recorded. An attempt that used more than 272,000 input tokens has its cost marked as incomplete, because one request that large costs more and only the total is known. Attempts that start a subagent are marked as incomplete.
- Antigravity CLI reports tokens but no cost, so Haro estimates its cost from its tokens and the list prices below. It reports the input, output and cache-read tokens of each run and no cache-write tokens: when its total is input plus output, Haro records cache write as 0, so a finished step's tokens are complete; a stopped attempt may still be incomplete. An estimate is stored with its attempt and never recalculated: changing a price later or upgrading Haro does not alter past executions, and attempts recorded before Haro estimated this cost stay unknown.
- `duration_seconds` adds the time that each attempt ran. Attempts running at the same time each count toward this sum. Models that take part in the same attempt each have its whole time, so do not add their durations.
- The execution's `started_at` records when Haro created it. Its `ended_at` records the last step close or skip when completed, or the cancellation when cancelled. `elapsed_seconds` measures that span, or the span to now while open. Resuming or reopening preserves the original start and includes the gap.
- `active_seconds` counts time with at least one attempt running, counting overlaps once. `idle_seconds` is the rest of the elapsed time. Haro gives no reason for idle time. The figures are rounded to milliseconds and active plus idle equals elapsed. If Haro lost the end of an attempt when its process died, `incomplete.duration` counts it and elapsed remains known. Active is then a minimum and idle a maximum.
- A step's `started_at` records its first attempt, including retries and reopens. Its `ended_at` records its latest close or skip after its last attempt. Its `elapsed_seconds` uses that end, or the execution's time limit while the step is open. Commands, generated list steps and consolidations use these same rules. A step that never ran has no timing fields. A step settled without its own close or skip after its last attempt has only `started_at`. If a completed or cancelled execution has lost its closing event, only its start time is known.
- In `steps[].models[]`, `effort` is the requested effort when present. The same model at different efforts has separate rows within a step.
- The answer that finishes an execution includes `time` in the execution state with elapsed, active and idle seconds, plus `incomplete.duration` when an attempt's end was lost. This is available regardless of `show_usage`. Use `haro usage` for the per-step details.
- `input` does not include the tokens read from or written to the cache. `reasoning` appears only when the CLI reports it apart from `output`.
- OpenCode does not say which model answered, so its entries have the one you asked for (`requested_model`). What its subagents use may not be in the figures, so attempts that start one are marked as incomplete.

### Silent agents

Haro measures silence from the start of each agent CLI or its last sign of life, using the time Haro received the event. After 10 minutes, `status` and `step wait` show `silent` for that step. It contains `since`, a `message`, and `stops_at` if Haro can stop the agent for silence. When the CLI reports a running tool, the notice names it in `tool` and omits `stops_at`. The next sign of life clears the notice. `step wait` keeps its usual wait limit.

After 20 minutes of silence, Haro stops the agent and tries the next one on the same files. The attempt records reason `no_activity`, and `step run` and `step wait` identify it and any replacement in a `no_activity` list. If no agent is left, the step fails. The stopped session is recorded and a replacement starts fresh. Parallel attempts each have their own watch.

Provider retry events recognized by Haro do not reset the silence timer. The step's `timeout_seconds` still applies to busy agents and running tools. OpenCode reports commands and subagents only when they end, so they can be stopped for silence. Command steps are governed by their total timeout.

Set `stop_silent_after_seconds` in `.haro/config.yaml` to change the 1200-second limit. The notice appears halfway to that limit. Set it to `0` for a notice after 10 minutes with no automatic stop. The default applies to new attempts of existing executions, without changing workflows or stored state. Haro v0.8.0 rejects the optional setting if it is present.

### Account quota

`haro quota` checks all supported agent CLIs in parallel for up to ten seconds without making an agent request. In the JSON response, `used_percent` is the percentage used, from 0 to 100, and `resets_at` is the reset time when reported. `obtained_at` and `age_seconds` tell you how recent the figure is. An unknown or expired window has a reason and a message in place of the percentage. The command succeeds even when figures are unavailable.

- Claude Code uses the latest quota event found in the recent attempt logs for each account in this project. The figure cannot reflect subsequent use elsewhere. A CLI session without a plan quota may leave the figures unknown.
- Codex CLI reads account rate limits from its app-server. API-key usage without a plan quota may leave the figures unknown.
- Antigravity CLI 1.6.5 or later reads account usage and converts the fraction remaining to the percentage used.
- OpenCode offers figures for the OpenCode Go plan. Save the key on one line in `$XDG_CONFIG_HOME/haro/opencode-go.key` when `XDG_CONFIG_HOME` is absolute, or in `~/.config/haro/opencode-go.key` otherwise. A nonempty `HARO_KEY_OPENCODE_GO` in Haro's environment takes precedence. Haro trims surrounding whitespace. Restrict the file to your user with `chmod 600`. Haro checks the target of a symbolic link and refuses files readable by group or others on Unix. Any program running as your user can read the file, including an agent with `commands.allow: all`. Haro uses the key only in the HTTPS request to `opencode.ai` and leaves it out of agent and command environments, execution records, and answers.

With `show_usage: true`, `usage.quota` in the response when an agent step ends includes the CLIs and accounts used by its attempts. Codex and OpenCode Go checks take up to two seconds. Antigravity checks take several seconds, so the summary points to `haro quota`. An OpenCode step checks quota only if an attempt requested an `opencode-go/` model or no model at all. The figures are informational. Recorded Claude Code quota failures can change which approved account runs. Quota, usage and reports give the `account` alias for an additional account.

`step run` and `step wait` include `quota_used_up` when a CLI ended an attempt with a recognized quota error. The answer lists the agents that ran out, their CLI messages, known reset times, and the attempts that took over. Detached runs expose the same details through `step wait`. Fallback continues automatically. If every agent tried ran out and the step fails, `earliest_reset` is the earliest known reset.

Codex reports quota exhaustion when the terminal error begins with “You've hit your usage limit”. Across all CLIs, errors that direct the user to billing follow ordinary failure handling. Codex can take up to two seconds to corroborate its printed local hour with an account reset. Claude Code uses the last rejected rate limit event of the attempt when available. OpenCode and Antigravity use a complete duration in the failure message and add one unit of its smallest part to allow for rounding. A missing `resets_at` means the reset is unknown.

`still_without_quota` appears beside `next` for offered runs that would start with agents whose quotas ran out in this execution. It follows the order of the offered command. Haro skips unavailable CLIs, resolves the consolidation policy where applicable, and puts an agent with a resumable approval session first. It chooses accounts as a run does, without checking their sign-in. The notice identifies the harness, requested model, affected steps, time of the failure, and known reset. The entry stops appearing after the known reset, when the affected run is no longer offered, or when a later attempt started after the failure and its CLI exited on its own without running out of quota. That exit clears the notice even if Haro rejects the result. Preparation failures, timeouts, cancellations, interruptions, and quota exhaustion reported alongside a permission denial leave the notice in place. With an unknown reset, use `ran_out_at` to judge the age of the notice. The field is informational and never blocks a run.

#### Model performance

`haro stats [--workflow <name>]` describes how each model performed in the stored executions, to help you choose the model for each step. It only reads the stored state: it changes no execution, runs no agent, and includes unfinished, failed, cancelled and earlier-version executions. `--workflow` filters by the stored workflow name.

The answer is grouped by workflow and by step with its item suffix removed (`implement@t1` and `implement@t2` are `implement`). Different workflows stay separate, and models are only shown together within the same step. Steps are alphabetical, and models by harness, model id and effort. There is no score, ranking or recommendation: the models did not do the same tasks, so the figures describe stored work and do not prove that one is better.

- A model is identified by `harness`, `model` or `requested_model` (never both, and neither for the CLI's unnamed default), and `effort` when requested. When the CLI reports which model answered, that model is used; a single reported model wins even if another was requested. When the CLI does not say, the requested model is kept. Subagent tokens and cost stay on the attempt's row, not split into another row.
- `attempts` counts every attempt of the model in the step. `ended` counts them by stored outcome: the attempt reason when it has one, otherwise its status. Only the outcomes that appeared are listed. `reported_failure` is its own outcome, not a failure of the model.
- A round is one piece of work of a step: it starts when the step can start and closes when the step is completed. `rounds` counts closed rounds as `first_try` (closed by the first attempt of that model in the round), `after_repeats` (closed by a later attempt of that model, for example after a repeat before accepting it) or `redone` (a closed round whose step was later reopened because of a verdict against it). A reset of a closed step is not rework; only a dependent step whose last attempt failed with `reported_failure` or `command_failed` causes rework. `corrections` counts rounds that ended with `reported_failure` and led to reopening a step they depend on: finding a defect is work too. A repeat on `awaiting_close` may be wrong work or a changed request, and the stored data cannot tell them apart, so it is `after_repeats`, without blame.
- `usage` follows `haro usage` and sums the attempts that count: all attempts of a step that was closed at least once, was skipped, or made a correction. `per_work` divides cost, time and each reported token kind by `first_try + after_repeats + corrections`, so attempts that did not serve, including redone ones, raise the cost per accepted work. When that divisor is zero there is no average, but `usage` still shows the total. Attempts of a step that was never closed, skipped or corrected are left out of `usage` and `per_work` and counted in `open`; use `haro usage <execution>` for that work.
- Unknown figures are omitted, never zero. `estimated_cost_usd` stays apart from `cost_usd` as in `haro usage`. `incomplete` is copied into `per_work`, so an average that includes an unknown attempt is a minimum.

What `haro stats` cannot tell: defects found after merging, or whether a verifier let a defect pass or reported a false one (results are accounts, not proof); corrections made by hand in the worktree; why a repeat on `awaiting_close` happened; the cause of an `agent_failed` (confirmed quota failures are available in step answers and reports); whether `permission_denied` comes from the project's configuration; why a step was reopened when the failed dependent was undeclared, reset, retried or skipped before the reopen, passed with findings, or the reopened step had no failed dependent itself; subagent work split by submodel; time spent waiting for approval; work reverted outside Haro; and cost or time of open work. Earlier versions that lack stored fields are not backfilled.

#### Comparing models on the same step

`haro compare <execution> <step> --agent "<cli> [model] [effort]"... [--judge "<cli> [model] [effort]"]` prepares a comparison of one agent step that already ran, from the start of its first attempt.

- It rebuilds the task, instructions, skills, input artifacts and feedback of that first attempt. For an included step, candidates and judges receive mapped inputs under the names the child uses, and any optional input that was absent stays absent. The start commit is where that attempt worked: the commit its copy started at for a read-only step, which can be one made by hand, or the last commit closed before it. The original result does not compete. If the start commit is gone, Haro answers `start_unknown` and creates nothing.
- Two to five candidates are required and the same one cannot be given twice. Command steps, steps repeated for a list and steps that declare a folder to write in are refused.
- Creating it runs no agent. The answer has the execution id, start commit, checks, `not_checked`, `agents_to_run` (candidates plus the two judge runs when a judge is named), and a warning that agents may have tools of your own setup that remember other work, such as a memory server over MCP: a candidate could copy the accepted solution or leave notes for the next one. Turn those tools off before running, or check `other_tools` in the report afterwards.
- It is stored as an execution named `compare:<workflow>`, with no branch and no main worktree. Steps are `<step>@<letter>` for each candidate, `<check>@<letter>` for each command step that depends only on the compared step, and `judge@1` and `judge@2` when a judge is named. Every step is read-only.
- Each candidate has its own small repository with only the start commit (no later history and no remote), runs only its chosen model, and is not told that it is compared. A quota error fails it without trying another model. Its changes stay in `changes.patch` in the evidence and never reach a branch.

Drive a comparison with the usual `step run --detach`, `step wait`, `step complete`, `step skip`, `step cancel` and `cancel`.

- Closing a candidate means it finished. Each check runs in a new copy with the candidate's patch applied before `worktree.setup`. If it changed no files, checks end with `no_changes`; a step without checks normally completes.
- A failed candidate or check can be repeated in a clean copy without the earlier attempt; after an approval it continues in the same copy and session. `--feedback`, `step reopen` and another model are refused for a candidate, and a finished candidate cannot be repeated.
- Skipping a candidate skips its checks; skipping a failed check leaves that candidate out. With fewer than two results left, Haro skips the pending or failed judge steps with reason `fewer than two results left`.
- Approving a folder to write outside a copy is refused: approve it to read or continue without it. Candidates, checks and judges count towards `max_parallel`. Setup or checks that need older commits or tags fail for all.

**The judge.** An optional `--judge` names another agent, parsed like `--agent`.

- It cannot be a candidate: Haro refuses a model id after the last `/` equal to a candidate's (ignoring case and CLI), or a shared CLI when either names no model. Aliases are invisible then, so propose a judge from another provider.
- It runs twice, as `judge@1` and `judge@2`, with the results in reverse order, because the order can change its preference. Letters are assigned at random only when there is a judge.
- It reads its own copy: the request, inputs, starting code, and every result complete under `.haro/artifacts/comparison/<letter>/`. For a code step that is `changes.patch` and produced files under `files/`; for a read-only step it is `report.json` and produced files under `files/` (no patch). It never gets candidates' summaries for code, costs, CLI names, models or left-out results.
- It is told to judge the work itself against the code rather than its documents, to look for defects with file and concrete case first, and that a tie is a good answer. Big files stay in the copy, not the prompt.
- A review that reports `fail` counts as finished when a judge is present; without one it stays `reported_failure`.
- On a quota error, `haro step run <id> judge@1 --harness H --model M [--effort E]` accepts another model that is not a candidate, and the report says who gave each answer.

The judge writes `comparison/verdict.json` with `results` (each letter once, with `asked`, `correct`, `complete` and `simple`, each a `grade` of `good`, `partial` or `bad` and a `why`, plus `defects` with `file` and `case`), `best` (a list) and `why`. Haro fails the judge with `invalid_verdict` on a missing, unreadable, oversized or non-object answer, a repeated key, a missing or unknown letter, a blank grade/why/file/case, or a missing/empty/repeated/unknown `best`; repeat or skip it. A valid verdict counts even if the judge reports `fail`; `fail` without one is `reported_failure`. A finished judge cannot be repeated, and a skipped judge gives no opinion. Skipping a candidate or check is refused while a judge is running, awaiting close or completed.

`haro report <execution>` has a `comparison` part where every candidate is a result, also when left out.

- Each result has `harness`, `model` or `requested_model`, `effort` when requested, checks, `left_out` with the skip reason, the `haro usage` figures, the patch path when there is one, and `other_tools`. A failed run keeps its attempts and usage; a failed check later skipped still shows `failed`.
- With a judge, `opinion` is apart from the facts and `about` says Haro did not check it. Each answer has its step, status, identity, usage, order, `best`, `why` and `other_tools`. `outcome` is `agreement`, `tie`, `disagreement`, `one_answer`, `no_answer` or `pending`, all normal results. `best_in_both` appears only with two answers and is empty on disagreement.
- `opinion.results` lists each result by letter with both answers' grades, reasons and defects, as opinions to check in the code. Warnings say when a result adds a candidate's CLI or model name (in added patch lines, produced files or `report.json`; unchanged lines do not count), when the judge answered with a candidate's model, or when a closed verdict cannot be read.
- `other_tools` comes from the saved transcripts: `used` with names and `may_be_more` if an attempt is not fully known, `none` only when every attempt is fully known, otherwise `unknown` (never shown as `none`). An attempt whose CLI never started does not count; without any attempt the field is absent. It only sees tool names, not memory read by a shell command, a file, or hooks and instructions. Haro does not block these tools or change your CLI configuration.

To turn off OpenCode MCP servers for this project without touching your own configuration, set it in `.haro/config.yaml`; Haro adds its own rules and the change affects every command until you change it back:

```yaml
harnesses:
  opencode:
    env:
      OPENCODE_CONFIG_CONTENT: '{"mcp":{"<server>":{"enabled":false}}}'
```

With Claude Code, MCP tools are denied under `dontAsk` unless `harnesses.claude.allow` or your own Claude settings allow them; do not allow them, and `optional: ["mcp__*"]` stops a denial from stopping the step. Antigravity CLI isolation was not verified.

`haro stats` leaves comparisons out, because its figures describe real work. The state is version 9 without new columns; v0.3.0 cannot open a project after this version opens it.

What a comparison cannot tell: which model is better in general (it is one task); that a passing check means the work is correct (checks see only what they test, and the judge can be wrong); that the judge did not guess the author by style or by knowing its own family; that a candidate did not see the original solution elsewhere on the machine, or through personal memory tools, which `other_tools` only shows when they appear as tools in the transcript; the exact original conditions (uncommitted files, ignored files, configuration and CLI versions were not stored); or that a judge disagreed consistently, since two orders are a sample.

#### Antigravity list prices

Haro includes this table, in USD per million tokens, standard tier, global, checked on 2026-12-28. Sources: [AI Studio](https://aistudio.google.com/docs/pricing) and [Gemini Enterprise Agent Platform](https://cloud.google.com/gemini-enterprise-agent-platform/generative-ai/pricing), and [Claude](https://platform.claude.com/docs/en/about-claude/pricing) for the Claude models. Effort endings (`-low`, `-medium`, `-high`, `-xhigh`, `-max`) do not change the price. The three flash models use their prices from 2027-01-01; until then their price is half of the table. `input_tokens` does not include cached input, and `output_tokens` includes thinking.

| Model | Input | Output | Cached input |
|---|---|---|---|
| `gemini-helium`, `gemini-4-hydrogen` | 1.50 | 7.50 | 0.075 |
| `gemini-4-neon` | 3.00 | 15.00 | 0.15 |
| `gemini-4-carbon`, `gemini-4-argon` | 4.00 | 20.00 | 0.20 |
| `claude-opus-5-5` | 4.00 | 20.00 | 0.20 |
| `claude-sonnet-5-5` | 2.00 | 10.00 | 0.10 |
| `gemini-3.8-flash`, `gemini-3.7-flash`, `gemini-3.6-flash` | 1.50 | 7.50 | 0.15 |

`gemini-3.1-pro-preview` and `gemini-pro-orchestrator` have no price, so their cost stays unknown: a request over 200,000 tokens to the first costs more and Haro only has the total of the attempt, and the second mixes models. The calculation was compared with real use only for `gemini-helium` (two runs). How Antigravity reports tokens and model ids for models that need a paid plan was not tried. With the free quota you pay nothing: the figure is what the work would cost at list price. From 2027-01-12, Google charges cache writes for Gemini models, including `gemini-helium`, at 1.25 times the input price; Claude models charge them already. Antigravity CLI does not report those tokens, so the estimate can then be lower than the real cost.

A project can add a model or change a price in `.haro/config.yaml`, without waiting for a new version of Haro:

```yaml
prices:
  gemini-helium:
    input: 1.50
    output: 7.50
    cache_read: 0.075
  my-new-model:
    input: 2.00
    output: 8.00
    cache_read: 0.20
```

Each entry needs `input`, `output` and `cache_read`, and can add `cache_write`, without which tokens written to the cache cost as input; none can be negative. An exact model id wins over its base id (the id without the effort ending), and the project's entries win over Haro's table. A model without a known price has no cost: it stays unknown, never `0`. Haro v0.3.0 does not know this setting and rejects the configuration, so everyone who uses the project needs a later version; a project without `prices` keeps the same configuration. A version without Codex support rejects `cache_write` and `harnesses.codex`.

#### Codex list prices

Standard tier, in USD per million tokens, checked on 2026-12-29 in [OpenAI's pricing](https://developers.openai.com/api/docs/pricing). Model names are compared whole. With a ChatGPT plan nothing is paid for each token: the figure is what the work would cost at list price. It was not compared with real use.

| Model | Input | Cached input | Cache write | Output |
|---|---|---|---|---|
| `gpt-5.6-sol` | 5.00 | 0.50 | 6.25 | 30.00 |
| `gpt-5.6-terra` | 2.00 | 0.20 | 2.50 | 12.00 |
| `gpt-5.6-luna` | 0.20 | 0.02 | 0.25 | 1.20 |
| `gpt-5.5` | 5.00 | 0.50 | - | 30.00 |
| `gpt-5.4` | 2.50 | 0.25 | - | 15.00 |
| `gpt-5.4-mini` | 0.75 | 0.075 | - | 4.50 |
| `gpt-6.3-astra`, `gpt-6.2-astra` | 8.00 | 0.40 | 10.00 | 40.00 |
| `gpt-6-astra` | 10.00 | 1.00 | 12.50 | 50.00 |
| `gpt-6.2-sol`, `gpt-6.1-sol` | 2.00 | 0.10 | 2.50 | 10.00 |
| `gpt-6-sol` | 2.00 | 0.20 | 2.50 | 10.00 |
| `gpt-6.1-terra` | 1.00 | 0.05 | 1.25 | 5.00 |
| `gpt-6-luna` | 0.10 | 0.01 | 0.125 | 0.50 |

A request of more than 272,000 input tokens costs twice the input and 1.5 times the output in all of them but `gpt-5.4-mini`; Haro uses the standard price and marks such an attempt as incomplete.

### Codex CLI

Haro runs `codex exec --json` with the prompt on standard input, the `workspace-write` sandbox without network, the `on-request` approval policy and `approvals_reviewer="user"`, without which a reviewer of Codex can approve a command by itself. It never passes `--dangerously-bypass-approvals-and-sandbox`, `--dangerously-bypass-hook-trust` or `danger-full-access`, and never reads `~/.codex`. Codex itself reads the project's `AGENTS.md`, your `~/.codex/config.toml`, your MCP servers and your hooks. Observed with Codex 0.180.0, a mock model and, with a ChatGPT account, `gpt-6.2-sol` and `gpt-6-luna`: the whole flow, approvals and an interruption. Windows and macOS have not been tried.

**Haro's hooks.** Codex has no rules that Haro could write for one run, so Haro gives it, for that run, two hooks (`PreToolUse` and `PermissionRequest`) that decide on each command and patch. Codex skips without notice a hook that the user has not reviewed, so **Haro vouches for its own two hooks**, for that run only, with the hash that `codex app-server` gives for each. If that cannot be done, or the version is older than 0.180.0, Codex is not started: the attempt fails with `agent_failed` and the next declared agent is tried. A hook that fails blocks the tool. If Codex says that it ran more commands or edits than the hook let pass, Haro stops it; this second barrier can only act once a command has begun. Typing into a command that is still running (`write_stdin`) runs no hook, so a shell without `-c` or a script is asked about.

**What can run.**

- Files are edited with `apply_patch`: in the scratch folder and in folders with `write`, and in the worktree if `harnesses.codex.allow` has `apply_patch`, as `haro init` writes it, or `commands.allow` is `all`. Never inside `.git`.
- `git` follows `git`, `commands.allow` and `commands.forbid` as with Claude Code. Add others to `allow` as `Bash(npm test)` or `Bash(go test *)`; a pattern must cover every simple command of a line.
- Without `commands: {allow: all}`, Haro also lets `ls`, `cat`, `head`, `tail`, `wc`, `nl`, `pwd`, `grep`, `rg`, `find` and `sed -n` with line numbers read the worktree, the scratch folder and the step's folders; reading elsewhere asks for that folder. A line with variables, wildcards, redirections or anything else Haro is not sure about is refused.
- **With `commands: {allow: all}`, reading outside the worktree is not asked about.**
- MCP tools are refused unless `allow` names them. To turn a server off, set `mcp_servers.<id>.enabled=false` in your own Codex configuration; Haro does not change it.

**The sandbox.** It lets commands write only in the worktree, the scratch folder, `/tmp` and folders with `write`, and gives no network; it can read the whole disk. **A command that Haro allows may also run outside it when the agent asks**, as an approved `git push` needs, and then nothing limits what it does. `~/.cache` is not writable inside, so `go build` and similar fail with their usual cache until the agent asks to run them again outside. On Ubuntu 24.04 or later the sandbox does not start unless the system has bubblewrap with its AppArmor profile: then every command and edit goes through that request, and Haro decides on each the same way.

### Claude Code personal setup

New projects created with `haro init` set `harnesses.claude.personal_setup: false`. For existing projects, an omitted, empty or `true` setting keeps Claude Code's usual setup. Haro v0.7.0 and earlier reject this field.

With `false`, Claude Code skips personal instructions and auto memory. Project instructions, deny rules, hooks and sign-in still apply. Bash and basic file tools remain visible. Name other tools in `allow`, including `Agent` for subagents or `Skill` for skills. Enabling `Skill` also exposes personal skills. MCP servers are disabled unless `allow` names an `mcp__` tool, which restores normal MCP loading. Your output style and any text your hooks add still apply.

Command and file approvals work as usual. If a tool is hidden, add it to `allow` and repeat the step. A continued session can retain its original instructions and tools. Codex, OpenCode and Antigravity reject `personal_setup: false`.

### What to expect

- Each execution works in its own folder, outside your checkout: `~/.local/state/haro/worktrees/` (`$XDG_STATE_HOME` if set, `%LocalAppData%` on Windows). It starts from a commit: uncommitted changes are not included.
- `haro status` and step responses show `outside_commits` when the branch has commits made outside Haro since the execution started. Each entry has the short hash, subject, and up to 20 changed paths. The list shows the newest 20 in branch order, with `earlier_outside_commits` counting older entries and `more_files` counting omitted paths. Haro redacts credentials and bounds quoted subjects and paths to 200 bytes. It shows a merge as one entry with paths changed against its first parent. A fast-forward exposes the commits it adds to the branch's first-parent history. With an existing branch, its starting tip is the baseline, so earlier work is outside the range. The list is informational and needs no approval. It is available after completion while the branch exists.
- Haro identifies its commits using the `Haro-Execution`, `Haro-Step` and `Haro-Attempt` lines it adds to a close commit, plus the matching hash in a stored `step_completed` event, including from another execution of the project. The first commit with matching lines for an attempt of this execution also counts as Haro's, covering a close that has committed before recording its event. This is a heuristic. Adding the lines by hand can hide a commit, removing them in a hook can make a Haro commit look external, and adding unrelated lines such as `Change-Id` is fine. An amend of an unrecorded close can still count as Haro's. A later cherry-pick of a Haro commit or a manual revert appears as an outside commit. If a rebase or amend drops a recorded commit from the branch's history, writing steps report `history_rewritten`. Status and read-only steps use the last recorded commit for their list. Edits to history after that recorded commit show the new hashes.
- The file tools of an agent work only in the execution's folder and in its scratch folder. When a step needs another one, your own checkout included, it stops as `awaiting_approval` and the agent that drives Haro asks you. If you agree, the agent continues where it stopped. The approval covers that folder, to read or to write, for that execution only, and the report lists it. Haro cannot tell who approved: it trusts the agent that drives it.
- If the requested folder does not exist, a read request fails with `folder_missing` without asking you. Run the step again to let the same session correct the path, or skip the step if it can be omitted. If the folder appears, a new request can be approved as usual. Reading a missing file in an existing external folder still asks for access. A write request still asks and explains when the requested folder would be created. The agent can create folders inside its worktree, scratch and approved write folders as usual.
- Each agent step also has a scratch folder, where the agent can create files and sample projects without asking: `~/.local/state/haro/scratch/<project>/<execution>/<step>`, next to `worktrees/`. It is not an approval, and nothing in it reaches the branch. It is kept while the step can continue or repeat, and deleted when the step is closed or skipped, so look at it before. If neither happens, for example because you cancelled the execution, a later agent step of the same project deletes it 30 days after its last use. Those of a checkout that you deleted or moved stay: delete them yourself.
- The same happens when a step cannot go on without a command that is not allowed: you see the exact command and decide. If you agree, the agent continues and can run that text, and no other, for the rest of the execution; if not, the execution stays stopped until you say how to go on. The text is fixed, but not what it runs: after you approve `sh build.sh`, the agent can still change `build.sh`. Commands that your own settings forbid are never asked for, nor those that seem to hold a credential or have invisible characters.
- To be asked only about what is forbidden, set `commands: {allow: all}` in `.haro/config.yaml`. Agents then run any command, except the ones in `commands.forbid`, the git commands that `git` leaves out with Claude Code, Antigravity and Codex and, with OpenCode, the ones that its configuration names with `ask` or `deny`. For those, the step stops and asks you, and an approved one can be part of a longer line, in the same folder and with nothing before it that changes it, such as variables or an input. Without `forbid`, the list is `git push *`, `gh pr merge *`, `gh release *`, `gh repo *` and `npm publish *`; `forbid: []` leaves it empty. Rules that deny a command in your Claude Code settings still prevail and cannot be approved, and those that ask do too. If OpenCode's configuration denies all commands, it stays so, and its exceptions too. A command in `forbid` is asked about even if that configuration denies it.
- This guides agents; it is not a barrier. Haro looks for forbidden commands inside a line, also in `sh -c "..."`, `$(...)` and after `timeout` or `sudo`, but a script or another program, such as `find -exec`, or a subagent of yours that OpenCode allows any command, can run a forbidden command, and commands use your credentials: `gh`, for example, acts with your GitHub account.
- OpenCode decides on each simple command of a line, so approving `a && b` also allows `a` and `b` on their own. It also asks for a command that you approved in a Claude Code step, because its own rules could forbid it. Its rules have no way to write a literal `*`: an approved command with one also allows the same text with any other character there. The approval also reaches its subagents `general` and `explore`.
- Antigravity CLI always runs with `--mode accept-edits`, never with `--dangerously-skip-permissions`, and its prompt goes on standard input. Haro writes its own rules for the run in `--settings` and never reads `~/.gemini`. It is not known whether `--settings` adds to the user's `~/.gemini/antigravity-cli/settings.json` or replaces it, so rules in that file may still apply or not.
- Antigravity has no exact rule for a command: it compares words from the start. Haro writes rules for what you approve and, with `commands.allow: all`, others that ask about any different command that `forbid` or `git` covers. Without `commands.allow: all`, a longer form of an approved command asks unless the project allows it. A `forbid` pattern without `*` also asks about longer commands (`npm publish` asks about `npm publish --tag x`), and a `*` that is not at the end covers up to 6 more words. An approved command can also run without its redirection.
- Antigravity does not separate a line that both joins commands and redirects, such as `npm test > out.txt && git push`: it compares the whole line. Haro also looks for forbidden commands inside those lines, in `sh -c "..."` and after programs such as `sudo` or `timeout`; a quoted text that begins with a forbidden command can ask too. If you approve such a line, exactly that line can run. Without `commands.allow: all`, Antigravity asks about these lines even if each command is allowed.
- Antigravity's native `allow` rules are written as `read_file`, `write_file`, `read_url`, `command` and `mcp`. Bare or wildcard `read_file`/`write_file` rules are limited to the execution's folder, its scratch folder and the step's folders; explicit path rules and command rules are passed as written. Approving a command gives the agent the exact text of each simple part of the line for the rest of the execution.
- A refused action never runs, but it does not fail the step if the agent went on and did the work without it. `denied_permissions` in the answer always lists it. An attempt to write in a folder outside is asked about even then, because part of the work could be missing, except in the system's temporary folder (`/tmp`).
- To avoid the question, declare the folders of a step in the [workflow](#workflows), and allow the usual commands of your project in `.haro/config.yaml` (including Antigravity's native rules) or in OpenCode's configuration.
- OpenCode has a single permission to use a folder, so it always asks to write; a folder approved or declared as `read` is not available to it. It also compares paths as they are written, without following links inside an approved folder.
- OpenCode's `edit` rules also apply in the scratch folder. Its own subagents, `general` and `explore`, can use it; for others, allow it in their permissions. If `OPENCODE_CONFIG_CONTENT` has something that is not plain JSON, such as comments, Haro does not touch it and the agent is not offered the folder.
- An approval prevails over the `external_directory` rules of your OpenCode configuration, and so does the scratch folder, without changing what they say of other folders. The other rules in your own Claude Code or OpenCode settings still apply, and Claude Code protects some files, such as `.git/config`, even in an approved folder: if the step needs them, it fails and says so. Antigravity's own settings may still apply as well; Haro never reads them and its rules use `ask`, never `deny`, so the user can approve a folder or command. None of this limits what a command does, so allow only commands you trust.
- The default `git: read` lets Claude Code, Codex and Antigravity use `log`, `diff`, `show`, `status`, `blame`, `ls-files`, `rev-parse`, `merge-base`, `ls-tree`, `show-ref` and `rev-list`. Claude Code and Codex also check read-only forms of `cat-file`, `describe`, `for-each-ref`, `branch`, `tag`, `grep` and `archive`. An archive may write a `.tar` or `.zip` in scratch or an editable worktree, outside `.git`. With restricted commands, archive needs approval if Git has a smudge or process filter configured. Antigravity compares words and asks about `--output` abbreviations in the first six argument positions. OpenCode uses its own configuration.
- Set `git` in `.haro/config.yaml` to an explicit list of commands, `none` or `all` to change the default. Choose `all` with care. The execution's folder shares branches, settings and hooks with your repository, and an agent can use your credentials.
- With `git: read` or a list, Haro also approves `mkdir` in the scratch folder, and in the execution's folder if `allow` lets the agent edit any file there. With `all` or `none`, `mkdir` depends only on your `allow` rules.
- With `commands.allow: all`, Claude Code and Codex can use Git in scratch, including scripts that create and enter a repository. Haro asks when it can identify a change to an existing repository outside scratch, a `.git` file or link transferred by `cp`, `rsync` or `mv` and left at the Git destination, a global or system configuration change, an explicit external config file, or a push to a local repository outside scratch. It also asks when the command sets `GIT_DIR`, `GIT_WORK_TREE` or `GIT_COMMON_DIR` to a literal path outside scratch. The usual global and system configuration reads and uncertain scratch commands can proceed. This is a guide, not a barrier. Haro checks direct push addresses as written, without following Git URL rewrites. Existing Git rules and `commands.forbid` still apply. Antigravity applies the same rules in scratch and the worktree. With restricted commands, Claude Code and Codex ask about using scratch repositories because their settings and hooks can run programs.
- On Unix, Haro sets Antigravity's `TMPDIR` to the step's scratch folder because Antigravity can write to its temporary folder without asking. An explicit `TMPDIR` in `harnesses.antigravity.env` takes precedence, so use a folder you want Antigravity to write to without approval. Other CLIs inherit `TMPDIR` unless their harness `env` sets it. If temporary space is limited, point `TMPDIR` at another disk.
- Git-ignored files, such as `.env`, are not in that folder unless `worktree.copy` lists them. `worktree.setup` runs commands such as `npm ci`.
- Closing a step commits every new or changed file in that folder. Some tools write their own files wherever an agent starts: if a new file is also uncommitted in your checkout, an agent step is not closed until you list its path in `worktree.ignore` or accept it.
- `worktree.ignore` treats `./tools`, `tools/`, and `tools` as the same repository-relative path in serial steps, parallel list parts, and included workflows. `not_in_branch` reports the configured path as `tools`.
- The folder is removed when everything is committed. It is kept, with a warning, if it holds unsaved changes, edited copies of your files, or nested repositories with local work. New files that git ignores are removed with it; closing a step lists them.
- A step with `read_only: true` works in its own copy, `<worktrees>/<project>/<execution>.<step>`. It leaves only its artifacts and result: other changes are listed in `discarded_changes` and saved as `changes.patch` in the attempt, never in the branch. Closing or skipping removes the copy; it is kept, with a warning, if the patch cannot be saved or it holds a nested repository with work.
- If an agent needs another permission, such as a tool that is not a command, the step fails and says which. Claude Code's, Antigravity's and Codex's are set in `.haro/config.yaml`; OpenCode's, in its own configuration. Haro always runs OpenCode with a named agent (`build` by default), because a customized default agent can override permission rules.
- The report shows, for each attempt, the model you asked for (`model`) and, with Claude Code, Antigravity and Codex, the exact ones that answered (`models_used`; with Codex, the ones its hooks were told). OpenCode does not say which model answered.
- Each agent attempt in `history` shows `cli_version` when the CLI reports a version. The field is omitted when unknown.
- Full output is kept in `.haro/state/`, unredacted and readable only by you.

### Release verification notes

- Networked installation is **not** exercised in ordinary CI: `go install ...@latest` is fragile against registry/proxy and tag timing, and coupling every pull request to that would make CI noisy. The repository gate instead proves that `haro init` works fully offline (`GOPROXY=off`) against the built binary.
- The release workflow (`.github/workflows/release.yml`, triggered only by `v*` tags) installs the **exact tag** with `GOPROXY=direct` into a clean `GOBIN` and executes it before publishing the binary asset.
- Resolution of `@latest` after a release is a manual post-release check (module proxies may lag a freshly pushed tag).

## Documentation

- [docs/product/first-version.md](docs/product/first-version.md) — what the first version does.

Written for a wider, later design; the first version definition prevails over them:

- [deltas-acceptance.md](deltas-acceptance.md) — verifiable acceptance criteria; of that design.
- [docs/v2/haro-constitucion.md](docs/v2/haro-constitucion.md) — normative project constitution.
- [docs/v2/haro-especificacion-tecnica.md](docs/v2/haro-especificacion-tecnica.md) — v2 technical specification (schema, DDL, interfaces, protocols).
- [docs/reference/](docs/reference/) — v1 behavior reference (oracle of the migration).

## Development

Requirements: Go (stable version; see `go.mod`).

```sh
go test ./...
HARO_REAL=1 go test ./e2e -run Real -v -timeout 60m   # uses your Claude Code, OpenCode, Antigravity and Codex accounts
HARO_MOCK_MODEL=1 go test ./e2e -run MockModel -v   # installed OpenCode, mock model: no account or cost
```

Before releasing Haro and after updating an agent CLI, run the short compatibility check on Linux.

```sh
HARO_REAL=1 go test ./e2e -run RealCheck -v -count=1 -timeout 30m
```

Use `-run 'RealCheck/codex'` to check just Codex. The check exercises command approval, outside file refusals, step results, cancellation during a running command and usage. For Claude Code, Codex and Antigravity, it also checks that a silent 60-second command survives a 40-second silence limit. It retries either file case once if neither access nor a refusal was observed. Failures print attempt details and the last lines of the CLI logs. It uses Haiku, gpt-5.6-luna and gemini-helium-low by default, plus OpenCode with a free mock model. Set only `HARO_MOCK_MODEL=1` to check OpenCode alone. Update the adapter's declared tested version after all its cases pass at a newer recorded version.

CI runs `go build ./...`, `go vet ./...`, the distribution gate (`scripts/verify-distribution.sh`), `go test ./... -race`, golangci-lint and govulncheck on every push to `main` and on every pull request. It also builds and runs the tests on macOS, and on Windows the unit tests and one whole workflow. All of them use simulated agent CLIs: Haro has been used with the real ones only on Linux. Tagged releases additionally publish a static binary; see [Installation](#installation).

- [CONTRIBUTING.md](CONTRIBUTING.md) — how to contribute.
- [SECURITY.md](SECURITY.md) — how to report vulnerabilities.

## License

MIT. See [LICENSE](LICENSE).
