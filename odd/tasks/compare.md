# Comparing models on the same step

Objective: compare chosen models on one stored agent step from its first start, without changing the original execution, the branch or `haro stats`. Branch: `feat/compare`. Tests: `go test ./e2e -run '^TestCompare'` and `go test ./...`.

Delivery 1 implements candidates and checks without the judge.

## Decisions

- A comparison is a stored execution named `compare:<workflow>`, with no branch and no main worktree. Its synthetic workflow definition carries stored-only fields (`Compare`, `CompareStep`), which `workflow.yaml` cannot use. Steps are `<step>@<letter>` for 2 to 5 candidates and `<check>@<letter>` for command steps whose only dependency is the compared step and that require no artifacts; other dependent command steps are listed in `not_checked`.
- The start is rebuilt from events: the last non-empty commit of a `step_completed` before the compared step's first `attempt_started`, or the base commit. Input artifacts are read from the producer attempt closed before that first attempt, at their stored path, with their SHA-256 checked, and saved under the comparison's run folder. The first attempt's feedback is stored with the comparison. If the start commit is gone, `start_unknown` and nothing is created.
- Every comparison step is read-only. Comparison copies are independent small repositories created with `git init` and `git fetch --depth 1` from a `file://` URL of the local repository, checking out the start commit with no remote. Existing copy, patch, attempt, approval, evidence and cancellation code is extended, not duplicated. Checks apply the candidate's saved `changes.patch` with `git apply --binary` before `worktree.copy` and `worktree.setup`.
- Only the chosen candidate model is in the synthetic step's agents, and overrides, feedback and reopen are refused. A failed candidate or check repeats in a clean copy without the earlier attempt; an approval continues in the same copy and session. Closing a candidate means it finished; if its patch cannot be saved closing fails with `patch_failed`, and skipping it is allowed. Skipping a candidate skips its checks; skipping a check leaves that candidate out. A candidate that changed no files has no patch: its checks do not run on the starting code and end as failed with reason `no_changes`, which can be skipped; a step without checks completes normally.
- A comparison candidate is not told it is compared in the full prompt, and gets the original step name; its attempt history is left empty so it does not see earlier attempts. The comparison stores the feedback of ancestor steps' attempts that started before the first attempt of the compared step, by step, and the diff from the original base commit to the start commit; the same prompt code writes the "Feedback given to" sections, and `changesSoFar` writes the stored diff to each candidate's copy, so its sections after "How to work" match the original first attempt's prompt except copy paths. Haro commands are refused inside comparison steps with `HARO_COMPARE=1`. Write-folder approvals are refused; read approvals remain per execution and therefore apply to later candidates.
- `haro report` gains a `comparison` part where every candidate stays, even when left out. Each result reuses `UsageView` and the identity logic of `haro usage`/`haro stats` (`harness`, `model` or `requested_model`, `effort`), plus checks, `left_out` with the reason given to `step skip`, and the patch path when there is one. A failed check that is skipped still shows `failed`; skipped candidates keep their attempt usage. `haro stats` skips comparison workflows. State is version 9 with an empty upgrade from 8; no new columns. Reasons: an earlier Haro would otherwise run checks against the start commit without the candidate patch and record false passes.
- Release notes for the next version must say the state moved to version 9 and that v0.3.0 cannot open a project once that version opens it.
- Limits: 2 to 5 candidates, `max_parallel` shared with other read-only steps, one chosen model per candidate, no judge yet and no command to put a result into a branch. Copies with only the start commit cannot satisfy setup or checks that need older history or tags.

## Files

- `internal/engine/compare.go` (new): plan, start/input rebuild, checks selection, synthetic workflow, candidate patch application, comparison report.
- `internal/workflow/workflow.go`: stored-only comparison fields.
- `internal/engine/copy.go`, `internal/gitrepo/gitrepo.go`: isolated copy creation/removal, patch application.
- `internal/engine/run.go`, `prompt.go`, `close.go`, `access.go`, `engine.go`, `stats.go`: candidate-only model, original prompt/feedback, comparison inputs, clean repeat, refusals, skip cascade, next, report, stats exclusion.
- `internal/cli/cli.go`, `internal/store/store.go`, `internal/store/store_test.go`: command, state version 9, version 8 upgrade test.
- `e2e/compare_test.go` (new): rules through real Haro commands and the simulated CLIs.
- Documents: `README.md`, `internal/project/guide.md`, `docs/product/first-version.md`.

## Evidence

- Before the change `TestComparePlan` failed with `unknown_command`. After it, all `TestCompare*` pass, covering start reconstruction and `start_unknown`, refusals, plan counts, chosen model only, no later history, new/changed/deleted/binary checks, clean repeat and approval continuation, leaving out candidates and skipped checks, same model at two efforts with identity and `UsageView` figures, left-out candidates keeping check/usage facts, no-change candidates ending checks with `no_changes`, killing Haro during a candidate, and unchanged branches, original report and stats.
- `internal/store/store_test.go` opens version 8 into version 9. No real agent CLI was run; real judge behavior and result quality remain for delivery 2.
- Not checked: submodule patches applied into check copies; copies from repositories whose start commit is unreachable by `git fetch --depth 1` from a local URL beyond the tested cases; real CLI behavior under comparison; Windows paths for the local `file://` URL.
