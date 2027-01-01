# Steps that change code at the same time

Approved by the owner on 2026-12-31: approach 2, with the recommended answers to the seven decisions. A conflict is solved by an agent, never by the orchestrator.

Marks: **[code]** read in the code of v0.7.0; **[measured]** from this project's history or logbooks; **[tried]** tried in the scratch folder, with real git; **[supposed]** not checked. No part of Haro was built: what Haro "does" in approaches 2 to 5 is the proposal.

## Summary

**Recommendation: approach 2, "write at the same time, join in turn".** Agents write in parallel, each in its own folder. Their work enters the branch one part at a time, in the order of the list, and each part's test runs on the joined code before the next part enters. The user asks for it with `parallel: true`. Without that line nothing changes.

**If git cannot join a part, a consolidation step solves it**: an agent with its own model and instructions, two attempts at most, and then the user decides. The orchestrator never solves a conflict, and the user can choose another way in the workflow.

| | 1. Leave it as it is | **2. Write together, join in turn** | 3. A whole branch for each part | 4. Same folder, separate files | 5. Several executions, joined at the end |
|---|---|---|---|---|---|
| What overlaps | reading only | the agents that write | everything in each part: write, test, review | the agents that write | whole executions |
| Who solves a conflict | there are none | **git; if not, the consolidation step; if not, the user** | the same | nobody: one overwrites the other | an agent step of a joining workflow, or the user |
| Right apart, wrong together | each test already sees everything | **the part's own test, run after joining; it says which part** | only if tests are repeated after joining | the tests, but not who caused it | the last test, for all parts at once |
| Extra tokens | 0 | 0, or one session for each conflict | the same, plus repeated reviews | repairs of mixed work | the same as 3, plus one design for each execution |
| Memory for two | 0.6 to 1.2 GB | 1.2 to 2.4 GB | 1.2 to 2.4 GB | 1.2 to 2.4 GB | 1.2 to 2.4 GB |
| Branch history | one line | **one line, as today** | a merge for each part | one line, commits with mixed work | a merge for each execution |
| Change in Haro, with tests | none | 1,350 lines the first version, 1,750 all | about 2,700 lines | about 700 lines | 0 to 300 lines |

Sizes are estimates: the copies of read-only steps took 1,362 added lines, and running them at the same time 1,241 [measured].

**Is it worth it?** Only when the parts are really independent and writing is the long part:

