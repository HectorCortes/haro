# Repeat steps, and run steps at the same time

Objective: that a workflow can express the whole process of gentle-ai: explore, specify, implement task by task, verify, review from several points of view, correct and remember.
Branch: `feat/repeat-and-parallel` for piece 1; each of the others has its own. Made with Haro's own workflow. Tests: `go test ./...`; real CLIs: `HARO_MOCK_MODEL=1` and `HARO_REAL=1`.

## Specs of piece 1

- S1: A group of steps is repeated, in order, for each item of a list that an earlier step produces.
- S2: Haro gives the format of the list to the agent that writes it, and checks it when the agent ends and when the step is closed.
- S3: The steps of an item, such as `implement@t1`, are ordinary steps: every command works on them, and each has its own attempts, artifacts, evidence and commit.
- S4: Each agent knows its item. Reopening an item does not reset the others.
- S5: When the list changes, items are compared by `id`. An identical one keeps its closed steps closed, and the answer lists it in `kept`. An item with only its `id` stays as it was in the last closed list.
- S6: The status, the report and the usage show the items.
- S7: Workflows, executions and answers that do not use this stay as they were.
- S8: Nothing depends on a single step running at a time more than before.

## Tasks

- [x] T1 Piece 1: repeat (S1-S8). Inline.
- [ ] T2 Measure piece 1 with the real CLIs; see the list below.
- [x] T3 Piece 2: `uses`. Inline, in its own branch, `feat/uses`.
- [x] T4 Piece 3: `read_only`, in a copy of its own, still one at a time.
- [x] T5 Piece 4: read-only steps at the same time.
- [ ] T6 Piece 5: the whole process with the real CLIs, on a real task. Finished on a small project with the three CLIs mixed and the reviews two at a time; see the end.

## Log

- L1 (user): "la idea es que Haro pueda realizar los mismos pasos que realiza gentle-ai, configurando correctamente los workflows"; "la idea es que en futuras versiones se puedan ejecutar steps de forma paralela".
- The process, in outline: (1) explore; (2) write a specification and a list of tasks, which the user approves; (3) for each task, implement it, test it and leave it in its own commit; (4) verify the whole with another model; (5) review it from up to four points of view, each without seeing the others, at the same time; (6) one bounded correction with all the findings, and a check limited to them; (7) keep what was decided in a memory outside the repository, with a command step. Only 3 and 5 could not be expressed.

### Piece 1

