// Package claude adapts Claude Code.
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// Adapter runs Claude Code in print mode.
type Adapter struct{}

func (Adapter) Binary() string { return "claude" }

func (Adapter) SupportsNoPersonalSetup() {}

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
	if in.Session != "" {
		args = append(args, "--resume", in.Session)
	}
	allow, deny, ask := gitRules(in)
	settings := map[string]any{}
	if hooked(in, ask) {
		settings["hooks"] = hooks(in)
	}
	if in.NoPersonalSetup {
		args = append(args, personalArgs(in.Allow)...)
		settings["autoMemoryEnabled"] = false
		settings["claudeMdExcludes"] = personalInstructions(in)
	}
	if len(settings) > 0 {
		data, _ := json.Marshal(settings)
		args = append(args, "--settings", string(data))
	}
	if allow = append(limited(in), allow...); len(allow) > 0 {
		args = append(append(args, "--allowedTools"), allow...)
	}
	if in.Checkout != "" {
		// Rules for Read also cover searches, and those for Edit, every tool
		// that changes files.
		// What is not allowed is denied anyway: these prevail over broader
		// rules, so they must go when there is access to a part.
		for _, r := range []struct{ tool, mode string }{{"Edit", agent.Write}, {"Read", agent.Read}} {
			if !slices.ContainsFunc(in.Access, func(a agent.Access) bool {
				return (a.Mode == agent.Write || r.mode == agent.Read) && slices.ContainsFunc(a.Paths(), func(p string) bool { return contains(in.Checkout, p) || contains(p, in.Checkout) })
			}) {
				deny = append([]string{r.tool + "(" + rulePath(in.Checkout) + "/**)"}, deny...)
			}
		}
	}
	if len(deny) > 0 {
		args = append(append(args, "--disallowedTools"), deny...)
	}
	return args
}

// hooked reports whether Claude Code must run Haro before each command.
func hooked(in agent.Invocation, ask bool) bool {
	return in.Haro != "" && (ask || in.AnyCommand || len(in.Commands)+len(in.Forbid) > 0 || len((Adapter{}).Git(in)) == 0)
}

// Env implements agent.Adapter.
func (Adapter) Env(agent.Invocation) []string { return nil }

// Usable implements agent.Adapter.
func (Adapter) Usable(list []agent.Access) []agent.Access {
	return slices.DeleteFunc(slices.Clone(list), func(a agent.Access) bool {
		return a.Command == "" && slices.ContainsFunc(a.Paths(), ambiguous)
	})
}

// Scratch implements agent.Adapter.
func (a Adapter) Scratch(in agent.Invocation) (usable bool, note string) {
	note = "\n- In your scratch folder, the tools Read, Edit and Write work"
	if len(in.Allow) > 0 {
		note += " even if they are not in that list"
	}
	note += "."
	if !in.AnyCommand {
		note += " In a shell, the same limits apply there as in your worktree."
	} else if !slices.Equal(a.Git(in), []string{agent.GitAll}) {
		note += agent.ScratchGitNote
	}
	if _, _, ask := gitRules(in); ask && in.Haro != "" && !in.AnyCommand {
		where := "in your scratch folder"
		if editsWorktree(in) {
			where += " and your worktree"
		}
		note += " You can also create folders with mkdir " + where + ": write each path in full, without variables, braces, wildcards or \"..\"." +
			"\n- Git is denied in your scratch folder: do not create repositories there."
	}
	return len(a.Usable([]agent.Access{{Path: in.Scratch, Mode: agent.Write}})) == 1, note
}

// editsWorktree reports whether the project lets the agent change any file of
// the worktree.
func editsWorktree(in agent.Invocation) bool {
	return in.Worktree != "" && slices.Contains(limited(in), "Edit("+rulePath(in.Worktree)+"/**)")
}

// ambiguous reports whether the rules for a path would also cover another one
// that exists, because of a character that cannot be written in a rule.
func ambiguous(path string) bool {
	for ; path != filepath.Dir(path); path = filepath.Dir(path) {
		name := filepath.Base(path)
		if !special.MatchString(name) {
			continue
		}
		pattern := special.ReplaceAllString(name, "?")
		entries, _ := os.ReadDir(filepath.Dir(path))
		for _, e := range entries {
			if e.Name() != name && matches(pattern, e.Name()) {
				return true
			}
		}
	}
	return false
}

func contains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// matches compares a name with one that has ? in place of any character.
func matches(pattern, name string) bool {
	p, n := []rune(pattern), []rune(name)
	for i := range p {
		if len(p) != len(n) || p[i] != '?' && p[i] != n[i] {
			return false
		}
	}
	return true
}

