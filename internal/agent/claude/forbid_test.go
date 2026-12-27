package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

// TestForbiddenInsideALine has lines that agents write, where the forbidden
// command is not at the start, or where its text is not a command.
func TestForbiddenInsideALine(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w, scratch := base+"/wt", base+"/scratch"
	for _, d := range []string{w, scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(git []string, approved, command string) string {
		in := agent.Invocation{Worktree: w, Scratch: scratch, Haro: "haro", AnyCommand: true, Git: git, Forbid: []string{"git push *", "gh pr merge *"}}
		if approved != "" {
			in.Commands = []agent.Access{{Command: approved, Mode: agent.Run}}
		}
		data, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		out := string(Adapter{}.Hook(hookArg(in), data))
		for _, d := range []string{"allow", "deny"} {
			if strings.Contains(out, `"permissionDecision":"`+d+`"`) {
				return d
			}
		}
		return ""
	}
	all := []string{agent.GitAll}
	for command, want := range map[string]string{
		"# don't stop here\ngit push":                 "deny",
		"cat > a <<'EOF'\nit's text\nEOF\ngit push":   "deny",
		"cat > a <<EOF\nrun\ngit push\nEOF\nls":       "allow",
		"cat > a <<-EOF\n\tgit push\n\tEOF\ngit push": "deny",
		"bash <<EOF\ngit push\nEOF":                   "deny",
		"git commit -m \"$(cat <<'EOF'\nfix: don't \"git push\"\n\ngit push is done later\nEOF\n)\"": "allow",
		"git commit -m \"$(cat <<'EOF'\nfix: don't \"stop\"\nEOF\n)\" && git push":                   "deny",
		"url=\"$(gh pr merge 1)\"":                "deny",
		"echo `git push`":                         "deny",
		"echo \"`git push`\"":                     "deny",
		"gh pr \\\n  merge 1":                     "deny",
		"git -c user.name=x push":                 "deny",
		"git -c user.name=x commit -m 'git push'": "allow",
		"git --git-dir ../x push":                 "deny",
		"timeout 60 git push":                     "deny",
		"sudo env A=1 git push":                   "deny",
		"eval 'git push'":                         "deny",
		"/usr/bin/gh pr merge 1":                  "deny",
		"case x in x) git push;; esac":            "deny",
		"cat <<< \"git push\"":                    "allow",
		"echo $'don\\'t'; git push":               "deny",
		"echo 'git push' > a # git push":          "allow",
		"echo ${x#a} && git push":                 "deny",
		"diff <(git push) b":                      "deny",
		"echo 'open":                              "allow",
		"git push 'open":                          "deny",
	} {
		if got := decide(all, "", command); got != want {
			t.Errorf("%q: want %s, got %s", command, want, got)
		}
	}
	for command, want := range map[string]string{
		"cd " + scratch + " && git init && git -c user.name=x commit": "allow",
		"(cd " + scratch + " && git init); git commit":                "deny",
		"cd " + scratch + " && git --git-dir=" + w + "/.git commit":   "deny",
		"cd " + scratch + " && GIT_DIR=" + w + "/.git git commit":     "deny",
		"cd " + scratch + " && cd \"$REPO\" && git commit":            "deny",
		"cd " + scratch + " && git -C \"$REPO\" commit":               "deny",
	} {
		if got := decide(nil, "", command); got != want {
			t.Errorf("%q: want %s, got %s", command, want, got)
		}
	}
	for command, want := range map[string]string{
		"git push && ls":              "allow",
		"timeout 60 git push":         "allow",
		"git push -f>log":             "deny",
		"git push $(cat x)":           "deny",
		"cd " + base + " && git push": "deny",
	} {
		if got := decide(all, "git push", command); got != want {
			t.Errorf("approved git push, %q: want %s, got %s", command, want, got)
		}
	}
}

// FuzzEachCommand checks that any line can be read.
func FuzzEachCommand(f *testing.F) {
	for _, s := range []string{"a \"$(b 'c", "`a \"`b", "cat <<A <<-'B'\nx\nA\n\ty", "a $'\\", "(a;(b)c))\\", "a <<", "x &> y 2>&1 | z"} {
		f.Add(s)
	}
	p := policy{Worktree: "/w", Any: true, Forbid: []string{"git push *"}}
	f.Fuzz(func(t *testing.T, line string) { p.forbidden("/w", line) })
}
