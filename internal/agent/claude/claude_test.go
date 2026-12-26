package claude

import (
	"github.com/HectorCortes/haro/internal/agent"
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

func TestArgsLimitPaths(t *testing.T) {
	in := agent.Invocation{Allow: []string{"Read", "Edit,Write", "Edit(*) Glob", "Edit(docs/**)", "Bash(npm test)"}, Worktree: "/data/my repo (1)/w", Checkout: "/home/ñ/[x]*,y 🚀"}
	got := strings.Join(Adapter{}.Args(in), "\n")
	want := "--allowedTools\nRead\nEdit(//data/my repo ?1?/w/**)\nGlob\nEdit(docs/**)\nBash(npm test)\n--disallowedTools\nRead(//home/?/?x???y */**)\nEdit(//home/?/?x???y */**)"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("want %s\ngot %s", want, got)
	}
}
