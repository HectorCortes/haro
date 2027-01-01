package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestScratchGitLocations(t *testing.T) {
	t.Parallel()
	h := newHook(t)
	repo := filepath.Join(h.scratch, "repo")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	git(h.worktree, "init", ".")
	git(h.worktree, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "original")
	git(h.scratch, "init", repo)
	git(h.scratch, "init", "--bare", "bare")
	git(repo, "remote", "add", "user", h.worktree)
	git(repo, "remote", "add", "origin", "https://example.org/repo")
	git(h.scratch, "init", "worktree-outside")
	git(filepath.Join(h.scratch, "worktree-outside"), "config", "core.worktree", h.worktree)
	git(h.worktree, "worktree", "add", "--detach", filepath.Join(h.scratch, "linked"))
	git(h.scratch, "clone", "--reference", h.worktree, h.worktree, "alternate")
	git(filepath.Join(h.scratch, "bare"), "config", "url."+h.worktree+".insteadOf", filepath.Join(h.scratch, "rewrite"))
	before := git(h.worktree, "show-ref")
	copied := filepath.Join(h.scratch, "copy")
	if err := os.Mkdir(copied, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, ".git"), []byte("gitdir: "+filepath.ToSlash(filepath.Join(h.worktree, ".git"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ line, want string }{
		{"git -C $S init", "allow"},
		{"git -C $S/repo commit", "allow"},
		{"git -C $S/bare gc", "allow"},
		{"git -C $S/alternate commit", "allow"},
		{"git -C $S/worktree-outside commit", "deny"},
		{"git -C $S/linked commit", "deny"},
		{"git -C $S/repo --git-dir=.git --work-tree=. commit", "allow"},
		{"git --git-dir=$S/repo/.git --work-tree=$S/repo commit", "allow"},
		{"git -C $S/repo --git-dir=$W/.git --work-tree=$W commit", "deny"},
		{"GIT_CONFIG_GLOBAL=/dev/null git -C $S/repo commit", "allow"},
		{"GIT_INDEX_FILE=$W/index git -C $S/repo add a", "allow"},
		{"GIT_WORK_TREE=$W git -C $S/repo commit", "deny"},
		{"export GIT_COMMON_DIR=$W/.git; git -C $S/repo commit", "deny"},
		{"env GIT_DIR=$W/.git git -C $S/repo commit", "deny"},
		{"cd $S/repo && GIT_DIR=$W/.git git log", "allow"},
		{"cd $S/repo && GIT_WORK_TREE=$W git diff", "allow"},
		{"cd $S/repo && GIT_WORK_TREE=$W git status", "allow"},
		{"cd $S/repo && GIT_WORK_TREE=$W git diff --out=$W/file", "deny"},
		{"cd $S/repo && export GIT_COMMON_DIR=$W/.git && git log", "allow"},
		{"export GIT_DIR=$S/repo/.git; git -C $S/repo commit", "allow"},
		{`GIT_WORK_TREE="$UNKNOWN" git -C $S/repo commit`, "allow"},
		{"export GIT_DIR=$W/.git; unset GIT_DIR; git -C $S/repo commit", "allow"},
		{"cd $S/missing; git commit", "allow"},
		{"cd $S/missing; sh -c 'git commit'", "allow"},
		{"false && cd $S/repo; git commit", "allow"},
		{"false &&\ncd $S/repo\ngit commit", "allow"},
		{"false && mkdir $S/new; cd $S/new; git commit", "allow"},
		{"mkdir $S/missing/child; cd $S/missing/child; git commit", "allow"},
		{"git -C $S/missing init $S/new; cd $S/new; git commit", "allow"},
		{"cd $S/repo & git commit", "allow"},
		{"cd $S/repo | git commit", "allow"},
		{"true || cd $S/repo && git commit", "allow"},
		{"cd $S/missing && git commit", "allow"},
		{"cd $S/missing &&\ngit commit", "allow"},
		{"mkdir -p $S/b\ncd $S/b\ngit init", "allow"},
		{"mkdir $S/c; cd $S/c; git init", "allow"},
		{"mkdir -p $S/e && cd $S/e && git init\ngit add .", "allow"},
		{"git init $S/d; cd $S/d; git status; git commit -m x", "allow"},
		{"git clone $W $S/c; cd $S/c; git commit", "allow"},
		{"cp -r $S/cop* $S/new && cd $S/new && git commit", "allow"},
		{"cp $W/testdata/*.go $S; git -C $S init", "allow"},
		{"cp \"$UNKNOWN\" $S; git -C $S init", "allow"},
		{"cd $S/repo && git config --global user.name x", "deny"},
		{"cd $S/repo && git config --global user.name", "allow"},
		{"cd $S/repo && git config --global --uns user.name", "deny"},
		{"cd $S/repo && git config --global --get user.name", "allow"},
		{"cd $S/linked && git config --global --type bool --get core.bare", "allow"},
		{"cd $S/repo && git config --system --get-all user.name", "allow"},
		{"cd $S/repo && git config --global --get-regexp user", "allow"},
		{"cd $S/repo && git config --system --list", "allow"},
		{"cd $S/repo && git config --global -l", "allow"},
		{"cd $S/repo && git config --global get user.name", "allow"},
		{"cd $S/repo && git config list --system", "allow"},
		{"cd $S/repo && git config --global --unset get", "deny"},
		{"echo --global user.name x | xargs git -C $S/repo config", "allow"},
		{"cd $S/repo && git config --file=$W/config user.name x", "deny"},
		{"cd $S/repo && git config --local user.name x", "allow"},
		{"cd $S/repo && git config core.worktree $W", "allow"},
		{"cd $S/repo && git init --separate-git-dir=$W/git", "allow"},
		{"cd $S/repo && git maintenance start", "allow"},
		{"cd $S/bare && git send-pack $W", "allow"},
		{"cd $S/bare && git push -o logging $W HEAD:main", "deny"},
		{"cd $S/bare && git push $S/rewrite HEAD:main", "allow"},
		{"cd $S/repo && git send-pack user", "allow"},
		{"cd $S/copy && git commit", "deny"},
		{"cp -r $S/copy $S/new && cd $S/new && git commit", "deny"},
		{"cp -r $S/copy/ $S/new && git -C $S/new commit", "deny"},
		{`cd $S/copy; cp -r . $S/new; git -C $S/new commit`, "deny"},
		{`cd $S/copy; cp -r "$PWD" $S/new; git -C $S/new commit`, "deny"},
		{`cd $S/copy; cp -r "$PWD/." $S/repo; git -C $S/repo commit`, "deny"},
		{`cd $S/copy; cp -r "$PWD"/. $S/repo; git -C $S/repo commit`, "deny"},
		{`cd $S/copy; cp -r "$(pwd)" $S/new; git -C $S/new commit`, "deny"},
		{"cp -rT $S/copy $S/repo; git -C $S/repo commit", "deny"},
		{"cp --archive --no-target-directory $S/copy $S/repo; git -C $S/repo commit", "deny"},
		{"rsync -a $S/copy/ $S/repo; git -C $S/repo commit", "deny"},
		{"mv -f $S/copy $S/new; git -C $S/new commit", "deny"},
		{"cp -r $S/copy $S/new; rm $S/new/.git; git -C $S/new commit", "allow"},
		{"cp -r $S/copy $S/new; rm -f -- $S/new/.git; git -C $S/new commit", "allow"},
		{"cp -r $S/copy $S/new; git -C $S/repo commit", "allow"},
		{"cp -r $S/copy/.g* $S/repo; git -C $S/repo commit", "deny"},
		{"cd $S/repo && git archive --remote=origin HEAD", "allow"},
		{"cd $S/repo && git cat-file --filters HEAD:a", "allow"},
		{"cd $S/repo && git rev-list --output=$W/file HEAD", "allow"},
		{"cd $S/repo && git clone $S/alternate $W/another", "allow"},
		{"cd $S/repo && git push unknown HEAD", "allow"},
		{"cd $S/repo && git push https://example.org/repo HEAD", "allow"},
		{"cd $S/repo && git push user HEAD", "deny"},
		{"cd $S/repo && git push origin HEAD", "allow"},
		{"cd $S/linked && git config --local --get user.name", "allow"},
		{"cd $S/linked && git status", "allow"},
	} {
		line := strings.NewReplacer("$S", filepath.ToSlash(h.scratch), "$W", filepath.ToSlash(h.worktree)).Replace(tc.line)
		data, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": line}})
		in := agent.Invocation{Worktree: h.worktree, Scratch: h.scratch, AnyCommand: true}
		out := string(Adapter{}.Hook(hookArg(in), data))
		if !strings.Contains(out, `"permissionDecision":"`+tc.want+`"`) {
			t.Errorf("%s: want %s, got %s", tc.line, tc.want, out)
		}
	}
	git(repo, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "scratch")
	if after := git(h.worktree, "show-ref"); after != before {
		t.Fatalf("the user's refs changed: %s", after)
	}
	nestedScratch := filepath.Join(h.worktree, "nested-scratch")
	if err := os.Mkdir(nestedScratch, 0o755); err != nil {
		t.Fatal(err)
	}
	in := agent.Invocation{Worktree: h.worktree, Scratch: nestedScratch, AnyCommand: true}
	line := "git -C " + filepath.ToSlash(nestedScratch) + " commit"
	data, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": line}})
	out := string(Adapter{}.Hook(hookArg(in), data))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "outside scratch") {
		t.Fatalf("Git would discover the parent repository: %s", out)
	}
}

func TestScratchGitDenialAdvice(t *testing.T) {
	t.Parallel()
	h := newHook(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = h.worktree
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "start")
	git("worktree", "add", "--detach", filepath.Join(h.scratch, "linked"))
	git("init", filepath.Join(h.scratch, "repo"))
	git("-C", filepath.Join(h.scratch, "repo"), "remote", "add", "user", h.worktree)
	for _, tc := range []struct{ line, check, advice string }{
		{"git -C $S/linked commit", "common directory or worktree is outside scratch", "Use git -C with a standalone repository"},
		{"cp -r $S/linked $S/copy && git -C $S/copy commit", "an earlier copy brings a .git file or link", "Clone the source into a fresh folder"},
		{"git -C $S/repo config --system user.name x", "configuration is outside scratch", "Use git config --local"},
		{"git -C $S/repo push user HEAD", "push destination is a local repository outside scratch", "Push to a local repository inside scratch"},
		{"git -C $W commit", "does not allow git commit", "use git -C with a path inside scratch"},
		{"GIT_DIR=$W/.git git -C $S/repo commit", "GIT_DIR points outside scratch", "Use a path inside scratch or unset GIT_DIR"},
	} {
		line := strings.NewReplacer("$S", filepath.ToSlash(h.scratch), "$W", filepath.ToSlash(h.worktree)).Replace(tc.line)
		in := agent.Invocation{Worktree: h.worktree, Scratch: h.scratch, AnyCommand: true}
		data, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": line}})
		out := string(Adapter{}.Hook(hookArg(in), data))
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, tc.check) || !strings.Contains(out, tc.advice) {
			t.Errorf("%s: expected denial with %q and %q, got %s", tc.line, tc.check, tc.advice, out)
		}
	}
}

