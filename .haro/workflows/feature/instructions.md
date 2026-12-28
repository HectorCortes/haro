Drive this workflow for the user.

1. Run `design`. Show the user the design, ask for their approval and wait for the answer before completing the step. You cannot approve it for them. If they want changes, run it again with their feedback.
2. Run `implement` and complete it when its summary matches the design.
3. If the workflow has a `test` step, run it. If it fails, reopen `implement` with `--cascade` and its output as feedback.
4. Run `verify` and `review` at the same time: start each with `--detach` and wait for both with `haro step wait`.
   - Wait until both stop before deciding. Read the result of each one that ends in `awaiting_close` and complete it.
   - If one fails with `reported_failure`, check its findings in the code. Reopen `implement` with `--cascade`, giving the findings of both as feedback, and continue from there. The files `verification.md` and `review.md` that each step produces have the details.
5. Show the user the report and the branch. Do not merge or push unless they ask.
