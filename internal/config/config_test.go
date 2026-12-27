package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGit(t *testing.T) {
	for value, want := range map[string]string{
		"":              "unset",
		"git: read":     "log diff show status blame ls-files",
		"git: none":     "",
		"git: []":       "",
		"git: all":      "all",
		"git: [log, x]": "log x",
		"git: log":      "error",
		"git: [all]":    "error",
		"git: ['a *']":  "error",
		"git: ['-c']":   "error",
		"git: {a: b}":   "error",
		"git:":          "unset",
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, ".haro"), 0o755); err != nil {
			t.Fatal(err)
		}
		text := "version: 1\nharnesses:\n  claude:\n    allow: [Read]\n    " + value + "\n"
		if err := os.WriteFile(filepath.Join(root, ".haro/config.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		got := "error"
		if c, err := Load(root); err == nil {
			git := c.Harnesses["claude"].Git
			if got = strings.Join(git, " "); git == nil {
				got = "unset"
			}
		} else if !strings.Contains(err.Error(), "git") {
			t.Errorf("%q: unclear error %v", value, err)
		}
		if got != want {
			t.Errorf("%q: want %q, got %q", value, want, got)
		}
	}
}
