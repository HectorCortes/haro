package antigravity

import (
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

func commandDecision(t *testing.T, settings, command string) string {
	t.Helper()
	return Simulate(settings, "command", command)
}

func TestAnyCommandAndGit(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"git push *"}}
	settings, perms := settingsFor(t, in)
	if !strings.Contains(strings.Join(perms.Allow, "\n"), "command(*)") {
		t.Errorf("allow: %v", perms.Allow)
	}
	for _, command := range []string{"npm test", "git log", "git status -s", "git diff --stat"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s", command, got)
		}
	}
	for _, command := range []string{"git push origin main", "git push", "git -C . log", "git log --output=x", "git log --o=x", "git -C . log --out=x"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
}

func TestGitLists(t *testing.T) {
	for name, c := range map[string]struct {
		git   []string
		allow []string
		ask   []string
	}{
		"read": {
			git:   agent.GitRead,
			allow: []string{"git log", "git log --oneline -5", "git diff main", "git show HEAD", "git status", "git blame a.txt", "git ls-files"},
			ask:   []string{"git push", "git commit", "git -C . log", "git log --output=a.txt", "git log --output a.txt", "git -C . log --o=a.txt"},
		},
		"list": {
			git:   []string{"show"},
			allow: []string{"git show HEAD"},
			ask:   []string{"git log", "git status", "git push", "git show --output=x"},
		},
		"none": {
			git: []string{},
			ask: []string{"git log", "git push", "git status"},
		},
		"all": {
			git:   []string{agent.GitAll},
			allow: []string{"git log", "git push", "git commit", "git log --output=x"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := agent.Invocation{Worktree: "/w", Git: c.git}
			settings, perms := settingsFor(t, in)
			for _, rule := range c.allow {
				command, _, _ := strings.Cut(rule, " ")
				_ = command
				if got := commandDecision(t, settings, rule); got != "allow" {
					t.Errorf("%q: want allow, got %s (allow=%v ask=%v)", rule, got, perms.Allow, perms.Ask)
				}
			}
			for _, command := range c.ask {
				if got := commandDecision(t, settings, command); got != "ask" {
					t.Errorf("%q: want ask, got %s", command, got)
				}
			}
			for _, rule := range perms.Deny {
				t.Errorf("never deny: %s", rule)
			}
		})
	}
}

func TestCheckoutAndPlaces(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", Scratch: "/s", Checkout: "/checkout",
		Access: []agent.Access{
			{Path: "/ext", Link: "/link", Mode: agent.Read},
			{Path: "/data", Mode: agent.Write},
		},
	}
	settings, _ := settingsFor(t, in)
	for _, c := range []struct{ kind, path, want string }{
		{"read_file", "/w/a", "allow"},
		{"write_file", "/w/a", "allow"},
		{"read_file", "/s/a", "allow"},
		{"write_file", "/s/a", "allow"},
		{"read_file", "/ext/a", "allow"},
		{"read_file", "/link/a", "allow"},
		{"write_file", "/ext/a", "ask"},
		{"read_file", "/data/a", "allow"},
		{"write_file", "/data/a", "allow"},
		{"read_file", "/checkout/a", "ask"},
		{"write_file", "/checkout/a", "ask"},
	} {
		if got := Simulate(settings, c.kind, c.path); got != c.want {
			t.Errorf("%s %s: want %s, got %s", c.kind, c.path, c.want, got)
		}
	}

	// An approved read folder inside the checkout removes only the read ask.
	in.Access = []agent.Access{{Path: "/checkout/docs", Mode: agent.Read}}
	settings, perms := settingsFor(t, in)
	if strings.Contains(strings.Join(perms.Ask, "\n"), "read_file(/checkout)") {
		t.Errorf("read ask should be gone: %v", perms.Ask)
	}
	if !strings.Contains(strings.Join(perms.Ask, "\n"), "write_file(/checkout)") {
		t.Errorf("write ask should stay: %v", perms.Ask)
	}
	if got := Simulate(settings, "read_file", "/checkout/other/a"); got != "ask" {
		t.Errorf("another checkout file: %s", got)
	}
	if got := Simulate(settings, "read_file", "/checkout/docs/a"); got != "allow" {
		t.Errorf("approved docs: %s", got)
	}
	if got := Simulate(settings, "write_file", "/checkout/docs/a"); got != "ask" {
		t.Errorf("write docs: %s", got)
	}

	// Approving write in the checkout removes both asks and allows writes there.
	in.Access = []agent.Access{{Path: "/checkout/docs", Mode: agent.Write}}
	settings, perms = settingsFor(t, in)
	for _, rule := range []string{"read_file(/checkout)", "write_file(/checkout)"} {
		if strings.Contains(strings.Join(perms.Ask, "\n"), rule) {
			t.Errorf("ask %s should be gone: %v", rule, perms.Ask)
		}
	}
	if got := Simulate(settings, "write_file", "/checkout/docs/a"); got != "allow" {
		t.Errorf("approved write: %s", got)
	}
}