- Ways compared: real steps for each item (chosen), one step with rounds, and one execution per item. With rounds, every command, attempt and artifact would need the pair of step and item; with real steps an id is enough, and almost all the code works unchanged.
- Decisions, taken by the assistant that reviewed the design and accepted by the user on 2026-12-27: a second commit is acceptable when an item is corrected after closing, because one exact commit would mean rewriting history; one command for each item and step, because closing agent work is accepting it; reopening an item leaves the others closed; the names `for_each` and `<step>@<item>`.
- Decision of the same kind that replaces the design: there is no `--items keep|repeat`. An identical item keeps its closed steps closed, also when a command makes the list, and the orchestrator reopens the ones that the change affects. The guide tells it to review `kept`.
- An item with only its `id` stays as it was in the last closed list. Asked to copy the text of what did not change, a real agent rewrote it and nothing was kept (measured, below). Haro takes the text from the steps of the item, not from the file of an earlier attempt, which may never have been closed. An `id` alone that is not in that list, or was removed from it, is `invalid_items`. Both checks of the list are the same function; closing replaces the file in the worktree in one move and saves that content as the artifact, so repeating it after a cut finds a complete list. The agent is told, with the ids, only when there is a closed list, and it is no longer asked to write that file "complete".
- How the closed steps are known: reopening the step that makes the list, or one before it, resets them with the reason `was_closed`. Closing the list again, if the item is identical, completes them. If something that is not the list is reopened, the mark is removed and they are repeated, as any dependent step.
- If the step that makes the list reports a failure and is skipped, the last closed list goes on: its marked steps are completed again. Without this they could be neither kept nor skipped, only repeated.
- Order is not a dependency: the first steps of an item wait for every step of the earlier ones, but cascades and feedback do not go from one item to another. The steps of an item also depend on what the group depends on; otherwise one whose previous step was skipped could run while the list is open.
- The state of a group is not stored: it comes from its steps. Its own row is pending, or skipped if it was skipped before there was a list.
- State version 6 adds a column to the steps, with the item. Once it opens a project's state, an earlier Haro can no longer open it: the notes of the next release must say so, and that v0.1.0 rejects a workflow with a group.
- Simpler than the design: `items` in the usage has the group and the item of each entry, so that two groups with the same list are not mixed. In the answer that closes a list they share one summary by item id; the status tells them apart.
- Left out: a command to skip a whole item, or a whole group once it has items. Its steps are skipped one by one.
- `docs/product/first-version.md` has only the lines of this piece. "A general language of conditions and loops" is out of scope because the task excludes it.
- Risk: items 1 (state format; the upgrade only adds a column) and 3 (workflow format, answers and prompt). An independent verification of a list that changes is advisable.
- Evidence: every scenario of `e2e/items_test.go` failed before the change, because the fields were rejected, except `TestAListMadeAgainBecauseOfAnEarlierStep`, written afterwards.
- Comparison with a build of the base commit, 1d5c03c: 59 answers and prompts of workflows without the new fields are the same, `haro help` included, and an execution started by that build goes on with this one. `haro guide` was not compared, because it changes, nor the build stamp of `haro version`. To repeat it in the next pieces: `go build -o bin/haro-base .` before changing anything, and then `go test ./e2e -run AnotherBuild -v -base <absolute path of bin/haro-base>`. Without `-base` those tests are skipped.
- Two tests changed because of the new state version: they go back to an earlier version, so they now also remove the new column.
- Checks, 2026-12-27: `go build ./...`, `go vet ./...` and `go test ./... -race` pass on Linux. golangci-lint, govulncheck and the Windows build were not run: the step was not allowed to.

- After adding the items with only their `id`, the same checks pass again. Their tests failed before that change. The comparison with the base build, 1d5c03c, was repeated and passes. golangci-lint and the Windows vet pass too.

### To measure with the real CLIs

Measured on a small shell project, with `specify` and one item on `claude-haiku-5-5` and the other items on DeepSeek Flash with OpenCode:

- The list was valid at the first attempt, with Claude Code.
- Two items were implemented, tested and closed in order, each in its commit, and each agent did only its item.
- The paths with `@` work with OpenCode, and the notes of each item were in their place.
- `specify` was reopened with "Also add a count command that prints how many notes there are. The two tasks already done do not change." The agent kept the ids and titles but wrote other `details`, even "Already implemented in an earlier attempt: verify". The answer was `added: [count-command]`, `changed: [add-command, list-command]`, and nothing was kept. An item with only its `id` is the answer to this.
- With that change, the same request to `claude-haiku-5-5` and to DeepSeek Flash with OpenCode, one run each: both wrote the two items that did not change with only their `id` and the new one in full, and the answer was `added: [count-command]`, `kept: [add-command, list-command]` (`t3`, and `t1` and `t2`, with DeepSeek). DeepSeek's list was also valid at the first attempt.
- Two earlier runs of that measurement with `claude-haiku-5-5` failed before making the list with `permission_denied`: it used `git ls-files`, which `git: read` does not have. The third had the instruction not to use git. It is corrected in a change of its own.

Not measured yet:

- Tasks of a sensible size in a larger project. If a list is not valid, whether the message is enough to correct it.
- With Claude Code, the rules and `mkdir` in the scratch folder of `implement@t1`. The simulated CLI and the hook accept them.
- The orchestrator follows `next` through the items with the guide alone, reviews `kept`, and does not run the group.
- Cost of each item: on this computer a session starts with about 79,000 tokens.

### Pieces left, with what the design decided

