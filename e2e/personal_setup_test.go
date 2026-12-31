//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const basicClaudeTools = "Read,Glob,Grep,Edit,Write,NotebookEdit,Bash"

type claudeSettings struct {
	Hooks             json.RawMessage
	AutoMemoryEnabled *bool
	ClaudeMdExcludes  []string
}

func readClaudeSettings(t *testing.T, args string) claudeSettings {
	t.Helper()
	if strings.Count(args, "\n--settings\n") != 1 {
		t.Fatalf("expected one --settings argument in %s", args)
	}
	_, tail, _ := strings.Cut(args, "\n--settings\n")
	line, _, _ := strings.Cut(tail, "\n")
	var settings claudeSettings
	if err := json.Unmarshal([]byte(line), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestClaudePersonalSetup(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	const file = ".haro/config.yaml"
	const config = "version: 1\ncommands: {allow: all}\nharnesses:\n  claude:\n    allow: [Read, 'Edit, Write']\n"
	p.write(file, config)
	id, wt, _ := p.start()
	call := func(number int) string {
		t.Helper()
		p.step("awaiting_close", id, "design")
		return p.args(fmt.Sprintf("%02d-claude-design", number))
	}
	before := call(0)
	original := readClaudeSettings(t, before)
	if original.AutoMemoryEnabled != nil || len(original.ClaudeMdExcludes) != 0 ||
		strings.Contains(before, "\n--tools\n") || strings.Contains(before, "--strict-mcp-config") {
		t.Fatalf("existing configuration changed: %s", before)
	}
	for i, setting := range []string{"true", ""} {
		p.write(file, config+"    personal_setup: "+setting+"\n")
		want(t, "same arguments", call(i+1), before)
	}
	p.write(file, config+"    personal_setup: false\n")
	args := call(3)
	contains(t, "reduced tools and MCP", args, "\n--tools\n"+basicClaudeTools+"\n", "\n--strict-mcp-config\n")
	if strings.Contains(args, "--setting-sources") {
		t.Fatal("user settings must load")
	}
	permissions := func(args string) string {
		_, value, _ := strings.Cut(args, "\n--allowedTools\n")
		return value
	}
	want(t, "same tool permissions", permissions(args), permissions(before))
	settings := readClaudeSettings(t, args)
	want(t, "same hook", string(settings.Hooks), string(original.Hooks))
	if settings.AutoMemoryEnabled == nil || *settings.AutoMemoryEnabled {
		t.Fatal("automatic memory is still enabled")
	}
	for _, path := range []string{
		filepath.Dir(p.dir) + "/.claude/CLAUDE.md", filepath.Dir(p.dir) + "/.claude/rules/**",
		filepath.Dir(wt) + "/CLAUDE.md", filepath.Dir(wt) + "/CLAUDE.local.md",
		filepath.Dir(wt) + "/AGENTS.md", filepath.Dir(wt) + "/.claude/AGENTS.md",
	} {
		if !slices.Contains(settings.ClaudeMdExcludes, path) {
			t.Errorf("missing exclusion %q in %v", path, settings.ClaudeMdExcludes)
		}
	}
	for _, path := range settings.ClaudeMdExcludes {
		if strings.HasPrefix(path, wt+"/") {
			t.Errorf("project instructions excluded by %q", path)
		}
	}
}

func TestClaudePersonalSetupToolsAndConfigDir(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	const file = ".haro/config.yaml"
	const config = "version: 1\nharnesses:\n  claude:\n    personal_setup: false\n    git: all\n    allow: ['WebFetch(domain:x)', Skill, 'Edit, Write', 'mcp__notes__*']\n"
	p.write(file, config)
	base := filepath.Dir(p.dir)
	p.env = append(p.env, "CLAUDE_CONFIG_DIR="+base+"/personal[(\u007b")
	id, wt, _ := p.start()
	for i, c := range []struct{ env, exclude, absent string }{
		{"", base + "/personal???", ""},
		{"../shared", filepath.Dir(wt) + "/shared", base + "/personal???"},
		{".claude-project", "", wt + "/.claude-project"},
	} {
		if c.env != "" {
			p.write(file, config+"    env: {CLAUDE_CONFIG_DIR: "+c.env+"}\n")
		}
		p.step("awaiting_close", id, "design")
		args := p.args(fmt.Sprintf("%02d-claude-design", i))
		contains(t, "selected tools", args, "\n--tools\n"+basicClaudeTools+",WebFetch,Skill,ToolSearch\n")
		if strings.Contains(args, "--strict-mcp-config") {
			t.Fatal("MCP must load when allow names an MCP tool")
		}
		settings := readClaudeSettings(t, args)
		if len(settings.Hooks) != 0 {
			t.Fatal("git: all without commands should have no hook")
		}
		for _, suffix := range []string{"/CLAUDE.md", "/rules/**"} {
			if c.exclude != "" && !slices.Contains(settings.ClaudeMdExcludes, c.exclude+suffix) {
				t.Errorf("missing exclusion %s", c.exclude+suffix)
			}
			if c.absent != "" && slices.Contains(settings.ClaudeMdExcludes, c.absent+suffix) {
				t.Errorf("unexpected exclusion %s", c.absent+suffix)
			}
		}
	}
}

func TestClaudePersonalSetupInitAndApproval(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	contains(t, "new project default", p.read(p.dir+"/.haro/config.yaml"), "    personal_setup: false\n")
	p.agent("design", `DENY="npm test"; RESULT=none`)
	id, _, _ := p.start()
	p.step("awaiting_approval", id, "design")
	p.ok("step", "allow", id, "design")
	p.agent("design", `echo d > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	first, resumed := p.args("00-claude-design"), p.args("01-claude-design")
	for _, args := range []string{first, resumed} {
		contains(t, "reduced tools and MCP", args, "\n--tools\n"+basicClaudeTools+"\n", "\n--strict-mcp-config\n")
	}
	contains(t, "continued session", resumed, "\n--resume\nc-1\n")
	initial, continued := readClaudeSettings(t, first), readClaudeSettings(t, resumed)
	if !slices.Equal(initial.ClaudeMdExcludes, continued.ClaudeMdExcludes) || continued.AutoMemoryEnabled == nil || *continued.AutoMemoryEnabled {
		t.Fatal("the continued session lost its exclusion settings")
	}
	if len(continued.Hooks) == 0 || string(continued.Hooks) == string(initial.Hooks) {
		t.Fatal("the hook must receive the approved command")
	}
}

func TestPersonalSetupConfigValidation(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	for _, name := range []string{"codex", "opencode", "antigravity"} {
		config := "version: 1\nharnesses:\n  " + name + ":\n    personal_setup: "
		p.write(".haro/config.yaml", config+"false\n")
		contains(t, "unsupported harness", get(p.fails("invalid_config", "status"), "error.message"), "personal_setup: false is not supported for "+name)
		p.write(".haro/config.yaml", config+"true\n")
		p.ok("status")
	}
	p.write(".haro/config.yaml", "version: 1\nharnesses: {claude: {personal_setup: invalid}}\n")
	p.fails("invalid_config", "status")
}
