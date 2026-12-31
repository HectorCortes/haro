# Pending

Small changes agreed for a coming version. Remove an entry in the change that makes it.

## Asked by the owner

- **The OpenCode Go key works however Haro is started.** Haro reads it from `$XDG_CONFIG_HOME/haro/opencode-go.key`, or `~/.config/haro/opencode-go.key`. `HARO_KEY_OPENCODE_GO`, if set, wins. Spaces and line ends are trimmed. A file that others can read is not used (not checked on Windows): the message gives the `chmod 600` to run. The key never appears in the environment of agents or commands, the state, the evidence or a message. `no_key` names the file first. Tests: started by path with an empty environment, precedence, permissions, an empty file, and the key absent from every output.
- **`haro usage` says how long things took.** For the execution: `started_at`, `ended_at` when it finished, `elapsed_seconds`, `active_seconds` (at least one attempt running, overlaps counted once) and `idle_seconds` (waiting for the orchestrator, the user or a quota). For each step: `started_at`, `ended_at` and `elapsed_seconds`, from its first attempt to its close. `duration_seconds` stays as it is. An interrupted attempt has no reliable end: it is listed in `incomplete`. The answer that finishes an execution carries the short version, and the guide tells the orchestrator to give the total time and the time, model, effort, CLI and cost of each step. `haro stats` keeps averages of the time that attempts ran. Tests: overlapping steps, a reopened step, an open and a cancelled execution, an interrupted attempt, an execution of v0.7.0.

## Less friction

- **A used-up quota is told as such.** Today an agent without quota only leaves `agent_failed` and the next agent of the step takes over. The answer of `haro step run` and `haro step wait` says which agent could not run, that its quota ran out, when it resets if the CLI tells it, and which agent took over; `next` says so again while a new attempt would meet the same limit. This only informs the orchestrator: the flow goes on with the next agent, without a question or a wait. The guide tells the orchestrator to mention the change of agent in its next report to the user, and to take the reset time into account when it starts later steps.
- Git works without asking in repositories inside a step's scratch folder, at least with `commands.allow: all`: any program can already run there.
- `git: read` also allows commands that only read, such as `git archive <tag>` and `git rev-parse`, if they cannot write outside the agent's folders.
- A request for access to a folder that does not exist is refused without asking the user.

## Workflows of this repository

- The `test` step of `feature` and `complete` runs golangci-lint, if it is installed.
- `verify.md` does not repeat the whole suite that the `test` step ran.
- The four reviews of `complete` move to an included workflow.

## Details

- Entries of `worktree.ignore` such as `./tools` are normalized for the parts of a list.
- Patches of a part are saved without hard links where the file system has none.
- `TestQuotaOpenCodeGo` received requests of another test once. The cause is not confirmed; it may be a reused port.
- Haro was not tried on Windows beyond its unit tests in CI. The end-to-end tests of parallel parts ran once on Linux with `core.autocrlf=true` and showed no defect.
- Edits made between the death of an agent's process and the next command of Haro are taken as the agent's: they cannot be told apart.
- Authors of a solution follow the path of a file. If the branch renames a file of an earlier solution and another file conflicts again, the renamed file loses its author in the commit and the report. No work is lost.