The order is the one of the tasks. With pieces 1 and 2 the whole process can already run, with the reviews one after another.

**Piece 2, `uses`.** Done; see the end. Like `requires`, but it accepts that the step that produces the file was skipped; the prompt then says that it is not available. Without it, "up to four" reviews is not possible: `requires` fails with `missing_artifact`. Small. To test: a skipped producer with `uses`, and with `requires`, which must not change. It would also help an item that requires the specification when the step that makes both was skipped.

**Piece 3, `read_only: true`.** For agent and command steps, also inside a group.

- The step works in a copy of its own: a detached git worktree on the last closed commit, in `<worktrees>/<project>/<execution>.<step>`, prepared with the same `copy` and `setup`. Haro does not check that the step changes nothing: it makes it irrelevant. The alternative, the same worktree with fewer permissions, was discarded because neither CLI limits what a command writes, and an agent could read what another review wrote. Its cost is one preparation for each step.
- Only its artifacts and result leave the copy, without a commit. If it changed files, the answer lists them in `discarded_changes` and the evidence keeps `changes.patch`; closing does not fail, because files that other tools write in every folder would block every review. If the patch cannot be saved, the copy is kept with a warning.
- The copy is kept while the step can continue or repeat, and removed on closing or skipping. Another run uses it; if the branch has advanced it is made again, except for a session that continues after an approval.
- An approval to write in another folder still works: `read_only` is about the project.
- Open to the user: whether a copy for each step is acceptable even if `setup` runs in each, whether to list and keep the changes instead of failing, and the name `read_only`. The design recommends yes to the three.

**Piece 4, at the same time.** Done; see the end. Only read-only steps. One that changes the project runs alone; otherwise `steps_running`, with the names. `reopen` answers the same if the step, or one it would reset, is running.

- A read-only step takes the execution's lock to start and to close, and holds its own, `steps/<step>.lock`, while it runs. Its row is written by whoever holds its lock. Any other command must hold the execution's lock and find the step's lock free, which is also how it knows that a process died.
- One `cancel` file for each read-only step. The tag of `worktree.setup` needs the name of the step: today it is `setup/0`, and cancelling one preparation would kill the others.
- `openStep` and `next` become lists, and `carriedChanges` ignores read-only steps. `ran` already looks at steps by name.
- It needs an independent verification: locks and cancellation.
- Joining the work of steps that write at the same time was discarded: Haro never merges, and the process asks for tasks in order.

**Piece 5.** The workflow of the whole process. A review that finds problems must end with `pass`, because a step that reports `fail` cannot be closed and the correction would never start: its instructions must say so, and if real agents do not follow it, a setting should change Haro's own text. "One bounded correction" is a rule of the workflow's instructions, not of Haro. To measure also: several processes of the same CLI and account at once, and the time, memory and cost of four reviews in this repository.

### Piece 2, done on 2026-12-27

- `uses` accepts what `requires` accepts, also inside a group, and a name cannot be in both. The dependency is the same: the step waits until the other one is closed or skipped.
- If the producer was skipped, the prompt says so, with the reason given for skipping. A file that a failed attempt left in the worktree is removed, so that neither an agent nor a command takes it for good.
- `requires` does not change: a skipped producer is still `missing_artifact`.
- Haro v0.1.0 rejects a workflow with `uses`, as any unknown field.
- Evidence: the tests of `e2e/uses_test.go` and the two new invalid definitions failed before the change.
- Risk: item 3 (workflow format, only an addition).

### Piece 3, done on 2026-12-28

