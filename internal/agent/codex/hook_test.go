//go:build !windows

package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/policy"
)

type fixture struct {
	t                                       *testing.T
	worktree, scratch, docs, other, outside string
	in                                      agent.Invocation
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, worktree: base + "/wt", scratch: base + "/scratch", docs: base + "/docs", other: base + "/read", outside: base + "/outside"}
	for _, d := range []string{f.worktree + "/src", f.scratch, f.docs, f.other, f.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{f.worktree + "/a.txt", f.outside + "/secret", f.other + "/b.txt"} {
		if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{f.worktree + "/out": f.outside, f.worktree + "/file": f.outside + "/secret"} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	f.in = agent.Invocation{Worktree: f.worktree, Scratch: f.scratch, Haro: "haro", Allow: []string{"apply_patch"}, Notes: base + "/hooks.jsonl",
		Access: []agent.Access{{Path: f.docs, Mode: agent.Write}, {Path: f.other, Mode: agent.Read}}}
	return f
}

func (f *fixture) expand(s string) string {
	return strings.NewReplacer("$W", f.worktree, "$S", f.scratch, "$D", f.docs, "$R", f.other, "$O", f.outside).Replace(s)
}

// ask runs a hook and returns "" when it lets the tool run, or the reason.
func (f *fixture) ask(event, tool, command string) string {
	f.t.Helper()
	data, _ := json.Marshal(policyFor(f.in))
	input, _ := json.Marshal(map[string]any{"hook_event_name": event, "cwd": f.worktree, "tool_name": tool, "model": "m", "tool_input": map[string]string{"command": f.expand(command)}})
	out := Adapter{}.Hook(policy.Encode(data), input)
	if event == preToolUse && out == nil {
		return ""
	}
	var v struct {
		H struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
			Request  struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		f.t.Fatalf("bad answer %q", out)
	}
	switch {
	case v.H.Request.Behavior == "allow":
		return ""
	case v.H.Request.Behavior == "deny" && strings.HasPrefix(v.H.Request.Message, haroPrefix):
		return v.H.Request.Message
	case v.H.Decision == "deny" && strings.HasPrefix(v.H.Reason, haroPrefix):
		return v.H.Reason
	}
	f.t.Fatalf("bad answer %q", out)
	return ""
}

func (f *fixture) check(tool string, allowed, refused []string) {
	f.t.Helper()
	for _, event := range []string{preToolUse, permissionRequest} {
		for _, c := range allowed {
			if why := f.ask(event, tool, c); why != "" {
				f.t.Errorf("%s %q: refused: %s", event, c, why)
			}
		}
		for _, c := range refused {
			if f.ask(event, tool, c) == "" {
				f.t.Errorf("%s %q: allowed", event, c)
			}
		}
	}
}

func TestReadingList(t *testing.T) {
	f := newFixture(t)
	f.check("Bash", []string{
		"ls", "ls -la src", "cat a.txt", "cat $W/a.txt $R/b.txt", "head -n 5 a.txt", "tail -5 a.txt", "wc -l a.txt", "nl a.txt", "pwd",
		"grep -rn x src", "grep -rn /api/users src", "rg -g '*.go' x", "find . -name '*.go' -type f", "sed -n 1,200p a.txt", "sed -n '5p;9,$p' a.txt",
		"cat a.txt | head -3", "cd src && ls", "cd $R && cat b.txt", "echo hi", "cat a.txt 2>/dev/null", "ls $O/nothing",
	}, []string{
		"cat $O/secret", "cat ../outside/secret", "cat out/secret", "cat file", "cat ~/.ssh/id_rsa_nothing $O/secret", "ls $O", "ls -LR .",
		"grep -R x .", "grep --dereference-recursive x .", "grep -f $O/secret a.txt", "grep -f$O/secret a.txt", "grep --file=$O/secret a.txt", "grep --reg=x $O/secret",
		"rg --pre sh x", "rg --pre=sh x", "rg --hostname-bin=x y", "rg -L x", "rg --follow x", "rg -z x", "rg x $O",
		"find . -exec rm {} +", "find . -execdir sh ';'", "find . -ok rm ';'", "find . -delete", "find . -fprint out.txt", "find . -fls x", "find -L .", "find . -follow", "find $O", "find -files0-from x",
		"wc --files0-from=a.txt", "wc --f=a.txt", "sed -i 's/a/b/' a.txt", "sed -n 'w out' a.txt", "sed -n 1e a.txt", "sed -n 1p -i a.txt", "sed 1p a.txt",
		"cat a.txt > b.txt", "cat a.txt; rm a.txt", "cat $(rm a.txt)", "cat `rm a.txt`", "cat *", "cat $HOME/x", "FOO=1 cat a.txt", "/bin/cat a.txt",
		"cat a.txt || rm a.txt", "cat a.txt & rm a.txt", "cd $O && ls", "cd out && ls", "cd src && cd .. && ls", "rm a.txt", "env", "xargs rm",
		"bash", "sh -i", "env bash", "echo x | bash", "sudo -s",
	})
}

func TestReadDenialNamesEachFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, event := range []string{preToolUse, permissionRequest} {
		why := f.ask(event, "Bash", "ls /")
		if !strings.Contains(why, "reading / needs the user's approval") {
			t.Errorf("existing root: %s", why)
		}
		why = f.ask(event, "Bash", "cd $O/missing && cat $O/secret")
		for _, want := range []string{"Check " + f.outside + "/missing", "reading " + f.outside + "/secret needs the user's approval"} {
			if !strings.Contains(why, want) {
				t.Errorf("want %q in %s", want, why)
			}
		}
	}
}