| Case in this project [measured, from the times of the commits] | One after another | At the same time |
|---|---|---|
| Three independent features started from one commit on 2026-12-30 (#69, #70, #71) | up to 57 min | 24 min, and then 17 min of joining by hand, with pull requests and fixes |
| The five parts of nested workflows (#76 to #80): the last four took up to 21, 24, 31 and 22 min | up to 99 min | **nothing to gain**: each part used the one before |
| `complete` in a copy of this repository: 14 min, one task | 14 min | **nothing to gain** |

So independence was found between features, seldom inside one. **It is not worth it** with one task, with tasks that build on each other, when the tests take as long as the writing, or without about 2.5 GB of free memory.

## Recommended: write together, join in turn

### What the user writes

```yaml
# .haro/workflows/complete/workflow.yaml
  - id: task
    depends_on: [specify]
    for_each: tasks.json
    parallel: true                       # its items can be written at the same time
    consolidate:                         # optional: who solves what git cannot join
      agents: [{harness: claude, model: claude-opus-5-6, effort: medium}]
      instructions: steps/consolidate.md
    steps:
      - {id: implement, type: agent, ..., requires: [spec.md]}
      - {id: test, type: command, depends_on: [implement], run: go test ./...}
```

The step that makes the list says which items need another one, in a new field, `after`. Haro explains it to that agent only when the group has `parallel: true`. In `complete` the user already approves this list, so they see what will overlap:

```json
{"items": [{"id": "t1", "title": "Export to CSV", "details": "..."},
           {"id": "t2", "title": "Quota command", "details": "..."},
           {"id": "t3", "title": "Quota in the report", "details": "...", "after": ["t2"]}]}
```

The limit is the present `max_parallel` (2 by default); readers, writers and consolidation count together. Workflow A with B and C uses the same words. **Both** must have `parallel: true`; if only one does, the workflow is refused, so that the line is never without effect:

```yaml
  - {id: b, type: workflow, workflow: build, depends_on: [plan], with: {spec.md: api.md}, parallel: true}
  - {id: c, type: workflow, workflow: build, depends_on: [plan], with: {spec.md: web.md}, parallel: true}
  - {id: verify, type: command, depends_on: [b, c], run: make test}
```

### What happens

| | t1 | t2 | t3 |
|---|---|---|---|
| 1 | `implement` writes in its folder | `implement` writes in its folder, at the same time | waits for t2 |
| 2 | closed: its commit enters the branch | finished; can be reviewed, **waits for its turn** | |
| 3 | `test` runs on the branch | waits | |
| 4 | | closed: git joins it on top of t1. **If it cannot, `consolidate@t2` runs** | |
| 5 | | `test` runs **with t1 and t2 together** | |
| 6 | | | starts, and sees t1 and t2 |

The one new rule: **a step can start before its turn, but its work only enters the branch in its turn.** Only agent steps that change code, and read-only steps, start early. Commands wait, because they must see the joined code. In a child workflow this helps from its first step on: a design step there needs `read_only: true`, or the writing waits for the turn.

### Who solves a conflict: the options

Haro joins t2 in **t2's own folder**, with git's three-way join. The branch only moves when the result is complete, so it never has a half-made join [tried]. If git stops, what follows was chosen beforehand, in `consolidate`:

| | **1. Consolidation step** (default) | 2. The agent that wrote the part | 3. The user |
|---|---|---|---|
| In the YAML | nothing, or `consolidate: {agents, instructions}` | `consolidate: author` | `consolidate: ask` |
| Who works | a new session that wrote neither part | the session that wrote t2, continued | nobody until the user chooses |
| Does it stop to ask? | no | no | always |
| It knows | both parts equally | why t2 is as it is; the other part, only from what Haro gives it | |
| Against | it starts from zero | it may favour its own side [supposed]; Haro continues a session only after an approval today [code], not one that ended | the work waits, also at night |
| Sessions for each conflict | 1, at most 2 | 1, at most 2, without a new start | 0, or 1 if the user sends an agent |

**The default is 1**, because it needs no extra line, costs nothing without a conflict, does not judge its own work, and appears in the report with its own model and cost. If `agents` is missing, it uses the list of the step that wrote the part, so Haro never chooses a model that the user did not write. If `instructions` is missing, Haro has a short text: keep what both parts wanted, change only what that needs, and report `fail` if they contradict each other.

**The step, in detail.** It is an ordinary step named `consolidate@t2` (or `c.consolidate`):

- **When:** only if there is a conflict. If not, it shows as skipped, "joined without a conflict", at no cost. The first part never needs it. Haro has no background service: `next` gives the command and the orchestrator starts it without asking, as any other step.
- **It receives:** the task; for t2 and for each part that entered after t2 started, the item, the result its agent reported and its diff, in files; the names of the files in conflict, with both versions and the original one marked in them; and the feedback given to those parts.
- **It works** in t2's folder. It may change any file, because a good solution can need another one, and may run the tests. Closing lists the files that neither part had touched. Its permissions, approvals, alternatives and scratch folder are those of any step.
- **It is closed** by the orchestrator, which accepts the work but does not make it. Haro checks that no marks are left and registers the solved files, because git reports a conflict until someone does [tried]. One commit enters the branch, named as t2's and marked as consolidated; t2's version before that is kept as a patch.
- **It is tested** by `test@t2`, on the branch. If that fails, the orchestrator reopens `consolidate@t2` with the output, and it works in a new folder from the branch.
- **The report** says for each part: joined by git, consolidated (model, attempts, cost), solved by hand, or left out.

**It always ends.** Two attempts for each part in the whole execution, whatever makes the second one necessary: marks left, a reported failure, a timeout or a failed test. Changing agent because a quota ran out, continuing after an approval and cancelling do not count. After the second, Haro starts no agent for that part until the user decides, and the orchestrator shows what they can do:

- **One more attempt**, also with another model: `haro step allow <execution> consolidate@t2`, which gives one and appears in the report. If it fails, the question comes back.
- **Solve it by hand** in t2's folder, and close with `--accept-changes`.
- **Leave the part out:** skip `consolidate@t2`. Its work is saved as a patch, its other steps are skipped with it, and parts with it in `after` start without it and are told so.

If the join was made and the tests are what fails, the work is already on the branch. Then the choices are one more attempt, a commit by the user and repeating the test, or cancelling the execution. Meanwhile other parts can go on writing, but none enters. `consolidate: ask` is the same step with no attempts before the question.

**The orchestrator cannot solve it quietly.** The guide forbids it. Haro cannot see who edits a file, but it can see that files changed while no agent was running: then closing answers `changed_by_hand` and needs `--accept-changes`, which is only for the user's own edits, and the report says so.

### Only on conflict, always, or once at the end?

Four parts mean three joins. If two of them have a conflict:

| | Sessions | For | Against |
|---|---|---|---|
| **At each join, only on conflict** | **2** (0 without conflicts), at most 4 | each part is tested on finished code; a failure names its part; `after` works | says nothing about a clean join: the tests do |
| At each join, always | 3, at most 6 | an agent also looks at clean joins | is paid even when nothing is wrong |
| One consolidation for all, at the end | 1, at most 2 | cheapest with many conflicts; sees everything | no part can be tested or used by another until then; one contradiction stops them all; a failed test does not say whose it is |

With two parts, the first and the last are the same. For #69 to #71 they would have been two sessions against one.

**So: consolidate at each join, only on conflict, and check the whole once at the end.** The second needs nothing new: it is an ordinary step after the group that reads the whole diff, as `verify` in `complete`.

**What a session costs:** about 79,000 tokens only to start on this computer (Claude Code with Sonnet 5) [measured]. The three features had diffs of 47, 47 and 71 KB [measured]; reading all three would add about 40,000 [supposed: 4 bytes for each token]. Consolidation runs in its turn, so it needs no more memory than `max_parallel` allows.

**Fewer conflicts, today and without Haro:** `merge=union` in `.gitattributes` keeps both sides of files where each change adds a line. For `docs/product/first-version.md` it avoids two of the three conflicts this project had, and it also joins two new entries of a lock file [tried]. It is wrong for code, where it can leave both versions of a line.

### Joined without a conflict, but wrong

`test@t2` runs on the branch with t1 and t2, so it fails there and points to t2. The orchestrator reopens `implement@t2` with the output, as today; it starts from the branch, with both parts. Tests only find what they cover: the review at the end is the second net. If nothing runs after a writing step in a `parallel` part, `haro workflows describe` and `haro doctor` warn that no step checks the joined code.

### Everything else

| | Result |
|---|---|
| Later steps | The same as today: one branch, one diff and the files that each step produced. |
| Reopen | Work not joined yet continues in its folder with its changes. Work already joined starts in a new folder from the branch. An earlier part that is reopened goes first; the others wait. The list cannot be made again while one of its items runs, as today. |
| Cancel, skip | One step, or all with the execution; folders are kept. A pending or failed step can be skipped, and its changes are saved as a patch. |
| Resume | Finished parts still wait for their turn. A part, or a consolidation, whose process died is repeated in its folder. |
| Approvals | One part can wait for an answer while the others go on. Approved commands are for the execution, as today. |
| Commits | One for each step, in the order of the list, on one line. No merges. If the branch already has the same change, the step closes without a commit, as a step without changes today. |
| Tokens | Without conflicts, the same sessions as in sequence. They use up a 5-hour quota sooner. Two agents may write the same helper twice, because neither sees the other. |

**Two costs to know.** `worktree.setup` (for example `npm ci`) runs once for each part. And files that git ignores, such as `node_modules`, stay in the part's folder: if a task adds a dependency, the test must install it (`npm ci && npm test`). Ports and databases are shared, as with read-only steps.

### First version, and what stays out

1. **Before building anything,** try approach 5 once with two real features: it should need no change in Haro, and shows how often this project has independent work.
2. **First version, about 1,350 lines:** groups with `parallel: true`, `after` in the list, and the consolidation step, with its default, its own agents and instructions, or `ask`. It is the case of `complete`.
3. **Then:** the same for included workflows (300 lines), and `consolidate: author` (100), once it is tried that the four CLIs can continue a session that ended. Until then the default already uses the same models, in a new session.

**Out:** consolidating also when git joined cleanly, or once for all the parts; two ordinary steps side by side (put them in a group or a child); testing or reviewing parts before joining; choosing the order by who ends first; joining different executions; turning it on in the `complete` that `haro init` installs.

**Must not change.** Without `parallel`, a step that changes code runs alone in the main folder, with the same order, answers and prompts, whatever `max_parallel` is. `consolidate` without `parallel` is refused. Haro still commits only to the execution's branch.

## The other approaches

**1. Leave it as it is.** No conflicts, and each agent builds on the previous one. It is the right choice for most of the work measured here, and remains the default.

**3. A whole branch for each part.** Same YAML, also `consolidate`; each part runs all its steps on its own branch, and a visible step `c.join` merges it. It saves more, because tests and reviews also overlap: in this project a verification that gave a result took from 2 to 11 min [measured]. But they saw code without the other part, so they must be repeated after joining or they prove little. Reopening a joined part needs a new branch, and every place that assumes one branch with one last commit changes. Approach 2 does not prevent it later.

**4. Same folder, separate files.** Each step would declare `files: [internal/api/**]`. A Go package whose tests pass fails as soon as another file of it is half written [tried]. The files are not separate either: each pair of the three independent features shared from 4 to 6 files, always `README.md`, the guide, the product document and `engine.go` [measured]. Haro cannot stop a command from writing elsewhere, nor tell whose change is whose to commit, reopen or skip. Discarded.

**5. Several executions and a joining one.** `haro run feature` twice works today [measured]; then a workflow would merge both branches, solve, test and review [supposed: not run]. It is one consolidation at the end, which should need no change in Haro. Each execution has its own report, approvals and cancellation. The user pays for one design in each, tells Haro nothing about their relation, and finds problems only at the end. The best option for whole features, and what was done by hand for #69 to #71.

## Decisions for the owner

| | Decision | Recommendation |
|---|---|---|
| 1 | Which approach? | **2**, and keep 5 for whole features. |
| 2 | How does the user ask for it? | **`parallel: true`** on the group, or on each of the included workflows. `max_parallel` alone never does. |
| 3 | In which order do parts enter the branch? | **The order of the list.** The result does not depend on which agent is faster. The cost: a slow first part makes the others wait. |
| 4 | Who solves a conflict if the workflow says nothing? | **A consolidation step, with the agents of the step that wrote the part.** The workflow can name others, or ask you. |
| 5 | When does it run? | **Only on conflict, at each join.** Clean joins are checked by each part's test and one review at the end. |
| 6 | How many attempts before asking you? | **Two for each part.** Each one more needs your approval. |
| 7 | Who says that tasks are independent? | **The step that makes the list, with `after`, and you when you approve it.** |

## What changes in Haro

| File | Change |
|---|---|
| `internal/workflow/workflow.go`, `items.go`, `include.go`, `order.go` | `parallel`, `consolidate`, `after` in items, their validation, the added step (a group that already has a step named `consolidate` is refused only with `parallel`), what `describe` shows |
| `internal/engine/engine.go`, `access.go` | A turn limits closing, not starting; `ready` and `next`; skip and reopen of a part; the attempt limit, and `step allow` for one more (today it accepts only access that an agent asked for) |
| `internal/engine/run.go`, `copy.go`, `close.go`, `internal/gitrepo/gitrepo.go` | A writing step in its own folder, with its own lock, that keeps its changes between attempts; the join, the marks, edits made by hand, moving the branch |
| `internal/engine/items.go`, `prompt.go`, `stats.go`, `doctor.go` | Items with `after`; what the consolidation step receives; "others are working at the same time"; its own row in the figures; the warning |
| `internal/store/store.go` | State version 11: v0.7.0 would ignore `parallel` and run the step in the main folder |
| `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`, `docs/releases/<tag>.md`, `odd/tasks/` | How to use it; "never solve a conflict yourself"; the fixed rules "only read-only steps run at the same time" and "never merges" |

**Riskiest places** [code]:

- Whether a step is read-only decides today, in more than 30 places of the engine, both *where it works* and *whether its changes are kept*. A part needs one without the other. A wrong place would discard work or commit it twice.
- A writing step holds the execution's lock while it runs. In a part it must not, and `test@t1` must be able to run while `implement@t2` writes. The last commit of the execution may only move in a turn, under that lock.
- With a conflict, `implement@t2` is finished but its work is not on the branch. Everything that takes "finished" for "committed" must know the difference: the report, `after`, reopening and recovery.

## How it will be verified

Through the real `haro` binary, simulated agent CLIs and real git. The tests fail today because the new fields are unknown:

- Two items that wait for each other to start: they only pass if they overlap. The same workflow without `parallel` never overlaps, also with `max_parallel: 4`.
- Closing out of turn; commits in the order of the list when the second ends first; `after` makes an item wait.
- A conflict that `consolidate@t2` solves, with its own agents and with the default ones; its prompt has both items, results and diffs; the branch does not move before it is closed. Without a conflict no agent starts.
- Marks left twice, `fail` twice and tests failing twice: each time the third start is refused, `step allow` gives exactly one, and solving by hand or leaving the part out ends the execution, where the join allows it. `ask` starts nothing.
- Files edited after the agent ended are refused without `--accept-changes`. Two parts right apart and wrong together: `test@t2` fails, `implement@t2` is reopened and the execution ends.
- A renamed, a deleted and a new file; reopen, cancel, skip, an approval and a killed process in one part while the other goes on, and in the consolidation; the list made again.
- The comparison with a build of v0.7.0: the same answers and prompts without the new fields, and an execution started by it continues.

**Only the real CLIs can confirm:** that an agent consolidates without losing one side, and whether a new session does it better than the author; that the maker of the list uses `after` well; the memory of two writers that also run tests; two sessions of one account at once.

## Evidence

**Measured, with the project's history.** The three executions of 2026-12-30 started from `9602fa6` and their implementations were closed at 16.5, 16.7 and 23.7 min, design and waits included. Joining them took two real merges, shown again with `git show --remerge-diff`: **both had conflicts**, three in two files. `60e94cd` (#70) had one: both sides added a line at the same place of `first-version.md`. `2ff51b1` (#71) had two: the same place, and neighbouring lines of `gitrepo.go`. `engine.go` was changed by all three and git joined it alone. All three were solved by keeping both sides. Other times come from the dates of commits, so they are upper limits. The time of the test suite is not in the logbooks, so the gain of a four-task list cannot be calculated.

**Tried in new repositories** (git 2.53.0). Two branches from one commit were joined in four ways. A merge and a cherry-pick, which approach 2 would use, gave the same result in every case:

| Case | Merge, cherry-pick | Plain patch | Patch with `--3way` |
|---|---|---|---|
| Same file, different places | joined | joined | joined |
| The same line, or neighbouring lines | conflict | refused | conflict |
| A file created by both: different / equal | conflict / joined, with nothing to commit | refused | conflict / joined |
| Renamed by one, changed by the other | **joined, in the new name** | refused | **conflict** |
| Deleted by one, changed by the other | conflict | refused | conflict |
| Lock file, both add an entry: normal / `merge=union` | conflict / joined | refused | conflict / joined |
| A function changed by one, called by the other | joined; each part passes, **together it does not compile** | joined | joined |
| A limit changed by one, used by the other | joined; each part passes, **together a test fails** | joined | joined |

- **Solving without `git add`:** git still listed the file as in conflict, until it was added. **Joining in a copy and moving the branch after:** the main folder followed, clean, with one line of history.
- **The three real executions, joined again in the six possible orders:** always the same three conflicts, in the same two files. So the order does not avoid them, and it can be the easiest one to understand. With `merge=union` in the product document, only the one of `gitrepo.go` was left, also in every order.

**Not checked:** any consolidation by a real agent; continuing a session that ended; whether the three real executions compile together before someone solves `gitrepo.go`; marks that also show the original version; a file deleted by one part, which has no marks, so Haro would name it and ask the agent to keep or delete it; generated files other than a lock file, which are better generated again; and Windows.

## Pull requests

1. Lists in parallel: `parallel: true` and `after`, a folder for each part, joining in turn. With a conflict, the user decides (`consolidate: ask` is the only way yet).
2. The consolidation step: its default, its own agents and instructions, two attempts and one more with approval.
3. The same for included workflows.
4. `consolidate: author`, once it is tried that each CLI can continue a session that ended.

The first release with any of them needs a rehearsal with real agents that includes a real consolidation.

## Progress

- The v0.8.0 rehearsal found a conflict caused by three parts generating different copies of `.atl/skill-registry.md`. Haro now reports paths created by both sides and suggests `.atl` when the whole hidden folder was absent from the start commit. The orchestrator reports the hint while consolidation proceeds. Adding the entry takes effect on the next command, and committing removal of the tracked file lets later parts join without consolidation.
- Configuration loading normalizes `worktree.ignore` for serial steps, list parts, and included workflows. Patch publication uses a project lock around publishing by hard link or falling back to a rename, so concurrent Haro writers preserve complete evidence and reuse or number patches as before.
- Focused tests verified staged clones stay out of parallel joins, ignored files are saved as evidence, and conflicts follow the documented recovery paths. The patch test forced link failures alongside successful links. The focused tests, `go vet ./...`, and lint on the changed packages passed.

- PR 4 adds `consolidate: author` for conflicts and records why a new session starts when Haro cannot reuse the writer's. See [the PR 4 log](parallel-writing-pr4.md).

- PR 3 extends ordered joins and consolidation to parallel included workflows. See [the PR 3 log](parallel-writing-pr3.md).

- PR 1a adds parallel list items and ordered joins with reopen or skip on conflict. PR 1b retains those choices and adds manual resolution and `consolidate: ask`.
- PR 2 adds conflict-only consolidation with configurable agents and instructions, an attempt budget, and shared Git refs for recovery snapshots. A new writer close decides consolidation again, while restoring unchanged work keeps its state and repair feedback.
- PR 2 decides the consolidation step from the present closes of all its item's writers, whatever their order: rewriting another writer keeps a repair request for work that is still present, reopening the solved part lists the consolidator with the cascade, and an accepted failed draft keeps the consolidator as its author.
- PR 2 derives consolidation state from open conflicts, current writer closes and the repair requested for a specific close. It preserves that repair through another writer's conflict and attributes solutions from folder contents.
- PR 2 saves skipped repair drafts, preserves contributions through repeated conflicts, and keeps conflict choices and reopen feedback available to the user.
- PR 1b adds marked conflict folders, manual closes, join results in reports, and warnings for unchecked joined code. See [the PR 1b log](parallel-writing-pr1b.md).