- `read_only: true` is accepted for agent and command steps, also inside a group. It gives the step a detached copy on the last closed commit at `<worktrees>/<project>/<execution>.<step>`. `worktree.copy` and `worktree.setup` run in it, and only the artifacts listed in `requires` or `uses` are restored. The execution's main folder is not required, and read-only steps do not prepare or check it.
- A copy is ready when `steps/<step>.commit` records its commit. A retry, or a continuation after an approval even if the branch advanced, reuses it and keeps the commit recorded for the patch. A copy without the marker is removed and made again; a copy on an older commit used by a new attempt saves its changes in the attempt that made them and is made again. Reopening starts fresh on the current commit with the previous produced files restored. If a continuation copy is gone, the agent starts a new session.
- Closing or skipping saves declared artifacts and undeclared artifacts under the attempt's `artifacts/`, saves the discarded changes as `changes.patch`, lists them in `discarded_changes`, and removes the copy. Ignored paths stay out of the patch. The untracked paths are added as intent-to-add through `--pathspec-from-file=-` with NUL separators, not as command arguments, so a large list cannot exhaust `ARG_MAX`. If the patch cannot be saved or a nested repository has local work, the copy is kept with a warning and the step still closes or skips. A later run that has to replace a kept copy fails with `setup_failed` naming the copy folder and telling the user to move or delete it and repeat the step.
- Failed read-only steps can be skipped; once the execution is cancelled, pending or failed read-only steps cannot be skipped either. Skipping uses the copy, so it works without the main folder and does not touch a same-named artifact of the main folder. Preparation failures are recorded as attempts with no cost and reason `setup_failed`, including output; the step can be repeated or skipped. A signal during copy preparation ends the attempt as `interrupted`, not `setup_failed`. A read-only command closes itself in the copy.
- `changesSoFar` uses the active copy. Prompts say the folder is a copy, that its changes are discarded, and that a main-folder path means the same path in the copy; the worktree wording is only used when true. Running attempts are left out of previous-attempt text.
- The state is version 8 with an empty upgrade from 7; v0.2.0 refuses the state and rejects `read_only`. Version 7 projects open and continue.
- Evidence: the new tests in `e2e/read_only_test.go` cover changes in a copy, patches and discarded lists, command steps, copy and setup, setup failure followed by retry, and skipping a failed step (also without the main worktree and with a main artifact of the same name), a cancelled execution's pending step, approval continuation after a branch advance, old copy changes in the attempt that made them, a kept copy error, signal during setup, pathspec-from-file intent-to-add, reopening with the previous report, a missing main worktree, undeclared and ignored files, nested work kept with a warning, a lost continuation copy, items in groups, isolation between reviews, and a half-made copy made again. `internal/store` covers the version 7 upgrade.
- The complete example marks `verify`, the four reviews and `check` as `read_only: true`; the instructions say they cannot change the branch and that `check` sees the committed correction.
- Targeted checks passed: each new `TestReadOnly...` test individually, `go test ./internal/...`, `go vet ./...` and `gofmt -l .`. The full suite, `-race`, golangci-lint and govulncheck were not run because the machine is low on memory.
- Risk: items 1 (state format, version 8), 3 (workflow format, results and prompts). This is PR 1: steps still run one at a time; locks, `max_parallel`, several names in `step wait` and concurrent scheduling are PR 2.

### Piece 4, done on 2026-12-28

