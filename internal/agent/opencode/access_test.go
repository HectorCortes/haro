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
