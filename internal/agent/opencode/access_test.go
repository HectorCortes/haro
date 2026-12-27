package opencode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

const goesOn = `"experimental":{"continue_loop_on_deny":true},`

func TestAccessKeepsTheOrderOfTheRules(t *testing.T) {
	const added = `"external_directory":{"/x":"allow","/x/**":"allow"}}}`
	for config, want := range map[string]string{
		"":                            `{` + goesOn + `"permission":{` + added,
		"null":                        `{` + goesOn + `"permission":{` + added,
		`{"permission":"deny","a":1}`: `{"a":1,` + goesOn + `"permission":{"*":"deny",` + added,
		`{"permission":{"edit":{"src/**":"allow","**/secret*":"deny"},"external_directory":"ask"}}`: `{` + goesOn + `"permission":{"edit":{"src/**":"allow","**/secret*":"deny"},"external_directory":{"*":"ask","/x":"allow","/x/**":"allow"}}}`,
		`{"a":1} // comment`: "",
	} {
		got := Adapter{}.Env(agent.Invocation{Access: []agent.Access{{Path: "/x", Mode: agent.Write}}, Env: map[string]string{configVariable: config}})
		if want == "" && got == nil {
			continue
		}
		if len(got) != 1 || got[0] != configVariable+"="+want {
			t.Errorf("%s:\nwant %s\ngot  %s", config, want, got)
		}
	}
}

func TestScratchFolder(t *testing.T) {
	const approved, own = `"external_directory":{"/x":"allow","/x/**":"allow"}`, `"external_directory":{"/s":"allow","/s/**":"allow"}`
	const helpers = `,"general":{"permission":{` + own + `}},"explore":{"permission":{` + own + `}}`
	for config, want := range map[string]string{
		"": `{` + goesOn + `"permission":{` + approved + `},"agent":{"build":{"permission":{` + own + `}}` + helpers + `}}`,
		`{"agent":{"plan":{"a":1},"build":{"b":2,"permission":{"edit":"deny","external_directory":{"/s/**":"deny","*":"deny"}}}}}`: `{` + goesOn + `"permission":{` + approved + `},"agent":{"plan":{"a":1},"build":{"b":2,"permission":{"edit":"deny","external_directory":{"*":"deny","/s":"allow","/s/**":"allow"}}}` + helpers + `}}`,
		`{"a":1} // comment`: "",
	} {
		in := agent.Invocation{Access: []agent.Access{{Path: "/x", Mode: agent.Write}}, Scratch: "/s", Env: map[string]string{configVariable: config}}
		usable, note := Adapter{}.Scratch(in)
		if usable != (want != "") || note != "" {
			t.Errorf("%s: usable %v, note %q", config, usable, note)
		}
		if got := (Adapter{}).Env(in); want != "" && (len(got) != 1 || got[0] != configVariable+"="+want) {
			t.Errorf("%s:\nwant %s\ngot  %s", config, want, got)
		}
	}
	// Without approvals, the rules of the project are not touched.
	in := agent.Invocation{Agent: "mine", Scratch: "/s", Env: map[string]string{configVariable: `{"permission":{"external_directory":"allow"}}`}}
	if got, want := (Adapter{}).Env(in)[0], configVariable+`={"permission":{"external_directory":"allow"},`+goesOn+`"agent":{"mine":{"permission":{`+own+`}}`+helpers+`}}`; got != want {
		t.Errorf("want %s\ngot  %s", want, got)
	}
	if usable, _ := (Adapter{}).Scratch(agent.Invocation{Scratch: "/s*", Env: map[string]string{configVariable: ""}}); usable {
		t.Error("a wildcard would allow other folders")
	}
}

func TestApprovedCommands(t *testing.T) {
	const config = `{"experimental":{"continue_loop_on_deny":false},"agent":{"build":{"permission":{"bash":"ask"}}}}`
	in := agent.Invocation{Env: map[string]string{configVariable: config}, Commands: []agent.Access{
		{Command: "ls *.go | cat", Mode: agent.Run, Parts: []string{"ls *.go", "cat"}}, {Command: `~/x "a?"`, Mode: agent.Run, Parts: []string{`~/x "a?"`}}}}
	const rules = `"b?sh":{"ls ?.go":"allow","cat":"allow","?/x \"a?\"":"allow"}}}`
	want := configVariable + `={"experimental":{"continue_loop_on_deny":false},"agent":{"build":{"permission":{"bash":"ask",` + rules +
		`,"general":{"permission":{` + rules + `,"explore":{"permission":{` + rules + `}}`
	if got := (Adapter{}).Env(in); len(got) != 1 || got[0] != want {
		t.Errorf("want %s\ngot  %s", want, got)
	}
}

