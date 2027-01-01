# Haro first version: product definition

> Status: approved by the project owner on 2026-12-24.
> Updated on 2026-12-26 for v0.1.0: folder access can be approved during a run.
> Updated on 2026-12-27 for v0.2.0: commands can be approved during a run, or all allowed except the forbidden ones; a refused action that the agent did without does not fail the step; what each execution used can be consulted; each agent step has a scratch folder; and a workflow can repeat steps for each item of a list.
> Updated on 2026-12-28: a read-only step works in a copy of its own and its changes are saved as a patch, not in the branch; up to a configurable number of read-only steps run at the same time.
> Updated on 2026-12-28: Antigravity CLI (`agy`) is a third agent CLI; Haro estimates its cost at list price, clearly marked, and never reads its private configuration.
> Updated on 2026-12-28: `haro stats` reports how each model performed in the stored executions, by workflow and step, without changing executions or recommending a model.
> Updated on 2026-12-28: a stored agent step can be compared with 2 to 5 chosen agents from the start of its first attempt, each in its own copy of only that commit, checked by command steps that depend only on the compared step; the report keeps every candidate with its identity, usage, checks and reason if left out, and a candidate with no changes is not checked on the starting code.
> Updated on 2026-12-29: a comparison can name an optional blind judge that runs twice in opposite order, keeps its opinion and defects apart from the facts, and reports agreement, tie, disagreement or missing answers without choosing; a comparison warns that agents may share memory tools, and its report says which other tools each candidate or judge used when the transcript shows it.
> Updated on 2026-12-29: Codex CLI (`codex`, by OpenAI) is a fourth agent CLI, with the features of the others; Haro vouches only for its own hooks, stops an attempt whose actions did not pass them, and estimates its cost at list price.
> Updated on 2026-12-29: a read-only step works on the last commit of the execution's branch, manual commits included, and warns in each attempt about the uncommitted changes of the execution's folder and about commits that left the branch's history; the diff it receives ends at the commit of its copy, and a comparison starts where the compared read-only step worked.
> Updated on 2026-12-30. A project with no workflows starts with `feature` for small changes and `complete` for large ones. An initialized project can install an included workflow explicitly.
> Updated on 2026-12-30: agent prompts and execution status identify commits made outside Haro, and the diff for a writing agent includes the branch commits in its worktree.
> Updated on 2026-12-30: `haro run --since <ref>` lets agents review work already committed before the execution. Opening the project state upgrades it to version 10, which Haro v0.6.0 cannot open.
> Updated on 2026-12-30: account quota is available by CLI on demand and in usage summaries when an agent step ends.
> Updated on 2027-01-01 to support an OpenCode Go key file and report quota failures in step answers.
> Updated on 2026-12-30. `haro doctor` checks project readiness before work starts.
> Updated on 2026-12-31. Agent attempts record the CLI version when known, and doctor flags newer untested versions in its findings.
> Updated on 2026-12-30. Workflows can declare the files they receive and offer.
> This document defines what the first version does. It does not define how it is built.

## Promise

A user asks their agent to take a task through design, implementation and verification. Haro runs each step with the chosen agent CLI and leaves the result on a branch, with evidence of every step.

## Roles

- **User**: states the task and decides whether to integrate the result.
- **Orchestrator agent**: reads the user's request, drives the workflow and decides when agent work is done, repeated, reopened or skipped.
- **Haro**: validates, runs, records and protects the work. It never interprets the user's prompt.
- **Agent CLI**: does the work of an agent step.

## Included

