Drive this workflow for the user.

1. Run `design`. Show the user the design, ask for their approval and wait for the answer before completing the step. You cannot approve it for them. If they want changes, run it again with their feedback.
2. Run `implement` and complete it when its summary matches the design.
3. If the workflow has a `test` step, run it. If it fails, reopen `implement` with `--cascade` and its output as feedback.
4. Run `verify`.
   - If it ends in `awaiting_close`, read its result and complete the step.
   - If it fails with `reported_failure`, reopen `implement` with `--cascade`, giving the findings as feedback, and continue from there. `verification.md` in the worktree has the details.
5. Show the user the report and the branch. Do not merge or push unless they ask.
