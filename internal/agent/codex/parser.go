package codex

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

type parser struct {
	agent.ActivityTracker
	res     agent.Result
	message string // of the last error event
	failed  string // of turn.failed
	ended   bool   // turn.completed
	usage   *counts

	// passes counts, by tool, what PreToolUse let run; commands and patches, what
	// Codex says that it ran.
	passes            map[string]int
	commands, patches map[string]bool
	blocked           string

	tools                  map[string]bool
	refusedTools           map[string]bool
	subagent, unknownItems bool
}

// counts is the usage of a turn. It is the one of the whole session.
type counts struct {
	Input      *int64 `json:"input_tokens"`
	Cached     *int64 `json:"cached_input_tokens"`
	CacheWrite *int64 `json:"cache_write_input_tokens"`
	Output     *int64 `json:"output_tokens"`
}

// tokens separates the input. The output has the reasoning, which is not
// reported apart.
func (c counts) tokens() (tokens agent.Tokens, partial bool) {
	input, partial := c.Input, c.CacheWrite == nil
	if input != nil {
		n := *input
		for _, part := range []*int64{c.Cached, c.CacheWrite} {
			if part != nil {
				n -= *part
			}
		}
		if n < 0 {
			n, partial = 0, true
		}
		input = &n
	}
	return agent.Reported(map[string]*int64{agent.InputTokens: input, agent.OutputTokens: c.Output,
		agent.CacheReadTokens: c.Cached, agent.CacheWriteTokens: c.CacheWrite}), partial
}

type item struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Text    string `json:"text"`
	Status  string `json:"status"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Command string `json:"command"`
}

// Line implements agent.Parser.
func (p *parser) Line(line []byte) {
	p.Alive = false
	var ev struct {
		Type     string          `json:"type"`
		ThreadID string          `json:"thread_id"`
		Message  string          `json:"message"`
		Error    json.RawMessage `json:"error"`
		Usage    *counts         `json:"usage"`
		Item     *item           `json:"item"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	p.Alive = ev.Type != "" && ev.Type != "error"
	switch ev.Type {
	case "thread.started":
		p.res.SessionID = ev.ThreadID
	case "turn.completed":
		p.ended, p.usage = true, ev.Usage
	case "turn.failed":
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(ev.Error, &failure)
		p.failed = failure.Message
		if p.failed == "" {
			p.failed = "codex reported that the turn failed"
		}
	case "error":
		p.message = ev.Message
	case "item.started", "item.completed":
		if it := ev.Item; it != nil {
			if ev.Type == "item.completed" {
				p.EndTool(it.ID)
			} else {
				switch it.Type {
				case "todo_list", "reasoning", "agent_message", "error":
					// These count as activity without keeping a tool open.
				case "command_execution":
					p.StartTool(it.ID, "Bash")
				case "file_change":
					p.StartTool(it.ID, patchTool)
				default:
					name := it.Type
					if it.Tool != "" {
						name = it.Tool
					}
					p.StartTool(it.ID, name)
				}
			}
			p.item(*it, ev.Type == "item.completed")
		}
	}
}

func (p *parser) item(it item, completed bool) {
	switch it.Type {
	case "agent_message":
		if completed {
			p.res.Text = it.Text
		}
	case "command_execution": // it starts only when the command is launched
		if it.Status != "declined" {
			p.commands = put(p.commands, it.ID)
			p.prove(len(p.commands), "Bash", "a command")
		}
	case "file_change":
		if completed && it.Status != "failed" && it.Status != "declined" {
			p.patches = put(p.patches, it.ID)
			p.prove(len(p.patches), patchTool, "an edit")
		}
	case "mcp_tool_call":
		if completed && it.Status != "failed" && it.Status != "declined" {
			p.tools = put(p.tools, "mcp__"+it.Server+"__"+it.Tool)
		}
	case "collab_tool_call":
		p.subagent = p.subagent || it.Tool == "spawn_agent"
	case "reasoning", "web_search", "todo_list", "error", "tool_call":
	default:
		p.unknownItems = true
	}
}

