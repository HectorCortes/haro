//go:build !windows

package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestGitDecisions(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c, w := base+"/repo", base+"/repo-wt" // names that share a prefix
	for _, d := range []string{c + "/src", w + "/src/app"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(c, w+"/link"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{base + "/git", w + "/nested/.git", w + "/bare/objects", w + "/bare/refs", w + "/bare/in"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for file, text := range map[string]string{w + "/.git": "gitdir: " + base + "/git\n", w + "/bare/HEAD": "ref: refs/heads/x\n"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(c+"/src", w+"/src/up"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	decide := func(git []string, command string) string {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		out := Adapter{}.Hook(hookArg(agent.Invocation{Worktree: w, Checkout: c, Git: git}), in)
		if len(out) == 0 {
			return "none"
		}
		var v struct {
			H struct {
				Event    string `json:"hookEventName"`
				Decision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out, &v); err != nil || v.H.Event != "PreToolUse" {
			t.Fatalf("bad answer %s", out)
		}
		return v.H.Decision
	}
	expand := strings.NewReplacer("$W", w, "$C", c, "$R", base)
	for want, commands := range map[string][]string{
		"allow": {
			"git log", "git log --oneline -5", "git -C $W log --oneline -5 -- a.txt 2>&1 | head -20", `git -C "$W" status`, "git -C '$W' status --short",
			"git --no-pager show --stat", "git -C $W --no-pager log", "git --no-pager -C $W diff", "git diff main..HEAD", "git diff main...HEAD -- src/app/x.go",
			"git show HEAD:src/app/x.go", "git show HEAD~1^:a.txt", "git show HEAD@{1}", "cd src && git diff --stat HEAD~1 -- ../a.txt", "cd $W && git log -1",
			"git status && git diff; git log -1\ngit blame -L 1,5 a.txt", "git log --format='%h %s' | grep -i fix | head -n 3", `git log --grep="a \"b\" $"`,
			"git log --author=x 2>/dev/null | wc -l", "git ls-files", "git -C $W ls-files && git log --stat | head -50", "git ls-files -o --exclude-standard src", "git diff --output-indicator-new=+", "echo '---' && git status", "git diff /dev/null a.txt", `git log --"on"eline`,
		},
		"deny": {
			"git diff /dev/null $C/private.txt", "git diff /dev/null ../repo/private.txt", "git diff /dev/null $R//repo/private.txt", "git diff /dev/null $R/./repo/private.txt",
			`git diff /dev/null $R/"repo"/private.txt`, `git diff /dev/null .""./repo/private.txt`, "git diff /dev/null ~/repo/private.txt", "git blame --contents ../repo/private.txt a.txt",
			"git blame --contents=$C/private.txt a.txt", "git diff --no-index a.txt $C", "git diff /dev/null link/private.txt", "cd src && git diff /dev/null ../../repo/private.txt",
			"git diff /dev/null src/up/../private.txt", "git blame --contents src/up/../private.txt a.txt", "git blame -wS../repo/private.txt a.txt",
			"X=1 git diff /dev/null $C/private.txt", "git diff /dev/null $C/private.txt > x", "git -C $C diff",
		},
		"none": {
			"ls", "echo hi", "cd src", "git -C $C ls-files", "git ls-files -oX../repo/private.txt", "git ls-files -o --exclude-from=$C/private.txt", "git commit -m x", "git branch x", "git push", "git -C $C log", "git -C $R log", "git log --output=x", "git log --outp=x", `git log --"ou"tput=x`,
			`git log --o\utput=x`, "git log --output x", "git log -1 --o''utput=x", "git log > x", "git log >> x", "git log 2>x", "git log && touch x", "git log | tee x", "git log | sort -o x",
			"git log | grep -f x y", "git log | head x.txt", "git log | grep a b", "git log $(touch x)", "git log `touch x`", `git log "$(touch x)"`, "git log $X", "git log &", "git log || git push",
			"(git log)", "git log <(ls)", "git log *.go", "git log {a,b}", "git -c core.pager=x log", "git --exec-path=x log", "GIT_PAGER=x git log", "/x/git log", "git", "git -C", "git log 'x",
			"cd .. && git log", "cd nowhere; git log", "git diff && cd src; git diff ../x", "cd src | git diff ../x", "git log | cd src; git diff ../x", "git diff /dev/null /etc/hostname", "git diff /dev/null ~/x", "git log -O../x", "git log =ls", "git log # x", "git log \\\n x", "git log |& cat", "git\tlog\x01",
			`git log -1 {--grep=\},--output=../repo/a.txt}`, `git log {--grep='}',--output=x}`, "git log a{1..3}", "git log {a}", "git log ''~/x", "git log -pO../repo/private.txt -1", "git log -pO/etc/x",
			"git -C nested status", "cd nested && git status", "git -C bare status", "cd bare/in && git status", "git -C src/up/.. log", "cd src/up/.. && git log",
			`git commit -m "what git diff $C/a.txt does"`,
		},
	} {
		for _, command := range commands {
			if got := decide(nil, expand.Replace(command)); got != want {
				t.Errorf("%s: want %s, got %s", command, want, got)
			}
		}
	}
	if err := os.WriteFile(w+"/.git", []byte("gitdir: nested/.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := decide(nil, "git status"); got != "none" {
		t.Errorf("replaced .git: got %s", got)
	}
	if err := os.WriteFile(w+"/.git", []byte("gitdir: "+base+"/git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]string{`git -C $W commit -m "Explain git log --output, and $C/a.txt"`: "allow", "git log": "none", "git commit -m $(x)": "none"} {
		if got := decide([]string{"commit"}, expand.Replace(command)); got != want {
			t.Errorf("list, %s: want %s, got %s", command, want, got)
		}
	}
	for _, bad := range [][2]string{{"%", "{}"}, {hookArg(agent.Invocation{Worktree: w}), "x"}, {hookArg(agent.Invocation{}), `{"cwd":"/","tool_name":"Bash","tool_input":{"command":"git log"}}`}} {
		if out := (Adapter{}).Hook(bad[0], []byte(bad[1])); len(out) != 0 {
			t.Errorf("bad input %q answered %s", bad, out)
		}
	}
}

func TestMkdirDecisions(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w, s, x := base+"/wt", base+"/scratch/implement@t1", base+"/ext"
	for _, d := range []string{w + "/src", w + "/nested/.git", s + "/sample", x, base + "/git"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{w + "/out": x, s + "/out": x, s + "/gone": x + "/none", w + "/in": s, w + "/g": w + "/nested/.git"} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(w+"/.git", []byte("gitdir: "+base+"/git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expand := strings.NewReplacer("$W", w, "$S", s, "$X", x)
	const (
		scratch  = "only in the scratch folder"
		both     = "also in the worktree"
		undecide = "never"
	)
	for where, commands := range map[string][]string{
		scratch: {
			"mkdir $S/a", "mkdir -p $S/a/b $S/c", "mkdir --parents -v --verbose '$S/a b'", "mkdir -- $S/a", "cd $S && mkdir a", "cd $S/sample; mkdir -p a/b", "mkdir $S/a && git status",
			"mkdir $S/a 2>&1 | tail -3", "mkdir in/a",
		},
		both: {"mkdir a", "mkdir -p src/a/b", "mkdir $W/a", "cd src && mkdir a", "mkdir a $S/b", "git log -1 && mkdir a", "mkdir -- -m"},
		undecide: {
			"mkdir", "mkdir -p", "mkdir $X/a", "mkdir $S/a $X/a", "mkdir /tmp/a", "mkdir out/a", "mkdir $S/out/a", "mkdir -p $S/gone/a", "mkdir ../a", "mkdir $S/../a", "mkdir -p ../new/../wt/a",
			"mkdir -m 777 $S/a", "mkdir -m777 $S/a", "mkdir --mode=777 $S/a", "mkdir -Z $S/a", "mkdir $S/{a,b}", "mkdir $S/*", "mkdir $HOME/a", "mkdir $S/$(x)", "mkdir $S/a > x",
			"mkdir $S/.git", "mkdir -p $S/a/.git/hooks", "mkdir $S/.GIT/x", "mkdir .git/x", "mkdir g/hooks", "mkdir $S/a && npm test", "mkdir $S/a; rm -r $S/a", "X=1 mkdir $S/a",
			"mkdir $S/a && cd $S/a", "cd $S && git init", "cd $S && git status", "git -C $S status", "git init $S/a", "/bin/mkdir $S/a", "rmdir $S/a", "cd $S", "mkdir $S/a &", "(mkdir $S/a)",
		},
	} {
		for _, command := range commands {
			for name, allow := range map[string][]string{"nothing": nil, "a part": {"Read", "Edit(docs/**)"}, "any file": {"Read", "Edit, Write"}} {
				in, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": expand.Replace(command)}})
				out := Adapter{}.Hook(hookArg(agent.Invocation{Worktree: w, Scratch: s, Allow: allow, Access: []agent.Access{{Path: x, Mode: agent.Write}}}), in)
				want := where == scratch || where == both && name == "any file"
				if got := strings.Contains(string(out), `"permissionDecision":"allow"`); got != want || !got && len(out) > 0 {
					t.Errorf("%s, allowing %s: want %v, got %q", command, name, want, out)
				}
			}
		}
	}
	in, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": "mkdir a"}})
	if out := (Adapter{}).Hook(hookArg(agent.Invocation{Worktree: w, Allow: []string{"Read"}}), in); len(out) > 0 {
		t.Errorf("without a scratch folder: %s", out)
	}
}

func TestArgsGit(t *testing.T) {
	for name, c := range map[string]struct {
		git       []string
		has, lack []string
	}{
		"default": {nil, []string{`"PreToolUse"`, `'/o'\\''x/haro' hook claude `}, []string{"Bash(git"}},
		"list":    {[]string{"log", "commit"}, []string{`"PreToolUse"`, "\nBash(git commit *)\n"}, []string{"Bash(git log", "Bash(git *)"}},
		"all":     {[]string{agent.GitAll}, []string{"--allowedTools\nRead(//w/**)\nBash(git *)\n"}, []string{"PreToolUse"}},
		"none":    {[]string{}, []string{"PreToolUse"}, []string{"Bash(git"}},
	} {
		got := strings.Join(Adapter{}.Args(agent.Invocation{Git: c.git, Allow: []string{"Read"}, Haro: "/o'x/haro", Worktree: "/w", Checkout: "/c"}), "\n") + "\n"
		for _, s := range c.has {
			if !strings.Contains(got, s) {
				t.Errorf("%s: missing %q in %s", name, s, got)
			}
		}
		for _, s := range c.lack {
			if strings.Contains(got, s) {
				t.Errorf("%s: unexpected %q in %s", name, s, got)
			}
		}
	}
}

func TestApprovedCommandIsExact(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"wt/sub", "scratch", "out"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := base + "/wt"
	for _, git := range [][]string{nil, {agent.GitAll}, {}} {
		for _, command := range []string{"npm test", `x),Bash(*`, "cat <<'E'\na, b\nE", `sh -c "echo $(date) > a" && ls *.go | wc`, "git push origin HEAD"} {
			in := agent.Invocation{Worktree: w, Scratch: base + "/scratch", Haro: "haro", Git: git, Commands: []agent.Access{{Command: command, Mode: agent.Run}}}
			answer := func(cwd, text string, more string) string {
				quoted, _ := json.Marshal(text)
				return string(Adapter{}.Hook(hookArg(in), []byte(`{"cwd":"`+cwd+`","tool_name":"Bash","tool_input":{"command":`+string(quoted)+more+`}}`)))
			}
			for _, cwd := range []string{w, w + "/sub", base + "/scratch"} {
				if out := answer(cwd, command, ""); !strings.Contains(out, `"permissionDecision":"allow"`) {
					t.Errorf("%s in %s: %s", command, cwd, out)
				}
			}
			for _, out := range []string{answer(w, command+" ", ""), answer(w, command+" && x", ""), answer(w, "x; "+command, ""),
				answer(base+"/out", command, ""), answer(w, command, `,"dangerouslyDisableSandbox":true`)} {
				if strings.Contains(out, `"allow"`) {
					t.Errorf("%s: something else was allowed: %s", command, out)
				}
			}
			args := strings.Join(Adapter{}.Args(in), "\n")
			if !strings.Contains(args, "PreToolUse") || strings.Contains(args, command) {
				t.Errorf("arguments: %s", args)
			}
		}
	}
	in, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": "mkdir a"}})
	all := agent.Invocation{Worktree: w, Allow: []string{"Edit"}, Git: []string{agent.GitAll}, Commands: []agent.Access{{Command: "x", Mode: agent.Run}}}
	if out := (Adapter{}).Hook(hookArg(all), in); len(out) > 0 {
		t.Errorf("an approval changes what the project decides: %s", out)
	}
}

func TestAnyCommand(t *testing.T) {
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
	forbid := []string{"git push *", "gh pr merge *", "terraform apply"}
	decide := func(in agent.Invocation, command string) string {
		in.Worktree, in.Scratch, in.Haro, in.Forbid = w, scratch, "haro", forbid
		data, _ := json.Marshal(map[string]any{"cwd": w, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		out := string(Adapter{}.Hook(hookArg(in), data))
		if out == "" {
			return ""
		}
		return regexp.MustCompile(`"permissionDecision":"(\w+)"`).FindStringSubmatch(out)[1]
	}
	all := agent.Invocation{AnyCommand: true, Git: []string{agent.GitAll}}
	read := agent.Invocation{AnyCommand: true}
	ask := agent.Invocation{Git: []string{agent.GitAll}}
	none := agent.Invocation{Git: []string{}}
	for _, c := range []struct {
		command              string
		all, read, ask, none string
	}{
		{"npm test > out.txt; rm -rf x", "allow", "allow", "", ""},
		{"gh pr view 12", "allow", "allow", "", ""},
		{"gh pr merge", "deny", "deny", "deny", "deny"},
		{"cd x && GH_TOKEN=y gh pr merge 12 --squash", "deny", "deny", "deny", "deny"},
		{"gh pr merged", "allow", "allow", "", ""},
		{"terraform apply", "deny", "deny", "deny", "deny"},
		{"terraform apply -auto", "allow", "allow", "", ""},
		{"git log | cat", "allow", "allow", "", "deny"},
		{"git commit -m 'git push'", "allow", "deny", "", "deny"},
		{"git -C . push origin", "deny", "deny", "deny", "deny"},
		{`bash -lc "npm ci && git push"`, "deny", "deny", "deny", "deny"},
		{"cd " + scratch + " && git init", "allow", "allow", "", "deny"},
		{"sleep 1 & git push", "deny", "deny", "deny", "deny"},
		{"false || (git push)", "deny", "deny", "deny", "deny"},
		{"for i in 1; do git push; done", "deny", "deny", "deny", "deny"},
		{"gh pr view 1 > git 2>&1", "allow", "allow", "", ""},
	} {
		for name, x := range map[string]struct {
			in   agent.Invocation
			want string
		}{"all": {all, c.all}, "read": {read, c.read}, "ask": {ask, c.ask}, "none": {none, c.none}} {
			if got := decide(x.in, c.command); got != x.want {
				t.Errorf("%s, %s: want %q, got %q", name, c.command, x.want, got)
			}
			x.in.Commands = []agent.Access{{Command: c.command, Mode: agent.Run}}
			if got := decide(x.in, c.command); got != "allow" {
				t.Errorf("%s, %s: approved, but %q", name, c.command, got)
			}
		}
	}
	approved := all
	approved.Commands = []agent.Access{{Command: "gh pr merge 1 --squash", Mode: agent.Run}}
	for command, want := range map[string]string{
		"gh pr merge 1 --squash > out.txt 2>&1 && cat out.txt": "allow",
		"echo x | gh pr merge 1 --squash":                      "deny",
		"gh pr merge 1 --squash --admin":                       "deny",
		"gh pr merge 2 --squash":                               "deny",
		"gh pr merge 1 --squash; git push":                     "deny",
	} {
		if got := decide(approved, command); got != want {
			t.Errorf("%s: want %s, got %s", command, want, got)
		}
	}
}
