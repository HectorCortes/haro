package claude

import (
	"fmt"
	"github.com/HectorCortes/haro/internal/agent"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModels(t *testing.T) {
	p := Adapter{}.NewParser()
	// Lines recorded from Claude Code 2.1.358, shortened.
	for _, l := range []string{
		`{"type":"system","subtype":"init","model":"claude-opus-5-6","session_id":"s"}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-5-6"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"claude-haiku-5-5"},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"assistant","message":{"model":"claude-sonnet-5-6"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"<synthetic>"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":{"model":"claude-haiku-5-5"},"parent_tool_use_id":null}`,
		`{"type":"assistant","message":"unexpected"}`,
		`{"type":"result","subtype":"success","result":"ok"}`,
	} {
		p.Line([]byte(l))
	}
	r := p.Result()
	if got := strings.Join(r.Models, " "); got != "claude-sonnet-5-6 claude-haiku-5-5" || !r.Finished {
		t.Fatalf("got %q, finished %v", got, r.Finished)
	}
}

func TestUsage(t *testing.T) {
	const (
		answer = `{"type":"assistant","message":{"model":"a"},"parent_tool_use_id":null}`
		two    = `{"type":"result","subtype":"success","total_cost_usd":0.75,"modelUsage":{"b":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4,"costUSD":0.5,"contextWindow":200000},"a":{"inputTokens":5,"costUSD":0.25}}}`
	)
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"several models":          {[]string{answer, two}, "cost=0.75 partial=false a 0.25 map[input:5]; b 0.5 map[cache_read:3 cache_write:4 input:1 output:2]; "},
		"no result":               {[]string{answer}, "cost=? partial=true unknown"},
		"stopped before a result": {[]string{message("m1", "a", 5), message("m1", "a", 5), message("m2", "a", 7), message("m3", "b", 1)}, "cost=? partial=true a ? map[cache_read:4 cache_write:6 input:12]; b ? map[cache_read:2 cache_write:3 input:1]; "},
		"a result prevails":       {[]string{message("m1", "a", 5), two}, "cost=0.75 partial=false a 0.25 map[input:5]; b 0.5 map[cache_read:3 cache_write:4 input:1 output:2]; "},
		"work after the result":   {[]string{two, answer, `{"type":"result","total_cost_usd":1,"modelUsage":{"a":{"costUSD":1}}}`, answer}, "cost=1 partial=true a 1 map[]; "},
		"the last result":         {[]string{two, `{"type":"result","total_cost_usd":1}`}, "cost=1 partial=false unknown"},
		"nothing used":            {[]string{`{"type":"result","is_error":true,"total_cost_usd":0,"modelUsage":{}}`}, "cost=0 partial=false "},
		"not reported":            {[]string{`{"type":"result","result":"ok"}`}, "cost=? partial=false unknown"},
		"another shape":           {[]string{`{"type":"result","total_cost_usd":1,"modelUsage":{"a":{"inputTokens":"5"}}}`}, "cost=1 partial=false unknown"},
	} {
		p := Adapter{}.NewParser()
		for _, l := range c.lines {
			p.Line([]byte(l))
		}
		r := p.Result()
		got := fmt.Sprintf("cost=%s partial=%t ", money(r.CostUSD), r.UsagePartial)
		if r.Usage == nil {
			got += "unknown"
		}
		for _, u := range r.Usage {
			got += fmt.Sprintf("%s %s %v; ", u.Model, money(u.CostUSD), u.Tokens)
		}
		if got != c.want {
			t.Errorf("%s: want %q, got %q", name, c.want, got)
		}
	}
}

