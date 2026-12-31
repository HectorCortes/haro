package claude

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// personalArgs limits visibility. The usual permission rules still apply.
func personalArgs(allow []string) []string {
	tools := []string{"Read", "Glob", "Grep", "Edit", "Write", "NotebookEdit", "Bash"}
	loadMCP := false
	for _, rule := range split(allow) {
		tool, _, _ := strings.Cut(rule, "(")
		if strings.HasPrefix(tool, "mcp__") {
			loadMCP = true
		} else if tool != "" && !slices.Contains(tools, tool) {
			tools = append(tools, tool)
		}
	}
	if loadMCP && !slices.Contains(tools, "ToolSearch") {
		tools = append(tools, "ToolSearch")
	}
	args := []string{"--tools", strings.Join(tools, ",")}
	if !loadMCP {
		args = append(args, "--strict-mcp-config")
	}
	return args
}

func personalInstructions(in agent.Invocation) []string {
	patterns := []string{}
	add := func(dir string, names ...string) {
		prefix := special.ReplaceAllString(strings.TrimSuffix(filepath.ToSlash(dir), "/"), "?")
		for _, name := range names {
			pattern := prefix + "/" + name
			if !slices.Contains(patterns, pattern) {
				patterns = append(patterns, pattern)
			}
		}
	}
	configDir, ok := in.Env["CLAUDE_CONFIG_DIR"]
	if !ok {
		configDir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if configDir == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			configDir = filepath.Join(home, ".claude")
		}
	}
	if configDir != "" {
		if !filepath.IsAbs(configDir) {
			configDir = filepath.Join(in.Worktree, configDir)
		}
		if !contains(in.Worktree, configDir) {
			add(configDir, "CLAUDE.md", "rules/**")
		}
	}
	for dir := filepath.Clean(in.Worktree); dir != filepath.Dir(dir); {
		dir = filepath.Dir(dir)
		add(dir, "CLAUDE.md", "CLAUDE.local.md", "AGENTS.md")
		add(filepath.Join(dir, ".claude"), "CLAUDE.md", "AGENTS.md", "rules/**")
	}
	return patterns
}