func TestForbiddenPatternsMatchAndAsk(t *testing.T) {
	for _, pattern := range []string{"git push *", "git * push", "* push", "git push*", "git push", "*", "npm publish *"} {
		t.Run(pattern, func(t *testing.T) {
			in := agent.Invocation{Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll}, Forbid: []string{pattern}}
			settings, _ := settingsFor(t, in)
			commands := []string{
				"git push", "git push origin main", "git pushx", "git x push", "git a b c push",
				"x push", "x y z push", "push", "npm publish pkg", "npm publish", "echo hi", "git log",
			}
			asked := false
			for _, command := range commands {
				forbid := matchForbid(pattern, command)
				got := commandDecision(t, settings, command)
				if forbid && got != "ask" {
					t.Errorf("%q matches %q but rule says %s", command, pattern, got)
				}
				if got == "ask" {
					asked = true
				}
			}
			if pattern == "*" && !asked {
				t.Error("nothing asked")
			}
		})
	}
	// A command that does not match is allowed when any command is allowed.
	in := agent.Invocation{Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll}, Forbid: []string{"git push *"}}
	settings, _ := settingsFor(t, in)
	for _, command := range []string{"git log", "npm test", "echo hi"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s", command, got)
		}
	}
	// Each part of a compound command is checked.
	if got := commandDecision(t, settings, "echo hi && git push origin main"); got != "ask" {
		t.Errorf("compound: %s", got)
	}
	if got := commandDecision(t, settings, `printf "a b" && git status`); got != "allow" {
		t.Errorf("allowed compound: %s", got)
	}
}

func TestApprovedCommandMatchingForbidden(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: agent.GitRead,
		Forbid:   []string{"git push *", "gh pr merge *"},
		Commands: []agent.Access{{Command: "git push origin main", Mode: agent.Run, Parts: []string{"git push origin main"}}},
	}
	settings, perms := settingsFor(t, in)
	if got := commandDecision(t, settings, "git push origin main"); got != "allow" {
		t.Errorf("approved command was not allowed: %s\nallow=%v\nask=%v", got, perms.Allow, perms.Ask)
	}
	for _, command := range []string{"git push origin main --force", "git push origin other", "git push upstream main", "git push origin main2", "gh pr merge 1"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
	// The known limit: a shorter prefix is allowed.
	for _, command := range []string{"git push", "git push origin"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s", command, got)
		}
	}

	// Several approved commands: no ask rule may match any of them.
	in.Commands = []agent.Access{{Command: "git push origin main && git push origin dev", Mode: agent.Run, Parts: []string{"git push origin main", "git push origin dev"}}}
	settings, perms = settingsFor(t, in)
	for _, command := range []string{"git push origin main", "git push origin dev"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s\nask=%v", command, got, perms.Ask)
		}
	}
	for _, command := range []string{"git push origin other", "git push origin main --force", "git push origin dev --force"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
}