func TestCommandPolicy(t *testing.T) {
	f := newFixture(t)
	f.in.Allow = append(f.in.Allow, "Bash(go test *)", "Bash(touch *)")
	f.check("Bash", []string{"go test ./...", "go test ./... 2>&1 | tail -5", "touch a && go test"},
		[]string{"go test ./... && git push", "go build ./...", "go test > out", "touch a; rm a"})
	f.in.Commands = []agent.Access{{Command: "git push && bash", Mode: agent.Run}}
	f.check("Bash", []string{"git push && bash"}, []string{"git push", "git push && bash "})
	// With any command, the parts of an approved line are approved too, as with
	// Claude Code.
	f.in.AnyCommand, f.in.Forbid = true, []string{"git push *"}
	f.check("Bash", []string{"git push && ls"}, nil)
	f.in.Commands = nil
	f.check("Bash", []string{"make && rm -rf x", "bash script.sh", "bash -c 'ls'", "bash -o pipefail script.sh", "bash -eo pipefail -c ls", "bash --version"}, []string{"git push", "sh -c 'git push'", "bash", "bash -l", "bash -c bash", "nohup zsh",
		"bash -o pipefail", "bash -eo pipefail", "bash -O extglob", "bash +O extglob", "sh +o errexit", "bash --rcfile /dev/null", "bash --init-file x", "bash -", "bash --"})
}

func TestPatches(t *testing.T) {
	f := newFixture(t)
	patch := func(lines ...string) string {
		return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch"
	}
	f.check(patchTool, []string{
		patch("*** Add File: new.txt", "+x"), patch("*** Update File: $W/a.txt", "@@", "+y", "*** End of File"), patch("*** Delete File: a.txt"),
		patch("*** Update File: a.txt", "*** Move to: src/b.txt"), patch("*** Add File: $S/x", "+x"), patch("*** Add File: $D/x", "+x"),
	}, []string{
		patch("*** Add File: $O/x"), patch("*** Add File: ../outside/x"), patch("*** Add File: $R/x"), patch("*** Add File: out/x"),
		patch("*** Update File: file"), patch("*** Delete File: file"), patch("*** Update File: a.txt", "*** Move to: $O/a"),
		patch("*** Add File: ok", "+x", "*** Add File: $O/x"), patch("*** Add File: .git/config"), patch("*** Add File: $S/.GIT/x"),
		patch("*** Add File: out/../x"), patch("  *** Add File: $O/x"), patch("*** Rename File: a"), patch(), "nonsense",
	})
	f.in.Allow = nil
	f.check(patchTool, []string{patch("*** Add File: $S/x")}, []string{patch("*** Add File: new.txt")})
}

func TestOtherToolsAndFailures(t *testing.T) {
	f := newFixture(t)
	f.in.Allow = []string{"mcp__memory__*"}
	f.check("mcp__memory__save", []string{""}, nil)
	f.check("mcp__other__save", nil, []string{""})
	if f.ask(preToolUse, "update_plan", "") != "" || f.ask(permissionRequest, "update_plan", "") == "" {
		t.Error("another tool of Codex")
	}
	// What cannot be read or recorded is refused.
	input := []byte(`{"hook_event_name":"PreToolUse","cwd":"/w","tool_name":"Bash","tool_input":{"command":"ls"}}`)
	for name, out := range map[string][]byte{
		"policy": Adapter{}.Hook("!", input),
		"input":  Adapter{}.Hook(policy.Encode([]byte(`{}`)), []byte("x")),
	} {
		if !strings.Contains(string(out), `"deny"`) {
			t.Errorf("%s: %s", name, out)
		}
	}
	f.in.Notes = f.worktree + "/none/hooks.jsonl"
	if !strings.Contains(f.ask(preToolUse, "Bash", "ls"), "record") {
		t.Error("it ran without a note")
	}
}
