package opencode

import (
	"fmt"
	"strings"
	"testing"
)

// Lines recorded from OpenCode 1.18.31 and 1.19.6.
const (
	subagentRejected = `{"type":"tool_use","sessionID":"s","part":{"tool":"task","state":{"status":"error","input":{"description":"Run"},"error":"Subagent failed (task_id: x): The user rejected permission to use this specific tool call."}}}`
	bashRejected     = `{"type":"tool_use","sessionID":"s","part":{"tool":"bash","state":{"status":"error","input":{"command":"touch s.txt"},"error":"The user rejected permission to use this specific tool call."}}}`
	bashDenied       = `{"type":"tool_use","sessionID":"s","part":{"tool":"bash","state":{"status":"error","input":{"command":"rm x"},"error":"The user has specified a rule which prevents you from using this specific tool call. Here are"}}}`
	unavailable      = `{"type":"tool_use","sessionID":"s","part":{"tool":"invalid","state":{"status":"completed","input":{"tool":"TOOL","error":"Model tried to call unavailable tool 'TOOL'. Available tools: AVAILABLE."}}}}`
	diagnostic       = "\x1b[93m\x1b[1m! \x1b[0mpermission requested: bash (touch s.txt); auto-rejecting"
)

func removed(tool, available string) string {
	return strings.NewReplacer("TOOL", tool, "AVAILABLE", available).Replace(unavailable)
}

func TestDenials(t *testing.T) {
	for name, c := range map[string]struct {
		out, diagnostics []string
		want             string
	}{
		"direct":                     {[]string{bashRejected}, []string{diagnostic}, "bash(touch s.txt)"},
		"subagent stopped":           {[]string{subagentRejected}, nil, "task"},
		"subagent that carried on":   {nil, []string{diagnostic}, "bash(touch s.txt)"},
		"command of several lines":   {nil, []string{"! permission requested: bash (cat <<E", "x", "E); auto-rejecting"}, "bash(cat <<E\nx\nE)"},
		"tool removed by a rule":     {[]string{removed("bash", "glob, read")}, nil, "bash"},
		"editing removed by a rule":  {[]string{removed("write", "glob, read")}, nil, "write"},
		"other editing tool offered": {[]string{removed("write", "apply_patch, read")}, nil, ""},
		"tool that does not exist":   {[]string{removed("run_shell", "bash, read")}, nil, ""},
		"rule and rejection":         {[]string{bashDenied, bashRejected}, []string{diagnostic}, "bash(rm x) bash(touch s.txt)"},
		"unrelated text is not one":  {nil, []string{"some warning"}, ""},
	} {
		p := Adapter{}.NewParser()
		for _, l := range c.out {
			p.Line([]byte(l))
		}
		for _, l := range c.diagnostics {
			p.Diagnostic([]byte(l))
		}
		if got := strings.Join(p.Result().Denials, " "); got != c.want {
			t.Errorf("%s: want %q, got %q", name, c.want, got)
		}
	}
}

func TestUsage(t *testing.T) {
	const (
		text     = `{"type":"text","part":{"text":"x"}}`
		begin    = `{"type":"step_start","part":{}}`
		first    = `{"type":"step_finish","part":{"reason":"tool-calls","cost":0.25,"tokens":{"total":15,"input":1,"output":2,"reasoning":3,"cache":{"read":4,"write":5}}}}`
		last     = `{"type":"step_finish","part":{"reason":"stop","cost":0.5,"tokens":{"total":150,"input":10,"output":20,"reasoning":30,"cache":{"read":40,"write":50}}}}`
		empty    = `{"type":"step_finish","part":{"reason":"stop"}}`
		noTokens = `{"type":"step_finish","part":{"reason":"stop","cost":0.5,"tokens":"x"}}`
		subagent = `{"type":"tool_use","part":{"tool":"task","state":{"status":"completed"}}}`
		one      = "0.25 map[cache_read:4 cache_write:5 input:1 output:2 reasoning:3]"
		both     = "0.75 map[cache_read:44 cache_write:55 input:11 output:22 reasoning:33]"
	)
	for name, c := range map[string]struct {
		lines   []string
		want    string
		partial bool
	}{
		"turns are added":         {[]string{begin, first, begin, text, last}, both, false},
		"no turns":                {[]string{begin, text}, "unknown", true},
		"a turn under way":        {[]string{first, begin}, one, true},
		"text of another turn":    {[]string{first, text}, one, true},
		"error in another turn":   {[]string{first, `{"type":"error","error":"x"}`}, one, true},
		"a turn without figures":  {[]string{first, empty}, one, true},
		"figures never reported":  {[]string{empty}, "unknown", false},
		"tokens of another shape": {[]string{noTokens}, "0.5 map[]", false},
		"tokens lost in a turn":   {[]string{first, noTokens}, "0.75 map[cache_read:4 cache_write:5 input:1 output:2 reasoning:3]", true},
		"subagents":               {[]string{first, subagent, last}, both, true},
	} {
		p := Adapter{}.NewParser()
		for _, l := range c.lines {
			p.Line([]byte(l))
		}
		r, got := p.Result(), "unknown"
		if len(r.Usage) == 1 {
			got = fmt.Sprint(*r.CostUSD, r.Usage[0].Tokens)
		}
		if got != c.want || r.UsagePartial != c.partial || (r.CostUSD == nil) != (r.Usage == nil) {
			t.Errorf("%s: want %q %t, got %q %t", name, c.want, c.partial, got, r.UsagePartial)
		}
	}
}