func TestInternalWildcardPatternIsLeftOutWhenItWouldShadow(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll},
		Forbid:   []string{"git * main"},
		Commands: []agent.Access{{Command: "git push main", Mode: agent.Run, Parts: []string{"git push main"}}},
	}
	settings, perms := settingsFor(t, in)
	if got := commandDecision(t, settings, "git push main"); got != "allow" {
		t.Errorf("approved command shadowed: %s\nask=%v", got, perms.Ask)
	}
	for _, ask := range perms.Ask {
		if strings.HasPrefix(ask, "command(regex:git") {
			t.Errorf("internal wildcard pattern was not left out: %s", ask)
		}
	}
	// Without an approved command, the pattern is written for up to 6 words.
	in.Commands = nil
	settings, _ = settingsFor(t, in)
	for _, command := range []string{"git push main", "git a b c main"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
}

func TestApprovedCommandWithWildcardIsLiteral(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", Git: agent.GitRead,
		Commands: []agent.Access{{Command: "npm test -- *", Mode: agent.Run, Parts: []string{"npm test -- *"}}},
	}
	settings, perms := settingsFor(t, in)
	if got := commandDecision(t, settings, "npm test -- *"); got != "allow" {
		t.Errorf("approved command: %s", got)
	}
	for _, command := range []string{"npm test -- other", "npm test -- * extra", "npm test --x"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q should not be covered by the approval: %s (allow=%v)", command, got, perms.Allow)
		}
	}
}

func TestGuardAskDoesNotShadowProjectOrAnotherApproval(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: agent.GitRead,
		Commands: []agent.Access{{Command: "npm test && npm test -- x", Mode: agent.Run, Parts: []string{"npm test", "npm test -- x"}}},
	}
	settings, perms := settingsFor(t, in)
	if got := commandDecision(t, settings, "npm test -- x"); got != "allow" {
		t.Errorf("longer approved command shadowed: %s ask=%v", got, perms.Ask)
	}
	if got := commandDecision(t, settings, "npm test -- x y"); got != "allow" {
		t.Errorf("any command must allow a longer form that nothing forbids: %s", got)
	}
	in = agent.Invocation{
		Worktree: "/w", Git: agent.GitRead, Allow: []string{"command(npm test)"},
		Commands: []agent.Access{{Command: "npm test", Mode: agent.Run, Parts: []string{"npm test"}}},
	}
	settings, _ = settingsFor(t, in)
	if got := commandDecision(t, settings, "npm test -- x"); got != "allow" {
		t.Errorf("project allow shadowed: %s", got)
	}
	in = agent.Invocation{
		Worktree: "/w", Git: agent.GitRead,
		Commands: []agent.Access{{Command: "npm test", Mode: agent.Run, Parts: []string{"npm test"}}},
	}
	settings, _ = settingsFor(t, in)
	for _, command := range []string{"npm test", "npm test -- x"} {
		want := "allow"
		if command != "npm test" {
			want = "ask"
		}
		if got := commandDecision(t, settings, command); got != want {
			t.Errorf("%q: want %s, got %s", command, want, got)
		}
	}
}

func TestExactForbiddenPatternApprovedDoesNotAskLongerCommand(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll},
		Forbid:   []string{"npm publish"},
		Commands: []agent.Access{{Command: "npm publish", Mode: agent.Run, Parts: []string{"npm publish"}}},
	}
	settings, perms := settingsFor(t, in)
	for _, command := range []string{"npm publish", "npm publish --tag x", "npm publish pkg"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s (ask=%v)", command, got, perms.Ask)
		}
	}

	in.Forbid = []string{"npm publish *"}
	settings, perms = settingsFor(t, in)
	if got := commandDecision(t, settings, "npm publish"); got != "allow" {
		t.Errorf("approved command shadowed: %s (ask=%v)", got, perms.Ask)
	}
	for _, command := range []string{"npm publish --tag x", "npm publish pkg"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
}

