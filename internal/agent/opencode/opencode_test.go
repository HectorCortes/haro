package opencode

import (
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
		"command of several lines":   {nil, []string{"! permission requested: bash (cat <<E", "x", "E); auto-rejecting"}, "bash(cat <<E)"},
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
