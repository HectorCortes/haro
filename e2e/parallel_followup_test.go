//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const parallelSubmoduleMessage = `this project has git submodules, and items cannot be written at the same time with them yet: remove "parallel: true" from task`

func TestParallelWritingRejectsSubmodules(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	base := p.git("rev-parse", "HEAD")
	// A gitlink can exist without a local clone or .gitmodules.
	p.git("update-index", "--add", "--cacheinfo", "160000,"+base+",lib/nested")
	p.git("commit", "-m", "add gitlink")
	head := p.git("rev-parse", "HEAD")
	branches := p.git("branch", "--list")
	worktrees := p.git("worktree", "list", "--porcelain")
	e := p.fails("invalid_state", "run", "flow")
	contains(t, "run advice", get(e, "error.message"), parallelSubmoduleMessage)
	want(t, "branches after refused start", p.git("branch", "--list"), branches)
	want(t, "worktrees after refused start", p.git("worktree", "list", "--porcelain"), worktrees)
	contains(t, "describe advice", get(p.ok("workflows", "describe", "flow"), "warnings"), `remove "parallel: true" from task`)
	contains(t, "doctor advice", dump(p.ok("doctor")["checks"]), `remove \"parallel: true\" from task`)
	id, _, _ := p.start("--base", base)
	p.closed(id, "specify")
	p.writer("t1", "echo agent > agent")
	p.step("awaiting_close", id, "implement@t1")
	dir := get(p.partStatus(id, "t1"), "worktree")
	p.git("-C", dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",lib/nested")
	before := p.git("-C", dir, "ls-files", "--stage")
	e = p.fails("invalid_state", "step", "complete", id, "implement@t1")
	contains(t, "close advice", get(e, "error.message"), parallelSubmoduleMessage)
	want(t, "staged gitlink survives", p.git("-C", dir, "ls-files", "--stage"), before)
	want(t, "agent file survives", p.read(filepath.Join(dir, "agent")), "agent\n")
	want(t, "part remains open", p.status(id, "implement@t1"), "awaiting_close")
}

func TestParallelWritingRetryReplacesRetiredFolder(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	flow := filepath.Join(p.dir, ".haro/workflows/flow/workflow.yaml")
	p.write(flow, strings.Replace(p.read(flow), "  - id: task", `  - {id: prep, type: command, depends_on: [specify], run: 'echo new >> prepared'}
  - id: task`, 1))
	p.write(flow, strings.Replace(p.read(flow), "    depends_on: [specify]", "    depends_on: [prep]", 1))
	p.write(".gitignore", ".env\n")
	config := filepath.Join(p.dir, ".haro/config.yaml")
	p.write(config, strings.Replace(p.read(config), "  copy: []", "  copy: [.env]", 1))
	p.write(".env", "original\n")
	p.commit("configure prep and copied file")
	id, _, branch := p.startParts()
	p.step("completed", id, "prep")
	p.writer("t1", "echo first > first; echo edited > .env")
	p.item(id, "t1")
	dir := get(p.partStatus(id, "t1"), "worktree")
	want(t, "edited file kept", p.read(filepath.Join(dir, ".env")), "edited\n")
	p.ok("step", "reopen", id, "prep", "--cascade", "--feedback", "prepare again")
	p.step("completed", id, "prep")
	p.git("worktree", "lock", dir)
	failure := p.step("failed", id, "implement@t1")
	contains(t, "replacement failed to move locked worktree", dump(failure), "Move it before writing")
	p.git("worktree", "unlock", dir)
	p.writer("t1", "test \"$(wc -l < prepared | tr -d ' ')\" = 2 || exit 3; echo second > second")
	p.step("awaiting_close", id, "implement@t1")
	p.ok("step", "complete", id, "implement@t1")
	p.step("completed", id, "test@t1")
	want(t, "retired folder still has the edited copy", p.read(filepath.Join(dir+".kept-1-1", ".env")), "edited\n")
	want(t, "linear history", p.git("rev-list", "--merges", "main.."+branch), "")
	want(t, "commits in order", p.git("log", "--reverse", "--format=%s", "main.."+branch),
		"haro(flow): prep\nharo(flow): implement@t1\nharo(flow): prep\nharo(flow): implement@t1")
}

func TestParallelWritingClearsRecoveredEvidenceError(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.writer("t1", "echo first > first")
	id, _, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t1")
	dir := get(p.partStatus(id, "t1"), "worktree")
	marker := filepath.Join(p.run(id), "steps", "implement@t1.evidence-error")
	p.write(marker, "previous evidence error")
	res := p.ok("step", "complete", id, "implement@t1")
	lacks(t, "stale warning", dump(res), "previous evidence error")
	for _, path := range []string{marker, dir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, got %v", path, err)
		}
	}
	p.partHistory(branch, "t1")
}
