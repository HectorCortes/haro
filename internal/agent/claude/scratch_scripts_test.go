//go:build !windows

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

func TestScratchScripts(t *testing.T) {
	t.Parallel()
	// Snapshot of the hook before the positive-evidence rule. The original
	// 50 scripts and the variable subshell were allowed in that run.
	previousDenials := map[string]bool{
		"for-loop": true, "while-loop": true, "conditional": true, "brace-group": true,
		"function": true, "xargs": true, "copy-visible-files": true, "init-inline-config": true,
		"clone-recurse-submodules": true, "scratch-below-repository": true,
	}
	for _, tc := range []struct{ name, script string }{
		{"mkdir-newlines", "mkdir -p @S@/b\ncd @S@/b\ngit init"},
		{"mkdir-semicolons", "mkdir @S@/c; cd @S@/c; git init"},
		{"mkdir-chain-then-line", "mkdir -p @S@/e && cd @S@/e && git init\ngit add ."},
		{"mkdir-parents", "mkdir -p @S@/dir/sub; cd @S@/dir; git init"},
		{"init-then-enter", "git init @S@/d; cd @S@/d; git status; git commit --allow-empty -m x"},
		{"init-bare", "git init --bare @S@/bare; cd @S@/bare; git symbolic-ref HEAD"},
		{"init-branch", "cd @S@; git init -b main second; cd second; git status"},
		{"clone-then-enter", "git clone @W@ @S@/copy; cd @S@/copy; git switch -c trial"},
		{"clone-default-directory", "cd @S@; git clone @W@; cd wt; git switch -c trial"},
		{"clone-reference", "git clone --reference @W@ @W@ @S@/copy; git -C @S@/copy commit --allow-empty -m x"},
		{"clone-no-local", "git clone --no-local @W@ @S@/copy; git -C @S@/copy branch trial"},
		{"clone-then-commit", "git clone -q @W@ @S@/copy && cd @S@/copy && git commit --allow-empty -m scratch"},
		{"cd-continuation", "mkdir @S@/new; cd @S@/new &&\n git init &&\n git add ."},
		{"cd-comment-continuation", "cd @S@/r && # use the sample\n git commit --allow-empty -m scratch"},
		{"cd-relative", "cd @S@; cd r; git commit --allow-empty -m scratch"},
		{"cd-quoted", "cd \"@S@/r\"; git branch trial"},
		{"subshell", "(cd @S@/r; git branch trial)"},
		{"bash-string", "bash -c 'cd @S@/r; git branch trial'"},
		{"git-location", "git -C @S@/r branch trial"},
		{"git-metadata-location", "git -C @S@/r --git-dir=.git --work-tree=. branch trial"},
		{"variable-cd", "S=@S@\ncd \"$S\" && git init"},
		{"variable-globals", "S=@S@; git -C \"${S}/r\" branch trial"},
		{"variable-nested", "S=@S@\nR=\"$S/new\"\nmkdir \"$R\"; cd \"$R\"; git init"},
		{"exported-path", "export R=@S@/r; cd \"$R\"; git branch trial"},
		{"mktemp-assignment", "D=$(mktemp -d \"@S@/sample.XXXXXX\") && cd \"$D\" && git init && git add ."},
		{"mktemp-with-variable", "S=@S@; D=$(mktemp -d \"$S/sample.XXXXXX\") &&\n git -C \"$D\" init"},
		{"mktemp-in-scratch", "cd @S@; D=$(mktemp -d ./sample.XXXXXX) && cd \"$D\" && git init"},
		{"copy-glob", "mkdir @S@/new; cp @W@/testdata/*.go @S@/new; cd @S@/new; git init; git add ."},
		{"copy-unknown-source", "cd @S@; cp \"$SOURCE_FILE\" .; git init; git add sample.go"},
		{"create-heredoc", "cd @S@/r\ncat > example <<'EOF'\ngit commit -m example\nEOF\ngit add example; git commit -m file"},
		{"create-printf", "cd @S@/r; printf '%s\\n' content > example; git add .; git commit -m example"},
		{"commit-inline-identity", "git -C @S@/r -c user.name=Scratch commit --allow-empty -m scratch"},
		{"commit-config-global-devnull", "GIT_CONFIG_GLOBAL=/dev/null git -C @S@/r commit --allow-empty -m scratch"},
		{"config-local", "cd @S@/r; git config --local user.name Scratch; git config --local user.email scratch@example.org"},
		{"branch-create", "git -C @S@/r branch trial"},
		{"switch-create", "git -C @S@/r switch -c trial"},
		{"branch-delete", "cd @S@/r; git branch trial && git branch -d trial"},
		{"merge-ff", "cd @S@/r; git switch -c trial; git commit --allow-empty -m trial; git switch main; git merge --ff-only trial"},
		{"merge-no-ff", "cd @S@/r; git switch -c trial; git commit --allow-empty -m trial; git switch main; git merge --no-ff -m merge trial"},
		{"tag-lightweight", "cd @S@/r; git tag v1; git tag --list"},
		{"tag-annotated", "git -C @S@/r tag -a v1 -m sample"},
		{"worktree-add", "git -C @S@/r worktree add --detach @S@/linked; cd @S@/linked && git commit --allow-empty -m scratch"},
		{"worktree-remove", "cd @S@/r; git worktree add -b trial ../linked; git worktree remove ../linked"},
		{"stash", "cd @S@/r; printf 'changed\\n' > tracked; git stash push -m test; git stash pop"},
		{"rebase", "cd @S@/r; git branch trial; git commit --allow-empty -m main; git switch trial; git rebase main"},
		{"reset", "cd @S@/r; git commit --allow-empty -m trial; git reset --hard HEAD^"},
		{"log-head", "cd @S@/r; git log --oneline | head -n 1"},
		{"log-tee", "git -C @S@/r log --oneline | tee @S@/log"},
		{"archive", "git -C @S@/r archive --format=tar -o @S@/tree.tar HEAD"},
		{"gc", "git -C @S@/r gc"},
		{"for-loop", "for repo in @S@/r; do git -C \"$repo\" branch trial; done"},
		{"while-loop", "cd @S@; while test ! -d loop; do mkdir loop; git -C loop init; done"},
		{"conditional", "if cd @S@/r; then git branch trial; fi"},
		{"brace-group", "{ cd @S@/r; git branch trial; }"},
		{"subshell-variable", "(R=@S@/r; cd \"$R\"; git branch trial)"},
		{"function", "sample() { cd \"$1\"; git branch trial; }; sample @S@/r"},
		{"xargs", "printf '%s\\n' @S@/r | xargs -I % git -C % branch trial"},
		{"copy-visible-files", "cd @S@/r; mkdir ../new; cp -r ./* ../new; cd ../new; git init; git add ."},
		{"init-inline-config", "git -c init.defaultBranch=trial init @S@/new; git -C @S@/new add ."},
		{"clone-recurse-submodules", "git clone --recurse-submodules @W@ @S@/new; git -C @S@/new branch trial"},
		{"scratch-below-repository", "cd @S@; git init new; cd new; git commit --allow-empty -m scratch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHook(t)
			if tc.name == "scratch-below-repository" {
				h.scratch = filepath.Join(h.worktree, "nested")
				if err := os.Mkdir(h.scratch, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			repo := filepath.Join(h.scratch, "r")
			sample := filepath.Join(h.worktree, "testdata", "sample.go")
			env := append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
				"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.org", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.org",
				"SOURCE_FILE="+sample)
			run := func(dir, program string, args ...string) string {
				t.Helper()
				cmd := exec.Command(program, args...)
				cmd.Dir, cmd.Env = dir, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %q: %v\n%s", program, args, err, out)
				}
				return string(out)
			}
			run(h.worktree, "git", "init", "-b", "main")
			run(h.worktree, "git", "commit", "--allow-empty", "-m", "original")
			before := run(h.worktree, "git", "show-ref")
			config := run(h.worktree, "git", "config", "--local", "--list")
			run(h.worktree, "git", "clone", h.worktree, repo)
			if err := os.Mkdir(filepath.Dir(sample), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sample, []byte("package sample\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("original\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run(repo, "git", "add", "tracked")
			run(repo, "git", "commit", "-m", "tracked")
			script := strings.NewReplacer("@S@", h.scratch, "@W@", h.worktree).Replace(tc.script)
			in := agent.Invocation{Worktree: h.worktree, Scratch: h.scratch, AnyCommand: true}
			input, _ := json.Marshal(map[string]any{"cwd": h.worktree, "tool_name": "Bash", "tool_input": map[string]string{"command": script}})
			decision := string(Adapter{}.Hook(hookArg(in), input))
			allowed := strings.Contains(decision, `"permissionDecision":"allow"`)
			if !allowed && !previousDenials[tc.name] {
				t.Errorf("previously allowed script now asks: %s: %s", tc.script, decision)
			} else if !allowed {
				t.Errorf("ordinary scratch script still asks: %s: %s", tc.script, decision)
			}
			run(h.worktree, "bash", "-e", "-o", "pipefail", "-c", script)
			if after := run(h.worktree, "git", "show-ref"); after != before {
				t.Fatalf("the user's refs changed: %s", after)
			}
			if after := run(h.worktree, "git", "config", "--local", "--list"); after != config {
				t.Fatalf("the user's Git config changed: %s", after)
			}
		})
	}
}
