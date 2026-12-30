//go:build !windows

package e2e

import (
	"path/filepath"
	"testing"
)

func TestRunSince(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"current", "base", "branch"} {
		t.Run(mode, func(t *testing.T) {
			p := newProject(t, `version: 1
steps:
  - {id: prep, type: command, run: "echo prep > prep.txt"}
  - {id: verify, type: agent, read_only: true, depends_on: [prep], agents: [{harness: claude}], instructions: steps/verify.md}
`)
			fork := p.git("rev-parse", "HEAD")
			p.git("switch", "-qc", "feature/x")
			p.write("feature.txt", "existing work\n")
			p.commit("existing work")
			tip := p.git("rev-parse", "HEAD")
			p.git("switch", "-q", "main")
			p.write("main.txt", "main only\n")
			p.commit("main only")
			args := []string{"--since", "main"}
			switch mode {
			case "current":
				p.git("switch", "-q", "feature/x")
			case "base":
				args = append(args, "--base", "feature/x")
			case "branch":
				args = append(args, "--branch", "feature/x")
			}
			p.write("dirty.txt", "uncommitted\n")
			run := p.ok(append([]string{"run", "flow"}, args...)...)
			id, wt, branch := get(run, "execution_id"), get(run, "worktree"), get(run, "branch")
			want(t, "execution starts at tip", get(run, "base_commit"), tip)
			want(t, "branch starts at tip", p.git("rev-parse", branch), tip)
			if (mode == "branch") != (branch == "feature/x") {
				t.Fatalf("unexpected branch for %s: %s", mode, branch)
			}
			contains(t, "dirty checkout warning", get(run, "warnings"), "uncommitted changes")
			// Moving the ref after start must leave the saved diff baseline intact.
			p.git("update-ref", "refs/heads/main", tip)
			p.step("completed", id, "prep")
			p.step("awaiting_close", id, "verify")
			diff := p.read(filepath.Join(readOnlyCopy(wt, id, "verify"), ".haro/artifacts/changes.diff"))
			contains(t, "review diff", diff, "+++ b/feature.txt", "+++ b/prep.txt")
			lacks(t, "review diff", diff, "main.txt", "dirty.txt")
			contains(t, "review prompt", p.prompt("verify"), "work done since main, from before this execution")
			p.ok("step", "complete", id, "verify")

			status, report := p.ok("status", id), p.ok("report", id)
			for _, view := range []obj{run, status, report} {
				want(t, "since ref", get(view, "since.ref"), "main")
				want(t, "since commit", get(view, "since.commit"), fork)
			}
			want(t, "outside commits", get(status, "outside_commits"), "")
			want(t, "report only its changes", get(report, "changes"), "[map[path:prep.txt status:added]]")
			lacks(t, "report commits", get(report, "commits"), "existing work", "main only")

			if mode == "base" {
				cmp := get(p.ok("compare", id, "verify", "--agent", "claude m1", "--agent", "opencode p/m2"), "execution_id")
				p.step("awaiting_close", cmp, "verify@a")
				candidate := filepath.Join(compareCopy(wt, cmp, "verify@a"), ".haro/artifacts/changes.diff")
				want(t, "candidate diff", p.read(candidate), diff)
				contains(t, "candidate prompt", p.prompt("verify@a"), "work done since main, from before this execution")
			}
		})
	}
}

func TestRunSinceRefusals(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	tip := p.git("rev-parse", "HEAD")
	tree := p.git("rev-parse", "HEAD^{tree}")
	unrelated := p.git("commit-tree", tree, "-m", "unrelated")
	for _, ref := range []string{"nope", unrelated} {
		v := p.fails("invalid_since", "run", "flow", "--branch", "unused", "--since", ref)
		contains(t, "invalid since", get(v, "error.message"), "is not a commit with history in common with where this execution starts")
	}
	v := p.fails("nothing_since", "run", "flow", "--branch", "unused", "--since", "main")
	contains(t, "nothing since", get(v, "error.message"), tip[:7], "name the branch with the work with --base <branch>")
	v = p.fails("branch_exists", "run", "flow", "--branch", "main", "--base", "HEAD")
	contains(t, "existing branch", get(v, "error.message"), "; to show agents the work it has since HEAD, use --since HEAD")
	p.git("branch", "idle", "main")
	v = p.fails("nothing_since", "run", "flow", "--branch", "idle", "--since", "main")
	contains(t, "nothing on a named branch", get(v, "error.message"), "branch idle, at commit "+tip[:7]+", has nothing that main does not have")
	want(t, "no execution", get(p.ok("status"), "executions"), "[]")
	want(t, "no branch", p.git("branch", "--list", "unused"), "")
}
