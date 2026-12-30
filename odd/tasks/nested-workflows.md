# Nested workflows: analysis

Status: analysis of 2026-12-30, requested by the project owner. Nothing is implemented. The product definition lists composition under "Later versions".

## Is it possible?

Yes, and at a moderate cost. The earlier core had it (`v2-composicion` in [the acceptance contract](../../deltas-acceptance.md), 11 criteria, all met), and the current core already does the hard part for groups: `workflow.Repeat` turns the steps of a `for_each` group into ordinary steps with their own names, dependencies and artifact folders, and the rest of Haro does not know where they came from.

The same rule works here: **a nested workflow is replaced by its steps when an execution starts.** There are no child executions. One execution keeps one branch, one worktree, one report, one cost and one state.

## What it would be good for

In this repository, `feature` and `complete` each keep their own copy of similar verification and review steps. With nesting, a project writes `review` once and uses it from both. It also lets people share a piece of a process, for example a security review, and not only whole workflows.

It is not needed to repeat steps (`for_each` does it) nor to run them at the same time (`read_only` does it).

## How it would look

```yaml
# .haro/workflows/feature/workflow.yaml
steps:
  - {id: implement, type: agent, ...}
  - id: review
    workflow: reviews            # .haro/workflows/reviews
    depends_on: [implement]
    with: {spec.md: design.md}   # its input spec.md is our design.md
  - id: publish
    type: command
    depends_on: [review]         # waits for all its steps
    requires: [review/findings.md]
```

```yaml
# .haro/workflows/reviews/workflow.yaml
inputs: [spec.md]
outputs: [findings.md]
steps: ...
```

`haro status` shows `review.risk`, `review.reliability` and so on, and every command accepts those names.

## Rules

- **Names.** A step is `<node>.<step>`. Today no id can have a dot, so names cannot collide, and the same workflow can be used twice.
- **Artifacts.** Each inclusion keeps its files in the folder `<node>/`, as items do. The step's instructions keep naming `findings.md`; Haro already tells the agent the full path.
- **Contract.** A workflow says what it needs (`inputs`) and what it offers (`outputs`). The one that includes it can use only that. Without this, changing a shared workflow breaks others without notice.
- **Order.** Its first steps wait for what the node depends on. What depends on the node waits for all its steps.
- **Reopening and skipping** act on steps, as now: only what really depends on the reopened step goes back.
- **Cycles** (`a` includes `b`, which includes `a`) are refused when the workflow is read, before anything runs.
- **Orchestrator's guide.** The `instructions.md` of each included workflow has to reach the orchestrator, marked with the node it is about.

## What changes in Haro

| Part | Change |
|---|---|
| `internal/workflow` | Load the included files, check the contract and the cycles, replace the node by its steps. Most of the work. |
| `internal/engine` | Little: the stored definition is already the expanded one. The report and the stats should group by node. |
| Stored state | No new tables. To check first: what an earlier Haro does with an execution whose steps have a dot in the name. If it does not manage it well, a new state version makes it refuse clearly. |
| Comparisons | A nested step can be compared like any other, because it is an ordinary step. |

Estimate: two pull requests of about 400 lines with their tests, one for loading and one for the report, stats and documents.

## Limits of a first version

- One level: an included workflow cannot include another. It covers the known uses, and allowing more later breaks nothing.
- No inclusion inside a `for_each` group, nor groups inside an included workflow that is used twice.
- Only workflows of the same project, by name. Never by URL or from outside `.haro`: a workflow runs commands.

## Recommendation

Do it, after the complete workflow is part of `haro init`. That workflow is the one that will show whether people want to reuse parts of it. Two decisions belong to the project owner: whether the contract is mandatory (recommended: yes), and whether one level is enough to start (recommended: yes).
