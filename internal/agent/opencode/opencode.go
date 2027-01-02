// Package opencode adapts OpenCode.
package opencode

import (
	"bytes"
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
// the project when they are written as a single word. A command must have been asked
// for by OpenCode, which has its parts: its rules could deny one that another CLI
// asked for, and an approval prevails over them.
func (Adapter) Usable(list []agent.Access) []agent.Access {
	return slices.DeleteFunc(slices.Clone(list), func(a agent.Access) bool {
		if a.Command != "" {
			return len(a.Parts) == 0
		}
		return a.Mode != agent.Write || strings.ContainsAny(a.Path+a.Link, "*?") // wildcards cannot be escaped
	})
}

// configVariable holds configuration that OpenCode adds to the one in files.
const configVariable = "OPENCODE_CONFIG_CONTENT"

// userConfig returns the configuration that the user has in the variable.
func userConfig(in agent.Invocation) (object, error) {
	text, ok := in.Env[configVariable]
	if !ok {
		text = os.Getenv(configVariable)
	}
	return parseObject([]byte(text))
}

// Scratch implements agent.Adapter.
func (a Adapter) Scratch(in agent.Invocation) (usable bool, note string) {
	_, err := userConfig(in)
	return err == nil && len(a.Usable([]agent.Access{{Path: in.Scratch, Mode: agent.Write}})) == 1, ""
}

// Env implements agent.Adapter.
func (Adapter) Env(in agent.Invocation) []string {
	config, err := userConfig(in)
	if err != nil {
		return nil // the user's own stays, and the access is denied
	}
	// Otherwise a denied action ends the run, even if the agent could do
	// without it.
	experimental := config.child("experimental")
	if experimental.child("continue_loop_on_deny") == nil {
		experimental.set("continue_loop_on_deny", json.RawMessage("true"))
		config.set("experimental", experimental.json())
	}
	if len(in.Access) > 0 {
		allowFolders(&config, in.Access)
	}
	general, shared := commandRules(in)
	if shared != nil {
		addRules(&config, shared)
	}
	if in.Scratch != "" || len(in.Commands) > 0 || general != nil {
		// Every step has this folder, so it cannot go with the rules of the
		// project: a list would replace "external_directory": "allow". The ones
		// of an agent are added to them, but its subagents do not inherit them.
		agents := config.child("agent")
		for i, name := range append([]string{cmp.Or(in.Agent, defaultAgent)}, subagents...) {
			one := agents.child(name)
			if i == 0 && general != nil { // its own rules prevail over the ones of the project
				addRules(&one, general)
			}
			if in.Scratch != "" {
				allowFolders(&one, []agent.Access{{Path: in.Scratch, Mode: agent.Write}})
			}
			allowCommands(&one, in.Commands)
			if len(one) > 0 {
				agents.set(name, one.json())
			}
		}
		config.set("agent", agents.json())
	}
	return []string{configVariable + "=" + string(config.json())}
}

// subagents are the ones that OpenCode brings.
var subagents = []string{"general", "explore"}

// allowFolders adds rules to the permissions in a configuration, of the project
// or of an agent.
func allowFolders(config *object, places []agent.Access) {
	permission := config.child("permission")
	folders := permission.child("external_directory")
	for _, a := range places {
		for _, path := range a.Paths() {
			path = filepath.ToSlash(path)
			folders.set(path, json.RawMessage(`"allow"`))
			folders.set(path+"/**", json.RawMessage(`"allow"`))
		}
	}
	permission.set("external_directory", folders.json())
	config.set("permission", permission.json())
}

// shell matches the permission "bash". The rules for commands go under this
// name because, under their own, they would replace the ones of the project when
// they are written as a single word.
const shell = "b?sh"

// allowCommands adds rules for the commands that the user approved. OpenCode
// decides on each simple command of a line.
func allowCommands(config *object, commands []agent.Access) {
	if len(commands) == 0 {
		return
	}
	var rules object
	for _, c := range commands {
		for _, part := range c.Parts {
			rules.set(literal(part), json.RawMessage(`"allow"`))
		}
	}
	addRules(config, rules)
}

// addRules puts rules for commands after the ones there are.
func addRules(config *object, rules object) {
	permission := config.child("permission")
	list := permission.child(shell)
	for _, r := range rules {
		list.set(r.key, r.value)
	}
	permission.set(shell, list.json())
	config.set("permission", permission.json())
}

// maxRules is the size of the rules that can be repeated in the configuration,
// which goes in a variable of at most 128 KiB.
const maxRules = 48 * 1024

// Inspect implements agent.Inspector.
func (Adapter) Inspect(in agent.Invocation) []string {
	if !in.AnyCommand {
		return nil
	}
	return []string{"debug", "agent", cmp.Or(in.Agent, defaultAgent)}
}

// CheckRules implements agent.Inspector.
func (Adapter) CheckRules(in agent.Invocation) error {
	if _, err := namedCommands(in.Rules); err != nil {
		return err
	}
	if rules, _ := commandRules(in); len(rules.json()) > maxRules {
		return errors.New("it has too many rules for commands")
	}
	return nil
}

// commandRules returns the rules for all commands. With AnyCommand, OpenCode
// only asks about the ones that its configuration names, also to deny them, and
// the ones that the project forbids. The ones in shared are also for other agents.
func commandRules(in agent.Invocation) (rules, shared object) {
	if in.AnyCommand {
		named, err := namedCommands(in.Rules)
		if err != nil || !named.usable {
			return nil, nil
		}
		rules, shared = named.rules, named.shared
	}
	for _, pattern := range in.Forbid {
		rules.set(pattern, json.RawMessage(`"ask"`))
		shared.set(pattern, json.RawMessage(`"ask"`))
	}
	return rules, shared
}

// named has the rules that allow everything except what the ones of an agent
// name. There are none if these deny everything with some exceptions, and the
// agent is not usable for commands if there are no exceptions either.
type named struct {
	rules  object
	usable bool
	// shared are the rules for other agents. The ones of this agent could allow
	// it what the project denies to the rest: there, that is still denied.
	shared object
}

func namedCommands(data []byte) (named, error) {
	var agent struct {
		Permission []struct{ Permission, Pattern, Action string }
	}
	if err := json.Unmarshal(data, &agent); err != nil || len(agent.Permission) == 0 {
		return named{}, errors.New("its rules could not be read")
	}
	rules, denied, exceptions := object{{"*", json.RawMessage(`"allow"`)}}, false, false
	everDenied := false
	var asked object
	for _, r := range agent.Permission {
		switch {
		case r.Permission != "bash" && r.Permission != "*":
		case r.Pattern == "*":
			// It replaces every earlier rule.
			rules, denied, exceptions = object{{"*", json.RawMessage(`"allow"`)}}, r.Action == "deny", false
			everDenied = everDenied || denied
		case r.Action == "allow":
			rules.set(r.Pattern, json.RawMessage(`"allow"`))
			exceptions = true
		default:
			rules.set(r.Pattern, json.RawMessage(`"ask"`))
			asked.set(r.Pattern, json.RawMessage(`"ask"`))
			exceptions = exceptions || r.Action == "ask"
		}
	}
	if denied {
		return named{usable: exceptions}, nil
	}
	var shared object
	if !everDenied {
		shared = slices.Clone(rules)
		for _, r := range asked {
			if slices.ContainsFunc(shared, func(f field) bool { return f.key == r.key && string(f.value) != string(r.value) }) {
				shared.set(r.key, r.value)
			}
		}
	}
	return named{rules, true, shared}, nil
}

// literal returns the narrowest pattern for a text. Wildcards cannot be
// escaped, but ? stands for a single character. OpenCode replaces ~ and $HOME
// at the start of a pattern.
func literal(text string) string {
	text = strings.ReplaceAll(text, "*", "?")
	if strings.HasPrefix(text, "~") || strings.HasPrefix(text, "$") {
		text = "?" + text[1:]
	}
	return text
}

// object is a JSON object that keeps the order of its fields: the last rule
// that matches decides.
type object []field

type field struct {
	key   string
	value json.RawMessage
}

func parseObject(data []byte) (object, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || string(data) == "null" {
		return nil, nil
	}
	if !json.Valid(data) || data[0] != '{' {
		return nil, errors.New("not a JSON object")
	}
	var o object
	d := json.NewDecoder(bytes.NewReader(data))
	_, _ = d.Token()
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		o.set(key.(string), value)
	}
	return o, nil
}

