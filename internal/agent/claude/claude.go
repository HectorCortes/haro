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
	if allow := limited(in.Allow, in.Worktree); len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if in.Checkout != "" {
		// Rules for Read also cover searches, and those for Edit, every tool
		// that changes files.
		args = append(args, "--disallowedTools", "Read("+rulePath(in.Checkout)+")", "Edit("+rulePath(in.Checkout)+")")
	}
	return args
}

// limited replaces the rules that allow changing any file by one that covers
// the worktree. Claude Code has a single kind of path rule for all the tools
// that change files; it ignores the ones written as Write(path).
func limited(allow []string, worktree string) []string {
	var rules []string
	for _, rule := range allow {
		switch strings.TrimSuffix(strings.TrimSpace(rule), "(*)") {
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

// special matches what may have a meaning in a rule. Claude Code has no way to
// escape it, so any single character is accepted in its place.
var special = regexp.MustCompile(`[^A-Za-z0-9/._ -]`)

// rulePath returns the pattern for everything under an absolute path.
func rulePath(dir string) string {
	volume := filepath.VolumeName(dir)
	dir = filepath.ToSlash(strings.TrimPrefix(dir, volume))
	if volume != "" {
		dir = "/" + strings.ToLower(strings.TrimSuffix(volume, ":")) + dir
	}
	return "/" + special.ReplaceAllString(dir, "?") + "/**"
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
		p.res.Denials = append(p.res.Denials, describe(d.Tool, d.Input))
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

func describe(tool string, input map[string]any) string {
	for _, key := range []string{"command", "file_path", "path", "url", "pattern"} {
		if v, ok := input[key].(string); ok && v != "" {
			return fmt.Sprintf("%s(%s)", tool, v)
		}
	}
	return tool
}