// message is an answer of the model. It is printed before it ends, so what it
// says about the output is not final.
func message(id, model string, input int) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"model":%q,"usage":{"input_tokens":%d,"output_tokens":1,"cache_read_input_tokens":2,"cache_creation_input_tokens":3}}}`, id, model, input)
}

func money(v *float64) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprint(*v)
}

func TestArgsLimitPaths(t *testing.T) {
	in := agent.Invocation{Git: []string{agent.GitAll}, Allow: []string{"Read", "Edit,Write", "Edit(*) Glob", "Edit(docs/**)", "Bash(npm test)"}, Worktree: "/data/my repo (1)/w", Checkout: "/home/ñ/[x]*,y 🚀"}
	got := strings.Join(Adapter{}.Args(in), "\n")
	want := "--allowedTools\nRead(//data/my repo ?1?/w/**)\nEdit(//data/my repo ?1?/w/**)\nGlob(//data/my repo ?1?/w/**)\nEdit(docs/**)\nBash(npm test)\nBash(git *)\n--disallowedTools\nRead(//home/ñ/?x???y 🚀/**)\nEdit(//home/ñ/?x???y 🚀/**)"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("want %s\ngot %s", want, got)
	}
}

// Claude Code 2.1.245 does not list what a rule denied.
func TestFilesDeniedByARule(t *testing.T) {
	const denied = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"%s","is_error":true,"content":"<tool_use_error>File is in a directory that is denied by your permission settings.</tool_use_error>"}]}}`
	for list, want := range map[string]int{"": 1, `{"tool_name":"Read","tool_input":{"file_path":"/c/a"}}`: 1} {
		p := Adapter{}.NewParser()
		p.Line([]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"1","name":"Read","input":{"file_path":"/c/a"}},{"type":"tool_use","id":"2","name":"Read","input":{"file_path":"/c/b"}}]}}`))
		p.Line([]byte(fmt.Sprintf(denied, "1")))
		p.Line([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"2","is_error":true,"content":"File does not exist."}]}}`))
		p.Line([]byte(`{"type":"result","subtype":"success","permission_denials":[` + list + `]}`))
		if r := p.Result(); len(r.Denials) != want || r.Denied["Read(/c/a)"].Path != "/c/a" {
			t.Errorf("%q: got %+v", list, r)
		}
	}
}

func TestDenied(t *testing.T) {
	x := filepath.ToSlash(filepath.VolumeName(t.TempDir())) + "/x/" // absolute also in Windows
	for input, want := range map[string]string{
		`"tool_name":"Read","tool_input":{"file_path":"/c/a"}`:                    "/c/a",
		`"tool_name":"NotebookEdit","tool_input":{"notebook_path":"/c/n"}`:        "/c/n",
		`"tool_name":"Glob","tool_input":{"pattern":"/c/**/*.go"}`:                "/c/",
		`"tool_name":"Glob","tool_input":{"pattern":"/c/sample.go"}`:              "/c/sample.go",
		`"tool_name":"Glob","tool_input":{"pattern":"sample.go","path":"/c/a"}`:   "/c/a",
		`"tool_name":"Glob","tool_input":{"pattern":"` + x + `*.go","path":"/c"}`: x,
		`"tool_name":"Grep","tool_input":{"pattern":"/c/"}`:                       "",
		`"tool_name":"Bash","tool_input":{"command":"/c/gradlew","path":"/c/x"}`:  "",
	} {
		p := Adapter{}.NewParser()
		p.Line([]byte(`{"type":"result","subtype":"success","permission_denials":[{` + input + `}]}`))
		r := p.Result()
		if got := r.Denied[r.Denials[0]].Path; got != want {
			t.Errorf("%s: want %q, got %q", input, want, got)
		}
	}
}

func TestAFolderNameCannotAddRules(t *testing.T) {
	in := agent.Invocation{Worktree: "/w", Allow: []string{"Read"}, Access: []agent.Access{{Path: "/x),Bash,Read(y\n\"`", Mode: agent.Read}}}
	want := "--allowedTools\nRead(//w/**)\nRead(//x??Bash?Read?y???)\nRead(//x??Bash?Read?y???/**)"
	if got := strings.Join(Adapter{}.Args(in), "\n"); !strings.HasSuffix(got, want) {
		t.Fatal(got)
	}
}

