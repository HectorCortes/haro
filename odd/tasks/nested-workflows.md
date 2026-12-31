Approved by the owner on 2026-12-30.

# Nested workflows: design

A step can be another workflow of the project. When an execution starts, that step is replaced by the steps of the other workflow, which can have children of its own. The same file also runs alone with `haro run`.

Words used here: the **parent** has a step of `type: workflow`, the **node**; the workflow it names is the **child**.

**How sure this is.**

- **[code]**: read in the current code, which is exactly `v0.6.0`.
- **[tried]**: seen with a prototype in the scratch folder, through the real `haro` binary and the simulated agent CLIs of `e2e/`. It has three levels, a group in the middle one, children side by side, and everything below except where it says otherwise. All existing tests pass with it. Of the 58 answers and prompts that `TestSameAnswersAsAnotherBuild` compares with v0.6.0, two differ, both by one error text (point 8). The prototype is not part of the result.
- **[supposed]**: not checked.

## Decisions for the owner

| | Decision | Recommendation |
|---|---|---|
| D1 | Is the contract mandatory? | **Yes.** A file crosses the border only through `inputs` or `outputs`. Without those lists nothing crosses, so there is nothing to write when there is nothing to share. |
| D2 | When is an input optional? | **When the child's steps have it in `uses`.** In `requires` it is mandatory, and the child cannot run alone. No new setting. |
| D3 | Must an input be mapped when both names are equal? | **Yes** (`with: {spec.md: spec.md}`). Otherwise files would be connected by accident. |
| D4 | Groups (`for_each`) inside a child? | **Allow.** It costs about 15 lines, and without it `complete` cannot be a child. |
| D5 | A child inside a group? | **Not now.** See point 3. |
| D6 | A limit of depth? | **No.** Limit what depth can cause: 200 steps in total and 80 characters per full name. |
| D7 | How does a review see work that is already on a branch? | **A new option, `--since <ref>`.** See point 5. |
| D8 | Does `haro stats` add the figures of a child used from two parents? | **No.** See point 7. |
| D9 | State version 10, with no way back to v0.6.0? | **Yes.** v0.6.0 crashes on these executions. See point 9. |
| D10 | Change the `feature` and `complete` workflows now? | **No.** See point 11. |
| D11 | Children that change code go one after another. Does that include the parent's ordinary steps that change code? | **Yes.** Otherwise one of them could run between `b.implement` and `b.test`, which is the same problem. See point 3. |
| D12 | The first child is reopened when the second is half done. Which goes first? | **The reopened one**, and then the second continues. See point 3. |

## Corrections to the analysis

