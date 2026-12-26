Design the change described in the task. Do not modify the project's files.

Read the relevant code first. Write a short design with:

- What will change, and in which files, including the documents that describe the behavior.
- How it will be verified: the tests that fail today, and what only the real agent CLIs can confirm.
- Decisions the user should confirm, if any, each with a recommendation.

Mark what you read in the code and what you only suppose about external tools.

Before finishing, look for errors in your own design and correct them:

- Compare it with each line of the task. If they disagree, the design is wrong.
- For each setting and each result that reaches the code you change, say what will be different. What the task did not ask for is a regression.
- Follow each new state until it ends, also when the user refuses or the same problem appears again.
- Tests go through the real path. They do not write by hand what the code under test must produce.
