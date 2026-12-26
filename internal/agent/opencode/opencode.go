// Package opencode adapts OpenCode.
package opencode

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// defaultAgent is chosen explicitly because the user's default agent may
// override the permissions configured for the project.
const defaultAgent = "build"

// Messages OpenCode 1.18 uses when a permission rule stops a tool.
const (
	rejectedMessage = "The user rejected permission"
	ruleMessage     = "The user has specified a rule which prevents"
)

// rejection is printed for every request it rejects, including the ones of
// subagents, which do not appear in the event stream. A command may span lines.
var rejection = regexp.MustCompile(`permission requested: (\S+) \((.*)`)

// exhausted matches provider errors that waiting does not solve soon. OpenCode
// keeps retrying them for hours. Ordinary rate limits are left to it.
var exhausted = regexp.MustCompile(`error\.error="([^"]*(?i:usage limit|quota exceeded|exceeded your current quota|insufficient (?:credit|balance|quota))[^"]*)`)

// logged matches an error whose cause OpenCode only writes to its log. The
// event stream then has a generic message with the same reference.
var logged = regexp.MustCompile(`message=failed ref=(\S+) error=("(?:[^"\\]|\\.)*")`)

var missingModel = regexp.MustCompile(`^ProviderModelNotFoundError: Model not found: (\S+?)\.?(?:\s|$)`)

// Adapter runs OpenCode in non-interactive mode.
type Adapter struct{}

func (Adapter) Binary() string { return "opencode" }

func (Adapter) Check(in agent.Invocation) error {
	if len(in.Allow) > 0 {
		return errors.New("allow is not supported for opencode: set its permissions in opencode.json")
	}
	if in.Git != nil {
		return errors.New("git is not supported for opencode: set its permissions in opencode.json")
	}
	return nil
}

// Usable implements agent.Adapter. OpenCode has one permission for reading and
// writing outside its folder. Adding a rule for edits would replace the ones of
// the project when they are written as a single word.
func (Adapter) Usable(list []agent.Access) []agent.Access {
	return slices.DeleteFunc(slices.Clone(list), func(a agent.Access) bool {
		return a.Mode != agent.Write || strings.ContainsAny(a.Path+a.Link, "*?") // wildcards cannot be escaped
	})
}

// configVariable holds configuration that OpenCode adds to the one in files.
const configVariable = "OPENCODE_CONFIG_CONTENT"

// Env implements agent.Adapter.
func (Adapter) Env(in agent.Invocation) []string {
	if len(in.Access) == 0 {
		return nil
	}
	config := map[string]any{}
	text, ok := in.Env[configVariable]
	if !ok {
		text = os.Getenv(configVariable)
	}
	if text != "" && json.Unmarshal([]byte(text), &config) != nil {
		return nil // the user's own stays; the access is denied, and asked for again
	}
	child := func(parent map[string]any, key string) map[string]any {
		m, ok := parent[key].(map[string]any)
		if !ok {
			m = map[string]any{}
			if parent[key] != nil {
				m["*"] = parent[key]
			}
			parent[key] = m
		}
		return m
	}
	folders := child(child(config, "permission"), "external_directory")
	for _, a := range in.Access {
		for _, path := range a.Paths() {
			path = filepath.ToSlash(path)
			folders[path], folders[path+"/**"] = "allow", "allow"
		}
	}
	data, _ := json.Marshal(config)
	return []string{configVariable + "=" + string(data)}
}

func (Adapter) Git(agent.Invocation) []string { return nil }

func (Adapter) Args(in agent.Invocation) []string {
	// Without logs, OpenCode retries provider errors in silence.
	args := []string{"run", "--format", "json", "--print-logs", "--log-level", "ERROR", "--agent", cmp.Or(in.Agent, defaultAgent)}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--variant", in.Effort)
	}
	if in.Session != "" {
		args = append(args, "--session", in.Session)
	}
	return args
}

func (Adapter) NewParser() agent.Parser { return &parser{} }

type parser struct {
	res   agent.Result
	texts []string

	denied, rejected, requested []string
	blocked                     string

	ref    string            // reference of the last error
	causes map[string]string // by reference
}

func (p *parser) Blocked() string { return p.blocked }

