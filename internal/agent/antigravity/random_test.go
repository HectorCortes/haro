package antigravity

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// What the user approved always runs, what the project forbids is always asked
// about, and nothing else is, for lines made at random.
func TestRulesForRandomLines(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(list []string) string { return list[r.IntN(len(list))] }
	forbidden := []string{"git push", "git push origin main", "git push --force", "git commit -m x", "npm publish", "npm publish --tag x", "gh release create v1", "gh release list"}
	harmless := []string{"npm test", "npm ci", "ls", "git log --oneline", "git status", "gh --version", "gh pr list", "go test ./...", "echo done"}
	line := func(bad bool) string {
		n := 1 + r.IntN(3)
		at := r.IntN(n)
		var b strings.Builder
		for i := range n {
			if i > 0 {
				b.WriteString(pick([]string{" && ", "; ", " | ", "\n", " || "}))
			}
			if bad && i == at {
				b.WriteString(pick(forbidden))
			} else {
				b.WriteString(pick(harmless))
			}
			b.WriteString(pick([]string{"", "", " > out.txt", " 2>&1", " >> /w/log"}))
		}
		return b.String()
	}
	for range 60 {
		in := agent.Invocation{Worktree: "/w", AnyCommand: true, Forbid: []string{"git push *", "npm publish *", "gh release *"}}
		approved := map[string]bool{}
		for range r.IntN(3) {
			c := line(true)
			parts := shell.Segments(c)
			in.Commands = append(in.Commands, agent.Access{Command: c, Mode: agent.Run, Parts: parts})
			approved[c] = true
			for _, p := range parts {
				approved[p] = true
				// Without its redirection it is the same command.
				forms := redirectionForms(tokenize(p))
				approved[strings.Join(forms[len(forms)-1], " ")] = true
			}
		}
		settings, _ := settingsFor(t, in)
		for c := range approved {
			if got := Simulate(settings, "command", c); got != "allow" {
				t.Fatalf("approved %q: %s with approvals %q", c, got, in.Commands)
			}
		}
		for range 10 {
			c := line(true)
			if approved[c] || !slices.ContainsFunc(shell.Segments(c), func(p string) bool {
				return !approved[p] && slices.ContainsFunc(forbidden, func(f string) bool { return strings.HasPrefix(p, f) })
			}) {
				continue
			}
			if got := Simulate(settings, "command", c); got != "ask" {
				t.Errorf("forbidden %q: %s with approvals %+v", c, got, in.Commands)
			}
			if c = line(false); Simulate(settings, "command", c) != "allow" {
				t.Errorf("harmless %q is asked about with approvals %+v", c, in.Commands)
			}
		}
	}
}
