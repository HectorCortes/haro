package opencode

import (
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestAccessKeepsTheOrderOfTheRules(t *testing.T) {
	const added = `"external_directory":{"/x":"allow","/x/**":"allow"}}}`
	for config, want := range map[string]string{
		"":                            `{"permission":{` + added,
		"null":                        `{"permission":{` + added,
		`{"permission":"deny","a":1}`: `{"a":1,"permission":{"*":"deny",` + added,
		`{"permission":{"edit":{"src/**":"allow","**/secret*":"deny"},"external_directory":"ask"}}`: `{"permission":{"edit":{"src/**":"allow","**/secret*":"deny"},"external_directory":{"*":"ask","/x":"allow","/x/**":"allow"}}}`,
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
		"": `{"permission":{` + approved + `},"agent":{"build":{"permission":{` + own + `}}` + helpers + `}}`,
		`{"agent":{"plan":{"a":1},"build":{"b":2,"permission":{"edit":"deny","external_directory":{"/s/**":"deny","*":"deny"}}}}}`: `{"permission":{` + approved + `},"agent":{"plan":{"a":1},"build":{"b":2,"permission":{"edit":"deny","external_directory":{"*":"deny","/s":"allow","/s/**":"allow"}}}` + helpers + `}}`,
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
	if got, want := (Adapter{}).Env(in)[0], configVariable+`={"permission":{"external_directory":"allow"},"agent":{"mine":{"permission":{`+own+`}}`+helpers+`}}`; got != want {
		t.Errorf("want %s\ngot  %s", want, got)
	}
	if usable, _ := (Adapter{}).Scratch(agent.Invocation{Scratch: "/s*", Env: map[string]string{configVariable: ""}}); usable {
		t.Error("a wildcard would allow other folders")
	}
}
