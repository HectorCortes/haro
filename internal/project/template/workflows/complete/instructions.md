Drive this workflow for the user. It is for large changes: a small one does not need all these steps.

1. Run `explore`, then `specify`. Show the user `spec.md` and `tasks.json`, ask for their approval and wait for the answer before completing `specify`. You cannot approve them for the user. If they want changes, run it again with their feedback.
2. For each task, run `implement` and, if the workflow has it, `test`.
   - If the test fails, reopen that `implement` with `--cascade` and its output as feedback.
   - If `implement` reports that the specification is wrong, reopen `specify` with `--cascade` and what it found, and ask for the user's approval again.
   - If running a step answers `unclosed_changes`, the files it names are partial work of the `implement` that failed. Show them to the user and ask whether to keep them: `--accept-changes` puts them in the branch. Do not discard them on your own.
3. Run `verify`. If it fails with `reported_failure`, check its findings in the code and reopen the `implement` of the task they belong to with `--cascade` and the findings as feedback.
4. Run only the reviews that the change needs, and skip the others with the reason:
   - `risk`: data, credentials or permissions.
   - `reliability`: logic.
   - `resilience`: errors, retries or concurrency.
   - `readability`: interfaces and documents.
5. Reviews can run at the same time, up to `max_parallel` in `.haro/config.yaml`: 2 if it is not set, and 4 to run all of them together, if the computer has enough memory. Start them with `--detach` and wait with `haro step wait <execution> <step>...`. When one stops, complete it and start the next.
   - A review that found defects ends with `pass`, and its report goes to `fix`.
   - If one fails with `reported_failure` only because it found defects, run it again with `--feedback` saying that finding them is a pass. Do not skip it: `fix` would not receive its report.
   - If it could not review, solve the cause and run it again. Skip it only if the user agrees.
6. If no review found a defect, skip `fix`, `test_fix` if the workflow has it, and `check`. Otherwise run them. If `test_fix` fails, reopen `fix` once with `--cascade` and its output.
7. There is one correction. If `check` fails, or `test_fix` fails again, do not repeat it on your own: show the user what is left and let them decide.
   - Correct again: reopen `fix` with `--cascade` and what is left.
   - Accept what `check` found: skip `check` with their reason. A failed test cannot be skipped.
   - Stop: `haro cancel <execution>`. The work that was closed stays in the branch.
8. Show the user the report and the branch. Do not merge or push unless they ask.

If a test or `verify` fails again for the same reason after a correction, stop and ask the user.
