// Package claude adapts Claude Code.
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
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
	if len(in.Allow) > 0 {
		args = append(append(args, "--allowedTools"), in.Allow...)
	}
	return args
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
