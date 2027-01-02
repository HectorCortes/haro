package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

type hook struct{ base, worktree, scratch string }

func TestHookAcceptsV080Policy(t *testing.T) {
	// The argument was emitted by hookArg from the v0.8.0 tag.
	fixture, err := os.ReadFile("testdata/hook-policy-v0.8.0.txt")
	if err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{
		"git push unapproved": "deny",
		"git push approved":   "allow",
		"echo hello":          "allow",
	} {
		input, err := json.Marshal(map[string]any{
			"cwd": "/worktree", "tool_name": "Bash", "tool_input": map[string]string{"command": command},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := (Adapter{}).Hook(strings.TrimSpace(string(fixture)), input); !strings.Contains(string(got), `"permissionDecision":"`+want+`"`) {
			t.Errorf("%q: want %s, got %s", command, want, got)
		}
	}
}

func newHook(t *testing.T) hook {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := hook{base, base + "/wt", base + "/scratch"}
	for _, d := range []string{h.worktree, h.scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// decide returns what is decided about a command when any is allowed. $W, $S
// and $O are the worktree, the scratch folder and another one.
func (h hook) decide(git []string, approved, command string) string {
	// In a shell of Windows a path has '/', because a backslash escapes.
	folders := strings.NewReplacer("$W", filepath.ToSlash(h.worktree), "$S", filepath.ToSlash(h.scratch), "$O", filepath.ToSlash(h.base))
	in := agent.Invocation{Worktree: h.worktree, Scratch: h.scratch, Haro: "haro", AnyCommand: true, Git: git, Forbid: []string{"git push *", "gh pr merge *", "gh repo *"}}
	if approved != "" {
		in.Commands = []agent.Access{{Command: folders.Replace(approved), Mode: agent.Run}}
	}
	data, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": folders.Replace(command)}})
	out := string(Adapter{}.Hook(hookArg(in), data))
	for _, d := range []string{"allow", "deny"} {
		if strings.Contains(out, `"permissionDecision":"`+d+`"`) {
			return d
		}
	}
	return ""
}

// TestForbiddenInsideALine has lines that agents write, where the forbidden
// command is not at the start, or where its text is not a command.
func TestForbiddenInsideALine(t *testing.T) {
	h := newHook(t)
	for name, c := range map[string]struct {
		git         []string
		allow, deny []string
	}{
		"any git command": {[]string{agent.GitAll}, []string{
			"cat > a <<EOF\nrun\ngit push\nEOF\nls",
			"cat <<'EOF' > a.md\n$(git push)\nEOF",
			"git commit -m \"$(cat <<'EOF'\nfix: don't \"git push\"\n\ngit push is done later\nEOF\n)\"",
			"git -c user.name=x commit -m 'git push'",
			`cat <<< "git push"`,
			"echo 'git push' > a # git push",
			"echo 'open",
			"npm test &>log; ls",
			"timeout 5 echo gh repo x",
			"gh pr view 5 --repo o/r",
		}, []string{
			"# don't stop here\ngit push",
			"cat > a <<'EOF'\nit's text\nEOF\ngit push",
			"cat > a <<-EOF\n\tgit push\n\tEOF\ngit push",
			"cat <<EOF > a.md\n$(git push)\nEOF",
			"bash <<EOF\ngit push\nEOF",
			"sudo bash <<EOF\ngit push\nEOF",
			"cat <<EOF | bash\ngit push\nEOF",
			"git commit -m \"$(cat <<'EOF'\nfix: don't \"stop\"\nEOF\n)\" && git push",
			`url="$(gh pr merge 1)"`,
			"echo `git push`",
			"echo \"`git push`\"",
			"gh pr \\\n  merge 1",
			"gh pr -R o/r merge 5",
			"git -c user.name=x push",
			"git --git-dir ../x push",
			"timeout 60 git push",
			"timeout -s KILL 5 git push",
			"find . -name x | xargs -n 1 git push",
			"sudo env A=1 git push",
			"eval 'git push'",
			"bash -ce 'git push'",
			"dash -c 'git push'",
			"/usr/bin/gh pr merge 1",
			"case x in x) git push;; esac",
			`echo $'don\'t'; git push`,
			"echo ${x#a} && git push",
			"echo $((1<<3))\ngit push",
			"echo $(( $(git push) ))",
			"((a = 1 << 3))\ngit push",
			"diff <(git push) b",
			"git push 'open",
			"npm test >log 2>&1& git push",
			"npm test >log&&git push",
		}},
		"only reading with git": {nil, []string{
			"cd $S && git init && git -c user.name=x commit",
			`cd $S && git -c user.name="$NAME" commit -m x`,
			"cd $S && GIT_AUTHOR_NAME=x git commit -m a",
			"cd $S && GIT_TERMINAL_PROMPT=0 git clone x",
			"mkdir -p $S/a && cd $S/a && git init",
			"command -v git gh node",
			"sudo apt-get install -y git curl",
			"timeout 60 grep -rn git internal/",
			"xargs grep -l git README.md < files",
			"cd $S && git --git-dir=$W/.git commit",
			`cd $S && cd "$REPO" && git commit`,
			`cd $S && git -C "$REPO" commit`,
			"cd $S && cd ~other && git commit -m a",
			"cd $S/nope || git commit",
		}, []string{
			"(cd $S && git init); git commit",
			"cd $S && GIT_DIR=$W/.git git commit",
			"cd $S && export GIT_DIR=$W/.git && git commit",
			"cd $S && cd ~/x && git commit -m a",
			"cd $S && git -C ~/x commit",
			"cd $S && pushd $O && git commit",
			"sudo -u me git commit",
			"env -u A B=1 git commit",
		}},
	} {
		for want, commands := range map[string][]string{"allow": c.allow, "deny": c.deny} {
			for _, command := range commands {
				if got := h.decide(c.git, "", command); got != want {
					t.Errorf("%s, %q: want %s, got %s", name, command, want, got)
				}
			}
		}
	}
}

// TestApprovedPart checks that an approval covers the same command in the same
// folder, and nothing that changes what it does.
func TestApprovedPart(t *testing.T) {
	h := newHook(t)
	for _, c := range []struct{ approved, command, want string }{
		{"git push", "git push && ls", "allow"},
		{"git push", "timeout 60 git push", "allow"},
		{"git push", "if git push; then echo a; fi", "allow"},
		{"git push", "! git push", "allow"},
		{"git push", "nohup git push > a 2>&1 &", "allow"},
		{"git push", "cd $W && git push", "allow"},
		{"cd $O && git push", "cd $O && git push && ls", "allow"},
		{"cd $O && git push", "git push; ls", "deny"},
		{"cd $S/fix && git push", "git push; ls", "deny"},
		{`cd "$X" && git push`, `cd "$Y" && git push`, "deny"},
		{"git push", "cd $O && git push", "deny"},
		{"git push", "cd $S && git push", "deny"},
		{"git push", "cd ~/other && git push", "deny"},
		{"git push", "git push -f>log", "deny"},
		{"git push", "git push $(cat x)", "deny"},
		{"git push", "echo --force | xargs git push", "deny"},
		{"git push", "env GIT_DIR=/o/.git git push", "deny"},
		{"git push", "export GIT_DIR=/o/.git; git push", "deny"},
		{"git push", "export GIT_DIR=/o/.git; sh -c 'git push'", "deny"},
		{"git push", "sudo git push", "deny"},
		{"gh pr merge 1", "env GH_REPO=o/other gh pr merge 1", "deny"},
		{"export GH_REPO=o/other; gh pr merge 1", "gh pr merge 1; ls", "deny"},
		{`T=v1; gh pr merge "$T"`, `T=v2; gh pr merge "$T"`, "deny"},
		{"cat a | xargs gh pr merge", "cat b | xargs gh pr merge", "deny"},
		{"gh pr merge 1 -F - < a", "gh pr merge 1 -F - < b", "deny"},
	} {
		if got := h.decide([]string{agent.GitAll}, c.approved, c.command); got != c.want {
			t.Errorf("approved %q, %q: want %s, got %s", c.approved, c.command, c.want, got)
		}
	}
}
