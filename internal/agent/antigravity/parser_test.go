package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func parseSample(t *testing.T, name string) agent.Result {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p := Adapter{}.NewParser()
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			p.Line([]byte(line))
		}
	}
	p.Diagnostic([]byte("some warning\n"))
	if why := p.Blocked(); why != "" {
		t.Fatalf("blocked: %s", why)
	}
	return p.Result()
}

func tokensString(t agent.Tokens) string {
	return fmt.Sprint(t)
}

func TestSamples(t *testing.T) {
	for name, c := range map[string]struct {
		file         string
		finished     bool
		failure      string
		text         string
		denials      string
		byRule       bool
		command      string
		parts        string
		deniedPath   string
		deniedMode   string
		models       string
		tokens       string
		usagePartial bool
	}{
		"ask command": {
			"ask.jsonl", false, "", "", "run_command(git push origin main)", false,
			"git push origin main", "git push origin main", "", "", "gemini-helium-low",
			"map[cache_read:9193 cache_write:0 input:13728 output:141]", false,
		},
		"ask command, done without output": {
			"done.jsonl", false, "", "", "run_command(gh completion -s bash > ran)", false,
			"gh completion -s bash > ran", "gh completion -s bash > ran", "", "", "gemini-helium-low",
			"map[cache_read:0 cache_write:0 input:11414 output:107]", false,
		},
		"deny command": {
			"deny.jsonl", false, "", "", "run_command(touch made.txt)", false,
			"touch made.txt", "touch made.txt", "", "", "gemini-helium-low",
			"map[cache_read:0 cache_write:0 input:11401 output:63]", false,
		},
		"exact": {
			"exact.jsonl", false, "", "", "run_command(git status -s)", false,
			"git status -s", "git status -s", "", "", "gemini-helium-low",
			"map[cache_read:38221 cache_write:0 input:20450 output:361]", false,
		},
		"edit": {
			"edit.jsonl", false, "", "", "edit_file(/probe/outside2/y.txt)", false,
			"", "", "/probe/outside2/y.txt", "write", "gemini-helium-low",
			"map[cache_read:0 cache_write:0 input:11446 output:189]", false,
		},
		"outside": {
			"outside.jsonl", false, "", "", "write_file(/probe/outside/x.txt)", false,
			"", "", "/probe/outside/x.txt", "write", "gemini-helium-low",
			"map[cache_read:0 cache_write:0 input:11449 output:161]", false,
		},
		"deny rule": {
			"look.jsonl", true, "", "done\n", `run_command(ls "a b")`, true,
			`ls "a b"`, `ls "a b"`, "", "", "gemini-helium-low",
			"map[cache_read:48041 cache_write:0 input:22453 output:386]", false,
		},
		"deny rule continued": {
			"all.jsonl", true, "", "Here is what happened for each step:", "run_command(echo done; git push origin main)", true,
			"echo done; git push origin main", "echo done|git push origin main", "", "", "gemini-helium-low",
			"map[cache_read:28456 cache_write:0 input:18223 output:533]", false,
		},
		"interrupted": {
			"int.jsonl", false, "interrupted", "", "", false,
			"", "", "", "", "gemini-helium-low",
			"map[cache_read:0 cache_write:0 input:11383 output:139]", false,
		},
		"read": {
			"read.jsonl", true, "", "hello\n", "", false,
			"", "", "", "", "gemini-helium-low",
			"map[cache_read:9190 cache_write:0 input:13694 output:99]", false,
		},
		"resume": {
			"resume.jsonl", true, "", "Ran `touch made.txt`", "", false,
			"", "", "", "", "gemini-helium-low",
			"map[cache_read:9720 cache_write:0 input:13925 output:106]", false,
		},
		"continued after an approval": {
			"ask2.jsonl", false, "", "", "run_command(git push origin main)", false,
			"git push origin main", "git push origin main", "", "", "gemini-helium-low",
			"map[cache_read:9471 cache_write:0 input:2414 output:72]", false,
		},
		"rules": {
			"rx.jsonl", true, "", "The refused commands were:", "", true,
			"", "", "", "", "gemini-helium-low",
			"map[cache_read:79176 cache_write:0 input:29111 output:817]", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := parseSample(t, c.file)
			if res.Finished != c.finished {
				t.Errorf("finished: want %v, got %v", c.finished, res.Finished)
			}
			if !strings.Contains(res.Failure, c.failure) {
				t.Errorf("failure: want %q, got %q", c.failure, res.Failure)
			}
			if c.text != "" && !strings.Contains(res.Text, c.text) {
				t.Errorf("text: want %q in %q", c.text, res.Text)
			}
			if c.file == "rx.jsonl" {
				if len(res.Denials) != 6 || !res.ByRule[res.Denials[0]] {
					t.Errorf("denials: %v byRule=%v", res.Denials, res.ByRule)
				}
				for _, d := range res.Denials {
					if !res.ByRule[d] {
						t.Errorf("%s is not by rule", d)
					}
				}
			} else if c.denials == "" {
				if len(res.Denials) != 0 {
					t.Errorf("denials: %v", res.Denials)
				}
			} else if len(res.Denials) != 1 || res.Denials[0] != c.denials {
				t.Errorf("denials: want [%s], got %v", c.denials, res.Denials)
			}
			if c.file != "rx.jsonl" && c.denials != "" {
				d := res.Denials[0]
				if res.ByRule[d] != c.byRule {
					t.Errorf("byRule: want %v, got %v", c.byRule, res.ByRule[d])
				}
				access := res.Denied[d]
				if c.command != "" {
					if access.Command != c.command || strings.Join(access.Parts, "|") != c.parts || access.Mode != "run" {
						t.Errorf("access: want command %q parts %q, got %+v", c.command, c.parts, access)
					}
				} else if access.Path != c.deniedPath || string(access.Mode) != c.deniedMode {
					t.Errorf("access: want path %q mode %q, got %+v", c.deniedPath, c.deniedMode, access)
				}
			}
			if got := strings.Join(res.Models, " "); c.models != "" && got != c.models {
				t.Errorf("models: want %q, got %q", c.models, got)
			}
			if res.CostUSD != nil {
				t.Errorf("cost must be nil, got %v", *res.CostUSD)
			}
			if res.UsagePartial != c.usagePartial {
				t.Errorf("usage partial: want %v, got %v", c.usagePartial, res.UsagePartial)
			}
			if c.tokens != "" {
				if len(res.Usage) != 1 {
					t.Fatalf("usage: %+v", res.Usage)
				}
				if res.Usage[0].CostUSD != nil {
					t.Errorf("usage cost must be nil")
				}
				if got := tokensString(res.Usage[0].Tokens); got != c.tokens {
					t.Errorf("tokens: want %s, got %s", c.tokens, got)
				}
				if res.Usage[0].Model != "gemini-helium-low" {
					t.Errorf("usage model: %q", res.Usage[0].Model)
				}
				if _, ok := res.Usage[0].Tokens[agent.ReasoningTokens]; ok {
					t.Errorf("thinking must not be reasoning")
				}
				if n, ok := res.Usage[0].Tokens[agent.CacheWriteTokens]; !ok || n != 0 {
					t.Errorf("cache_write: want 0, got %d (present %v)", n, ok)
				}
			}
		})
	}
}

