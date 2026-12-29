package policy

import "testing"

// FuzzEachCommand checks that any line can be read.
func FuzzEachCommand(f *testing.F) {
	for _, s := range []string{"a \"$(b 'c", "`a \"`b", "cat <<A <<-'B'\nx\nA\n\ty", "a $'\\", "(a;(b)c))\\", "a <<", "x &> y 2>&1 | z", "$((`(( ", "cat <<A\n$(`\\"} {
		f.Add(s)
	}
	p := Policy{Worktree: "/w", Any: true, Forbid: []string{"git push *"}}
	f.Fuzz(func(t *testing.T, line string) { p.forbidden("/w", line, false) })
}
