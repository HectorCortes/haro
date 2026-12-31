# Parallel writing PR 3

Parallel include nodes use the same detached worktrees, join journal, conflict records and consolidation decision as list items. The loaded definition records the enclosing nodes, close order and which lists stay in item order. Child work can start before its turn. A writing join and a command that uses the execution worktree wait until the earlier child is done.

Each unit reuses the existing consolidation attempts and attribution. A repair can reset a check between writers even though that check does not statically depend on the consolidator. An optional writer without an open conflict can be skipped on its own only when another writer of that child is closed.

## Verification

- The initial included-workflow walk failed because the loader refused `parallel` on an include.
- During implementation, the walk found that the join still read the conflict policy through the writer's group, and that a failed check could keep running ahead of an opened consolidation repair. Conflict policy now comes from the consolidator, with the stored group policy as a fallback. A check of the repaired writer waits for the repair.
- The list fixture exposed a name shared by a list's consolidation template and its containing child. Their runtime identities remain `c.consolidate@t1` and `c.consolidate`.
- An initial 200-seed run passed in 152 seconds. It covered reopening an earlier step while the later writer was running, awaiting close, conflicted, awaiting consolidation close or joined, and completing or skipping the optional writer after repair.

## Walk results

`e2e/included_walk_test.go` has two walks. They run two child seeds (0 and 3) and one list seed (0) in the normal suite. `HARO_INCLUDED_CHILDREN_WALK_SEEDS` and `HARO_INCLUDED_LISTS_WALK_SEEDS` set a larger count.

- Before review, 200 seeds of each walk passed. The children walk took about 350 seconds, and the lists walk took about 400 seconds per 100 seeds.
- The last 200-seed lists run found two faults in the walk, none in the engine. Seed 88: the order check looked at the final history and at the state of the `c` steps, so it flagged earlier work that was reopened after `c` had joined. It now checks, at each new `c` commit, that everything of `b` is completed or skipped. Seed 100: the walk closed a `c` item by hand while `b` was reopened, which `next` had not offered; Haro refused it with `not_its_turn`, as it should.
- As in the item walk, after the random operations a failed check with no offered repair is fixed by a commit on the main branch.

## Checks before review

- `go test ./... -count=1` passes; the `e2e` package takes about 380 seconds.
- `-race` passes on `e2e` and `internal/...` filtered to the parallel, consolidation, include, nested, conflict, part, item and `for_each` tests. The whole suite was not run with `-race`.
- `golangci-lint`, `go vet ./...` and `GOOS=windows go vet ./...` pass.

## Review corrections

- List member templates now carry the earlier child's start order for writing commands and consolidators. Repetition already copies that order to each item. In both list modes, the regression showed that `next` offered the independent command and `step run` accepted it while the earlier writer was pending. Seed 0 of the expanded list walk also failed before the fix when `next` offered `c.test@t1` after the earlier item reopened. The walk now produces an early list from a read-only agent and checks both `ready` and `next` for starts that would violate the child's turn.
- Doctor checks generated consolidation steps in the workflow that declares their policy. The regression checks the validation error for an unknown harness and the diagnostic for a known harness with an unavailable binary. The outer workflow does not repeat the generated step's diagnostic.
- Skipping an optional writer preserves a consolidation attempt for a different writer's current conflict or repair. The three-writer regression previously reverted the prepared solution to pending. It now verifies that the solution is still awaiting close and reaches the branch.
- Scripted cases cover cancellation, approval and interruption during a join in one repository. They also cover comparing an included writer with its check, running a user-defined `consolidate` step alone and validating it under an ordinary include, and refusing submodules at start and join. Independent cases run in parallel and share the included-workflow fixture setup.

### Review verification

- With two test workers, the PR's default end-to-end cases took 39.275 seconds without race instrumentation. The same selection took 41.200 seconds with `-race`, including the 2.950 seconds measured for end-to-end harness startup with no tests selected. That gives 38.250 seconds for the added cases as an estimate of their cost over main.
- Both expanded walks passed 200 seeds each in 1296.903 seconds combined with two test workers. After the list ordering correction, the new start-order invariant held throughout, and the runs found no further failures.
- The broader parallel-related race selection passed, with 305.242 seconds in the end-to-end package. The internal suite, `golangci-lint` and `GOOS=windows go vet ./...` passed. The workflow's test step runs the full suite.

### Final review corrections

- The reopened writer and the never-run optional writer both reproduced an accepted skip while the sole writer with a joined commit was reopened. Both now receive the existing refusal for joined work, and the regression checks that the branch and reopen feedback survive. The conflict guidance already withheld skip when the unit had a joined commit.
- The default list walk uses seed 0, which reproduced the earlier list start-order defect.
- A plain `GET /` reproduced the quota proxy failure. It now receives HTTP 400 without failing the test. A CONNECT with the wrong host or an Authorization header still fails and reports the method and host.
- Twenty seeds of each included-workflow walk passed alongside both skip regressions, the prepared-solution check and the quota test. The focused run took 123.654 seconds with two test workers.

The comparison with v0.7.0 gave the same 58 answers and prompts, and an execution started with it continues.

### Time in CI

The first CI run reached the limit of 10 minutes of `go test` for the end-to-end package on macOS. That package had been growing there: 123 to 284 seconds before parallel writing, 365 with it, and 468 with the consolidation step. When the limit was reached, only tests that run one at a time had run: 87 of 404, most of them from the last pull requests. 77 of them now run at the same time as the others. The rest use real agents, compare builds or change the environment. CI sets a limit of 20 minutes.

`consolidate: author` is PR 4. A rehearsal with real agents remains required before release.