func TestScratchGitInheritedConfig(t *testing.T) {
	h := newHook(t)
	config := filepath.Join(h.base, "gitconfig")
	if err := os.WriteFile(config, []byte("[user]\nname = Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	in := agent.Invocation{Worktree: h.worktree, Scratch: h.scratch, AnyCommand: true}
	scratch, config := filepath.ToSlash(h.scratch), filepath.ToSlash(config)
	for command, want := range map[string]string{
		"git -C " + scratch + " init":                                  "allow",
		"GIT_CONFIG_GLOBAL=" + config + " git -C " + scratch + " init": "allow",
	} {
		input, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		if out := string(Adapter{}.Hook(hookArg(in), input)); !strings.Contains(out, `"permissionDecision":"`+want+`"`) {
			t.Errorf("%s: want %s, got %s", command, want, out)
		}
	}
}

func TestReadGitAdditionalForms(t *testing.T) {
	t.Parallel()
	h := newHook(t)
	for _, tc := range []struct{ line, want string }{
		{"git rev-parse --show-toplevel", "allow"},
		{"git branch --show-current", "allow"},
		{"git archive --format=zip -o $S/a.zip HEAD", "allow"},
		{"git branch -v name", "deny"},
		{"git cat-file --filters HEAD:a", "deny"},
		{"git rev-list --output=$W/a HEAD", "deny"},
		{"git archive --remote=origin HEAD", "deny"},
		{"git archive -o $W/.git/a.tar HEAD", "deny"},
	} {
		if got := h.decide(nil, "", tc.line); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.line, got, tc.want)
		}
	}
}

