package codex

import (
	"bytes"
	"os"
	"reflect"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func parse(t *testing.T, file string, notes ...string) *parser {
	t.Helper()
	data, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	p := &parser{}
	for _, n := range notes {
		p.Note([]byte(n))
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		p.Line(line)
	}
	return p
}

const (
	passedCommand = `{"event":"PreToolUse","tool":"Bash","model":"gpt-5.6-luna","decision":"pass","command":"echo a"}`
	passedPatch   = `{"event":"PreToolUse","tool":"apply_patch","model":"gpt-5.6-luna","decision":"pass"}`
)

func TestParserRun(t *testing.T) {
	p := parse(t, "run.jsonl", passedCommand, passedPatch)
	res := p.Result()
	want := agent.Tokens{agent.InputTokens: 1200, agent.CacheReadTokens: 800, agent.CacheWriteTokens: 0, agent.OutputTokens: 200}
	if !res.Finished || res.Text != "Done." || res.SessionID != "0199-abc" || res.Failure != "" || p.Blocked() != "" {
		t.Fatalf("%+v, %q", res, p.Blocked())
	}
	if len(res.Usage) != 1 || res.Usage[0].Model != "gpt-5.6-luna" || !reflect.DeepEqual(res.Usage[0].Tokens, want) || !res.SessionUsage || res.UsagePartial {
		t.Fatalf("usage %+v", res.Usage)
	}
	if !res.ToolsKnown || len(res.OtherTools) != 0 || res.CostUSD != nil {
		t.Fatalf("%+v", res)
	}
}

// What ran without the hook letting it stops Codex.
func TestParserProof(t *testing.T) {
	for _, notes := range [][]string{nil, {passedCommand}, {passedPatch},
		{`{"event":"PreToolUse","tool":"Bash","decision":"deny","command":"echo a"}`, passedPatch}} {
		if parse(t, "run.jsonl", notes...).Blocked() == "" {
			t.Errorf("%v: not stopped", notes)
		}
	}
}

func TestParserFailure(t *testing.T) {
	res := parse(t, "failed.jsonl").Result()
	if res.Finished || res.Usage != nil || res.ToolsKnown ||
		res.Failure != "Your access token could not be refreshed. Please log out and sign in again." {
		t.Fatalf("%+v", res)
	}
}

func TestParserRefusals(t *testing.T) {
	p := &parser{}
	for _, n := range []string{
		`{"event":"PreToolUse","tool":"Bash","decision":"deny","command":"git push"}`,
		`{"event":"PermissionRequest","tool":"Bash","decision":"deny","command":"git push"}`,
		`{"event":"PreToolUse","tool":"Bash","decision":"deny","command":"cat /o/f","access":[{"path":"/o/f","access":"read"}]}`,
		`{"event":"PreToolUse","tool":"apply_patch","decision":"deny","access":[{"path":"/o/g","access":"write"}]}`,
		"not json",
	} {
		p.Note([]byte(n))
	}
	for _, line := range []string{
		`2026-12-29 ERROR codex_core::tools::router: error=Command blocked by PreToolUse hook: Haro: no`,
		`2026-12-29 ERROR codex_core::tools::router: error=Command blocked by PreToolUse hook: theirs`,
		`2026-12-29 ERROR codex_core::tools::router: error=exec_command failed: CreateProcess { message: "Rejected(\"not now\")" }`,
		`2026-12-29 ERROR codex_core::tools::router: error=exec_command failed: CreateProcess { message: "Rejected(\"Haro: no\")" }`,
		"model_reasoning_effort is deprecated",
	} {
		p.Diagnostic([]byte(line))
	}
	res := p.Result()
	want := []string{"Bash(git push)", "read(/o/f)", "apply_patch(/o/g)", "hook(theirs)", "hook(not now)"}
	if !reflect.DeepEqual(res.Denials, want) {
		t.Fatalf("%q", res.Denials)
	}
	if res.Denied["Bash(git push)"].Command != "git push" || res.Denied["read(/o/f)"].Mode != agent.Read ||
		res.Denied["apply_patch(/o/g)"].Mode != agent.Write || !res.ByRule["hook(theirs)"] {
		t.Fatalf("%+v %+v", res.Denied, res.ByRule)
	}
}

// A version that does not say what it wrote to the cache leaves the usage as a minimum.
func TestParserUnknownCacheWrite(t *testing.T) {
	p := &parser{}
	p.Line([]byte(`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":1}}`))
	if res := p.Result(); !res.UsagePartial || res.Usage[0].Tokens[agent.InputTokens] != 6 {
		t.Fatalf("%+v", res)
	}
}