1. Prepare a project, and list and describe its workflows. Initialization installs `feature` and `complete` when the workflows folder is absent or empty and preserves existing files. An initialized project can install either workflow with `haro workflows add <workflow>`, which refuses existing paths and names outside the included set.
2. Command steps and agent steps, with dependencies and artifacts.
3. OpenCode, Claude Code, Antigravity CLI (`agy`) or Codex CLI (`codex`, 0.180.0 or later), and the model, chosen per step. They can be changed when running a step, and a step can declare ordered alternatives to use if one fails.
4. Complete context for the agent: instructions, skills, previous artifacts and feedback. The agent receives the contents, not only file paths. “Changes so far” includes a diff up to the commit the agent works on and a bounded list of commits made outside Haro. The prompt presents the commit text as data, says Haro did not check the commits, and asks the agent to check them against the task and report findings. The task or feedback must ask before the agent reverts or rewrites one. Writing sessions that continue after approval receive the list and refreshed diff when there are outside commits. Comparisons omit the list.
5. One worktree and one branch per execution, with a configurable way to prepare the worktree (for example, installing dependencies).
6. Agent steps are closed by the orchestrator, never automatically. On closing a step, Haro validates its declared artifacts and commits the work.
7. Repeat with feedback, reopen, skip, cancel and resume.
8. Access to folders outside the worktree, declared in the step or approved by the user during the run, and commands that the user approves during the run. A project can let agents run any command, except the ones it forbids, which need that approval.
9. Status, evidence and a change report, with structured responses for the orchestrator. Execution status lists commits made outside Haro after the execution's base, up to 20 commits and 20 changed paths each. A merge counts as one entry against its first parent. The list is informational and requires no approval. Comparison status omits it.
   The report includes `cli_version` in each agent attempt's history when the parallel version probe returns a number. Haro stops the probe if it is still running one second after the CLI ends.
10. Cost, tokens and time of an execution, per step and per model, as the agent CLIs report them and, for Antigravity and Codex, with a cost estimated at list price: on demand, or as each step ends if the project asks for it. What no CLI reported or what cannot be estimated is shown as unknown, not as zero. An estimate is marked as such, also inside totals that add reported and estimated costs, and is fixed when each attempt ends. Haro includes a price table with the date it was checked, and a project can add or change prices in its configuration. Antigravity reports tokens and time but no cost; the calculation was compared with real use only for `gemini-helium`, models without a known price stay unknown, and Antigravity does not report cache writes. Codex reports tokens but no cost; the estimate was not compared with real use, is marked incomplete when the input passes the length from which the provider charges more, and an interrupted Codex run loses its usage.
11. A scratch folder for each agent step, outside the worktree and the user's checkout, where the agent can try things without asking. Nothing in it reaches the branch.
12. Repetition of a group of steps, in order, for each item of a list that an earlier step produces and Haro checks. Each item is run, closed, repeated, reopened or skipped on its own, and no commit mixes items.
13. Read-only agent and command steps, also inside a group, work in a copy of the last commit of the execution's branch, manual commits included, taken when the step starts, and prepared as a worktree is. Only their artifacts and result leave the copy; Haro commits nothing from it. Other changes are saved as a patch in the evidence and listed when the step ends; the copy is removed when the step is closed or skipped, and kept with a warning if the patch cannot be saved or it holds work of its own. Outside comparisons, successful closure with discarded files adds a `warning` with their names and patch path. `step wait` repeats it for the latest completed attempt of a command step. The warning explains how to keep the changes by applying and committing the patch, or how to let the step write by removing `read_only` and starting a new execution. Incidental files from tests and builds can be ignored. The diff a read-only agent receives ends at the commit of its copy, also when the copy was kept. The uncommitted changes of the execution's folder are not in the copy: each attempt says so in a `warning` that repeats at each start, and says so too, while working on the last recorded commit, when a recorded commit leaves the history of the branch.
14. Read-only steps and writing agents in a `parallel: true` group or included workflow can run at the same time, up to `max_parallel` (2 by default). Commands in those groups and workflows do not count. `step wait` accepts several names and returns the first that is not running. Other writing steps run alone. `workflows describe` shows possible partners, exclusive steps, and overlap between items in `at_the_same_time`. When `steps next` offers two or more concurrent starts, its `note` gives the wait command. Cancelling one step or the whole execution stops the corresponding running steps, and a dead attempt is recorded as interrupted without touching live ones. State version 11 prevents v0.7.0 from opening these executions.
15. A read-only report of how each model performed in the stored executions, by workflow and step: attempts and how they ended, closed rounds and rework, reviewer corrections, and cost, tokens and time for each accepted piece of work, with unknown figures left unknown and open work counted apart. It compares only models in the same step, gives counts and no score, ranking or recommendation, and changes no execution.
16. A comparison of one stored agent step with 2 to 5 chosen agents from the start of its first attempt: the same task, instructions, input artifacts and feedback, each in its own copy of only the start commit and with only that agent, checked by the command steps that depend only on the compared step, and reported as facts with each patch in the evidence. The report keeps every candidate, also when left out, with its harness, model or requested model, effort, usage, checks, other tools seen in its transcript, and the reason it was left out; a candidate that changed nothing has its checks end with `no_changes` instead of running on the starting code. An optional judge named by the user, never a candidate, runs twice in opposite order with the same request, inputs and every result complete, blind to candidate identities and left-out results; it writes a checked verdict with grades, reasons and defects, its opinion stays apart from the facts, agreement, tie, disagreement and missing answers are normal results, a judge's quota failure can be replaced by another non-candidate model, a review that reports `fail` counts as finished when there is a judge, and a skipped judge gives no opinion. Comparisons warn at creation that agents may use memory tools that share other work, do not block them, and report `other_tools` as used, none or unknown with names when the transcript shows them, never showing unknown as none. It creates no branch, touches no original execution, and leaves comparisons out of `haro stats`.

