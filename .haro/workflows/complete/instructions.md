Drive this workflow for the user. It is for large changes: for a small one, `feature` is enough.

1. Run `explore`, then `specify`. Show the user `spec.md` and `tasks.json`, ask for their approval and wait for the answer before completing `specify`. You cannot approve them for the user. If they want changes, run it again with their feedback.
2. For each task, run `implement` and `test`. If the test fails, reopen that `implement` with `--cascade` and its output as feedback.
3. Run `verify`. If it fails with `reported_failure`, check its findings in the code and reopen the `implement` of the task they belong to with `--cascade` and the findings as feedback.
4. Run only the reviews that the change needs, and skip the others with the reason:
   - `reviews.risk`: data, credentials or permissions.
   - `reviews.reliability`: logic.
   - `reviews.resilience`: errors, retries or concurrency.
   - `reviews.readability`: interfaces and documents.
5. Start the reviews with `--detach`, up to `max_parallel` at once, and wait with `haro step wait <execution> <step>...`. When one stops, complete it and start the next.
6. If no review found a defect, skip `fix` and `check`. Otherwise run both. There is one correction: if `check` still finds something, tell the user instead of repeating it.
7. Show the user the report and the branch. Do not merge or push unless they ask.