func TestPartialUsageFromStepUpdates(t *testing.T) {
	p := Adapter{}.NewParser()
	for _, line := range []string{
		`{"event":"init","conversation_id":"conv-1","init":{"model":"m","cwd":"/w"}}`,
		`not json`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":1,"cache_read_tokens":3}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":1,"output_tokens":2,"thinking_tokens":1,"cache_read_tokens":3}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"he"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"llo"}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"\n","usage":{"input_tokens":10,"output_tokens":20,"thinking_tokens":5,"cache_read_tokens":30}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"conv-1","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"sleep 40"}}}}`,
	} {
		p.Line([]byte(line))
	}
	res := p.Result()
	if res.Finished || res.UsagePartial != true {
		t.Errorf("finished %v partial %v", res.Finished, res.UsagePartial)
	}
	if res.Text != "hello\n" {
		t.Errorf("text: %q", res.Text)
	}
	if len(res.Usage) != 1 || tokensString(res.Usage[0].Tokens) != "map[cache_read:33 input:11 output:22]" {
		t.Errorf("usage: %+v", res.Usage)
	}
	if res.SessionID != "conv-1" {
		t.Errorf("session: %q", res.SessionID)
	}
}

func TestDeniedActionsWithoutStep(t *testing.T) {
	p := Adapter{}.NewParser()
	p.Line([]byte(`{"event":"result","result":{"status":"SUCCESS","response":"","denied_actions":[{"action":"command","display_name":"Bash"}]}}`))
	res := p.Result()
	if res.Finished || len(res.Denials) != 1 || res.Denials[0] != "Bash" {
		t.Fatalf("%+v", res)
	}
	if len(res.Denied) != 0 || len(res.ByRule) != 0 {
		t.Errorf("unexpected maps: %+v %+v", res.Denied, res.ByRule)
	}
}