17. The percentage of account quota used, with reset times and the age of the figure, by agent CLI. `haro quota` checks all supported CLIs without making an agent request. With `show_usage: true`, a step's usage summary includes quota for each CLI its attempts used, within a short time limit. Claude Code figures come from recent attempt evidence for the project. Antigravity is checked on demand because it takes several seconds. OpenCode figures cover the Go plan. Haro reads its key from the environment or from a private configuration file, with the environment taking precedence. Unknown or expired figures come with a reason and have no percentage. A recognized terminal quota failure is reported in `quota_used_up` with the replacement attempt and reset when known. Codex corroborates the printed hour with account quota, Claude Code uses a rejected rate limit event in that attempt, and OpenCode and Antigravity use a complete duration from the failure with an allowance for rounding. If all agents tried ran out, the step fails and reports the earliest known reset. The execution shows `still_without_quota` beside `next` while an offered step begins with affected agents. These notices are informational. Fallback continues automatically, and a quota notice never asks for approval or prevents a new attempt.
18. `haro doctor` reports readiness as JSON without changing project files or Haro state. It checks Git, the repository and commit identity, Haro configuration, workflow definitions, and CLI availability, versions and sign-in when known. It identifies steps without usable agents, steps left with an alternative, and steps that use unconfigured harnesses. A nested step's CLI problem appears once, under the workflow that defines it. An invalid child is reported for each workflow that includes it, with advice pointing to the child's folder. Errors cause exit code 1. Warnings allow work to start. The checks are time-limited and make no agent requests.
    A CLI newer than its adapter's last tested version adds “not tested yet” to the finding without changing readiness or exit status.
19. Workflow definitions can declare `inputs` and `outputs`. An input named only in `uses` is optional. When it is absent Haro removes a stale copy before the step runs and tells the agent. An input in `requires` or `for_each` is mandatory, so the workflow is valid but Haro refuses to run it on its own before creating an execution. The workflow list shows its first mandatory input as `needs`. Outputs name files produced outside groups and are validated when the workflow is loaded.
20. A step of `type: workflow` includes another project workflow, with further inclusions allowed. The execution uses full step names, separate artifact folders, explicit `with` mappings for inputs, declared outputs and joined orchestrator instructions. Naming a whole inclusion in a step command returns `step_not_found` and lists its steps. A group in a child can use a list produced in that child or passed through inputs. Its item names and artifact folders include the node. An inclusion inside a group is unsupported. Haro validates cycles, contracts and expansion limits before creating an execution. Read-only steps can overlap under the usual limits. The concurrency description includes nested steps by full name and accounts for their `after` order. Included workflows that change the project run in dependency and file order relative to other writing nodes, groups and ordinary steps. An independent pair of includes with `parallel: true` can start writing before its join order permits closure. A later writer in the same child awaiting close can be closed or repeated before reopened work goes ahead.

21. Claude Code steps can omit personal instructions, auto memory, MCP servers and extra tools with `personal_setup: false`. The user's deny rules, hooks and sign-in still apply. New projects opt in at initialization. Existing projects choose it in their configuration.

## Branches

The worktree is where the agent works. The branch is where the result is kept.

The user may name a branch in their prompt. The orchestrator passes it to Haro as explicit values: the branch and, optionally, its base.

