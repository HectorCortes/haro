// Package claude adapts Claude Code.
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// Adapter runs Claude Code in print mode.
type Adapter struct{}

func (Adapter) Binary() string { return "claude" }

func (Adapter) Check(in agent.Invocation) error {
	if in.Agent != "" {
		return errors.New("the agent setting is not supported for claude")
	}
	return nil
}

// Args selects the mode that denies whatever is not allowed in advance.
func (Adapter) Args(in agent.Invocation) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "dontAsk"}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--effort", in.Effort)
	}
	allow, deny := gitRules(in)
	if allow = append(limited(in.Allow, in.Worktree), allow...); len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if in.Checkout != "" {
		// Rules for Read also cover searches, and those for Edit, every tool
		// that changes files.
		deny = append([]string{"Read(" + rulePath(in.Checkout) + ")", "Edit(" + rulePath(in.Checkout) + ")"}, deny...)
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}

// Git lets agents consult the history unless the project says otherwise.
func (Adapter) Git(in agent.Invocation) []string {
	if in.Git == nil {
		return agent.GitRead
	}
	return in.Git
}

// Characters with a meaning in a rule for commands, or for the shell.
const commandSpecial = "*()[]{}\\\"'`$"

// gitRules returns the rules for git. Claude Code allows some commands that
// only read by itself, but not when they name the folder, as agents often do.
func gitRules(in agent.Invocation) (allow, deny []string) {
	git := (Adapter{}).Git(in)
	if len(git) == 0 {
		return nil, []string{"Bash(git *)"}
	}
	if slices.Equal(git, []string{agent.GitAll}) {
		return []string{"Bash(git *)"}, nil
	}
	forms := []string{"git", "git --no-pager"}
	if dir := filepath.ToSlash(in.Worktree); dir != "" && !strings.ContainsAny(dir, commandSpecial) {
		forms = append(forms, "git -C "+dir, `git -C "`+dir+`"`)
	}
	for _, c := range git {
		for _, form := range forms {
			allow = append(allow, "Bash("+form+" "+c+" *)")
		}
	}
	for _, form := range []string{"git", "git *"} {
		// These write to any file with --output, also when abbreviated.
		for _, c := range []string{"log", "diff", "show"} {
			deny = append(deny, "Bash("+form+" "+c+" *--ou*)")
		}
		// This one can compare, and so read, files outside the repository.
		deny = append(deny, "Bash("+form+" diff *--no-index*)", "Bash("+form+" diff *../*)")
	}
	if in.Checkout != "" {
		dir := strings.Map(func(c rune) rune {
			if strings.ContainsRune(commandSpecial, c) {
				return '*'
			}
			return c
		}, filepath.ToSlash(in.Checkout))
		deny = append(deny, "Bash(git *"+dir+")", "Bash(git *"+dir+" *)", "Bash(git *"+dir+"/*)")
	}
	return allow, deny
}

// limited replaces the rules that allow changing any file by one that covers
// the worktree. Claude Code has a single kind of path rule for all the tools
// that change files; it ignores the ones written as Write(path).
func limited(allow []string, worktree string) []string {
	var rules []string
	for _, rule := range split(allow) {
		switch strings.TrimSuffix(rule, "(*)") {
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			if worktree != "" {
				rule = "Edit(" + rulePath(worktree) + ")"
			}
		}
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	return rules
}

// split separates the rules written together, as in "Edit, Write", which Claude
// Code accepts. Spaces and commas inside parentheses belong to the rule.
func split(allow []string) []string {
	var rules []string
	for _, text := range allow {
		depth := 0
		rules = append(rules, strings.FieldsFunc(text, func(c rune) bool {
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			return depth <= 0 && (c == ' ' || c == ',')
		})...)
	}
	return rules
}

// Characters that may have a meaning in a rule. Claude Code has no way to
// escape them, so any character is accepted in their place. The ones beyond
// the basic plane, such as emoji, count as two.
var (
	wide    = regexp.MustCompile(`[\x{10000}-\x{10FFFF}]`)
	special = regexp.MustCompile(`[^A-Za-z0-9/._ -]`)
)

// rulePath returns the pattern for everything under an absolute path.
func rulePath(dir string) string {
	volume := filepath.VolumeName(dir)
	dir = filepath.ToSlash(strings.TrimPrefix(dir, volume))
	if volume != "" {
		dir = "/" + strings.ToLower(strings.TrimSuffix(volume, ":")) + dir
	}
	dir = special.ReplaceAllString(wide.ReplaceAllString(dir, "??"), "?")
	return "/" + dir + "/**"
}

func (Adapter) NewParser() agent.Parser { return &parser{} }

type parser struct{ res agent.Result }

func (p *parser) Line(line []byte) {
	var ev struct {
		Type      string          `json:"type"`
		Subtype   string          `json:"subtype"`
		SessionID string          `json:"session_id"`
		IsError   bool            `json:"is_error"`
		Result    string          `json:"result"`
		Errors    []string        `json:"errors"`
		Cost      float64         `json:"total_cost_usd"`
		Message   json.RawMessage `json:"message"`
		Parent    string          `json:"parent_tool_use_id"`
		Denials   []struct {
			Tool  string         `json:"tool_name"`
			Input map[string]any `json:"tool_input"`
		} `json:"permission_denials"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if ev.SessionID != "" {
		p.res.SessionID = ev.SessionID
	}
	if ev.Type == "assistant" && ev.Parent == "" { // subagents choose their own model
		p.answered(ev.Message)
	}
	if ev.Type != "result" {
		return
	}
	p.res.Text, p.res.CostUSD = ev.Result, ev.Cost
	for _, d := range ev.Denials {
		denial := describe(d.Tool, d.Input)
		p.res.Denials = append(p.res.Denials, denial)
		if file := target(d.Tool, d.Input); file != "" {
			if p.res.DeniedFiles == nil {
				p.res.DeniedFiles = map[string]string{}
			}
			p.res.DeniedFiles[denial] = file
		}
	}
	if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
		p.res.Failure = strings.TrimSpace(ev.Result + " " + strings.Join(ev.Errors, "; "))
		if p.res.Failure == "" {
			p.res.Failure = "claude reported " + ev.Subtype
		}
		return
	}
	p.res.Finished = true
}

// answered records the model of a message. Claude Code marks with <synthetic>
// the messages it writes itself.
func (p *parser) answered(message json.RawMessage) {
	var m struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(message, &m) != nil || m.Model == "" || m.Model == "<synthetic>" || slices.Contains(p.res.Models, m.Model) {
		return
	}
	p.res.Models = append(p.res.Models, m.Model)
}

func (p *parser) Diagnostic([]byte) {}

func (p *parser) Blocked() string { return "" }

func (p *parser) Result() agent.Result { return p.res }

// pathKeys are the inputs of Claude Code's tools that name a file or folder.
var pathKeys = []string{"file_path", "notebook_path", "path"}

// target returns the file or folder a tool was used on, or "" for commands.
func target(tool string, input map[string]any) string {
	keys := pathKeys
	switch tool {
	case "Bash":
		return ""
	case "Glob": // its pattern can be a whole path
		keys = append(slices.Clone(keys), "pattern")
	}
	for _, key := range keys {
		if v, ok := input[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func describe(tool string, input map[string]any) string {
	for _, key := range slices.Concat([]string{"command"}, pathKeys, []string{"url", "pattern"}) {
		if v, ok := input[key].(string); ok && v != "" {
			return fmt.Sprintf("%s(%s)", tool, v)
		}
	}
	return tool
}
