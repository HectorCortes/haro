# Parallel writing PR 3

Parallel include nodes use the same detached worktrees, join journal, conflict records and consolidation decision as list items. The loaded definition records the enclosing nodes, close order and which lists stay in item order. Child work can start before its turn. A writing join and a command that uses the execution worktree wait until the earlier child is done.

Each unit reuses the existing consolidation attempts and attribution. A repair can reset a check between writers even though that check does not statically depend on the consolidator. An optional writer can be skipped on its own after other work in its child closes.

## Verification

- The initial included-workflow walk failed because the loader refused `parallel` on an include.
- During implementation, the walk found that the join still read the conflict policy through the writer's group, and that a failed check could keep running ahead of an opened consolidation repair. Conflict policy now comes from the consolidator, with the stored group policy as a fallback. A check of the repaired writer waits for the repair.
- The list fixture exposed a name shared by a list's consolidation template and its containing child. Their runtime identities remain `c.consolidate@t1` and `c.consolidate`.
- An initial 200-seed run passed in 152 seconds. It covered reopening an earlier step while the later writer was running, awaiting close, conflicted, awaiting consolidation close or joined, and completing or skipping the optional writer after repair.

## Walk results

`e2e/included_walk_test.go` has two walks. They run 4 and 3 fixed seeds in the normal suite (25 seconds); `HARO_INCLUDED_CHILDREN_WALK_SEEDS` and `HARO_INCLUDED_LISTS_WALK_SEEDS` set a larger count.

- 200 seeds of each walk pass. The children walk takes about 350 seconds; the lists walk about 400 seconds per 100 seeds, so run it in two halves (`-run 'TestIncludedListsWalk/^[0-9]{1,2}$'` and `/^1[0-9]{2}$`).
- The last 200-seed lists run found two faults in the walk, none in the engine. Seed 88: the order check looked at the final history and at the state of the `c` steps, so it flagged earlier work that was reopened after `c` had joined. It now checks, at each new `c` commit, that everything of `b` is completed or skipped. Seed 100: the walk closed a `c` item by hand while `b` was reopened, which `next` had not offered; Haro refused it with `not_its_turn`, as it should.
- As in the item walk, after the random operations a failed check with no offered repair is fixed by a commit on the main branch.

## Checks

- `go test ./... -count=1` passes; the `e2e` package takes about 380 seconds.
- `-race` passes on `e2e` and `internal/...` filtered to the parallel, consolidation, include, nested, conflict, part, item and `for_each` tests. The whole suite was not run with `-race`.
- `golangci-lint`, `go vet ./...` and `GOOS=windows go vet ./...` pass.

## Left

- No scripted end-to-end case for included workflows covers cancel, approval, a killed process during the join, `compare` of a child's writer, a child that runs alone with a step named `consolidate`, or the submodule refusal.
- The comparison with v0.7.0 was not run.

`consolidate: author` is PR 4. A rehearsal with real agents remains required before release.