| Request | Behavior |
|---|---|
| No branch named | Create `haro/<workflow>-<id>` from the current commit |
| New branch | Create it from the given base, or from the current commit |
| Existing branch | Continue on it without rewriting its history |
| Any start with `--since <ref>` | Keep the branch and starting commit from the cases above. Agent diffs start at the common ancestor of the starting commit and the ref. |
| Branch already checked out elsewhere | Do not start, and explain why |

Haro saves the ref and the chosen ancestor as `since` in status and report, and reuses that baseline for comparisons. The report and `outside_commits` still cover work from the execution's starting commit. A ref with no common history is rejected, as is a common ancestor equal to the starting commit.

- Before closing a step, Haro checks that the worktree is still on the agreed branch. If it is not, the step is not closed and Haro reports it.
- A worktree is removed only when all its work is committed. It is kept if the execution failed or anything is unsaved.

## Fixed rules

- Haro does not judge the work or choose the path.
- Quota is informational. It never chooses an agent or blocks a step. Recognized usage-limit errors qualify for a notice. Billing errors from any CLI follow ordinary failure handling. The notice beside `next` follows the offered run's agent order, including CLI availability, consolidation policy and approval-session continuation. It remains in place when a later attempt runs out of quota while reporting a permission denial.
- Haro commits accepted changes to the execution's branch and can fast-forward it to join a parallel part. The user controls merging it into another branch and pushing it.
- Read-only steps and parallel writing parts have separate worktrees, artifacts and evidence. They share ports, databases and containers.
- Parallel parts can start before their turn, after any earlier items they listed in `after` finish. Haro joins them in list order, and commands run on the joined code. On conflict, Haro leaves Git's marks in the writer's folder and saves its changes as a patch. The item's consolidation step starts in that folder with the writer's agents by default, or with the group's configured `consolidate` agents and instructions. It waits for its turn and uses a parallel slot. A clean join skips the step. Accepting a consolidation advances the branch with one commit for the writer, and the report identifies the consolidator.
- Each item has two consolidation attempts for the execution by default. `consolidate: ask` starts with zero. After the budget is used, `step allow` grants one more. An interrupted agent uses an attempt. Cancellation, an approval request and a setup failure do not. The user can also have the part written again, leave it out if the item has no branch commit, or solve it in the folder and close with `--accept-changes`. Haro refuses remaining marks. Reopening a completed consolidation after a failed check starts a repair in a new folder with the same budget.
- A parallel group or include can set `consolidate: author`. Each conflict attempt can continue the session that wrote the part with its recorded harness, model and effort in its original folder. If the session fails to continue, Haro starts a new session with the same agent before trying the writer's alternatives. A missing session or CLI, an agent override, or a recreated folder also starts a new session. Repairs after failed checks start new sessions with the writer's agent. The attempt's `warning` explains these starts. Approval continuations keep the usual approval prompt. Usage reported cumulatively by the CLI is charged once across the writer and the consolidator.
- An item's open conflict takes priority over repair. A repair resumes with its original feedback after another writer's conflict closes, while the writer close that prompted it is still current. Remaking the same list preserves current repairs. Rewriting the part they refer to discards them. Skipping a repair saves its draft as a patch and keeps the original join. For an exhausted repair that conflicts, Haro offers manual resolution or another authorized attempt. Reopening consolidation during an open conflict passes the user's feedback to the next attempt. Haro compares folder contents to attribute solutions to the consolidator, the user, or both, and preserves attribution for retained contributions through subsequent conflicts. Shared Git refs protect conflict and join recovery snapshots from garbage collection in any checkout until they are no longer needed. Status warns when a conflict snapshot is missing.
- A part reset with an earlier step starts in a new folder when run again, with its unjoined work saved as a patch. The report lists how each closed writing part was joined or left out. `workflows describe` and `doctor` warn if no dependent command or read-only step checks the joined code of a parallel writer in or after its group.
- At least two included workflows must be able to overlap to use `parallel: true`. Each writer joins in dependency and file order after the earlier child finishes. Commands that change code and consolidation steps also wait for the earlier child, including inside ordered and parallel lists and after the earlier child reopens. A child retains its internal order, including ordered lists. A child has one consolidation step for its own writers, and its list items and parallel nested includes have separate consolidation steps and budgets. Doctor checks the agents of generated consolidation steps under the workflow containing the include. An optional writer without an open conflict can be skipped individually only when another writer of that child is closed. Another writer's open consolidation attempt is retained.
- A workflow with parallel groups or parallel included workflows refuses a starting commit with Git submodules and refuses to join a part that adds or updates one.
- When Haro closes, skips, or replaces a part, it lists ignored paths and links in `not_in_branch` and saves small files in the attempt evidence. When leaving a conflicting part, it saves the user's edits in a `by-hand` patch in the conflict attempt's evidence and reports the path. Saved part patches are reused for identical content and numbered for different content. The join excludes nested repositories in `worktree.ignore` or `.haro/artifacts`, including staged ones. If a hook brings one into the attempted commit, Haro stops the join and names the repository. Haro reports the location of folders kept for evidence it could not save, edited `worktree.copy` files, or nested repositories with local work.
- A join stops before touching a part if it would overwrite untracked files there. Haro retries the commit once with changes a hook made if the first commit failed or left edits uncommitted. A successful join adds at most one commit. A failed or interrupted join restores the part's pre-join work, including excluded tracked files, and reports the patch with any hook changes. If recovery needs intervention, Haro warns and blocks operations on that part that would change its work. Status, cancellation, and work on other steps remain available.
- Work in a read-only step's copy never reaches the branch. Haro saves it as a patch in the evidence, or keeps the copy with a warning if it cannot.
- Haro never bypasses permissions. If an agent needs a folder outside its worktree, other than its scratch folder, or a command that is not allowed, the step stops until the user approves it, and then continues. If the user refuses, nothing else runs until they decide how to go on. If it needs any other permission it does not have, the step fails and says so. Antigravity always runs with `--mode accept-edits` and never with a flag that skips permissions; Haro never reads its private configuration. Codex always runs with its `workspace-write` sandbox and `on-request` approvals, never with a flag that skips the sandbox, approvals or hook trust, and Haro never reads its saved session. A command that Haro's rules allow may run outside that sandbox, and Codex reads the whole disk inside it.
- What an agent was refused never runs. It does not fail a step whose agent went on and did the work without it, and the result of the step always shows it.
- An approval covers one folder, to read or to write, or the exact text of one command, for one execution, and appears in the report. It never prevails over what the user's own settings forbid for commands, with one exception: with OpenCode, if the project allows any command or forbids that one itself, Haro asks about what OpenCode's configuration denies.
- The scratch folder is not an approval and does not appear as one. It is kept while its step can continue or repeat. Haro deletes only the ones it created. On Unix, Antigravity uses it as `TMPDIR` because the CLI can write to its temporary folder without approval. An explicit `TMPDIR` in the Antigravity harness environment takes precedence.
- When state is ambiguous, Haro stops and explains instead of guessing.
- Adding another agent CLI does not require changing the core.