// limited replaces the rules that allow using any file by ones that cover the
// worktree, the access granted and the scratch folder. Claude Code has a single
// kind of path rule for all the tools that change files; it ignores the ones
// written as Write(path).
func limited(in agent.Invocation) []string {
	var rules []string
	add := func(rule string) {
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}
	readers := []string{"Read"}
	for _, rule := range split(in.Allow) {
		tool := strings.TrimSuffix(rule, "(*)")
		switch tool {
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			tool = "Edit"
		case "Read":
		case "Glob", "Grep":
			readers = append(readers, tool)
		default:
			tool = ""
		}
		if tool != "" && in.Worktree != "" {
			rule = tool + "(" + rulePath(in.Worktree) + "/**)"
		}
		add(rule)
	}
	for _, a := range in.Places() {
		tools := readers
		if a.Mode == agent.Write {
			tools = append(slices.Clone(readers), "Edit")
		}
		for _, tool := range tools {
			for _, path := range a.Paths() {
				add(tool + "(" + rulePath(path) + ")")
				add(tool + "(" + rulePath(path) + "/**)")
			}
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

// special has the characters that are not known to be taken literally in a rule.
// Claude Code has no way to escape them, so any character is accepted in their
// place. Parentheses and commas could even end the rule and add another one.
var special = regexp.MustCompile(`[^\p{L}\p{M}\p{N}\p{So}/._ +@=~'#%&!;:$-]`)

// rulePath returns the pattern for an absolute path.
func rulePath(dir string) string {
	volume := filepath.VolumeName(dir)
	dir = filepath.ToSlash(strings.TrimPrefix(dir, volume))
	if volume != "" {
		dir = "/" + strings.ToLower(strings.TrimSuffix(volume, ":")) + dir
	}
	dir = special.ReplaceAllString(dir, "?")
	return "/" + dir
}

// AskToStop implements agent.Stopper.
func (Adapter) AskToStop() {}

func (Adapter) NewParser() agent.Parser { return &parser{} }

type parser struct {
	agent.ActivityTracker
	res   agent.Result
	calls map[string]call // file tools and commands used, by their identifier
	rules []call          // the ones a rule denied
	// allCalls has every tool call by its identifier, to find tools that are
	// not Claude Code's own and denied calls.
	allCalls   map[string]call
	deniedIDs  map[string]bool
	deniedKeys map[string]bool
	taskIDs    map[string]bool
	children   map[string]bool
	// answers has what each answer used, by its identifier, until a result
	// says the total.
	answers       map[string]agent.Usage
	ended         bool
	lastRateLimit rateLimitInfo
}

var quotaFailure = regexp.MustCompile(`(?i)^you['’]ve (?:hit|reached) your (?:[^\r\n.]+ )?limit\b`)

type call struct {
	Tool  string         `json:"tool_name"`
	Input map[string]any `json:"tool_input"`
}

func (p *parser) Line(line []byte) {
	p.Alive = false
	var ev struct {
		Type      string          `json:"type"`
		Subtype   string          `json:"subtype"`
		SessionID string          `json:"session_id"`
		IsError   bool            `json:"is_error"`
		Result    string          `json:"result"`
		Errors    []string        `json:"errors"`
		Cost      *float64        `json:"total_cost_usd"`
		Usage     json.RawMessage `json:"modelUsage"`
		Message   json.RawMessage `json:"message"`
		Parent    string          `json:"parent_tool_use_id"`
		Denials   []call          `json:"permission_denials"`
		RateLimit json.RawMessage `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	p.Alive = ev.Type != "" && ev.Type != "rate_limit_event" && ev.Type != "api_retry" &&
		(ev.Type != "system" || ev.Subtype != "api_retry")
	if ev.SessionID != "" {
		p.res.SessionID = ev.SessionID
	}
	if ev.Type == "rate_limit_event" {
		p.lastRateLimit = rateLimitInfo{}
		var info rateLimitInfo
		if json.Unmarshal(ev.RateLimit, &info) == nil {
			p.lastRateLimit = info
		}
		return
	}
	if ev.Type == "assistant" && ev.Parent == "" { // subagents choose their own model
		p.answered(ev.Message)
	}
	if (ev.Type == "assistant" || ev.Type == "user") && ev.Parent != "" {
		if p.children == nil {
			p.children = map[string]bool{}
		}
		p.children[ev.Parent] = true
	}
	if ev.Type == "assistant" || ev.Type == "user" {
		p.watch(ev.Message)
	}
	if ev.Type == "assistant" {
		p.res.UsagePartial = true // until a result includes it
		p.answer(ev.Message)
	}
	if ev.Type != "result" {
		return
	}
	p.ended = true
	p.res.Text, p.res.CostUSD, p.res.Usage, p.res.UsagePartial = ev.Result, ev.Cost, usage(ev.Usage), false
	if p.deniedKeys == nil {
		p.deniedKeys = map[string]bool{}
	}
	for _, d := range ev.Denials {
		p.deniedKeys[callKey(d.Tool, d.Input)] = true
	}
	for i, d := range append(ev.Denials, p.rules...) {
		denial := describe(d.Tool, d.Input)
		if i >= len(ev.Denials) {
			if p.res.ByRule == nil {
				p.res.ByRule = map[string]bool{}
			}
			p.res.ByRule[denial] = true
			if slices.Contains(p.res.Denials, denial) {
				continue
			}
		}
		p.res.Denials = append(p.res.Denials, denial)
		if p.res.Denied == nil {
			p.res.Denied = map[string]agent.Access{}
		}
		if command, _ := d.Input["command"].(string); d.Tool == "Bash" && command != "" {
			p.res.Denied[denial] = agent.Access{Command: command, Mode: agent.Run}
		} else if file := target(d.Tool, d.Input); file != "" {
			access := agent.Access{Path: file}
			switch d.Tool {
			case "Read", "Glob", "Grep":
				access.Mode = agent.Read
			case "Edit", "Write", "MultiEdit", "NotebookEdit":
				access.Mode = agent.Write
			}
			if d.Tool == "Glob" || d.Tool == "Grep" {
				access.SearchPath, _ = d.Input["path"].(string)
			}
			p.res.Denied[denial] = access
		}
	}
	if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
		p.res.Failure = strings.TrimSpace(ev.Result + " " + strings.Join(ev.Errors, "; "))
		p.res.QuotaUsedUp = nil
		if quotaFailure.MatchString(p.res.Failure) && !agent.QuotaBillingError(p.res.Failure) {
			p.res.QuotaUsedUp = &agent.QuotaUsedUp{}
		}
		if p.res.Failure == "" {
			p.res.Failure = "claude reported " + ev.Subtype
		}
		return
	}
	p.res.QuotaUsedUp = nil
	p.res.Finished = true
}

// usage reads what each model used. It is decoded apart from the rest of the
// line, so that an unexpected shape only loses these figures.
func usage(raw json.RawMessage) []agent.Usage {
	var models map[string]struct {
		Input      *int64   `json:"inputTokens"`
		Output     *int64   `json:"outputTokens"`
		CacheRead  *int64   `json:"cacheReadInputTokens"`
		CacheWrite *int64   `json:"cacheCreationInputTokens"`
		Cost       *float64 `json:"costUSD"`
	}
	if json.Unmarshal(raw, &models) != nil || models == nil {
		return nil
	}
	list := []agent.Usage{}
	for _, name := range slices.Sorted(maps.Keys(models)) {
		m := models[name]
		list = append(list, agent.Usage{Model: name, CostUSD: m.Cost, Tokens: agent.Reported(map[string]*int64{
			agent.InputTokens: m.Input, agent.OutputTokens: m.Output, agent.CacheReadTokens: m.CacheRead, agent.CacheWriteTokens: m.CacheWrite})})
	}
	return list
}

// ruleDenied is what Claude Code answers when a rule denies a file. Some
// versions leave these out of the list of denials.
const ruleDenied = "denied by your permission settings"

// commandDenied is what it answers when a rule denies a command. The answer
// about a command that nothing allows does not have its text.
const commandDenied = "Permission to use Bash with command "

// watch finds the files and commands that a rule denied.
func (p *parser) watch(message json.RawMessage) {
	var m struct {
		Content []struct {
			Type    string          `json:"type"`
			ID      string          `json:"id"`
			Name    string          `json:"name"`
			Input   map[string]any  `json:"input"`
			Use     string          `json:"tool_use_id"`
			IsError bool            `json:"is_error"`
			Content json.RawMessage `json:"content"`
		} `json:"content"`
	}
	if json.Unmarshal(message, &m) != nil {
		return // the content can also be plain text
	}
	for _, c := range m.Content {
		if c.Type == "tool_result" {
			p.EndTool(c.Use)
		}
		switch {
		case c.Type == "tool_use":
			p.StartTool(c.ID, c.Name)
			used := call{Tool: c.Name, Input: c.Input}
			if p.allCalls == nil {
				p.allCalls = map[string]call{}
			}
			if c.ID != "" {
				p.allCalls[c.ID] = used
			}
			if c.Name == "Task" || c.Name == "Agent" {
				if p.taskIDs == nil {
					p.taskIDs = map[string]bool{}
				}
				p.taskIDs[c.ID] = true
			}
			if c.Name == "Bash" || target(c.Name, c.Input) != "" {
				if p.calls == nil {
					p.calls = map[string]call{}
				}
				p.calls[c.ID] = used
			}
		case c.Type == "tool_result" && c.IsError && (strings.Contains(string(c.Content), ruleDenied) || strings.Contains(string(c.Content), commandDenied)):
			if p.deniedIDs == nil {
				p.deniedIDs = map[string]bool{}
			}
			p.deniedIDs[c.Use] = true
			if used, ok := p.calls[c.Use]; ok {
				p.rules = append(p.rules, used)
			}
		}
	}
}

func callKey(tool string, input map[string]any) string {
	data, _ := json.Marshal(input)
	return tool + "\x00" + string(data)
}

func (p *parser) tools() (names []string, known bool) {
	seen := map[string]bool{}
	for id, c := range p.allCalls {
		if !strings.HasPrefix(c.Tool, "mcp__") {
			continue
		}
		if p.deniedIDs[id] || p.deniedKeys[callKey(c.Tool, c.Input)] {
			continue
		}
		seen[c.Tool] = true
	}
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	known = p.ended
	if known {
		for id := range p.taskIDs {
			if !p.children[id] {
				known = false
				break
			}
		}
	}
	return names, known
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

func (p *parser) Diagnostic([]byte) { p.Alive = false }

func (p *parser) Blocked() string { return "" }

// answer keeps what an answer used. Each part of it repeats the same figures.
// The output is left out: they are printed before it ends.
func (p *parser) answer(message json.RawMessage) {
	var m struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			Input      *int64 `json:"input_tokens"`
			CacheRead  *int64 `json:"cache_read_input_tokens"`
			CacheWrite *int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(message, &m) != nil || m.ID == "" || m.Model == "" || m.Model == "<synthetic>" {
		return
	}
	tokens := agent.Reported(map[string]*int64{agent.InputTokens: m.Usage.Input, agent.CacheReadTokens: m.Usage.CacheRead, agent.CacheWriteTokens: m.Usage.CacheWrite})
	if tokens == nil {
		return
	}
	if p.answers == nil {
		p.answers = map[string]agent.Usage{}
	}
	p.answers[m.ID] = agent.Usage{Model: m.Model, Tokens: tokens}
}

func (p *parser) Result() agent.Result {
	res := p.res
	if res.QuotaUsedUp != nil {
		res.QuotaUsedUp = &agent.QuotaUsedUp{ResetsAt: p.lastRateLimit.rejectedReset()}
	}
	if !p.ended && len(p.answers) > 0 {
		// It was killed: this is less than what it used.
		models := map[string]agent.Tokens{}
		for _, u := range p.answers {
			models[u.Model] = models[u.Model].Plus(u.Tokens)
		}
		for _, name := range slices.Sorted(maps.Keys(models)) {
			res.Usage = append(res.Usage, agent.Usage{Model: name, Tokens: models[name]})
		}
	}
	res.OtherTools, res.ToolsKnown = p.tools()
	return res
}

// pathKeys are the inputs of Claude Code's tools that name a file or folder.
var pathKeys = []string{"file_path", "notebook_path", "path"}

// target returns the file or folder a tool was used on, or "" for commands.
func target(tool string, input map[string]any) string {
	keys := pathKeys
	switch tool {
	case "Bash":
		return ""
	case "Glob":
		pattern, _ := input["pattern"].(string)
		path, _ := input["path"].(string)
		i := strings.IndexAny(pattern, "*?[{")
		if i < 0 {
			if filepath.IsAbs(pattern) || path == "" {
				return pattern
			}
			if info, err := os.Stat(path); filepath.IsAbs(path) && err == nil && info.IsDir() {
				return filepath.Join(path, pattern)
			}
			return path
		}
		base := filepath.ToSlash(pattern[:i])
		base = base[:strings.LastIndex(base, "/")+1]
		if filepath.IsAbs(pattern) {
			return base
		}
		if path == "" && base == "" {
			return ""
		}
		return strings.TrimSuffix(filepath.ToSlash(filepath.Join(path, base)), "/") + "/"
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
