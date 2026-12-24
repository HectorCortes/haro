Drive this workflow for the user.

1. Run `design`. Show the user the design and ask for approval before completing the step. If they want changes, run it again with their feedback.
2. Run `implement` and complete it when its summary matches the design.
3. Run `verify` and read `verification.md` in the worktree.
   - If the verdict is PASS, complete the step.
   - If it is FAIL, reopen `implement` with `--cascade`, giving the findings as feedback, and continue from there.
4. Show the user the report and the branch. Do not merge or push unless they ask.
