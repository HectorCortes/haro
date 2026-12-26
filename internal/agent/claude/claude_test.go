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
		if r := p.Result(); len(r.Denials) != want || r.DeniedFiles["Read(/c/a)"].Path != "/c/a" {
			t.Errorf("%q: got %+v", list, r)
		}
	}
}

func TestDeniedFiles(t *testing.T) {
	for input, want := range map[string]string{
		`"tool_name":"Read","tool_input":{"file_path":"/c/a"}`:                   "/c/a",
		`"tool_name":"NotebookEdit","tool_input":{"notebook_path":"/c/n"}`:       "/c/n",
		`"tool_name":"Glob","tool_input":{"pattern":"/c/**/*.go"}`:               "/c/",
		`"tool_name":"Glob","tool_input":{"pattern":"/x/*.go","path":"/c"}`:      "/x/",
		`"tool_name":"Grep","tool_input":{"pattern":"/c/"}`:                      "",
		`"tool_name":"Bash","tool_input":{"command":"/c/gradlew","path":"/c/x"}`: "",
	} {
		p := Adapter{}.NewParser()
		p.Line([]byte(`{"type":"result","subtype":"success","permission_denials":[{` + input + `}]}`))
		r := p.Result()
		if got := r.DeniedFiles[r.Denials[0]].Path; got != want {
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
