// Package antigravity adapts Antigravity CLI (agy).
package antigravity

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// Adapter runs Antigravity CLI in non-interactive mode.
type Adapter struct{}

func (Adapter) Binary() string { return "agy" }

func (Adapter) Check(in agent.Invocation) error {
	if in.Agent != "" {
		return errors.New("the agent setting is not supported for antigravity")
	}
	return validateAllow(in.Allow)
}

// Args builds the command line. The prompt goes on standard input, so it never
// reaches the limit of the arguments. accept-edits is always passed so that a
// personal account never falls back to a mode that approves more by itself.
func (Adapter) Args(in agent.Invocation) []string {
	args := []string{"--output-format", "stream-json", "--no-server", "--mode", "accept-edits"}
	if in.Model != "" {
		args = append(args, "--model", in.Model)
	}
	if in.Effort != "" {
		args = append(args, "--effort", in.Effort)
	}
	if in.Session != "" {
		args = append(args, "--conversation", in.Session)
	}
	perms, err := buildPermissions(in)
	if err != nil {
		perms = permissions{Allow: []string{}, Ask: []string{}, Deny: []string{}}
		if perms.Allow == nil {
			perms.Allow = []string{}
		}
	}
	if perms.Allow == nil {
		perms.Allow = []string{}
	}
	if perms.Ask == nil {
		perms.Ask = []string{}
	}
	if perms.Deny == nil {
		perms.Deny = []string{}
	}
	if data, err := perms.settingsJSON(); err == nil {
		args = append(args, "--settings", string(data))
	}
	return args
}

// Git returns the git commands the project allows. Antigravity does not decide
// them from its own configuration, so the default is reading the history.
func (Adapter) Git(in agent.Invocation) []string {
	if agent.DefaultGit(in.Git) {
		return slices.Concat(agent.GitRead, []string{"rev-parse", "merge-base", "ls-tree", "show-ref", "rev-list"})
	}
	return in.Git
}

func (Adapter) Env(in agent.Invocation) []string {
	// Antigravity can write to its temporary folder without asking.
	if _, set := in.Env["TMPDIR"]; set || in.Scratch == "" || runtime.GOOS == "windows" {
		return nil
	}
	return []string{"TMPDIR=" + in.Scratch}
}

// Usable drops folders whose names contain wildcards, which cannot be written
// safely in a rule target. Commands and plain paths remain.
func (Adapter) Usable(list []agent.Access) []agent.Access {
	return slices.DeleteFunc(slices.Clone(list), func(a agent.Access) bool {
		return a.Command == "" && slices.ContainsFunc(a.Paths(), func(p string) bool {
			return strings.ContainsAny(p, "*?")
		})
	})
}

// Scratch implements agent.Adapter.
func (a Adapter) Scratch(in agent.Invocation) (usable bool, note string) {
	note = "\n- In your scratch folder, the tools read_file, write_file and edit_file work"
	if len(in.Allow) > 0 {
		note += " even if they are not in that list"
	}
	note += "."
	if !in.AnyCommand {
		note += " In a shell, the same limits apply there as in your worktree."
	} else if !slices.Equal(a.Git(in), []string{agent.GitAll}) {
		note += " Git commands need the same approvals there as in the worktree, because Antigravity's rules cannot tell which repository git would use."
	}
	return len(a.Usable([]agent.Access{{Path: in.Scratch, Mode: agent.Write}})) == 1, note
}

// AskToStop implements agent.Stopper. Antigravity ends in about a second after
// SIGINT, with the usage of the run in its result.
func (Adapter) AskToStop() {}

func (Adapter) NewParser() agent.Parser { return &parser{} }

type usageCounts struct {
	Input     *int64 `json:"input_tokens"`
	Output    *int64 `json:"output_tokens"`
	CacheRead *int64 `json:"cache_read_tokens"`
	Total     *int64 `json:"total_tokens"`
}

func (u usageCounts) tokens() agent.Tokens {
	return agent.Reported(map[string]*int64{
		agent.InputTokens:     u.Input,
		agent.OutputTokens:    u.Output,
		agent.CacheReadTokens: u.CacheRead,
	})
}

