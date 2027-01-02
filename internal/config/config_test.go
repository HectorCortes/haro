package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSilenceConfig(t *testing.T) {
	for line, want := range map[string]string{
		"": "1200", "stop_silent_after_seconds: 0": "0",
		"stop_silent_after_seconds: 3": "3", "stop_silent_after_seconds: -1": "error",
	} {
		root := t.TempDir()
		dir := filepath.Join(root, ".haro")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("version: 1\n"+line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := "error"
		if cfg, err := Load(root); err == nil {
			got = strconv.Itoa(cfg.StopSilentAfterSeconds)
		}
		if got != want {
			t.Errorf("%q: want %q, got %q", line, want, got)
		}
	}
}

func TestShowUsage(t *testing.T) {
	for line, want := range map[string]string{
		"":                  "false",
		"show_usage: true":  "true",
		"show_usage: false": "false",
		"show_usage: often": "error",
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, ".haro"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".haro/config.yaml"), []byte("version: 1\n"+line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := "error"
		if c, err := Load(root); err == nil {
			got = strconv.FormatBool(c.ShowUsage)
		}
		if got != want {
			t.Errorf("%q: want %q, got %q", line, want, got)
		}
	}
}

func TestWorktreeIgnorePaths(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".haro")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const config = "version: 1\nworktree:\n  ignore: [tools, tools/, ./tools]\n  copy: [./tools/]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Worktree.Ignore, " "); got != "tools tools tools" {
		t.Errorf("ignore = %q", got)
	}
	if got := strings.Join(cfg.Worktree.Copy, " "); got != "./tools/" {
		t.Errorf("copy = %q", got)
	}
}

func TestGit(t *testing.T) {
	for value, want := range map[string]string{
		"":              "unset",
		"git: read":     "read",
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

func TestPrices(t *testing.T) {
	for name, c := range map[string]struct {
		yaml, want, err string
	}{
		"none":          {"", "", ""},
		"empty prices":  {"prices:\n", "", ""},
		"empty map":     {"prices: {}\n", "", ""},
		"new model":     {"prices:\n  my-model:\n    input: 1.5\n    output: 7.5\n    cache_read: 0\n", "my-model 1.5 7.5 0", ""},
		"override":      {"prices:\n  gemini-helium:\n    input: 2\n    output: 8\n    cache_read: 0.1\n", "gemini-helium 2 8 0.1", ""},
		"zero is valid": {"prices:\n  m:\n    input: 0\n    output: 0\n    cache_read: 0\n", "m 0 0 0", ""},
		"empty entry":   {"prices:\n  gemini-helium:\n", "", "gemini-helium"},
		"null entry":    {"prices:\n  gemini-helium: null\n", "", "gemini-helium"},
		"empty mapping": {"prices:\n  gemini-helium: {}\n", "", "gemini-helium"},
		"repeated":      {"prices:\n  m: {input: 1, output: 2, cache_read: 0}\n  m: {input: 3, output: 4, cache_read: 0}\n", "", "already defined"},
		"missing rate":  {"prices:\n  m:\n    input: 1\n    output: 2\n", "", "cache_read"},
		"negative":      {"prices:\n  m:\n    input: -1\n    output: 2\n    cache_read: 0\n", "", "at least 0"},
		"not finite":    {"prices:\n  m:\n    input: .inf\n    output: 2\n    cache_read: 0\n", "", "finite"},
		"nan":           {"prices:\n  m:\n    input: 1\n    output: .nan\n    cache_read: 0\n", "", "finite"},
		"unknown field": {"prices:\n  m:\n    input: 1\n    output: 2\n    cache_read: 3\n    extra: 4\n", "", "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".haro"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".haro/config.yaml"), []byte("version: 1\n"+c.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(root)
			if c.err != "" {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), c.err) {
					t.Fatalf("want an error with %q, got %v", c.err, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				if len(cfg.Prices) != 0 {
					t.Fatalf("want no prices, got %v", cfg.Prices)
				}
				return
			}
			for model, p := range cfg.Prices {
				if got := fmt.Sprintf("%s %g %g %g", model, p.Input, p.Output, p.CacheRead); got != c.want {
					t.Fatalf("want %q, got %q", c.want, got)
				}
				return
			}
			t.Fatal("no price was loaded")
		})
	}
}
