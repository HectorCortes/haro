//go:build !windows

package claude

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The words Haro sees must be the ones a shell would pass. It builds odd lines
// and compares, for each one it is sure about, with the shells installed here.
func TestParseAgreesWithShells(t *testing.T) {
	pieces := []string{"a", "b", "1", "-", "--output=x", "..", "/", ",", "{", "}", "@{", "@{1}", "'", "'", `"`, `"`, `\`, "$", "`", "~", "=", "#", "!", "*", "?", "[", "]",
		"(", ")", "<", ">", "2>&1", "2>/dev/null", "2", "&", "|", ";", "&&", "%", "^", ":", "\n", "\t", " ", " ", " ", " ", "HEAD", "é"}
	seed := int64(1)
	if s := os.Getenv("HARO_SEED"); s != "" {
		_, _ = fmt.Sscan(s, &seed)
	}
	random := rand.New(rand.NewSource(seed)) //nolint:gosec // a repeatable test
	var lines, want []string
	for range 200000 {
		line := "git "
		for range 1 + random.Intn(9) {
			line += pieces[random.Intn(len(pieces))]
		}
		commands, sure := parse(line, false)
		if !sure || !strings.ContainsAny(line, "'\"\\{}~=#;&|>\n") || slices.ContainsFunc(commands, func(c []string) bool { return c[0] != "git" }) {
			continue
		}
		lines = append(lines, line)
		text := ""
		for _, c := range commands {
			text += fmt.Sprintf("%q", c[1:])
		}
		want = append(want, text)
	}
	if len(lines) < 5000 {
		t.Fatalf("only %d lines", len(lines))
	}
	for _, shell := range []string{"bash", "zsh"} {
		path, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s is not installed", shell)
			continue
		}
		var script strings.Builder
		script.WriteString("git() { for a in \"$@\"; do printf '%s\\001' \"$a\" >&3; done; printf '\\002' >&3; }\nexec 3>&1 1>/dev/null 2>&1\n")
		for _, l := range lines {
			script.WriteString("eval '" + strings.ReplaceAll(l, "'", `'\''`) + "'\nprintf '\\003' >&3\n")
		}
		dir := t.TempDir()
		cmd := exec.Command(path)
		if shell == "zsh" {
			cmd = exec.Command(path, "-f")
		}
		cmd.Dir, cmd.Env, cmd.Stdin = dir, []string{"HOME=" + os.Getenv("HOME"), "PATH=/nonexistent", "LC_ALL=C.UTF-8"}, strings.NewReader(script.String())
		out, err := cmd.Output()
		if err != nil {
			t.Logf("%s: %v", shell, err)
		}
		got := bytes.Split(out, []byte{3})
		if len(got) != len(lines)+1 {
			t.Fatalf("%s: %d answers for %d lines", shell, len(got)-1, len(lines))
		}
		bad := 0
		for i, l := range lines {
			text := ""
			calls := strings.Split(string(got[i]), "\x02")
			for _, c := range calls[:len(calls)-1] {
				words := strings.Split(c, "\x01")
				text += fmt.Sprintf("%q", words[:len(words)-1])
			}
			// A line the shell rejects runs nothing. Pipes have no fixed order.
			if text != want[i] && text != "" && !strings.Contains(l, "|") {
				if bad++; bad <= 15 {
					t.Errorf("%s: %q: Haro sees %s, the shell %s", shell, l, want[i], text)
				}
			}
		}
		if files, _ := os.ReadDir(dir); len(files) > 0 {
			t.Errorf("%s: a line wrote files: %v", shell, files)
		}
		t.Logf("%s: %d lines, %d different", shell, len(lines), bad)
	}
}
