package agent

import "testing"

func TestFindVersion(t *testing.T) {
	for output, want := range map[string]string{
		"2.1.358 (Claude Code)\n":      "2.1.358",
		"codex-cli 0.180.0\n":          "0.180.0",
		"1.6.5\n":                      "1.6.5",
		"1.19.6\n":                     "1.19.6",
		"git version 2.53.0.windows.1": "2.53.0",
		"No version available":         "",
	} {
		if got := FindVersion(output); got != want {
			t.Errorf("FindVersion(%q) = %q, want %q", output, got, want)
		}
	}
}