func TestPartsOfACommand(t *testing.T) {
	for _, c := range []struct {
		request, command string
		subagent         bool
		want             string
	}{
		{`touch a, echo "x, y", cat`, `touch a && echo "x, y" > b; ls | cat`, false, `touch a|echo "x, y"|cat`},
		{"echo a, b", "echo a, b", false, "echo a, b"},
		{"touch a, touch b", "touch a, touch b", true, "touch a, touch b|touch a|touch b"},
	} {
		if got := strings.Join(parts(c.request, c.command, c.subagent), "|"); got != c.want {
			t.Errorf("%s: want %s, got %s", c.request, c.want, got)
		}
	}
}

func TestAnyCommand(t *testing.T) {
	rules := func(list string) []byte {
		return []byte(`{"permission":[{"permission":"*","action":"allow","pattern":"*"},` + list + `{"permission":"edit","action":"deny","pattern":"*"}]}`)
	}
	for list, want := range map[string]string{
		"": `{"*":"allow","git push *":"ask"}`,
		`{"permission":"bash","pattern":"*","action":"ask"},{"permission":"bash","pattern":"rm -rf *","action":"ask"},{"permission":"bash","pattern":"ssh *","action":"deny"},{"permission":"bash","pattern":"ssh -V","action":"allow"},`: `{"*":"allow","rm -rf *":"ask","ssh *":"ask","ssh -V":"allow","git push *":"ask"}`,
		`{"permission":"bash","pattern":"ls *","action":"deny"},{"permission":"bash","pattern":"*","action":"deny"},`:                                                                                                                     `{}`,
		`{"permission":"bash","pattern":"*","action":"deny"},{"permission":"bash","pattern":"git *","action":"allow"},`:                                                                                                                   `{"git push *":"ask"}`,
	} {
		in := agent.Invocation{AnyCommand: true, Forbid: []string{"git push *"}, Rules: rules(list)}
		if err := (Adapter{}).CheckRules(in); err != nil {
			t.Fatal(err)
		}
		if got, _ := commandRules(in); string(got.json()) != want {
			t.Errorf("%s:\nwant %s\ngot  %s", list, want, got.json())
		}
	}
	if err := (Adapter{}).CheckRules(agent.Invocation{AnyCommand: true, Rules: []byte("x")}); err == nil {
		t.Error("rules that cannot be read were accepted")
	}
	in := agent.Invocation{AnyCommand: true, Rules: rules(""), Env: map[string]string{configVariable: ""}, Commands: []agent.Access{{Command: "git push", Mode: agent.Run, Parts: []string{"git push"}}}}
	if got := (Adapter{}).Env(in)[0]; !strings.Contains(got, `"build":{"permission":{"b?sh":{"*":"allow","git push":"allow"}}}`) || !strings.Contains(got, `"permission":{"b?sh":{"*":"allow"}},"agent"`) {
		t.Error(got)
	}
}

// TestSharedRules checks that other agents do not get what the project denies
// and only the main one is allowed.
func TestSharedRules(t *testing.T) {
	for list, want := range map[string]string{
		`{"permission":"bash","pattern":"*","action":"deny"},{"permission":"bash","pattern":"*","action":"allow"}`:                                                            `{"git push *":"ask"}`,
		`{"permission":"bash","pattern":"ssh *","action":"deny"},{"permission":"bash","pattern":"ssh *","action":"allow"},{"permission":"bash","pattern":"x","action":"ask"}`: `{"*":"allow","x":"ask","ssh *":"ask","git push *":"ask"}`,
	} {
		_, got := commandRules(agent.Invocation{AnyCommand: true, Forbid: []string{"git push *"}, Rules: []byte(`{"permission":[` + list + `]}`)})
		if string(got.json()) != want {
			t.Errorf("%s:\nwant %s\ngot  %s", list, want, got.json())
		}
	}
	// Without a scratch folder nor approvals, the subagents have nothing to add.
	in := agent.Invocation{Forbid: []string{"git push *"}, Env: map[string]string{configVariable: ""}}
	if _, value, _ := strings.Cut((Adapter{}).Env(in)[0], "="); !json.Valid([]byte(value)) {
		t.Error(value)
	}
}