func TestCacheWriteFromTotal(t *testing.T) {
	for _, c := range []struct{ name, usage, want string }{
		{"total is input plus output", `{"input_tokens":2,"output_tokens":3,"cache_read_tokens":5,"total_tokens":5}`, "map[cache_read:5 cache_write:0 input:2 output:3]"},
		{"total differs", `{"input_tokens":2,"output_tokens":3,"total_tokens":6}`, "map[input:2 output:3]"},
		{"no total", `{"input_tokens":2,"output_tokens":3}`, "map[input:2 output:3]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := Adapter{}.NewParser()
			p.Line([]byte(`{"event":"result","result":{"status":"SUCCESS","response":"ok","usage":` + c.usage + `}}`))
			res := p.Result()
			if !res.Finished || res.UsagePartial || len(res.Usage) != 1 {
				t.Fatalf("%+v", res)
			}
			if got := tokensString(res.Usage[0].Tokens); got != c.want {
				t.Errorf("tokens: want %s, got %s", c.want, got)
			}
		})
	}
}

func TestTextFallbackAndMalformedLines(t *testing.T) {
	p := Adapter{}.NewParser()
	for _, line := range []string{
		`unexpected`,
		`{"event":"init","conversation_id":"c","init":{"model":"m"}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","text_delta":"hello "}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"world\n"}}`,
		`{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"","usage":{"input_tokens":1}}}`,
	} {
		p.Line([]byte(line))
	}
	res := p.Result()
	if !res.Finished || res.Text != "hello world\n" || res.Usage == nil || len(res.Usage) != 1 || tokensString(res.Usage[0].Tokens) != "map[input:1]" {
		t.Errorf("%+v", res)
	}
}

func TestOtherTools(t *testing.T) {
	tool := func(index int, state, name, extra string) string {
		return fmt.Sprintf(`{"event":"step_update","step_update":{"step_index":%d,"state":%q,"step_type":"tool","tool_name":%q,"tool_info":{"name":%q,%s}}}`, index, state, name, name, extra)
	}
	const done = `"output":"ok"`
	const denied = `"error":{"type":"TOOL_ERROR","message":"permission check failed: Matches user-configured deny rule."}`
	for name, c := range map[string]struct {
		lines []string
		names string
	}{
		"other tool": {
			[]string{
				`{"event":"init","init":{"model":"m"}}`,
				tool(1, "ACTIVE", "read_file", `"parameters":{"Path":"x"}`),
				tool(1, "DONE", "read_file", `"parameters":{"Path":"x"},`+done),
				tool(2, "DONE", "mcp__memory__search", `"parameters":{},`+done),
				`{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`,
			}, "mcp__memory__search",
		},
		"denied tool": {
			[]string{
				tool(1, "ACTIVE", "mcp__memory__write", `"parameters":{}`),
				tool(1, "ERROR", "mcp__memory__write", `"parameters":{},`+denied),
				`{"event":"result","result":{"status":"SUCCESS","response":"ok"}}`,
			}, "",
		},
	} {
		p := Adapter{}.NewParser()
		for _, l := range c.lines {
			p.Line([]byte(l))
		}
		res := p.Result()
		if got := strings.Join(res.OtherTools, " "); got != c.names || res.ToolsKnown {
			t.Errorf("%s: want %q false, got %q %v", name, c.names, got, res.ToolsKnown)
		}
	}
}
