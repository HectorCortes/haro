# Included workflows

## 2026-12-30

- The binary embeds one template for each included workflow. Initialization installs both when the workflows folder is absent or empty. `workflows add` reserves one new folder in the owning checkout and uses the same template writer as initialization.
- The `complete` template follows this project's workflow. Every agent step starts with the same Claude Code and OpenCode choices as `feature`. The test commands after each task and after the correction are opt-in so each project can supply its own commands.
- The acceptance tests first exposed the missing workflow and command. With the change, simulated Claude Code and OpenCode each completed the workflow on their own. The tests covered the parallel review limit, repeating a failed review, delivering its report to the correction, reopening after failed tests, and closing or skipping the final check. They also compared an explicitly added workflow with the fresh template and checked that the add command touched only the new workflow folder.
- The README links to the embedded template. The v0.2.0 release notes link to their tag, where the example file was verified locally. The v0.5.1 tag also still contains the example used by its README.
- `go build ./...`, `go vet ./...` and `go test ./...` passed.
- Release note follow-up. Haro versions before v0.3.0 reject the bundled `complete` definition because it uses `read_only`. Real provider sessions and their permission prompts still need a release trial with user approval.
- Both reviews passed. One found that the instructions did not say what to do with the partial files of an `implement` that failed before `specify` is reopened; they now ask the user.

### Rehearsal with real agents

- `complete` was run on a small Python project from a new `haro init`, with the test steps uncommented. With OpenCode and DeepSeek V4.1 Flash it ended by itself: two reviews found a defect each, one correction solved both and the check confirmed it (10 agent attempts, 7 minutes, 0.09 USD at list price).
- With Claude Code and Sonnet 5.6, `verify` asked for approval to run a script and continued after it. Then `fix` stopped: it needed a command that it had not tried to run, and Haro's message blamed the only thing that had been denied, a memory tool of the user's own setup. The message now starts with what the agent says it needs.
- `fix` had also been told that it could run the script approved for `verify`, which was in a scratch folder already deleted. The approval of a command that uses the scratch folder of a step is now only for that step.