func (p *parser) Diagnostic(line []byte) {
	if m := exhausted.FindSubmatch(line); m != nil && p.blocked == "" {
		p.blocked = string(m[1])
	}
	if m := logged.FindSubmatch(line); m != nil {
		if cause, err := strconv.Unquote(string(m[2])); err == nil {
			if p.causes == nil {
				p.causes = map[string]string{}
			}
			p.causes[string(m[1])] = cause
		}
	}
	if m := rejection.FindSubmatch(line); m != nil {
		p.requested = append(p.requested, fmt.Sprintf("%s(%s)", m[1], strings.TrimSuffix(string(m[2]), "); auto-rejecting")))
	}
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
		state := ev.Part.State
		switch action := describe(ev.Part.Tool, state.Input); {
		case ev.Part.Tool == "invalid":
			if tool := removedTool(state.Input); tool != "" {
				p.denied = append(p.denied, tool)
			}
		case state.Status != "error":
		case strings.Contains(state.Error, ruleMessage):
			p.denied = append(p.denied, action)
		case strings.Contains(state.Error, rejectedMessage):
			p.rejected = append(p.rejected, action)
		}
	case "step_finish":
		p.res.CostUSD += ev.Part.Cost
		// Only the last finish counts: "tool-calls" means more work follows.
		p.res.Finished = ev.Part.Reason == "stop"
		if ev.Part.Reason != "stop" && ev.Part.Reason != "tool-calls" {
			p.res.Failure = "opencode stopped early: " + ev.Part.Reason
		}
	case "error":
		p.res.Failure, p.ref = errorMessage(ev.Error)
	}
}

func (p *parser) Result() agent.Result {
	// Both lists describe the same rejections; the longer one is complete.
	rejected := p.rejected
	if len(p.requested) > len(rejected) {
		rejected = p.requested
	}
	p.res.Denials = append(slices.Clone(p.denied), rejected...)
	for i, r := range p.requested {
		folder, ok := strings.CutPrefix(r, "external_directory(")
		if !ok || i >= len(rejected) || len(p.requested) != len(rejected) {
			continue
		}
		if p.res.DeniedFiles == nil {
			p.res.DeniedFiles = map[string]agent.Access{}
		}
		p.res.DeniedFiles[rejected[i]] = agent.Access{Path: filepath.FromSlash(strings.TrimSuffix(strings.TrimSuffix(folder, ")"), "/*")), Mode: agent.Write}
	}
	p.res.Text = strings.Join(p.texts, "\n")
	if cause := p.causes[p.ref]; p.res.Failure != "" && cause != "" {
		p.res.Failure = explain(cause)
	}
	return p.res
}

// alternatives lists, for each built-in tool, the ones that do the same work.
// Which editing tool OpenCode offers depends on the model.
var alternatives = map[string][]string{
	"bash": nil, "read": nil, "glob": nil, "grep": nil, "webfetch": nil, "task": nil,
	"edit":        {"write", "apply_patch"},
	"write":       {"edit", "apply_patch"},
	"apply_patch": {"edit", "write"},
}

// removedTool returns the built-in tool the agent tried to use and OpenCode
// did not offer. A rule that denies a tool for every input removes it.
func removedTool(input map[string]any) string {
	tool, _ := input["tool"].(string)
	message, _ := input["error"].(string)
	same, builtIn := alternatives[tool]
	_, list, found := strings.Cut(message, "Available tools: ")
	if !builtIn || !found || !strings.Contains(message, "unavailable tool") {
		return ""
	}
	for _, offered := range strings.Split(strings.TrimSuffix(list, "."), ", ") {
		if slices.Contains(same, offered) {
			return ""
		}
	}
	return tool
}

func explain(cause string) string {
	if m := missingModel.FindStringSubmatch(cause); m != nil {
		return fmt.Sprintf("OpenCode does not offer the model %s. Its provider may have no key configured, or the name may be wrong; 'opencode models' lists the available ones.", m[1])
	}
	return cause
}

// errorMessage returns the message of an error and its reference in the log.
func errorMessage(raw json.RawMessage) (message, ref string) {
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		return text, ""
	}
	var obj struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
			Ref     string `json:"ref"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &obj)
	return cmp.Or(obj.Data.Message, obj.Name, "opencode reported an unknown error"), obj.Data.Ref
}

func describe(tool string, input map[string]any) string {
	for _, key := range []string{"command", "filePath", "path", "url", "pattern"} {
		if v, ok := input[key].(string); ok && v != "" {
			return fmt.Sprintf("%s(%s)", tool, v)
		}
	}
	return tool
}