- Read-only steps run at the same time, up to `max_parallel` in `.haro/config.yaml` (a whole number from 1; 2 by default, also when the setting is absent). It counts running read-only steps of the execution, commands and their preparation included. Over the limit, `step run` answers `too_many_running` with the running steps and starts nothing; `steps next` offers only the starts that fit and lists the running steps together in one `step wait`, with one `step cancel` each.
- A read-only step takes the execution's lock only to start and to record an attempt, and holds `steps/<step>.lock` from its start until its outcome is recorded. A running row is changed only by the holder of that lock or, under the execution's lock, by a process that finds it free and records the attempt as interrupted. Recovery leaves a live read-only step alone by testing its lock while holding the execution's lock. Every write reloads the execution and steps after taking the lock, so `PlaceSteps` cannot overwrite a fresh outcome.
- `settleInterrupted` checks each running read-only step's own lock; `Status` takes the execution's lock only to look for dead steps and composes the answer after releasing it. Writes wait 2 s for the execution's lock, or up to 30 s when the workflow has read-only steps and no writing step is running.
- Cancelling one read-only step writes only `steps/<step>.cancel`; cancelling the execution writes each running step's file, retries until none runs, and only marks the execution cancelled while holding the lock. A writing step keeps the execution's lock during its whole run and answers `execution_busy` to a read-only start; a read-only start while a writing step waits to be closed is allowed. A writing start while a read-only step runs, or reopening a step that a running step depends on (or the running step itself), answers `steps_running`. `resume` prepares nothing while steps run.
- `step wait` accepts several names and returns the first in the order given that is not running, also if it ended before the call; with one name its behavior is unchanged. `ready` leaves a writing step out while anything runs or a writing step waits to be closed, and a read-only step out only while a writing step runs; the limit does not affect it. `next` joins closings, decisions, starts that fit (with `--detach` for read-only steps) and the wait/cancel block. Workflows without `read_only` keep their previous `ready`, `next`, `wait`, error and lock answers.
- `worktree.setup` processes of a writing step now carry their step and attempt in `HARO_ATTEMPT`, like copies, so cancelling one preparation cannot kill another. "The branch is missing" counts only writing steps.
- Evidence: `e2e/parallel_test.go` covers overlapping reviews synchronized with files, one failing and one asking approval while a third runs, cancelling one (also during setup) while the other goes on, cancelling the execution with usage and resuming, a signal and a SIGKILL affecting only one step with its usage, writing start and reopen blocked while a read-only step runs, `max_parallel` default/1/invalid/over-limit and `next` when a place frees, six starts of one step making one attempt, several reviews ending while a list is closed, and `step wait` with several names. `e2e/cli_test.go` updates the `step wait` help line; `e2e/base_test.go` ignores `haro help` in the comparison because that line changes by design.
- Docs updated: `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`, `internal/project/template/config.yaml`, `docs/releases/v0.3.0.md` and this logbook. The state stays at version 8 (no new columns); v0.2.0 rejects `read_only` and `max_parallel`.
- Risk: items 1 (locks and recovery), 3 (answers, `next`, `step wait` with several names) and concurrency under real processes. Checks run for this piece: `gofmt -l .`, `go vet ./...`, `GOOS=windows go vet ./...`, `go test ./internal/...`, focused e2e groups and `go test ./e2e -run 'TestParallel|ReadOnly'`; the comparison with the PR 1 build passes with `haro help` left out, as designed. The full suite and `-race` were not run because the machine is low on memory.

### Measured with the real CLI on 2026-12-28

Two reviews of a small shell script with `claude-haiku-5-5`, started with `--detach`, one run of each kind:

| | At the same time | One after another |
|---|---|---|
| Time | 30 s | 62 s |
| Peak memory of both and Haro | 1.2 GB | 0.5 GB |
| Cost | 0.047 USD | 0.040 USD |

- Both reviewers edited the same file on purpose. Neither saw the change of the other, and it was listed in `discarded_changes` and never reached the branch.
- One of the four reviews ended with `fail` because it had found defects: the instructions of the trial did not say that finding them is a `pass`. The ones of `docs/examples/complete` do.
- Not measured: four at once, OpenCode with several processes, and an approval while another real agent runs.

### The whole process with parallel reviews, tried on 2026-12-28

- `docs/examples/complete` with only two changes, the agent (DeepSeek Flash through OpenCode in every step) and the test command, on the same kind of notes tool. A script drove it and closed the steps without a review by a person.
- Explore, specify, two tasks with their tests, verify, four reviews two at a time, correct and check: 14 attempts, 0.08 USD and 1.7 GB of peak memory with two OpenCode at once. It reached the last step in 4 minutes. The four reviews took 212 s of work in 124 s.
- The program was tried by hand and does what was asked.
- `check` asked for the folder of artifacts of the main worktree: it needed the specification and the example did not list it. It used to find it because all steps shared a folder. Corrected with `requires: [spec.md]`; the corrected example was not run again. An author who marks a step `read_only` has to list everything it reads.
- With the folder refused, `check` ran again and ended with `fail`: two `notes.sh` at the same time can lose a note, a defect that a review had reported and the correction neither solved nor discarded. Haro stopped there, as the process says: there is one correction and then the user decides.

