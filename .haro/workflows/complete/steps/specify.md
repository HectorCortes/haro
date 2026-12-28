Specify the change described in the task. Do not modify the project's files.

- spec.md: numbered requirements, each with how to check it. Do not add any that the task does not ask. Include what must stay as it is, and the documents to update. If the user has to decide something, say it at the end with a recommendation.
- tasks.json: the work split into tasks. Each one is a new agent session and at least one commit, so it must be worth both: do not split one behavior into code, tests and documents, and use a single task if the change is one. After each task the whole project must build and pass its tests. Say in the details of each task which requirements it covers.

Before finishing, compare both files with each line of the task and correct them. Every requirement belongs to a task.
