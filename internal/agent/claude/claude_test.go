package claude

import (
	"github.com/HectorCortes/haro/internal/agent"
	"strings"
	"testing"
)

func TestModels(t *testing.T) {
	p := Adapter{}.NewParser()
	// Lines recorded from Claude Code 2.1.358, shortened.
	for _, l := range []string{
		`{"type":"system","subtype":"init","model":"claude-opus-5-6","session_id":"s"}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-5-6"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"claude-haiku-5-5"},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-5-6"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"<synthetic>"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"claude-haiku-5-5"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":"unexpected"}`,
		`{"type":"result","subtype":"success","result":"ok"}`,
	} {
		p.Line([]byte(l))
	}
	r := p.Result()
	if got := strings.Join(r.Models, " "); got != "claude-sonnet-5-6 claude-haiku-5-5" || !r.Finished {
		t.Fatalf("got %q, finished %v", got, r.Finished)
	}
}

func TestArgsLimitPaths(t *testing.T) {
	in := agent.Invocation{Git: []string{agent.GitAll}, Allow: []string{"Read", "Edit,Write", "Edit(*) Glob", "Edit(docs/**)", "Bash(npm test)"}, Worktree: "/data/my repo (1)/w", Checkout: "/home/ñ/[x]*,y 🚀"}
	got := strings.Join(Adapter{}.Args(in), "\n")
	want := "--allowedTools\nRead\nEdit(//data/my repo ?1?/w/**)\nGlob\nEdit(docs/**)\nBash(npm test)\nBash(git *)\n--disallowedTools\nRead(//home/?/?x???y ??/**)\nEdit(//home/?/?x???y ??/**)"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("want %s\ngot %s", want, got)
	}
}

func TestDeniedFiles(t *testing.T) {
	for input, want := range map[string]string{
		`"tool_name":"Read","tool_input":{"file_path":"/c/a"}`:                   "/c/a",
		`"tool_name":"NotebookEdit","tool_input":{"notebook_path":"/c/n"}`:       "/c/n",
		`"tool_name":"Glob","tool_input":{"pattern":"/c/**/*.go"}`:               "/c/**/*.go",
		`"tool_name":"Glob","tool_input":{"pattern":"/x/*.go","path":"/c"}`:      "/c",
		`"tool_name":"Grep","tool_input":{"pattern":"/c/"}`:                      "",
		`"tool_name":"Bash","tool_input":{"command":"/c/gradlew","path":"/c/x"}`: "",
	} {
		p := Adapter{}.NewParser()
		p.Line([]byte(`{"type":"result","subtype":"success","permission_denials":[{` + input + `}]}`))
		r := p.Result()
		if got := r.DeniedFiles[r.Denials[0]]; got != want {
			t.Errorf("%s: want %q, got %q", input, want, got)
		}
	}
}

func TestArgsGit(t *testing.T) {
	args := func(git []string, worktree string) (allowed, denied string) {
		all := strings.Join(Adapter{}.Args(agent.Invocation{Git: git, Worktree: worktree, Checkout: "/c (1)"}), "\n") + "\n"
		allowed, denied, _ = strings.Cut(all, "--disallowedTools")
		return allowed, denied
	}
	has := func(name, text string, rules ...string) {
		t.Helper()
		for _, r := range rules {
			if !strings.Contains(text, "\n"+r+"\n") {
				t.Errorf("%s: missing %s in %s", name, r, text)
			}
		}
	}
	allowed, denied := args(nil, "/w x")
	has("default", allowed, "Bash(git log *)", "Bash(git -C /w x status *)", `Bash(git -C "/w x" blame *)`, "Bash(git --no-pager diff *)", "Bash(git show *)")
	has("default", denied, "Bash(git log *--ou*)", "Bash(git * show *--ou*)", "Bash(git diff *--no-index*)", "Bash(git * diff *../*)",
		"Bash(git */c *1*/*)", "Bash(git */c *1*)", "Bash(git */c *1* *)")
	if strings.Contains(allowed, "commit") || strings.Contains(allowed, "Bash(git *)") {
		t.Errorf("default allows changes: %s", allowed)
	}
	allowed, _ = args(nil, "/w*")
	if strings.Contains(allowed, "/w*") {
		t.Errorf("a folder name became a pattern: %s", allowed)
	}
	allowed, denied = args([]string{"log", "commit"}, "/w")
	has("list", allowed, "Bash(git -C /w commit *)")
	has("list", denied, "Bash(git diff *--ou*)")
	if strings.Contains(allowed, "status") {
		t.Errorf("list: %s", allowed)
	}
	allowed, denied = args([]string{agent.GitAll}, "/w")
	has("all", allowed, "Bash(git *)")
	if strings.Contains(denied, "git") {
		t.Errorf("all: %s", denied)
	}
	allowed, denied = args([]string{}, "/w")
	has("none", denied, "Bash(git *)")
	if strings.Contains(allowed, "git") {
		t.Errorf("none: %s", allowed)
	}
}
