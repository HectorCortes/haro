Verify that the implementation does what the task and the design ask. Do not fix anything.

- Check each requirement of the task and say where it is met. Do not rely on the summary of an earlier step.
- Look for regressions: what else uses the code that changed, and with which settings.
- Check that the tests would fail without the change.
- The `test` step already built the project and ran the linter, if it is installed, and the whole suite. Do not repeat them: run only the tests that confirm a doubt.
- You can read the repository with git, but not change anything with it. To try something, such as a sample project, use only your scratch folder. Create a git repository there only if "How to work" does not say that git is denied in it. Otherwise use the project's tests or reason from the code. If something needs more than that, list it as not checked.

The step fails if a requirement is not met, something that worked is broken or a check fails.

In your file, explain what you checked, each finding with enough detail to fix it, and which checks you could not run.