## Later versions

- Gemini CLI and other agent CLIs.
- Approval of other permissions during a run, such as tools that are not commands.
- A background service.
- Coordination between parallel executions.

## Out of scope

- Embedded terminal.
- Multiple users.
- Graphical interface.
- A general language of conditions and loops.

## Done when

All of the following hold in a real repository, using the real agent CLIs and not only simulated ones:

- The complete flow works with OpenCode, with Claude Code, with Antigravity CLI, with Codex CLI, and with them mixed in one execution.
- An execution interrupted midway resumes without losing or repeating closed steps.
- When verification fails, implementation is reopened with feedback and the flow then finishes.
- A list of several items finishes after one of them fails and is corrected.
- The final branch contains exactly the changes listed in the report.

## Relationship with earlier documents

The [constitution](../v2/haro-constitucion.md), the [technical specification](../v2/haro-especificacion-tecnica.md) and the [acceptance contract](../../deltas-acceptance.md) were written for a wider scope. They describe a later design, and this document prevails for the first version. The known differences are:

- They include the background service, approval of any permission during a run and path coordination, which this version defers.
- They do not require a result branch or a commit per step.
- The technical specification has no per-step model, skills or worktree preparation, and no command to close an agent step.
- A workflow that declares `inputs` or `outputs` can run on its own if it has no mandatory inputs. The acceptance contract treats workflows with these declarations as only includable.
- A workflow step maps its child's inputs with `with`; the acceptance contract calls the mapping `bindings`. Reopening follows `depends_on` across inclusions.
