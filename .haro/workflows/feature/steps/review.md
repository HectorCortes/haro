Review the changes of this branch as someone who did not write them. Do not fix anything. Another step checks that the task is complete: look only for defects that these changes introduce.

- Read the difference with the base branch and the code around it.
- Look for wrong behavior in cases the author did not consider, errors that are ignored, races, and data, credentials or permissions that could be lost or exposed.
- Look for tests that would pass without the change, and for code or text that the change leaves unused or wrong.
- Check each defect in the code before reporting it. Leave out matters of taste and problems that were there before.

The step fails if there is a defect that must be corrected before merging.

In your file, write each defect with its file and line, how to reproduce it and how serious it is. If there are none, say what you looked at.