func TestReadGitArchiveWithoutAnyCommand(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	h := newHook(t)
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	original := filepath.Join(h.base, "original")
	linked := filepath.Join(h.base, "linked")
	git(h.base, "init", original)
	if err := os.WriteFile(filepath.Join(original, "sample"), []byte("sample\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(original, "add", "sample")
	git(original, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-m", "original")
	git(original, "worktree", "add", "--detach", linked)
	in := agent.Invocation{Worktree: linked, Checkout: original, Scratch: h.scratch}
	decision := func(command string) string {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"cwd": linked, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
		out := string(Adapter{}.Hook(hookArg(in), data))
		if strings.Contains(out, `"permissionDecision":"allow"`) {
			return "allow"
		}
		return "ask"
	}
	at := filepath.ToSlash(filepath.Join(h.scratch, "source.tar"))
	checks := []struct {
		command string
		args    []string
	}{
		{"git rev-parse --verify HEAD", []string{"rev-parse", "--verify", "HEAD"}},
		{"git merge-base --is-ancestor HEAD HEAD", []string{"merge-base", "--is-ancestor", "HEAD", "HEAD"}},
		{"git ls-tree --full-tree -r HEAD", []string{"ls-tree", "--full-tree", "-r", "HEAD"}},
		{"git show-ref --head", []string{"show-ref", "--head"}},
		{"git rev-list --count HEAD", []string{"rev-list", "--count", "HEAD"}},
		{"git cat-file -t HEAD", []string{"cat-file", "-t", "HEAD"}},
		{"git describe --always HEAD", []string{"describe", "--always", "HEAD"}},
		{"git describe --always --abbrev", []string{"describe", "--always", "--abbrev"}},
		{"git describe --always --abbrev=12 HEAD", []string{"describe", "--always", "--abbrev=12", "HEAD"}},
		{"git for-each-ref --format=%(refname)", []string{"for-each-ref", "--format=%(refname)"}},
		{"git for-each-ref --merged", []string{"for-each-ref", "--merged"}},
		{"git branch --show-current", []string{"branch", "--show-current"}},
		{"git tag --list", []string{"tag", "--list"}},
		{"git grep -n -e sample", []string{"grep", "-n", "-e", "sample"}},
		{"git grep -esample", []string{"grep", "-esample"}},
		{"git archive --format=tar -o " + at + " HEAD", []string{"archive", "--format=tar", "-o", at, "HEAD"}},
		{"git archive -o" + at + " HEAD", []string{"archive", "-o" + at, "HEAD"}},
	}
	before := git(original, "show-ref")
	for _, check := range checks {
		command := strings.ReplaceAll(check.command, "%(refname)", "'%(refname)'")
		if got := decision(command); got != "allow" {
			t.Errorf("%s: want allow, got %s", command, got)
			continue
		}
		git(linked, check.args...)
	}
	if got := git(original, "show-ref"); got != before {
		t.Fatalf("read commands changed the refs: %s", got)
	}
	for _, line := range []string{
		"git grep --textconv -e x", "git rev-list --out=y HEAD", "git describe --dirty",
		"git branch -vv new", "git tag --sort=v:refname new", "git cat-file --filters HEAD:a",
		"git for-each-ref --format='%(signature:grade)'", "git archive --remote=origin --exec=foo HEAD",
		"git for-each-ref --sort=signature", "git branch --sort=-signature:grade --list",
		"git archive --worktree-attributes HEAD", "git archive -o " + filepath.ToSlash(filepath.Join(original, "outside.tar")) + " HEAD",
	} {
		if got := decision(line); got != "ask" {
			t.Errorf("%s: want ask, got %s", line, got)
		}
	}
	git(original, "config", "filter.sample.smudge", "touch "+filepath.ToSlash(filepath.Join(h.scratch, "marker")))
	if got := decision("git archive -o " + at + " HEAD"); got != "ask" {
		t.Errorf("archive with configured filter: want ask, got %s", got)
	}
	if _, err := os.Stat(filepath.Join(h.scratch, "marker")); !os.IsNotExist(err) {
		t.Fatalf("checking archive executed the filter or could not inspect its marker: %v", err)
	}
	in.Git = []string{"archive"}
	if got := decision("git archive --remote=origin HEAD"); got != "allow" {
		t.Errorf("explicit archive list: want allow, got %s", got)
	}
}
