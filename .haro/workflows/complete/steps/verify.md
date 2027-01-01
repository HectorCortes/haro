Check each requirement of spec.md against the code by running it. Correct nothing.

- Do not rely on the summary of an earlier step.
- Look for regressions: what else uses the code that changed, and with which settings.
- Check that the tests would fail without the change.
- The `test` step already built the project and ran the linter, if it is installed, and the whole suite. Do not repeat them: run only what shows a requirement or confirms a doubt.

Leave one verdict per requirement in verification.md, with enough detail to correct the ones that are not met, and what you could not check. Report fail if any is not met or something that worked is broken.
