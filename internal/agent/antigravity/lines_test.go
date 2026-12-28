package antigravity

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func checkCommands(t *testing.T, in agent.Invocation, decisions map[string][]string) {
	t.Helper()
	settings, _ := settingsFor(t, in)
	for want, commands := range decisions {
		for _, command := range commands {
			if got := commandDecision(t, settings, command); got != want {
				t.Errorf("%q: want %s, got %s", command, want, got)
			}
		}
	}
}

// The real CLI compares a line that joins commands and redirects as one word.
func TestForbiddenCommandInsideALine(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"git push *", "gh release *", "npm publish *", "*deploy*"}}
	checkCommands(t, in, map[string][]string{
		"ask": {
			"npm test > out.txt && git push",
			"npm test > out.txt && git push origin main",
			"git push origin main 2>&1 | tail -5",
			"gh --version > v.txt; gh release create v1",
			"(cd x; npm publish) > log",
			"cat > a.txt <<'EOF'\nhello\nEOF\ngit push",
			"a > x && A=1 git push",
			"a > x && /usr/bin/git push",
			"a > x && sudo -u me git push",
			"a > x && timeout 5 npm publish --tag x",
			"a > x && sh -c 'git push'",
			"a > x && echo $(gh release list)",
			"if true; then git push; fi > log",
			"a > x && make deploy-all",
			"a > x && git commit -m b",
			"a > x && git -C . log",
			"git log --output=y > x; ls",
			"git log --oneline --out y > x; ls",
			"bash -c 'git push'", "sh -c \"ls; npm publish\"", "/bin/bash -lc 'gh release list'",
			"sudo git push", "timeout 5 git push origin", "env A=1 npm publish", "A=1 git push", "sudo git commit",
		},
		"allow": {
			"npm test > out.txt && echo done",
			"npm test 2>&1 | tail -5",
			"git log --oneline > log.txt; git diff --stat >> log.txt",
			"git status>x&&ls",
			"cat > a.md <<'EOF'\nHow to use git hooks, and gh release notes.\nEOF\nls",
			"a > x && grep -r npm publisher",
			"sh tests.sh", "bash -c 'npm test'", "timeout 60 npm test", "sudo git log", "A=1 npm test",
		},
	})
}

func TestApprovedLine(t *testing.T) {
	line := "npm test > out.txt && git push origin main"
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"git push *", "gh release *"},
		Commands: []agent.Access{{Command: line, Mode: agent.Run, Parts: []string{"npm test > out.txt", "git push origin main"}}}}
	checkCommands(t, in, map[string][]string{
		"allow": {line, "git push origin main", "npm test", "ls"},
		"ask": {
			line + " --force", "npm test > out.txt && git push origin other", "npm test > out.txt && git push",
			"a > x && gh release list", "gh release list",
		},
	})
	// Without commands.allow: all, only that line runs.
	in.AnyCommand, in.Forbid = false, nil
	checkCommands(t, in, map[string][]string{
		"allow": {line},
		"ask":   {"npm test > out.txt && git push origin other", line + " --force", "a > x && ls"},
	})
}

func TestApprovedShellAndWrapper(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"git push *"},
		Commands: []agent.Access{{Command: "bash -c 'git push origin'", Mode: agent.Run}, {Command: "timeout 5 git push", Mode: agent.Run}}}
	checkCommands(t, in, map[string][]string{
		"allow": {"bash -c 'git push origin'", "timeout 5 git push", "npm test", "sh tests.sh"},
		"ask":   {"bash -c 'git push other'", "timeout 6 git push", "sudo git push", "a > x && git push"},
	})
}

func TestForbidEverythingAlsoAsksAboutLines(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"*"}, Commands: []agent.Access{{Command: "npm test", Mode: agent.Run}}}
	checkCommands(t, in, map[string][]string{"allow": {"npm test"}, "ask": {"ls", "npm test > x && ls", "npm test > x\nls"}})
}

// Linux limits one argument to 128 KiB, and the CLI ignores a rule that is not
// a valid regex.
func TestManyPatternsAndLongApprovals(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"*deploy*", "docker * push *", "git push *"}}
	for i := range 40 {
		in.Forbid = append(in.Forbid, fmt.Sprintf("command%d release *", i))
	}
	line := "npm test > a && " + strings.Repeat("git push origin main; ", 100) + "ls"
	quoted := "git commit -m '" + strings.Repeat("a long message ", 100) + "'"
	wrapped := "sudo " + quoted
	for _, c := range []string{line, quoted, wrapped} {
		in.Commands = append(in.Commands, agent.Access{Command: c, Mode: agent.Run})
	}
	settings, perms := settingsFor(t, in)
	if len(settings) > 100<<10 {
		t.Errorf("the rules take %d bytes", len(settings))
	}
	for _, rule := range slices.Concat(perms.Allow, perms.Ask) {
		if words, ok := strings.CutPrefix(rule, "command(regex:"); ok {
			for _, w := range strings.Fields(strings.TrimSuffix(words, ")")) {
				if _, err := compileWord(w); err != nil {
					t.Fatalf("invalid rule %.200s: %v", rule, err)
				}
			}
		}
	}
	checkCommands(t, in, map[string][]string{
		"allow": {line, quoted, wrapped, "npm test"},
		"ask":   {"a > x && command7 release now", "git commit -m other", "sudo git commit -m other", "a > x; git push"},
	})
}

// The real CLI also compares a redirection joined to its file, and could leave
// it out: no form of an approved command can be asked about.
func TestApprovedCommandWithRedirection(t *testing.T) {
	for _, command := range []string{"gh completion -s bash > /w/a.txt", "gh completion -s bash >/w/a.txt 2>&1", "gh completion 2>> a.txt < b.txt"} {
		in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"gh completion *"},
			Commands: []agent.Access{{Command: command, Mode: agent.Run, Parts: []string{command}}}}
		_, perms := settingsFor(t, in)
		for _, tokens := range redirectionForms(tokenize(command)) {
			for _, rule := range perms.Ask {
				if _, target, ok := ruleTarget(rule); ok && strings.HasPrefix(rule, "command(") && matchCommandTarget(target, tokens) {
					t.Errorf("%q is asked about by %.200s", tokens, rule)
				}
			}
		}
		checkCommands(t, in, map[string][]string{"allow": {command}, "ask": {"gh completion -s zsh", "gh completion -s bash > other.txt", "gh completion 2>> other.txt"}})
	}
	want := [][]string{{"a", ">", "b", "c"}, {"a", ">b", "c"}, {"a", "> b", "c"}, {"a", "c"}}
	for _, command := range []string{"a > b c", "a >b c"} {
		if got := redirectionForms(tokenize(command)); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("%q: got %q", command, got)
		}
	}
}