func put(set map[string]bool, key string) map[string]bool {
	if set == nil {
		set = map[string]bool{}
	}
	set[key] = true
	return set
}

// prove stops Codex when it runs more than what the hook let pass: the hook did
// not run, or its refusal was ignored.
func (p *parser) prove(ran int, tool, what string) {
	if ran > p.passes[tool] && p.blocked == "" {
		p.blocked = "codex ran " + what + " that Haro's hook did not let pass, so it was stopped: its hooks do not work here"
	}
}

// Note implements agent.Noter.
func (p *parser) Note(line []byte) {
	var n note
	if json.Unmarshal(line, &n) != nil {
		return
	}
	if n.Model != "" && !slices.Contains(p.res.Models, n.Model) {
		p.res.Models = append(p.res.Models, n.Model)
	}
	if n.Decision == passed && n.Event == preToolUse {
		if p.passes == nil {
			p.passes = map[string]int{}
		}
		p.passes[n.Tool]++
	}
	if n.Decision != denied {
		return
	}
	switch {
	case len(n.Access) > 0:
		verb := patchTool
		if n.Tool == "Bash" {
			verb = "read"
		}
		for _, a := range n.Access {
			p.deny(verb+"("+a.Path+")", a)
		}
	case n.Tool == "Bash" && n.Command != "":
		p.deny("Bash("+n.Command+")", agent.Access{Command: n.Command, Mode: agent.Run})
	default:
		p.refusedTools = put(p.refusedTools, n.Tool)
		p.deny(n.Tool, agent.Access{})
	}
}

// deny records a refusal once, although both hooks can see the same action.
func (p *parser) deny(denial string, access agent.Access) {
	if slices.Contains(p.res.Denials, denial) {
		return
	}
	p.res.Denials = append(p.res.Denials, denial)
	if access.Path == "" && access.Command == "" {
		return
	}
	if p.res.Denied == nil {
		p.res.Denied = map[string]agent.Access{}
	}
	p.res.Denied[denial] = access
}

// refusals are what Codex writes in standard error when a hook refuses.
var refusals = []*regexp.Regexp{
	regexp.MustCompile(`error=Command blocked by PreToolUse hook: (.*)$`),
	regexp.MustCompile(`error=exec_command failed: .*Rejected\(\\?"(.*?)\\?"\)`),
}

// Diagnostic records the refusals of the user's own hooks, which leave no note.
func (p *parser) Diagnostic(line []byte) {
	p.Alive = false
	for _, refusal := range refusals {
		m := refusal.FindSubmatch(line)
		if m == nil || strings.HasPrefix(string(m[1]), haroPrefix) {
			continue
		}
		denial := "hook(" + string(m[1]) + ")"
		p.deny(denial, agent.Access{})
		if p.res.ByRule == nil {
			p.res.ByRule = map[string]bool{}
		}
		p.res.ByRule[denial] = true
	}
}

// Blocked implements agent.Parser.
func (p *parser) Blocked() string { return p.blocked }

// Result implements agent.Parser.
func (p *parser) Result() agent.Result {
	res := p.res
	res.Finished = p.ended && p.failed == ""
	switch {
	case p.failed != "":
		res.Failure = p.failed
	case !p.ended:
		res.Failure = p.message
	}
	failure := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(res.Failure, "’", "'")))
	if strings.HasPrefix(failure, "you've hit your usage limit") && !agent.QuotaBillingError(failure) {
		res.QuotaUsedUp = &agent.QuotaUsedUp{}
	}
	if p.usage != nil {
		tokens, partial := p.usage.tokens()
		if tokens != nil {
			model := ""
			if len(res.Models) > 0 {
				model = res.Models[0]
			}
			res.Usage = []agent.Usage{{Model: model, Tokens: tokens}}
			res.SessionUsage, res.UsagePartial = true, partial
		}
	}
	res.UsagePartial = res.UsagePartial || p.subagent
	for name := range p.tools {
		if !p.refusedTools[name] {
			res.OtherTools = append(res.OtherTools, name)
		}
	}
	slices.Sort(res.OtherTools)
	res.ToolsKnown = p.ended && !p.subagent && !p.unknownItems
	return res
}
