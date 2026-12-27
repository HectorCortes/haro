//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (p *proj) args(call string) string {
	p.t.Helper()
	return p.read(p.fake + "/calls/" + call + ".args")
}

func TestWorktreesAreOutsideTheCheckout(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    allow: [Read, Edit, Write, 'Bash(go test *)']\n")
	id, wt, _ := p.start()
	base := filepath.Dir(p.dir)
	if strings.HasPrefix(wt, p.dir) || !strings.HasPrefix(wt, base+"/data/haro/worktrees/my-repo-") {
		t.Fatalf("worktree at %s", wt)
	}
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("00-claude-design")
	s := p.scratch("design")
	contains(t, "arguments", args, "\n--allowedTools\nRead(/"+wt+"/**)\nEdit(/"+wt+"/**)\nBash(go test *)\nRead(/"+s+")\nRead(/"+s+"/**)\nEdit(/"+s+")\nEdit(/"+s+"/**)\n--disallowedTools\n",
		"\n--disallowedTools\nRead(/"+p.dir+"/**)\nEdit(/"+p.dir+"/**)\n", "\n--settings\n{", " hook claude ")
	contains(t, "prompt", p.prompt("design"), "Bash(go test *), these git commands in a shell: log, diff, show, status, blame, ls-files. Any other")
	contains(t, "prompt", p.prompt("design"), p.dir+" is the user's own copy")
	p.ok("step", "complete", id, "design")
	want(t, "checkout", p.git("status", "--porcelain", "--", ".", ":(exclude).haro/config.yaml"), "")
}

func TestReachingForTheCheckoutIsBlockedButNotFatal(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	const work = `; echo D > .haro/artifacts/design.md`
	p.agent("design", `DENY_READ="`+p.dir+`x/app.txt"`+work)
	p.step("awaiting_close", id, "design") // another folder it did not need
	p.agent("design", `DENY="`+p.dir+`/gradlew test"`+work)
	want(t, "a command is not a reach", get(p.step("failed", id, "design"), "reason"), "permission_denied")
	p.agent("design", `DENY_NOTEBOOK="`+p.dir+`/n.ipynb"`+work)
	p.step("awaiting_close", id, "design")
	p.agent("design", `DENY_READ="`+p.dir+`/app.txt"`+work)
	v := p.step("awaiting_close", id, "design")
	contains(t, "recorded", get(v, "attempts.0.denied_permissions"), "Read("+p.dir+"/app.txt)")
}

func TestWorktreeOnAnotherFileSystem(t *testing.T) {
	t.Parallel()
	data, err := os.MkdirTemp("/dev/shm", "haro-e2e")
	if err != nil {
		t.Skip("no second file system: ", err)
	}
	defer func() { _ = os.RemoveAll(data) }()
	p := newFlow(t)
	p.env = append(p.env, "XDG_STATE_HOME="+data)
	id, wt, _ := p.start()
	contains(t, "worktree", wt, data)
	p.agent("design", `mkdir -p .haro/artifacts/more; echo D > .haro/artifacts/design.md; echo KEEP > .haro/artifacts/more/extra.md; ln -s design.md .haro/artifacts/link`)
	p.step("awaiting_close", id, "design")
	p.step("awaiting_close", id, "design") // moves the earlier version out
	want(t, "earlier version", p.read(p.run(id)+"/attempts/design/2/previous/design.md"), "D\n")
	p.ok("step", "complete", id, "design")
	for _, s := range []string{"implement", "check", "verify"} {
		if s == "check" {
			p.step("completed", id, s)
			continue
		}
		p.step("awaiting_close", id, s)
		v := p.ok("step", "complete", id, s)
		want(t, "warnings", get(v, "execution.warnings"), "")
	}
	want(t, "undeclared files kept", p.read(p.run(id)+"/leftover/more/extra.md"), "KEEP\n")
	if isThere(wt) {
		t.Fatal("the worktree was not removed")
	}
}

// Executions started by an earlier version have their worktree in the checkout.
func TestWorktreeInsideTheCheckoutStillWorks(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	old := p.run(id) + "/worktree"
	p.git("worktree", "move", wt, old)
	if err := os.Remove(p.run(id) + "/worktree.path"); err != nil {
		t.Fatal(err)
	}
	want(t, "worktree", get(p.ok("status", id), "worktree"), old)
	p.step("awaiting_close", id, "design")
	if strings.Contains(p.args("00-claude-design"), p.dir+")") || strings.Contains(p.args("00-claude-design"), "(/"+p.dir+"/**)") {
		t.Fatal("the agent cannot reach its own worktree")
	}
	p.ok("step", "complete", id, "design")
	p.dir = old
	want(t, "from inside", get(p.ok("status", id), "execution_id"), id)
}

func TestDataFolderInsideTheRepository(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.env = append(p.env, "XDG_STATE_HOME="+p.dir+"/.local/state")
	id, wt, _ := p.start()
	contains(t, "worktree", wt, p.dir+"/.local/state/")
	want(t, "status", p.git("status", "--porcelain"), "")
	want(t, "warnings", get(p.ok("run", "flow"), "warnings"), "")
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	want(t, "changes", get(p.ok("status", id), "uncommitted_changes"), "[app.txt feature.txt]")
}

func TestTheProjectIsFoundFromAnywhereInAWorktree(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	from := func(dir string) *proj { q := *p; q.dir = dir; return &q }
	p.git("init", "-q", wt+"/deep/nested")
	want(t, "nested repository", get(from(wt+"/deep/nested").ok("status", id), "execution_id"), id)

	marker := filepath.Dir(wt) + "/.haro-checkout"
	p.write(marker, "")
	from(wt).fails("worktree_failed", "status", id)
	if isThere(wt + "/.haro/state") {
		t.Fatal("the worktree was taken for a project")
	}
	if err := os.RemoveAll(p.dir + "/../data"); err != nil {
		t.Fatal(err)
	}
	p.ok("resume", id)
	want(t, "restored", get(from(wt).ok("status", id), "execution_id"), id)
}

func TestGitPermissions(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	const config = "version: 1\nharnesses:\n  claude:\n    allow: [Read, Edit, Write]\n    git: "
	for value, wants := range map[string][2]string{
		"[log]": {" hook claude ", "Write, these git commands in a shell: log. Any other"},
		"all":   {"\nBash(git *)\n--dis", "Write, any git command in a shell. Any other"},
		"none":  {"/**)\nBash(git *)\n", "Do not use git"},
	} {
		p.write(".haro/config.yaml", config+value+"\n")
		if err := os.RemoveAll(p.fake + "/calls"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p.fake+"/calls", 0o755); err != nil {
			t.Fatal(err)
		}
		id, _, _ := p.start()
		p.step("awaiting_close", id, "design")
		contains(t, value, "\n"+p.args("00-claude-design"), wants[0])
		contains(t, value, p.prompt("design"), wants[1])
	}
	p.write(".haro/config.yaml", config+"push it\n")
	contains(t, "invalid", get(p.fails("invalid_config", "run", "flow"), "error.message"), "read, all, none")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  opencode:\n    git: read\n")
	contains(t, "opencode", get(p.fails("invalid_config", "run", "flow"), "error.message"), "opencode.json")
}
