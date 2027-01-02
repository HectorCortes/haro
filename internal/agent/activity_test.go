package agent_test

import (
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/antigravity"
	"github.com/HectorCortes/haro/internal/agent/claude"
	"github.com/HectorCortes/haro/internal/agent/codex"
	"github.com/HectorCortes/haro/internal/agent/opencode"
)

func TestActivityEvents(t *testing.T) {
	type event struct {
		line              string
		diagnostic, alive bool
		tool              string
	}
	for _, tc := range []struct {
		name    string
		adapter agent.Adapter
		events  []event
	}{
		{"claude", claude.Adapter{}, []event{
			{`{"type":"system","subtype":"api_retry"}`, false, false, ""},
			{`{"type":"api_retry"}`, false, false, ""},
			{`{"type":"rate_limit_event"}`, false, false, ""},
			{`{"type":"assistant","parent_tool_use_id":"parent","message":{"content":[{"type":"tool_use","id":"one","name":"Bash"},{"type":"tool_use","id":"two","name":"Read"}]}}`, false, true, "Bash"},
			{`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"one"}]}}`, false, true, "Read"},
			{`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"two","is_error":true}]}}`, false, true, ""},
		}},
		{"codex", codex.Adapter{}, []event{
			{`{"type":"error","message":"Reconnecting... 2/5"}`, false, false, ""},
			{`{"type":"item.started","item":{"type":"command_execution","id":"item_0"}}`, false, true, "Bash"},
			{`{"type":"item.updated","item":{"type":"command_execution","id":"item_0"}}`, false, true, "Bash"},
			{`{"type":"item.completed","item":{"type":"command_execution","id":"item_0"}}`, false, true, ""},
		}},
		{"antigravity", antigravity.Adapter{}, []event{
			{`{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"hi"}}`, false, true, ""},
			{`{"event":"step_update","step_update":{"step_type":"tool","step_index":1,"state":"ACTIVE","tool_info":{"name":"run_command"}}}`, false, true, "run_command"},
			{`{"event":"step_update","step_update":{"step_type":"tool","step_index":1,"state":"ERROR"}}`, false, true, ""},
		}},
		{"opencode", opencode.Adapter{}, []event{
			{`{"type":"error","error":{"name":"APIError"}}`, false, false, ""},
			{"stream error: 503 Service Unavailable", true, false, ""},
			{"! permission requested: bash (echo hi); auto-rejecting", true, true, ""},
			{`{"type":"tool_use","part":{"tool":"bash","state":{"status":"completed"}}}`, false, true, ""},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.adapter.NewParser()
			watcher, ok := p.(agent.ActivityParser)
			if !ok {
				t.Fatal("parser does not report activity")
			}
			for _, e := range append(tc.events, event{`{"type":"new_event","event":"new_event"}`, false, true, ""}, event{"malformed", false, false, ""}) {
				if e.diagnostic {
					p.Diagnostic([]byte(e.line))
				} else {
					p.Line([]byte(e.line))
				}
				if alive, tool := watcher.Activity(); alive != e.alive || tool != e.tool {
					t.Errorf("%s: got (%v, %q), want (%v, %q)", e.line, alive, tool, e.alive, e.tool)
				}
			}
		})
	}
}