// resultTokens reads the total of a run. Antigravity reports no cache-write
// tokens, but its total_tokens is exactly input plus output when nothing else
// was used. Reporting cache write as 0 in that case marks a finished run as
// complete; when total_tokens is different or absent, it stays unknown.
func (u usageCounts) resultTokens() agent.Tokens {
	counts := map[string]*int64{
		agent.InputTokens:     u.Input,
		agent.OutputTokens:    u.Output,
		agent.CacheReadTokens: u.CacheRead,
	}
	if u.Total != nil && u.Input != nil && u.Output != nil && *u.Total == *u.Input+*u.Output {
		zero := int64(0)
		counts[agent.CacheWriteTokens] = &zero
	}
	return agent.Reported(counts)
}

type deniedAction struct {
	Action      string `json:"action"`
	DisplayName string `json:"display_name"`
}

type resultEvent struct {
	ConversationID string          `json:"conversation_id"`
	Status         string          `json:"status"`
	Response       string          `json:"response"`
	Error          string          `json:"error"`
	Usage          json.RawMessage `json:"usage"`
	DeniedActions  []deniedAction  `json:"denied_actions"`
}

type toolDenial struct {
	desc   string
	action string
	access agent.Access
	rule   bool
}

type parser struct {
	agent.ActivityTracker
	res agent.Result

	model         string
	text          strings.Builder
	lastResult    *resultEvent
	toolDenials   []toolDenial
	silent        []toolDenial // done without an output, as some denied ones
	lastToolError string
	toolUses      map[int]toolUse

	responses      map[int]agent.Usage
	activeResponse map[int]bool
	usageFromSteps bool
	continued      bool // the session had steps before this run
}

type toolUse struct {
	name   string
	denied bool
}