func TestSegments(t *testing.T) {
	for line, want := range map[string]string{
		"echo done; git push origin main":         "echo done|git push origin main",
		`printf "a b" && git status`:              `printf "a b"|git status`,
		"touch any.txt && echo ok > redirect.txt": "touch any.txt|echo ok > redirect.txt",
		"cat <<'EOF'\nhello\nEOF\necho done":      "cat <<'EOF'\nhello\nEOF|echo done",
		`echo "$(git push)" && ls`:                `echo "$(git push)"|ls`,
		"npm test | grep a | head -3":             "npm test|grep a|head -3",
		"echo ok 2>&1 && ls":                      "echo ok 2>&1|ls",
		"echo 'a;b' && echo \"c|d\"":              `echo 'a;b'|echo "c|d"`,
		"cd x && (a; b) && git status":            "cd x|(a; b)|git status",
	} {
		if got := strings.Join(shell.Segments(line), "|"); got != want {
			t.Errorf("%q: want %q, got %q", line, want, got)
		}
	}
}

func TestForbidEverythingWithApprovedCommand(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll},
		Forbid:   []string{"*"},
		Commands: []agent.Access{{Command: "echo ok", Mode: agent.Run, Parts: []string{"echo ok"}}},
	}
	settings, perms := settingsFor(t, in)
	if got := commandDecision(t, settings, "echo ok"); got != "allow" {
		t.Errorf("approved command asks: %s ask=%v", got, perms.Ask)
	}
	for _, command := range []string{"echo other", "echo ok extra", "npm test", "git push"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}
}

func TestForbidWildcardAnywhereMatchesSameCommands(t *testing.T) {
	cases := []struct {
		pattern string
		words   []string
	}{
		{"*publish", []string{"a", "b", "x", "publish", "git"}},
		{"git *push", []string{"git", "push", "a", "b", "x"}},
		{"kubectl * prod", []string{"kubectl", "prod", "a", "b", "x"}},
		{"a*b c", []string{"a", "b", "c", "x", "ab", "axb"}},
		{"*x*", []string{"a", "x", "b", "axb", "git", "push"}},
		{"rm -rf *", []string{"rm", "-rf", "a", "b", "x"}},
		{"gh pr merge *", []string{"gh", "pr", "merge", "a", "b"}},
	}
	for _, c := range cases {
		t.Run(c.pattern, func(t *testing.T) {
			in := agent.Invocation{Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll}, Forbid: []string{c.pattern}}
			settings, perms := settingsFor(t, in)
			if len(perms.Ask) > 40 {
				t.Errorf("too many ask rules: %d", len(perms.Ask))
			}
			var commands []string
			var add func(prefix []string, depth int)
			add = func(prefix []string, depth int) {
				if len(prefix) > 0 {
					commands = append(commands, strings.Join(prefix, " "))
				}
				if depth == 5 {
					return
				}
				for _, w := range c.words {
					add(append(prefix, w), depth+1)
				}
			}
			add(nil, 0)
			for _, command := range commands {
				if !matchForbid(c.pattern, command) {
					continue
				}
				if got := commandDecision(t, settings, command); got != "ask" {
					t.Fatalf("%q matches %q but rule says %s (ask=%v)", command, c.pattern, got, perms.Ask)
				}
			}
		})
	}
}

func TestExactForbiddenPatternAsksLongerCommands(t *testing.T) {
	in := agent.Invocation{
		Worktree: "/w", AnyCommand: true, Git: []string{agent.GitAll},
		Forbid: []string{"npm publish"},
	}
	settings, _ := settingsFor(t, in)
	for _, command := range []string{"npm publish", "npm publish --tag x"} {
		if got := commandDecision(t, settings, command); got != "ask" {
			t.Errorf("%q: want ask, got %s", command, got)
		}
	}

	// An approved longer command cannot be excluded from the ask rule for the
	// shorter pattern, so the pattern is left out for this execution.
	in.Commands = []agent.Access{{Command: "npm publish --tag x", Mode: agent.Run, Parts: []string{"npm publish --tag x"}}}
	settings, _ = settingsFor(t, in)
	for _, command := range []string{"npm publish", "npm publish --tag x"} {
		if got := commandDecision(t, settings, command); got != "allow" {
			t.Errorf("%q: want allow, got %s", command, got)
		}
	}
}