| `odd/tasks/nested-workflows.md` says | What is true |
|---|---|
| One level is enough | The owner wants several. Expanding from the bottom up needs no more code than one level. [tried] |
| "The step's instructions keep naming `findings.md`; Haro already tells the agent the full path." | Only for what the step produces. An input appears as `check/spec.md` while the instructions say `spec.md`, and a command gets no path at all. Point 2 solves it. [code] |
| Engine: "little" | Right in size (about 110 lines), but it must resolve inputs, tell agents and commands where the files are, and raise the state version. |
| "The report and the stats should group by node." | Not needed: the steps are together and share a prefix. |
| Groups in a child are a problem when it is "used twice" | They are not: every name has the prefix. [tried] |
| "No id can have a dot, so names cannot collide." | True for ids. Folders can collide: a step could produce `check/x.md` beside a node `check`. That folder is reserved, as for groups. |
| `feature` and `complete` keep copies of similar verification and review | Verification is similar. The reviews are not: in `feature` a defect is `fail`; in `complete` it is `pass` and another step corrects it. |
| Do it after `complete` is part of `haro init` | Already so (#69). |
| Two pull requests | Four, one of them for `--since`. |

Differences with `v2-composicion` in `deltas-acceptance.md`, which describes a later design: `with` replaces `bindings` (F-04); a workflow with `inputs` or `outputs` can run alone (F-03 and U-03 treat it as only includable); and reopening follows `depends_on`, as today, not which files feed which step (F-06). `type: workflow`, several levels and static cycles match it. `first-version.md` prevails and will record the differences.

## 1. What the user writes

```yaml
# .haro/workflows/feature/workflow.yaml
steps:
  - {id: design, type: agent, ..., produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], ..., requires: [design.md]}
  - id: check
    type: workflow
    workflow: reviews             # .haro/workflows/reviews
    depends_on: [implement]       # after another step
    with: {spec.md: design.md}    # its input: our file
  - id: publish
    type: command
    depends_on: [check]           # waits for all its steps
    requires: [check/risk.md]     # <node>/<output>
    run: cat .haro/artifacts/check/risk.md
```

```yaml
# .haro/workflows/reviews/workflow.yaml
version: 1
description: Review a change.
inputs: [spec.md]
outputs: [risk.md]
steps:
  - {id: risk, type: agent, read_only: true, ..., uses: [spec.md], produces: [risk.md]}
  - {id: tests, type: command, read_only: true, run: go test ./...}
```

- A node has only `id`, `type`, `depends_on`, `workflow` and `with`. Agents and models are those of the child; `haro step run --model` still changes them for one run.
- `inputs`: files that its steps use and none of them produces. `outputs`: files that its steps produce and a parent can use. `with` maps an input of the child to a file of the parent, which can be one of the parent's own inputs.
- `with` can take the output of another node: `with: {spec.md: first/risk.md}`. [tried]

### Optional and mandatory inputs

| The child's steps have it in | Not given by the parent, or run alone |
|---|---|
| only `uses` | Optional. The step runs without the file. |
| `requires` of some step, or `for_each` | Mandatory. The parent is refused, and the child cannot run alone. |

`uses` keeps its present meaning, "it may be missing", and gets one more reason for it. The agent reads [tried]:

```
# Artifact: spec.md

(not given: this workflow runs without this file. Do the step from the task and the rest of this text.)
```

No empty file is left, and one with that name from earlier is removed [tried]. A command must check that the file exists. The user gives a specification to a review that runs alone as the task: `haro run reviews --task-file docs/spec.md`.

With several levels, **being mandatory goes up**. If a grandchild needs a file in `requires` and the child gives it one of its own inputs, that input is mandatory in the child too, although its own steps only have it in `uses`. So a missing file is always found before anything runs, never at the lower step. An optional input not given at the top reaches every lower level as "not given". [tried]

`haro run` of a workflow with a mandatory input creates nothing [tried]:

```json
{"error": {"code": "workflow_needs_inputs",
  "message": "workflow reviews cannot run on its own: reviews needs \"spec.md\", because its step risk has it in requires. Run a workflow that includes it, or move the file to uses there so that it is optional"}}
```

Run alone, steps have their plain names (`risk`, `.haro/artifacts/risk.md`) and `outputs` has no effect.

## 2. Names and files

**One rule: a child has its own folder, where its files and its inputs have the names it knows.** With `release` → `security` → `assess`:

| | Run alone | As `check` | Two levels down |
|---|---|---|---|
| step `risk` | `risk` | `check.risk` | `release.security.risk` |
| `produces: [risk.md]` | `risk.md` | `check/risk.md` | `release/security/risk.md` |
| input `spec.md` | not given | `check/spec.md`, a copy of the closed `design.md` | `release/security/spec.md`, a copy of the same `design.md` |
| step of a group, item `t1` | `implement@t1` | `check.implement@t1` | `release.security.implement@t1` |
| what it produces | `task/t1/note.md` | `check/task/t1/note.md` | `release/security/task/t1/note.md` |

Files are in `.haro/artifacts/`. `instructions` and `skills` are read from the child's folder and from `.haro`, as now. `folders` do not change. `result.json` and `changes.diff` stay where they are; Haro gives their paths.

- **Agents** get the content of each input, the full path of what to produce, and one new line: `The files that the instructions of this step name are in <worktree>/.haro/artifacts/release/security.` Instruction files are not changed.
- **Commands** get `HARO_ARTIFACTS`: the folder of the node, or `.haro/artifacts` in a step that is not nested. `cat "$HARO_ARTIFACTS/spec.md"` then works in every case. The folder exists before the step starts. [tried]
- `{artifact:...}` references do not exist in the current code [code], and none are added.
- If the step behind an input is skipped, `uses` and `requires` behave as today, at any level. [tried]

**Dots.** The node of a step is what comes before the *last* dot. No code of the engine cuts names at a dot today [code]; the two places that cut at `@` stay right, because items have no dots. `sweepScratch` relies on "step names have no dots": the scratch folder of a step `check.haro` would look like one of its marks, so it will look only at files.

**Lengths.** The full name is part of two folder names (the copy of a read-only step and the evidence) and its node is repeated in the artifact path. With the limit of 80 characters, a typical path stays under the 260 of Windows by my estimate. Real names are shorter: `release.security.readability` has 28. The limit does not apply to steps that are not nested.

**How it is stored.** The definition has the replaced steps, each with `"from": "<its workflow>"`, and one map that goes straight to the original file, whatever the levels [tried]:

```json
"given": {"release/spec.md": "design.md", "release/assess/what.md": "design.md"}
```

`Workflow.Producer` looks there first, so dependencies, ownership of files and reading artifacts keep one path.

## 3. Order, children side by side and groups

- The steps of the child without `depends_on` wait for what the node depends on. What depends on the node waits for **all** its steps.
- `read_only` steps run at the same time as today, with the same `max_parallel`.

### Two children side by side: how are their changes joined?

**There is nothing to join.** All steps work on one branch, and Haro never runs two steps that change code at the same time [code]. What the parent writes decides the rest:

```yaml
steps:
  - {id: b, type: workflow, workflow: backend}
  - {id: c, type: workflow, workflow: frontend}
  - {id: verify, type: command, depends_on: [b, c], run: make test}   # both, together
```

| `b` and `c` | What happens |
|---|---|
| Both only read | Their steps run at the same time, each in its own copy, up to `max_parallel` for the whole execution. `verify` can have `b/risk.md` and `c/risk.md` in `requires`. [tried] |
| Both change code | One complete child after the other, in the order of the file. `c` works on top of the commits of `b`, and `verify` sees both. [tried] |
| One only reads | It does not wait and nobody waits for the whole of it. Its steps read the last commit, which can be between `b.implement` and `b.test`. If it must see `b` finished, it needs `depends_on: [b]`. [tried] |

**The rule for order.** A node *changes code* if any of its steps, at any level, is not `read_only`. That includes a command that only runs tests and does not say `read_only: true`. Such a node is never mixed with another node, a group or an ordinary step that changes code (D11). When no dependency says which goes first, it is the order of the file, but always after what each one depends on: if `b` depends on `d`, and `d` is written after `c`, the order is `c`, `d`, `b`. This cannot block itself. [tried]

- **Two ordinary steps** keep today's behavior, so workflows without nodes do not change.
- **More levels** follow the same rule at each one: the children of a child are ordered among themselves, and the whole child is ordered in its parent. [tried]
- `c` waits even if `b` cannot start yet, for example because it waits for an approval. The items of a group already behave so.
- The reviews inside `c` get the diff of the whole execution, so they see the changes of `b` too, as every later step does today. [code]

**How.** `Step.After`, which already orders the items of a group, fits. The steps of the later child get all the steps of the earlier one there. Two changes:

- It is stored (`"after"` in the definition), because it comes from the file and not from the list of a group.
- Every step of the child has it, not only the first as in groups. Otherwise reopening `b` would let `c.test` run in the middle.

It is not a dependency: reopening `b` does not reset `c`, and an output of `b` still needs `depends_on` to be used.

**`haro steps next`** offers only `b.implement` at the start, then `b.test`, and `c.implement` when `b` ends. Asking for `c.implement` before gives the present answer [tried]:

```
c.implement depends on unfinished steps: b.implement, b.test, b.review
```

**When something goes wrong in `b`:**

| What happens | Result [tried, except the last] |
|---|---|
| A step of `b` fails | `c` does not start. `b` is repeated, reopened or skipped as today. |
| A step of `b` is skipped | It counts as done. `c` starts when no step of `b` is left. |
| `b` is reopened and `c` has ended | `c` stays closed, and `b` works on top of it. |
| `b` is reopened and `c` is half done | The closed steps of `c` stay closed. `b` goes first, complete, and then `c` continues (D12). This is also the way out when `c.test` fails because of a defect in `b`. |
| The same, and a step of `c` waits to be closed | That step is closed or repeated first, because its work is in the worktree. Then `b`. |
| The same, and a step of `c` is running | It ends first, or is cancelled. |

In the fourth case `b.test` runs with the closed commits of `c` in the branch: reopening never removes commits [code]. The step after both is what checks the result.

The fifth case needs a small correction. Today, with the items of a group, `next` offers `step run <step> --feedback` for the step that waits to be closed, and `step run` refuses it with `dependencies_pending` [tried]. A step that waits to be closed will ignore `after`.

### Groups

- **Groups inside a child work** [tried]: the list can be made in the child or come from the parent through an input, one or two levels up. The agent that makes the list is told its format, and items that do not change are kept when the list is made again. The `complete` of `haro init` runs as a child without changing its file; I tried it up to its first item. What a group produces cannot be an output, because there is one per item.
- **A child inside a group is refused** (D5). Its inputs would have a different source for each item, and a child with a group would be a group inside a group, which Haro does not have. I estimate 60 to 80 lines and one more exception for the user to learn. Adding it later breaks nothing.

## 4. Commands on nested steps

Every command takes the full name: `haro step run <execution> release.security.risk`.

| Command | Result |
|---|---|
| `reopen` | By dependencies, across levels: `reopening release.plan also resets release.implement@t1, ..., release.assess.risk, release.sum; repeat with --cascade to accept`. A step beside it stays closed, and so does a child beside it (point 3). [tried] |
| `skip` | One step at a time [tried], or a group without a list, as today [code]. |
| `allow` | Works; the approval is for the execution. [tried] |
| `cancel`, `resume` | Work, for one step or the execution. [tried] |
| `compare` | Works, also with an input from two levels up or one not given, and for a step that goes after another child [tried]. A command that depends on a node is a check only if the node has a single step; otherwise it is in `not_checked`. |

Acting on a whole node does not work. The answer names its steps [tried]:

```
release.assess is an included workflow; name one of its steps: release.assess.risk, release.assess.tests
```

There is no new step state. A nested step that fails, is refused an approval or repeats the same problem ends as any other.

## 5. Reviewing work that already exists

Today `haro run reviews --branch feature/x` starts at the tip of the branch, so there is no diff; `--base` is refused with `branch_exists`; and if the user is on that branch, `branch_in_use` [code, tried]. A review alone would see nothing.

**`--since <ref>`: the diff that agents read starts where the work left `<ref>`** (the last commit in common), instead of where the execution starts. It changes nothing else and goes with the present options [tried]:

| The user writes | Works on |
|---|---|
| `haro run reviews --since main` | a new branch from the current commit. The user can stay on `feature/x`. |
| `haro run reviews --base feature/x --since main` | a new branch from `feature/x` |
| `haro run reviews --branch feature/x --since main` | `feature/x` itself, if it is not checked out |

```
# Changes so far

The diff of the work done since main, from before this execution, and of everything earlier steps changed is in <...>/changes.diff. Read that file instead of running git.
```

- Later commits of `main` are not in the diff. Uncommitted changes are not either, and the existing warning says so.
- The report still lists only what this execution did, and `outside_commits` does not list the earlier work. `status` and `report` add `"since": {"ref": "main", "commit": "..."}` (`report` not in the prototype). Only the commit found at the start is used, so nothing changes if `main` moves.
- `haro compare` gives candidates the same diff.
- It is stored in the definition; no table changes.

| Mistake | Code and message |
|---|---|
| Nothing to see | `nothing_since`: `the execution would start at commit 6dc93ba, which has nothing that main does not have; name the branch with the work with --base <branch>` |
| Not a commit, or no common history | `invalid_since`: `"nope" is not a commit with history in common with where this execution starts` |
| `--base` on an existing branch | `branch_exists`, as today, and now it adds: `; to show agents the work it has since main, use --since main` (not in the prototype) |

Both new errors create nothing. **Why not accept `--base` there?** It would remove a protection: today someone who asks for a new branch and names one that exists is stopped. It would also put the earlier work in the report as if the execution had done it.

## 6. Guide for the orchestrator

`instructions` in `haro run` and `workflows describe` has the text of the parent, then one part for each child with an `instructions.md`, at any level, with the full path of its node [tried]:

```
# Included workflow: deep, as release.assess

Where this part names a step `x`, its full name is `release.assess.x`. Its files are in `release/assess/`.

Run risk and tests at once.
```

The included text is not rewritten: changing names inside prose would be guessing.

## 7. Status, report, usage and stats

- `status`, `report` and `usage` list nested steps where the node was, as ordinary steps. There is one total and no subtotal per node. Commits say `haro(feature): check.fix`.

```json
{"id": "release.assess.risk", "type": "agent", "status": "pending", "depends_on": ["release.task"], "read_only": true}
```

- `depends_on` of a step after a node lists all the steps of the node. With large children `status` is longer, not different. It does not list `after`, as today with items; `ready` and `next` already take it into account.
- **`haro stats` counts a nested step under the workflow that was run**: `feature` / `check.risk`, `complete` / `check.risk` and `reviews` / `risk` are three rows, **not added together**. The README says that workflows stay separate because their tasks differ, and that is as true of a review of small changes as of large ones. It also keeps totals free of double counting. `--workflow reviews` shows only the times that it ran alone.
- `from` is stored, so adding them could be offered later, also for past executions. Moving a step to a child gives it a new name, so its earlier figures stay in the old row.

## 8. Errors

They appear before anything runs, in `run`, `describe`, `list` and `doctor`, with code `invalid_workflow`. The message says which workflow was asked for and, if the mistake is in another file, that file and its level:

```
workflow release: .haro/workflows/deep/workflow.yaml, included as security.assess: steps.tests.type: must be "command", "agent" or "workflow", found "comand"
```

All were seen with the prototype [tried]. After that start:

| Mistake | Message |
|---|---|
| Missing workflow | `steps.check.workflow: there is no workflow "nothing" in .haro/workflows` |
| No `workflow` | `steps.check.workflow: required; it is the name of a folder in .haro/workflows` |
| Cycle, of any length | `steps.again.workflow: cycle: a -> b -> c -> a` (itself: `a -> a`) |
| Mandatory input not mapped | `steps.check.with: reviews cannot work without "spec.md": its step risk has it in requires; say which file it is` |
| The same, needed lower | `steps.release.with: security cannot work without "notes.md": its step assess gives it to deep as "extra.md", and there the step tests has it in requires; say which file it is` |
| Unknown input | `steps.check.with: "other.md" is not in the inputs of reviews (spec.md)` |
| Mapped to nothing | `steps.check.with: no step produces "nope.md"` |
| Mapped to a step that may not be done | `steps.check.with: "design.md" comes from design, which is not in depends_on` |
| Output not declared | `steps.publish.requires: "check/tests.md" is not in the outputs of reviews (risk.md)` |
| Output that no step produces | `outputs: no step produces "nope.md"` |
| Output of a group | `outputs: "note.md" is produced once for each item of task, so it cannot be an output` |
| Input also produced | `inputs: "risk.md" is also produced by risk` |
| Input that nobody uses | `inputs: no step uses "more.md"` |
| Repeated input (`outputs` the same) | `inputs: "spec.md" is repeated` |
| Reserved name | `inputs: "result.json" is reserved for Haro` |
| Same id for a step and a node | `steps.check: duplicate id` |
| File in the folder of a node | `steps.implement.produces: "check/x.md" is in a folder reserved for the files of check` |
| Depends on an inner step | `steps.publish.depends_on: "check.risk" is a step of an included workflow; depend on check` |
| Other fields in a node | `steps.check.type: a workflow step has only id, type, depends_on, workflow and with` |
| `workflow` or `with` in another step | `steps.plan.type: workflow and with only apply to steps of type "workflow"` |
| Node in a group | `steps.x.type: a workflow cannot be included inside a group` |
| Name too long | `steps: assess.rrr... is a name of 97 characters; with included workflows the limit is 80` |
| Too many steps | `steps: with the included workflows there are 256; the limit is 200` |

The last one is needed even with short files: 40 workflows that each include the next one twice would be 2^40 steps. It is refused at once.

Not giving an optional input is not an error, so forgetting it shows only in the prompt and in its absence from `given`.

## 9. Compatibility

**What exists does not change.**

- The new fields are errors today, so no valid workflow has them. Without them, the stored definition is the same: all are omitted when empty. `after` is only filled when there is a node.
- Executions started by v0.6.0 continue: `TestExecutionOfAnotherBuildContinues` passes with it as the older build. [tried]
- Three things reach existing workflows:
  - Commands receive `HARO_ARTIFACTS`; a step that sets it in its own `env` keeps its value.
  - The error for an unknown type now says `"command", "agent" or "workflow"`.
  - Repeating the step of an item that waits to be closed is accepted after an earlier item is reopened. Today it is refused although `next` offers it (point 3).

**v0.6.0 with these executions, if the state version stayed at 9** [tried]: `step run` **crashes** (nil pointer in `session.inputs`, `internal/engine/close.go:401`) with a nested input and also with an optional one not given, even in a workflow with no children. It would also ignore `since` and show no diff, and ignore `after` and mix two children [code].

**So the state version goes to 10**, without table changes, as versions 8 and 9 did. v0.6.0 then answers, for every command that opens the state: `open state: state version 10 was written by another version of haro`. [tried]

The cost: once the new version opens a project, even with `haro status`, v0.6.0 cannot open it again. The release notes must say so.

In a team, v0.6.0 rejects the files that use this (`field workflow not found in type workflow.Step`). Its other workflows keep working.

## 10. `doctor`, `list` and `describe`

- **`describe feature`** shows what will run: the replaced steps, `from`, `given`, `after` and the joined guide. `after` is where the user sees the order that Haro chose for two children. `describe reviews` shows its `inputs` and `outputs`.
- **`list`** adds `needs` to a workflow that cannot run alone, with its first mandatory input, so the orchestrator does not choose it. Optional inputs are not listed there.

```json
{"name": "reviews", "description": "Review a change.", "valid": true, "needs": "spec.md"}
```

- **`doctor`** already validates every workflow, children included. It skips steps with `from` when it looks for missing CLIs, so each problem appears once, under the file to edit. An invalid child gives an error for itself and one for each workflow that includes it, all with the advice to fix the child's file. [tried]

## 11. The included workflows

No change now, neither in this repository nor in `haro init`.

- The two reviews have different contracts, and the instructions of `verify` name different files and ask different things. Sharing them would cost a third folder, new step names and separate `haro stats` rows.
- `haro workflows add feature` would have to install the child too.
- `complete` can already be used as a child as it is, for example followed by a review of the project.

A `reviews` workflow that a user runs alone with `--since` may be worth adding to `haro init` later, once someone has used one.

## What changes, by file

| File | Change |
|---|---|
| `internal/workflow/include.go` (new, about 215 lines) | Load the child, cycles, contract, replacement, limits, guides, location of errors |
| `internal/workflow/order.go` (new, about 45 lines) | Which nodes change code, and what each one goes after |
| `internal/workflow/workflow.go` | New fields; `After` is stored; validation of nodes, `inputs` and `outputs`; which inputs are mandatory; `Producer` through `given` |
| `internal/workflow/items.go` | Folder of the items of a nested group; the steps of its items also go after what the group goes after |
| `internal/engine/start.go` | `workflow_needs_inputs`; `--since` |
| `internal/engine/close.go` | Read an input under its real name, or as not given; create the node's folder; `since` in the report |
| `internal/engine/changes.go` | Start of the diff and its text |
| `internal/engine/prompt.go`, `run.go` | The new line and the "not given" text; `HARO_ARTIFACTS`; naming a node in `step wait` |
| `internal/engine/compare.go` | Inputs under their real name or not given; start of the diff |
| `internal/engine/engine.go` | `needs`, `since`, the message for a node; a step that waits to be closed ignores `after` |
| `internal/engine/doctor.go`, `scratch.go` | Skip steps with `from`; the file to fix; look only at files |
| `internal/gitrepo/gitrepo.go`, `internal/cli/cli.go` | Last commit in common; `--since` and its help |
| `internal/store/store.go` | Version 10 |
| `README.md`, `internal/project/guide.md` | How to write a child, inputs, two children side by side, `--since`; how to drive them |
| `docs/product/first-version.md` | New items in "Included"; the "Branches" table; composition leaves "Later versions" and the differences with earlier documents |
| `docs/releases/<tag>.md` | The new feature and the state version |
| `odd/tasks/nested-workflows.md`, `earlier-ideas.md` | Corrections, decisions and evidence |

Text for `guide.md`:

> A step named `check.risk` is the step `risk` of a workflow included as `check`. Drive it like any other, with its full name. The instructions of each included workflow come after those of the main one. Included workflows that change the project go one after another, complete, in the order that `after` shows in `haro workflows describe`; follow `haro steps next`. A workflow with `needs` in the list cannot run on its own. To review work that is already on a branch, add `--since <the branch it came from>`; Haro creates a new branch, and the user can stay on theirs. If the user has a specification, pass it as the task.

## Pull requests

The prototype has about 550 changed lines of code, so the total with tests and documents is about 1,450. Lines below are estimates.

**1. `feat: show agents the work a branch already has`** (about 250). `--since` and state version 10. Useful alone, with any workflow.
- Tests: the three commands of point 5, with commits on `main` after the branch: the diff has the work and not those commits; the report has neither; `compare` gives the same diff; both errors create no execution or branch. In `internal/store`, a state of version 9 opens.

**2. `feat: declare the files a workflow receives and offers`** (about 350). `inputs`, `outputs`, optional and mandatory, `workflow_needs_inputs`, `needs`. Useful alone: an input in `uses` can be absent.
- Tests: a table of invalid contracts; an optional input alone, for an agent and for a command, with a stale file in the folder that must go; a mandatory one is refused and creates nothing; `compare` of a step with an input not given.

**3. `feat: use a workflow as a step of another`** (about 650). Several levels, names, files, prompt, `HARO_ARTIFACTS`, guides, cycles, limits, and the order of children that change code. Groups in a child are refused until the next one. It goes over 400 because without any of these parts a nested execution would run wrongly; without the order, two children could mix their changes.
- Tests: the example of point 1 to the end, checking prompt, command output, artifact names, order, `instructions` and branch; the same child file alone and as a child; three levels with an input that goes down two, given and not given; the mandatory input of a grandchild; the table of point 8 at the first and at the third level; one child used twice, one feeding the other; two rows in `stats`.
- Tests of children side by side:
  - Two that only read: each one waits for the other to start, so they pass only if they run at once; the next step gets both outputs.
  - Two that change code: `ready` after each step; `c.implement` is refused before its turn; `b.test` sees only the files of `b`.
  - The table of point 3: a failure, a skip, and `b` reopened with `c` ended, half done, waiting to be closed and running; and `b` reopened because `c.test` failed.
  - `b` depends on a step written after `c`; an ordinary step and a group of the parent beside a node; a child that only reads beside one that writes; children of a child. Each runs to the end following only `ready`.
  - With a group and no nodes, repeating the step that waits to be closed after an earlier item is reopened.

**4. `feat: allow groups in included workflows`** (about 300). Groups in a child, comparisons with inputs by their real name, `doctor` without duplicates, the message for a node, the scratch sweep. Until then, comparing a step with a mapped input is refused with `missing_artifact` and creates nothing [code], and `doctor` repeats problems.
- Tests: a list made in the child and one from two levels up; making it again keeps equal items; a child with a group that goes after another child; `complete` of `haro init` as a child; compare a nested step, and a nested command as a check; `doctor` with a missing CLI and with an invalid child; reopen with `--cascade`, approval, skip, cancel and resume; a scratch folder `check.haro` is not swept.

## Verification

- **Fail today**: every new test. The fields and `--since` do not exist, and the last test of pull request 3 fails with `dependencies_pending`. The tests write only YAML files, commits and what the simulated agents do; names, paths, order and state come from the binary.
- **Must stay equal**: `go test ./e2e -run AnotherBuild -base <v0.6.0>` in each pull request, besides the usual gate. The only accepted difference is the text for an unknown type, from the third on.
- **Not covered by the prototype**: Windows paths, `-race`, the added text of `branch_exists`, `since` in the report, and reopening `b` while a step of `c` is running.
- **Only the real CLIs can confirm** [supposed to work]:
  - that models follow instructions that say `spec.md` when the file is `release/security/spec.md`. The content is in the prompt, and steps of groups already write in subfolders;
  - that a review does useful work when `spec.md` is not given;
  - that an orchestrator uses the full names when an included guide says `risk`.

  Before the release, run one review with Claude Code and one with OpenCode, each alone with `--since` and as a child.

## Left out

- **Changing code at the same time in several branches and merging them.** Conflicts would need another agent. A merge without conflicts can still be broken, so the tests would have to run again. And reopening one child after the merge would mean undoing its part.
- A child inside a group.
- Workflows from outside the project.
- Giving files on the command line, or taking them from an earlier execution. The owner discarded both.
- Default mappings, and changing agents, models or other settings of the child from the node.
- Choosing the order of two children in any way other than their place in the file or `depends_on`.
- Skipping or reopening a whole node; subtotals per node; adding figures of a child across parents.
- Including uncommitted changes in `--since`.
- Installing children with `haro init` or `haro workflows add`.

## Progress

1. Implemented `--since` and the upgrade to state version 10. The new end-to-end tests failed before implementation and now pass, along with the v0.6.0 transcript and stored execution checks.
2. Implemented workflow input and output declarations, mandatory-input refusal and `needs`, and handling of absent optional inputs in steps and comparisons. The new end-to-end tests failed before implementation and now pass, along with the v0.6.0 transcript and stored execution checks.
3. Implemented nested workflow steps with explicit artifact mappings, scoped files and guides, validation, and ordering for steps that change the project. The new regressions failed before implementation and pass with simulated agents. The v0.6.0 transcript has only the approved unknown-type wording change, and a stored v0.6.0 execution continues.
4. Implemented groups in included workflows, mapped and absent comparison inputs for candidates and judges, deduplicated CLI diagnostics, node-name errors, and a file-only scratch sweep. The new end-to-end regressions failed before implementation and pass with simulated CLIs. The v0.6.0 transcript and stored-execution checks pass.
5. Implemented `at_the_same_time` for workflow descriptions, a note for concurrent read-only starts, and warnings with recovery instructions when read-only changes are discarded, including after a detached command. The new end-to-end regressions failed before implementation and pass after it. The v0.6.0 comparison is pending because exporting that tag requires approval.