func TestScratchRules(t *testing.T) {
	for allow, want := range map[string]string{
		"":           "--allowedTools\nRead(//s)\nRead(//s/**)\nEdit(//s)\nEdit(//s/**)",
		"Read, Grep": "--allowedTools\nRead(//w/**)\nGrep(//w/**)\nRead(//s)\nRead(//s/**)\nGrep(//s)\nGrep(//s/**)\nEdit(//s)\nEdit(//s/**)",
	} {
		in := agent.Invocation{Worktree: "/w", Scratch: "/s", Allow: split([]string{allow})}
		if got := strings.Join(Adapter{}.Args(in), "\n"); !strings.HasSuffix(got, want) {
			t.Errorf("%q: got %s", allow, got)
		}
	}
	dir := t.TempDir()
	for _, name := range []string{"a[b", "a-b"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if usable, _ := (Adapter{}).Scratch(agent.Invocation{Scratch: filepath.Join(dir, "a[b")}); usable {
		t.Error("its rules would also cover the other folder")
	}
}

func TestAmbiguousFolders(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a[b", "a-b", "c[d", "e+f", "e-f"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]int{"a[b": 0, "a-b": 1, "c[d": 1, "e+f": 1, "a[b/x": 0} {
		if got := (Adapter{}).Usable([]agent.Access{{Path: filepath.Join(dir, name), Mode: agent.Read}}); len(got) != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestDeniedCommands(t *testing.T) {
	p := Adapter{}.NewParser()
	for _, l := range []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"1","name":"Bash","input":{"command":"rm x"}},{"type":"tool_use","id":"2","name":"Bash","input":{"command":"npm test"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"1","is_error":true,"content":"Permission to use Bash with command rm x has been denied."}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"2","is_error":true,"content":"Permission to use Bash has been denied because Claude Code is running in don't ask mode."}]}}`,
		`{"type":"result","subtype":"success","permission_denials":[{"tool_name":"Bash","tool_input":{"command":"rm x"}},{"tool_name":"Bash","tool_input":{"command":"npm test"}}]}`,
	} {
		p.Line([]byte(l))
	}
	r := p.Result()
	if len(r.Denials) != 2 || !r.ByRule["Bash(rm x)"] || r.ByRule["Bash(npm test)"] || r.Denied["Bash(npm test)"].Command != "npm test" {
		t.Errorf("%+v", r)
	}
}

func TestOtherTools(t *testing.T) {
	tool := func(id, name, input, parent string) string {
		return fmt.Sprintf(`{"type":"assistant","parent_tool_use_id":%s,"message":{"model":"m","content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`, parent, id, name, input)
	}
	const result = `{"type":"result","subtype":"success","result":"ok","permission_denials":[{"tool_name":"mcp__memory__write","tool_input":{"x":1}}]}`
	ruleDeniedLine := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"m4","is_error":true,"content":"denied by your permission settings"}]}}`
	for name, c := range map[string]struct {
		lines []string
		names string
		known bool
	}{
		"used and denied": {
			[]string{
				tool("m1", "mcp__memory__search", `{"q":"x"}`, "null"),
				tool("t1", "Task", `{}`, "null"),
				tool("m2", "mcp__other", `{}`, `"t1"`),
				tool("m3", "mcp__memory__write", `{"x":1}`, "null"),
				tool("m4", "mcp__bad", `{}`, "null"),
				ruleDeniedLine,
				result,
			}, "mcp__memory__search mcp__other", true,
		},
		"task without child messages": {
			[]string{tool("t1", "Task", `{}`, "null"), result}, "", false,
		},
		"stopped before result": {
			[]string{tool("m1", "mcp__memory__search", `{}`, "null")}, "mcp__memory__search", false,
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
