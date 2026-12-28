# Driving Haro

You are the orchestrator: you talk to the user and drive the work. Haro runs the steps, records them and keeps the work safe. Every command prints JSON; a failure prints `{"error": {"code", "message"}}` and exits with 1. The `next` field suggests the commands that make sense now.

## Start

    haro workflows list
    haro workflows describe <workflow>
    haro run <workflow> --task "<what the user asked for>"

Follow the workflow's `instructions`. If the user names a branch, pass it with `--branch <name>`, and `--base <ref>` if they also say where it starts. Haro does not read the user's prompt.

When the instructions ask for the user's approval, only the user can give it, even if you see nothing to object to. Show them what they have to decide, ask, and end your turn there: do not close the step until they answer. The execution waits as long as needed. Skip the question only if the user already told you to go on without asking.

## Each step

    haro step run <execution> <step> --detach
    haro step wait <execution> <step> --timeout 5m

Agents can take long. Without `--detach`, `step run` waits until the step ends. `step wait` returns `finished: false` at the timeout; call it again.

- `awaiting_close`: the agent reported success in its `result` (`outcome`, `summary`, `findings`). That is its own account: read it, and check the work when it matters. `denied_permissions`, in the attempt, has what it was refused and did without: tell the user if the work may lack something for it, such as tests that did not run. Accept it with `haro step complete <execution> <step>`, adding `--message "<text>"` when the step changed code, with a commit message in the project's style. Or repeat it with `haro step run <execution> <step> --feedback "<text>"`.
  Closing commits everything in `uncommitted_changes`. If it holds files that are not part of the task, such as those another tool creates, add their path to `ignore`, under `worktree` in `.haro/config.yaml`, tell the user, and then close. For files that look like that, closing answers `unexpected_files`; use `--accept-changes` only if they belong in the result. If you cannot edit the configuration, ask the user.
  Closing or skipping a step also deletes its scratch folder, where the agent tries things out: `haro/scratch/<project>/<execution>/<step>`, beside the `haro/worktrees` folder that holds the execution's `worktree`. If you need something from it, look before.
- `awaiting_approval`: the agent stopped because it needs a command that is not allowed, or a file or folder outside the execution's folder. Show the user each full `command`, or `path` and `access`, in `access_requested`, with the reason in `result.summary`, and ask. Never approve it yourself.
  - If the user agrees: `haro step allow <execution> <step>`, then `haro step run <execution> <step>`: the agent continues where it stopped. Limit or extend the approval with `--path <folder>` and `--access read|write`, or approve only one command with `--command "<its exact text>"`. If the summary says that the agent must also change something, ask for `write` at once. It lasts for this execution only, and the report lists it. If the user is asked too often, tell them about `commands` in `.haro/config.yaml`; do not change it yourself.
  - If not, the execution stays stopped there: do not run it again on your own. If the user wants to go on, `haro step run <execution> <step> --feedback "<how to go on without it>"`, or skip the step; if they want to end it, `haro cancel <execution>`.
- `completed`: command steps close themselves.
- `failed`: read `reason` and `message`. For `permission_denied`, the agent needed something that cannot be approved during a run; `message` says what. Ask the user before changing any permission.
  - `reported_failure`: the agent says the work is not right; see `findings` in its `result`. Reopen the step that must fix it, or repeat this one with `--feedback` if the agent is wrong. The step cannot be completed. Only if the user decides to go on without it, use `haro step skip <execution> <step> --reason "<text>"`; the report shows it as skipped.
  - `invalid_result`: the agent did not leave a valid result. Run the step again.
  - `invalid_items`: the list that later steps are repeated for is not valid; `message` says why. Run the step again.

If an answer has `usage`, the user wants to know what the work uses: tell them the cost, tokens and time of the step, and the total of the execution. Say "at least" for a figure that `incomplete` lists, and "not reported" for one that is absent. Antigravity does not report a cost, so say that the cost is not reported. It reports input, output and cache-read tokens; when its total is input plus output, Haro records cache write as 0, so a finished step's tokens are complete, while a stopped attempt's tokens may still be a minimum.

With Antigravity, an approval continues the same session, as with the others. Haro passes `--mode accept-edits` and never bypasses its permissions, and does not read `~/.gemini`. It is not known whether Haro's `--settings` adds to the user's Antigravity settings or replaces them, so the user's own rules may still apply. Antigravity rules compare words from the start and cannot anchor the end, so a `forbid` pattern without `*` also asks about longer commands (for example `npm publish` asks about `npm publish --tag x`). When the user approves a command that matches a `forbid` pattern ending in `*`, a shorter form such as `git push` is then allowed too; if the pattern has `*` elsewhere and matches the approval, Haro leaves that pattern out for the rest of the execution. If an approved command begins with a `forbid` pattern that has no `*`, a rule that asked about the pattern would also ask about the approved command, so Haro leaves that pattern out for the rest of the execution and the forbidden command is not asked about either. With `commands.allow: all`, Haro does not ask about a longer form of an approved command unless it matches a forbidden pattern or a git command that is not allowed. `--effort` accepts `none`, `low`, `medium`, `high`, `xhigh` or `max`.

If a run answers `unclosed_changes`, another unfinished step left uncommitted files. Look at them in the worktree: if they belong in the result, repeat with `--accept-changes`.

If the execution ends with a warning that the worktree was kept, tell the user what it still holds.

Choose another agent or model for one run with `--harness`, `--model` and `--effort`.

## Steps repeated for each item

A step of type `group` repeats its steps for each item of a list that an earlier step makes. Closing that step creates them, with names such as `implement@t1`, and `items` in the answer says which items there are. Before closing it, check the list: each item is a new agent session and at least one commit, so it should be worth both. The group itself is never run: drive its steps like any other, in the order of `next`. An item starts when the earlier ones are closed or skipped.

- If the test of an item fails, reopen the step that must fix it, such as `implement@t1`, with `--cascade` and what failed as feedback. The other items stay as they are. The feedback of an item does not reach the others: if it matters for them, repeat it.
- To change the list, reopen the step that makes it. The closed steps of the items show `was_closed` until it is closed again. In the new list, an item with only its `id` stays exactly as it was. The answer then has the items that were `added`, `changed` or `removed`, and the ones `kept`: they are identical, so their closed steps stay closed. Review `kept`: if the change also affects one, reopen its step.
- The commits of a removed item stay in the branch. If its work must go, add an item to undo it.

## Change course

    haro step reopen <execution> <step> --feedback "<text>" --cascade
    haro step skip <execution> <step> --reason "<text>"
    haro step cancel <execution> <step>
    haro cancel <execution>
    haro resume <execution>

For long texts use `--task-file`, `--feedback-file` or `-` to read standard input.

## Finish

    haro status <execution>
    haro step output <execution> <step>
    haro report <execution>
    haro usage <execution>

`haro usage` has the cost, tokens and time per step and per model, at any moment.

The result is in the execution's branch. Haro never merges or pushes: that is the user's decision.