func TestFailureShowsTheCause(t *testing.T) {
	const (
		generic  = `{"type":"error","sessionID":"s","error":{"name":"UnknownError","data":{"message":"Unexpected server error. Check server logs for details.","ref":"err_1"}}}`
		specific = `{"type":"error","sessionID":"s","error":{"name":"APIError","data":{"message":"Authentication Fails"}}}`
		noModel  = `timestamp=T level=ERROR run=r message=failed ref=err_1 error="ProviderModelNotFoundError: Model not found: deepseek/deepseek-flash. Did you mean: deepseek-flash?" cause="ProviderModelNotFoundError: Model not found: deepseek/deepseek-flash.\n    at <anonymous>"`
		other    = `timestamp=T level=ERROR run=r message=failed ref=err_1 error="Error: cannot read \"x\"" cause="y"`
	)
	missing := "OpenCode does not offer the model deepseek/deepseek-flash. Its provider may have no key configured, or the name may be wrong; 'opencode models' lists the available ones."
	for name, c := range map[string]struct{ line, diagnostic, want string }{
		"missing model":    {generic, noModel, missing},
		"another cause":    {generic, other, `Error: cannot read "x"`},
		"cause of another": {generic, strings.Replace(noModel, "err_1", "err_2", 1), "Unexpected server error. Check server logs for details."},
		"already clear":    {specific, noModel, "Authentication Fails"},
		"error overcome":   {`{"type":"step_finish","part":{"reason":"stop"}}`, noModel, ""},
	} {
		// The two streams are read at the same time, so any order is possible.
		for _, diagnosticFirst := range []bool{true, false} {
			p := Adapter{}.NewParser()
			if diagnosticFirst {
				p.Diagnostic([]byte(c.diagnostic))
			}
			p.Line([]byte(c.line))
			if !diagnosticFirst {
				p.Diagnostic([]byte(c.diagnostic))
			}
			if got := p.Result().Failure; got != c.want {
				t.Errorf("%s: want %q, got %q", name, c.want, got)
			}
		}
	}
}

func TestOtherTools(t *testing.T) {
	use := func(tool, state, msg string) string {
		return `{"type":"tool_use","part":{"tool":"` + tool + `","state":{"status":"` + state + `","input":{},"error":"` + msg + `"}}}`
	}
	stop := `{"type":"step_finish","part":{"reason":"stop"}}`
	for name, c := range map[string]struct {
		lines []string
		names string
		known bool
	}{
		"used, built-in and denied": {
			[]string{
				use("mcp__memory__search", "completed", ""),
				use("read", "completed", ""),
				use("mcp__memory__write", "error", ruleMessage),
				stop,
			}, "mcp__memory__search", true,
		},
		"delegated to subagents": {
			[]string{use("task", "completed", ""), stop}, "", false,
		},
		"denied task still delegates": {
			[]string{use("task", "error", ruleMessage), stop}, "", false,
		},
		"stopped before the end": {
			[]string{use("mcp__memory__search", "completed", "")}, "mcp__memory__search", false,
		},
		"only built-ins": {
			[]string{use("bash", "completed", ""), use("todowrite", "completed", ""), use("websearch", "completed", ""), use("patch", "completed", ""), stop}, "", true,
		},
	} {
		p := Adapter{}.NewParser()
		for _, l := range c.lines {
			p.Line([]byte(l))
		}
		res := p.Result()
		if got := strings.Join(res.OtherTools, " "); got != c.names || res.ToolsKnown != c.known {
			t.Errorf("%s: want %q %v, got %q %v", name, c.names, c.known, got, res.ToolsKnown)
		}
	}
}

func TestRemovedToolIgnoresOtherBuiltins(t *testing.T) {
	message := func(tool string) map[string]any {
		return map[string]any{"tool": tool, "error": "Tool " + tool + " is unavailable tool. Available tools: bash, read."}
	}
	for _, tool := range []string{"websearch", "todoread", "patch"} {
		if got := removedTool(message(tool)); got != "" {
			t.Errorf("%s was taken for a removed built-in tool: %q", tool, got)
		}
	}
	if got := removedTool(message("edit")); got != "edit" {
		t.Errorf("edit should still be reported as removed, got %q", got)
	}
}
