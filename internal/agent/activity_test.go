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
			{`{"type":"item.started","item":{"type":"todo_list","id":"plan"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"reasoning","id":"thought"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"agent_message","id":"message"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"error","id":"error"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"command_execution","id":"item_0"}}`, false, true, "Bash"},
			{`{"type":"item.updated","item":{"type":"command_execution","id":"item_0"}}`, false, true, "Bash"},
			{`{"type":"item.completed","item":{"type":"command_execution","id":"item_0"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"file_change","id":"edit"}}`, false, true, "apply_patch"},
			{`{"type":"item.completed","item":{"type":"file_change","id":"edit"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"mcp_tool_call","id":"mcp","tool":"lookup"}}`, false, true, "lookup"},
			{`{"type":"item.completed","item":{"type":"mcp_tool_call","id":"mcp"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"collab_tool_call","id":"collab","tool":"spawn_agent"}}`, false, true, "spawn_agent"},
			{`{"type":"item.completed","item":{"type":"collab_tool_call","id":"collab"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"web_search","id":"search"}}`, false, true, "web_search"},
			{`{"type":"item.completed","item":{"type":"web_search","id":"search"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"tool_call","id":"tool"}}`, false, true, "tool_call"},
			{`{"type":"item.completed","item":{"type":"tool_call","id":"tool"}}`, false, true, ""},
			{`{"type":"item.started","item":{"type":"future_item","id":"future"}}`, false, true, "future_item"},
			{`{"type":"item.completed","item":{"type":"future_item","id":"future"}}`, false, true, ""},
			{`{"type":"item.completed","item":{"type":"todo_list","id":"plan"}}`, false, true, ""},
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