type stepUpdate struct {
	ConversationID string `json:"conversation_id"`
	StepIndex      int    `json:"step_index"`
	State          string `json:"state"`
	StepType       string `json:"step_type"`
	TextDelta      string `json:"text_delta"`
	ToolName       string `json:"tool_name"`
	ToolInfo       struct {
		Name       string         `json:"name"`
		Parameters map[string]any `json:"parameters"`
		Output     *string        `json:"output"`
		Error      *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
	Usage json.RawMessage `json:"usage"`
}

func (p *parser) Line(line []byte) {
	p.Alive = false
	var ev struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		Init           *struct {
			Model string `json:"model"`
		} `json:"init"`
		Step *stepUpdate  `json:"step_update"`
		Res  *resultEvent `json:"result"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	p.Alive = ev.Event != ""
	if ev.ConversationID != "" {
		p.res.SessionID = ev.ConversationID
	}
	switch ev.Event {
	case "init":
		if ev.Init != nil && ev.Init.Model != "" && p.model == "" {
			p.model = ev.Init.Model
			p.res.Models = append(p.res.Models, ev.Init.Model)
		}
	case "step_update":
		if ev.Step != nil {
			p.update(*ev.Step)
		}
	case "result":
		if ev.Res != nil {
			p.result(*ev.Res)
		}
	}
}

func (p *parser) update(s stepUpdate) {
	if s.ConversationID != "" {
		p.res.SessionID = s.ConversationID
	}
	switch s.StepType {
	case "user_input":
		p.continued = p.continued || s.StepIndex > 0
	case "agent_response":
		p.text.WriteString(s.TextDelta)
		if len(s.Usage) > 0 {
			var raw usageCounts
			if json.Unmarshal(s.Usage, &raw) == nil {
				if tokens := raw.tokens(); tokens != nil {
					if p.responses == nil {
						p.responses = map[int]agent.Usage{}
					}
					p.responses[s.StepIndex] = agent.Usage{Model: p.model, Tokens: tokens}
					p.usageFromSteps = true
				}
			}
		}
		switch s.State {
		case "ACTIVE":
			if p.activeResponse == nil {
				p.activeResponse = map[int]bool{}
			}
			p.activeResponse[s.StepIndex] = true
		case "DONE", "ERROR":
			delete(p.activeResponse, s.StepIndex)
		}
	case "tool":
		tool := cmp.Or(s.ToolInfo.Name, s.ToolName)
		switch s.State {
		case "ACTIVE":
			p.StartTool(strconv.Itoa(s.StepIndex), tool)
		case "DONE", "ERROR":
			p.EndTool(strconv.Itoa(s.StepIndex))
		}
		if s.State == "DONE" && s.ToolInfo.Error == nil && s.ToolInfo.Output == nil {
			p.recordTool(s.StepIndex, tool, true)
			p.silent = append(p.silent, newDenial(tool, s.ToolInfo.Parameters, false))
			return
		}
		if s.State != "ERROR" || s.ToolInfo.Error == nil {
			p.recordTool(s.StepIndex, tool, false)
			return
		}
		msg := s.ToolInfo.Error.Message
		p.lastToolError = strings.TrimSpace(msg)
		byRule := strings.HasSuffix(strings.TrimSpace(msg), "Matches user-configured deny rule.")
		ask := strings.Contains(msg, "user denied permission")
		if !byRule && !ask {
			p.recordTool(s.StepIndex, tool, false)
			return
		}
		p.recordTool(s.StepIndex, tool, true)
		p.toolDenials = append(p.toolDenials, newDenial(tool, s.ToolInfo.Parameters, byRule))
	}
}

func (p *parser) recordTool(index int, name string, denied bool) {
	if p.toolUses == nil {
		p.toolUses = map[int]toolUse{}
	}
	u := p.toolUses[index]
	if name != "" {
		u.name = name
	}
	u.denied = u.denied || denied
	p.toolUses[index] = u
}

func newDenial(tool string, params map[string]any, byRule bool) toolDenial {
	target := toolTarget(tool, params)
	desc := tool
	if target != "" {
		desc = fmt.Sprintf("%s(%s)", tool, target)
	}
	return toolDenial{desc: desc, action: toolAction(tool), access: toolAccess(tool, target), rule: byRule}
}

func (p *parser) result(r resultEvent) {
	if r.ConversationID != "" {
		p.res.SessionID = r.ConversationID
	}
	p.lastResult = &r
}

func toolTarget(tool string, params map[string]any) string {
	keys := []string{"Path", "path", "file_path", "filePath"}
	if tool == "run_command" {
		keys = []string{"CommandLine", "commandline", "command", "Command"}
	}
	for _, key := range keys {
		if v, ok := params[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func toolAccess(tool, target string) agent.Access {
	switch tool {
	case "run_command":
		if target == "" {
			return agent.Access{}
		}
		return agent.Access{Command: target, Mode: agent.Run, Parts: shell.Segments(target)}
	case "read_file":
		if target == "" {
			return agent.Access{}
		}
		return agent.Access{Path: target, Mode: agent.Read}
	case "write_file", "edit_file":
		if target == "" {
			return agent.Access{}
		}
		return agent.Access{Path: target, Mode: agent.Write}
	}
	return agent.Access{}
}

func toolAction(tool string) string {
	switch tool {
	case "run_command":
		return "command"
	case "read_file":
		return "read_file"
	case "write_file", "edit_file":
		return "write_file"
	}
	return ""
}

func (p *parser) Diagnostic([]byte) { p.Alive = false }

func (p *parser) Blocked() string { return "" }

func (p *parser) Result() agent.Result {
	res := p.res
	if p.lastResult != nil {
		r := p.lastResult
		if r.Response != "" {
			res.Text = r.Response
		} else {
			res.Text = p.text.String()
		}
		statusBad := r.Status != "SUCCESS"
		res.Failure = ""
		if statusBad || strings.TrimSpace(r.Error) != "" {
			res.Failure = strings.TrimSpace(cmp.Or(r.Error, r.Status))
			res.QuotaUsedUp = agent.TerminalQuota(r.Error)
			if res.Failure == "" {
				res.Failure = p.lastToolError
			}
		}
		if !statusBad && strings.TrimSpace(r.Error) == "" && len(r.DeniedActions) == 0 && !p.hasAskDenial() {
			res.Finished = true
		}
		var raw usageCounts
		if len(r.Usage) > 0 && json.Unmarshal(r.Usage, &raw) == nil {
			tokens := raw.resultTokens()
			if p.continued {
				// The result has the usage of the whole session and the previous
				// attempts already count theirs: only the steps are of this run.
				tokens = p.stepTokens(tokens)
			}
			if tokens != nil {
				res.Usage = []agent.Usage{{Model: p.model, Tokens: tokens}}
				res.UsagePartial = p.continued && len(p.activeResponse) > 0
			}
		}
		if res.Usage == nil && p.usageFromSteps {
			res.Usage = p.stepUsage()
			res.UsagePartial = true
		}
		if res.Usage == nil {
			res.UsagePartial = p.noResultUsage()
		}
	} else {
		res.Text = p.text.String()
		if p.lastToolError != "" {
			res.Failure = p.lastToolError
		}
		if p.usageFromSteps {
			res.Usage = p.stepUsage()
		}
		res.UsagePartial = true
	}
	res.CostUSD = nil

	// Tool denials carry the exact command or path. denied_actions without a
	// matching tool step only says the display name or the action.
	used := make([]bool, len(p.toolDenials))
	denials := []string{}
	denied := map[string]agent.Access{}
	byRule := map[string]bool{}
	seen := map[string]bool{}
	add := func(desc string, access agent.Access, rule bool) {
		if desc == "" || seen[desc] {
			return
		}
		seen[desc] = true
		denials = append(denials, desc)
		if access.Command != "" || access.Path != "" || access.Mode != "" {
			denied[desc] = access
		}
		if rule {
			byRule[desc] = true
		}
	}
	if p.lastResult != nil {
		for _, action := range p.lastResult.DeniedActions {
			matched := false
			for i, d := range p.toolDenials {
				if !used[i] && (action.Action == "" || d.action == action.Action) {
					used[i] = true
					matched = true
					break
				}
			}
			// The CLI sometimes ends a denied tool as done, without an output. The
			// run ends there, so it is the last one.
			if !matched && len(p.silent) > 0 {
				if d := p.silent[len(p.silent)-1]; d.action == action.Action {
					add(d.desc, d.access, false)
					matched = true
				}
			}
			if !matched {
				add(cmp.Or(action.DisplayName, action.Action), agent.Access{}, false)
			}
		}
	}
	for _, d := range p.toolDenials {
		add(d.desc, d.access, d.rule)
	}
	res.Denials = denials
	if len(denied) > 0 {
		res.Denied = denied
	}
	if len(byRule) > 0 {
		res.ByRule = byRule
	}
	builtin := map[string]bool{"read_file": true, "write_file": true, "edit_file": true, "run_command": true}
	otherSeen := map[string]bool{}
	for _, u := range p.toolUses {
		if u.name != "" && !u.denied && !builtin[u.name] {
			otherSeen[u.name] = true
		}
	}
	for name := range otherSeen {
		res.OtherTools = append(res.OtherTools, name)
	}
	slices.Sort(res.OtherTools)
	res.ToolsKnown = false
	return res
}

func (p *parser) hasAskDenial() bool {
	for _, d := range p.toolDenials {
		if !d.rule {
			return true
		}
	}
	return false
}

func (p *parser) stepUsage() []agent.Usage {
	tokens := p.stepTokens(nil)
	if tokens == nil {
		return nil
	}
	return []agent.Usage{{Model: p.model, Tokens: tokens}}
}

// stepTokens adds what each response of this run used. Only the result, if it is
// given, can say that nothing was written to the cache.
func (p *parser) stepTokens(result agent.Tokens) agent.Tokens {
	tokens := agent.Tokens(nil)
	for _, u := range p.responses {
		tokens = tokens.Plus(u.Tokens)
	}
	if written, ok := result[agent.CacheWriteTokens]; ok && tokens != nil {
		tokens[agent.CacheWriteTokens] = written
	}
	return tokens
}

func (p *parser) noResultUsage() bool {
	return len(p.activeResponse) > 0 || p.lastResult == nil
}