// child returns the object in a field. A single word is a rule for everything.
func (o object) child(key string) object {
	for _, f := range o {
		if f.key != key {
			continue
		}
		if c, err := parseObject(f.value); err == nil {
			return c
		}
		return object{{"*", f.value}}
	}
	return nil
}

// set puts a field at the end.
func (o *object) set(key string, value json.RawMessage) {
	*o = append(slices.DeleteFunc(*o, func(f field) bool { return f.key == key }), field{key, value})
}

func (o object) json() json.RawMessage {
	if len(o) == 0 {
		return json.RawMessage("{}")
	}
	var b bytes.Buffer
	for i, f := range o {
		b.WriteByte("{,"[min(i, 1)])
		key, _ := json.Marshal(f.key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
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
	agent.ActivityTracker
	res   agent.Result
	texts []string

	denied, rejected, requested []string
	open                        bool // the last request goes on in the next line
	blocked                     string

	ref    string            // reference of the last error
	causes map[string]string // by reference

	turns     int             // finished ones
	cost      *float64        // of the finished turns
	tokens    agent.Tokens    // of the finished turns
	reported  map[string]int  // turns that reported each figure
	underWay  bool            // a turn began and has not finished
	delegated bool            // to subagents, whose turns do not appear
	used      map[string]bool // tool names used, to find those not built in
}

func (p *parser) useTool(name string) {
	if name == "" {
		return
	}
	if p.used == nil {
		p.used = map[string]bool{}
	}
	p.used[name] = true
}

// finish adds what a turn used. The tokens are decoded apart from the rest of
// the line, so that an unexpected shape only loses these figures.
func (p *parser) finish(cost *float64, raw json.RawMessage) {
	p.turns++
	p.underWay = false
	if p.reported == nil {
		p.reported = map[string]int{}
	}
	if cost != nil {
		if p.cost != nil {
			*cost += *p.cost
		}
		p.cost = cost
		p.reported["cost"]++
	}
	var t struct {
		Input     *int64 `json:"input"`
		Output    *int64 `json:"output"`
		Reasoning *int64 `json:"reasoning"`
		Cache     struct {
			Read  *int64 `json:"read"`
			Write *int64 `json:"write"`
		} `json:"cache"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return
	}
	tokens := agent.Reported(map[string]*int64{agent.InputTokens: t.Input, agent.OutputTokens: t.Output, agent.ReasoningTokens: t.Reasoning,
		agent.CacheReadTokens: t.Cache.Read, agent.CacheWriteTokens: t.Cache.Write})
	for kind := range tokens {
		p.reported[kind]++
	}
	p.tokens = p.tokens.Plus(tokens)
}

// usage returns what the finished turns used, and whether there may be more.
func (p *parser) usage() (list []agent.Usage, partial bool) {
	partial = p.underWay || p.delegated
	for _, n := range p.reported {
		partial = partial || n != p.turns
	}
	if p.cost != nil || p.tokens != nil {
		list = []agent.Usage{{CostUSD: p.cost, Tokens: p.tokens}}
	}
	return list, partial
}

func (p *parser) Blocked() string { return p.blocked }

func (p *parser) Diagnostic(line []byte) {
	p.Alive = false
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
	text := ""
	if m := rejection.FindSubmatch(line); m != nil {
		p.requested = append(p.requested, string(m[1])+"(")
		p.open, text = true, string(m[2])
		p.Alive = true
	} else if p.open {
		p.Alive = !bytes.Contains(bytes.ToLower(line), []byte("stream error"))
		text = "\n" + string(line)
	}
	if p.open {
		text, found := strings.CutSuffix(text, "); auto-rejecting")
		p.requested[len(p.requested)-1] += text
		if found {
			p.requested[len(p.requested)-1] += ")"
			p.open = false
		}
	}
}

func (p *parser) Line(line []byte) {
	p.Alive = false
	var ev struct {
		Type      string          `json:"type"`
		SessionID string          `json:"sessionID"`
		Error     json.RawMessage `json:"error"`
		Part      struct {
			Text   string          `json:"text"`
			Reason string          `json:"reason"`
			Cost   *float64        `json:"cost"`
			Tokens json.RawMessage `json:"tokens"`
			Tool   string          `json:"tool"`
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
	p.Alive = ev.Type != "" && ev.Type != "error"
	if ev.SessionID != "" {
		p.res.SessionID = ev.SessionID
	}
	switch ev.Type {
	case "step_start":
		p.underWay = true
	case "text":
		p.underWay = true
		p.texts = append(p.texts, ev.Part.Text)
	case "tool_use":
		p.underWay = true
		p.delegated = p.delegated || ev.Part.Tool == "task"
		state := ev.Part.State
		switch action := describe(ev.Part.Tool, state.Input); {
		case ev.Part.Tool == "invalid":
			if tool := removedTool(state.Input); tool != "" {
				p.denied = append(p.denied, tool)
			}
		case state.Status != "error":
			p.useTool(ev.Part.Tool)
		case strings.Contains(state.Error, ruleMessage):
			p.denied = append(p.denied, action)
		case strings.Contains(state.Error, rejectedMessage):
			p.rejected = append(p.rejected, action)
		default:
			p.useTool(ev.Part.Tool)
		}
	case "step_finish":
		p.finish(ev.Part.Cost, ev.Part.Tokens)
		// Only the last finish counts: "tool-calls" means more work follows.
		p.res.Finished = ev.Part.Reason == "stop"
		if ev.Part.Reason != "stop" && ev.Part.Reason != "tool-calls" {
			p.res.Failure = "opencode stopped early: " + ev.Part.Reason
		}
	case "error":
		p.underWay = true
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
	p.res.Denied, p.res.OnlyRead, p.res.ByRule = map[string]agent.Access{}, map[string]bool{}, map[string]bool{}
	for _, d := range p.denied {
		p.res.ByRule[d] = true
	}
	for i, r := range p.requested {
		if len(p.requested) != len(rejected) {
			break
		}
		kind, what, _ := strings.Cut(strings.TrimSuffix(r, ")"), "(")
		switch kind {
		case "external_directory":
			p.res.Denied[rejected[i]] = folders(what)
			tool, _, _ := strings.Cut(rejected[i], "(")
			p.res.OnlyRead[rejected[i]] = slices.Contains([]string{"read", "glob", "grep", "list"}, tool)
		case "bash":
			command, ok := strings.CutPrefix(rejected[i], "bash(")
			if command = strings.TrimSuffix(command, ")"); ok && command != "" {
				p.res.Denied[rejected[i]] = agent.Access{Command: command, Mode: agent.Run, Parts: parts(what, command, len(p.requested) > len(p.rejected))}
			}
		}
	}
	p.res.Text = strings.Join(p.texts, "\n")
	p.res.CostUSD = p.cost
	p.res.Usage, p.res.UsagePartial = p.usage()
	if cause := p.causes[p.ref]; p.res.Failure != "" && cause != "" {
		p.res.Failure = explain(cause)
	}
	p.res.QuotaUsedUp = nil
	if p.blocked != "" {
		p.res.QuotaUsedUp = agent.TerminalQuota(p.blocked)
	} else if !p.res.Finished {
		p.res.QuotaUsedUp = agent.TerminalQuota(p.res.Failure)
	}
	seen := map[string]bool{}
	for name := range p.used {
		if !builtinTools[name] {
			seen[name] = true
		}
	}
	for name := range seen {
		p.res.OtherTools = append(p.res.OtherTools, name)
	}
	slices.Sort(p.res.OtherTools)
	p.res.ToolsKnown = p.res.Finished && !p.delegated
	return p.res
}

// folders separates the ones of a request, which OpenCode prints as FOLDER/*
// with commas between them. The name of a folder can also have a comma.
func folders(request string) agent.Access {
	list := strings.Split(strings.TrimSuffix(request, "/*"), "/*, ")
	for i, f := range list {
		list[i] = filepath.FromSlash(strings.TrimSuffix(f, "/") + "/")
	}
	return agent.Access{Path: list[0], Mode: agent.Write, Also: list[1:]}
}

// parts separates the simple commands of a request, which OpenCode prints with
// commas between them. A comma that is also in the command belongs to a part.
func parts(request, command string, subagent bool) []string {
	var list []string
	for _, piece := range strings.Split(request, ", ") {
		if n := len(list) - 1; n >= 0 && strings.Contains(command, list[n]+", "+piece) {
			list[n] += ", " + piece
		} else {
			list = append(list, piece)
		}
	}
	if subagent && strings.Contains(request, ", ") {
		// The request is all that is known of its command.
		list = append(list, strings.Split(request, ", ")...)
	}
	return list
}

// alternatives lists, for each built-in tool, the ones that do the same work.
// Which editing tool OpenCode offers depends on the model.
var alternatives = map[string][]string{
	"bash": nil, "read": nil, "glob": nil, "grep": nil, "webfetch": nil, "task": nil,
	"edit":        {"write", "apply_patch"},
	"write":       {"edit", "apply_patch"},
	"apply_patch": {"edit", "write"},
}

// builtinTools are the names OpenCode uses for its own tools, without the
// alternatives above being confused with tools it does not offer.
var builtinTools = map[string]bool{
	"bash": true, "read": true, "glob": true, "grep": true, "webfetch": true, "task": true,
	"edit": true, "write": true, "apply_patch": true,
	"list": true, "websearch": true, "codesearch": true, "patch": true,
	"multiedit": true, "multi_edit": true, "todowrite": true, "todoread": true,
	"skill": true, "question": true, "lsp": true, "think": true,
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
