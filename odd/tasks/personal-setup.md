# Claude Code personal setup

The approved design measured 61,801 starting tokens with Claude Code 2.1.358 and Haiku 5.5, 29,473 after excluding personal instructions and auto memory, 25,431 after disabling MCP, and 10,056 with only the basic tools. These counts exclude Haro's prompt. The design's mock model saw the project's `CLAUDE.md` and the `AGENTS.md` it imported. The user's deny rules and hooks, project deny rules and Haro's command hook still applied. The real calls used the owner's sign-in.

Haro merges its hook and instruction exclusions into a single settings argument. The tool list controls visibility. Existing permission arguments are unchanged. An `mcp__` rule restores normal MCP discovery, and `Skill` exposes both project and personal skills. The project can explicitly opt in, and new projects opt in at initialization. This repository will opt in by hand after the installed Haro supports it.

## Next release

Haro v0.7.0 and earlier reject `harnesses.claude.personal_setup`. Upgrade Haro before sharing a new project's generated configuration with teammates on those versions.

## Verification

The new simulated tests failed before implementation and passed afterward. They check the generated arguments, exclusions, approval resume and defaults. The full simulated `go test ./...` passed. Real CLI tests were disabled for this step. The real flow and interruption, project instruction loading, MCP via ToolSearch and the unavailable WebFetch case remain to be checked against the implementation.