### Rehearsal of v0.3.0 on 2026-12-28

- `docs/examples/complete` with `requires: [spec.md]` in `check`, `commands: {allow: all}` and the same task. DeepSeek Flash through OpenCode in every step except `risk` (Antigravity, `gemini-helium-low`) and `resilience` (Claude Haiku). A script drove it and closed the steps.
- It finished with `pass`: 14 attempts and 7.8 minutes of work. OpenCode cost 0.06 USD and the Claude review 0.22 USD; Antigravity reports no cost. The four reviews, two at a time with three different CLIs, took 215 s of work in 126 s. The program was tried by hand and does what was asked.
- `verify` stopped once to ask for `/tmp`: it had copied a file there in one trial, was refused, did the trial in its scratch folder and ended with `pass`. An attempt to write outside is asked about even if the agent finished, since part of the work could be missing. The system's temporary folder is now an exception.
- An execution started with v0.2.0 and waiting to be closed was closed, continued and finished with this version. v0.2.0 then rejects the state with a clear message.

### The whole process, tried on 2026-12-27

- On a shell notes tool of about ten lines: add `remove <number>` and number the list. Eleven kinds of step: explore, specify, implement and test two tasks, verify, two reviews of three (the third was skipped), correct, check and keep the specification outside the repository with a command. Sonnet 5.6 specified, Haiku 5.5 checked and DeepSeek Flash did the rest. A script drove it, not an agent, and closed every step without a review by a person.
- It finished: 15 attempts, 7.5 minutes and 0.50 USD, of which 0.41 were the specification. The final program was then tried by hand and is right.
- The verification found nothing and the two reviews reported 15 defects, for example that notes became readable by others and that a link was replaced by a file. The correction solved them, according to the check. Both reviews ended with `pass`, as their instructions asked, so Haro needs no setting for that.
- Three steps failed with `permission_denied` and finished when repeated with an indication. In two, the agent cleaned its scratch folder with `rm -rf`, and the user's OpenCode configuration asks before that command: with nobody to answer, OpenCode refuses it and stops the agent. In the other, Claude ran `sh tests.sh; echo "exit=$?"` and only `sh tests.sh` was allowed; it had finished its work and reported `pass`.
- Agents are now told to leave their trials in the scratch folder. In a review by DeepSeek, alternating the two texts, 0 of 4 finished with the old one and 2 of 4 with the new one. It helps, but few runs, and it is not enough.
- Decided by the user on 2026-12-27: a refused command that the agent did without no longer fails the step. See `odd/tasks/approve-command.md`.
- The process is in `docs/examples/complete`, with the four reviews. That exact file is only validated, not run.

### The whole process in this repository, on 2026-12-28

- `.haro/workflows/complete` is `docs/examples/complete` with the models and checks of this repository. `feature` is for small changes and `complete` for large ones. Decided by the user: which agents each step lists, and Anthropic models with medium effort at most for now, also in `feature`.
- Defect found when writing it: `check` has to tell whether a defect was discarded with a good reason, but it never received the reasons, because a step does not see the final message of another one. `fix` now leaves them in `correction.md` and `check` requires it. Corrected in the example too.
- Tried in a copy of the repository with a small change of the configuration (one task): the 11 kinds of step ended with `pass`, 13 attempts, 14 minutes and 0.59 USD, with v0.3.0. A script drove it and closed the steps without a review by a person. `specify` and `risk` used DeepSeek Flash instead of their first agent, Opus and Antigravity, to spare their quotas: those two were not tried here.
- `verify` and `check` list a free model first. Its quota had run out, and Haro went on with the next one by itself. In `check` the next one is Sonnet, which cost 0.48 USD of the 0.59.
- The reviews found one defect, a test whose name did not match its data. It was corrected, and `check` confirmed it.
