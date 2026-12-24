// Package opencode adapts OpenCode.
package opencode

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// defaultAgent is chosen explicitly because the user's default agent may
// override the permissions configured for the project.
const defaultAgent = "build"

// Messages OpenCode 1.18 uses when a permission rule stops a tool.
var denialMessages = []string{
	"The user rejected permission",
	"The user has specified a rule which prevents",
}

// Adapter runs OpenCode in non-interactive mode.
type Adapter struct{}

func (Adapter) Binary() string { return "opencode" }

func (Adapter) Check(in agent.Invocation) error {
	if len(in.Allow) > 0 {
		return errors.New("allow is not supported for opencode: set its permissions in opencode.json")
	}
	return nil
}

func (Adapter) Args(in agent.Invocation) []string {
	args := []string{"run", "--format", "json", "--agent", cmp.Or(in.Agent, defaultAgent)}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--variant", in.Effort)
	}
	return args
}

func (Adapter) NewParser() agent.Parser { return &parser{} }

type parser struct {
	res   agent.Result
	texts []string
}

func (p *parser) Line(line []byte) {
	var ev struct {
		Type      string          `json:"type"`
		SessionID string          `json:"sessionID"`
		Error     json.RawMessage `json:"error"`
		Part      struct {
			Text   string  `json:"text"`
			Reason string  `json:"reason"`
			Cost   float64 `json:"cost"`
			Tool   string  `json:"tool"`
			State  struct {
				Status string         `json:"status"`
				Error  string         `json:"error"`
				Input  map[string]any `json:"input"`
			} `json:"state"`
		} `json:"part"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if ev.SessionID != "" {
		p.res.SessionID = ev.SessionID
	}
	switch ev.Type {
	case "text":
		p.texts = append(p.texts, ev.Part.Text)
	case "tool_use":
		for _, msg := range denialMessages {
			if ev.Part.State.Status == "error" && strings.HasPrefix(ev.Part.State.Error, msg) {
				p.res.Denials = append(p.res.Denials, describe(ev.Part.Tool, ev.Part.State.Input))
			}
		}
	case "step_finish":
		p.res.CostUSD += ev.Part.Cost
		// Only the last finish counts: "tool-calls" means more work follows.
		p.res.Finished = ev.Part.Reason == "stop"
		if ev.Part.Reason != "stop" && ev.Part.Reason != "tool-calls" {
			p.res.Failure = "opencode stopped early: " + ev.Part.Reason
		}
	case "error":
		p.res.Failure = errorMessage(ev.Error)
	}
}

func (p *parser) Result() agent.Result {
	p.res.Text = strings.Join(p.texts, "\n")
	return p.res
}

func errorMessage(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		return text
	}
	var obj struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &obj)
	return cmp.Or(obj.Data.Message, obj.Name, "opencode reported an unknown error")
}

func describe(tool string, input map[string]any) string {
	for _, key := range []string{"command", "filePath", "path", "url", "pattern"} {
		if v, ok := input[key].(string); ok && v != "" {
			return fmt.Sprintf("%s(%s)", tool, v)
		}
	}
	return tool
}
