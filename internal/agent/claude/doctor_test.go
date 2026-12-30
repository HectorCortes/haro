package claude

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestExamineAuth(t *testing.T) {
	for _, tc := range []struct {
		version, output string
		err             error
		wantAuth        bool
		known, signedIn bool
	}{
		{version: "2.1.316"},
		{version: "2.1.317", output: `{"loggedIn":true,"email":"private@example.invalid"}`, wantAuth: true, known: true, signedIn: true},
		{version: "2.1.358", output: `{"loggedIn":false}`, wantAuth: true, known: true},
		{version: "2.1.358", output: "{\"loggedIn\":false}\na warning", wantAuth: true, known: true},
		{version: "2.1.358", output: `{"email":"private@example.invalid"}`, wantAuth: true},
		{version: "2.1.358", err: context.DeadlineExceeded, wantAuth: true},
	} {
		called := false
		run := func(env map[string]string, args []string, _ func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte(tc.version + " (Claude Code)"), nil
			}
			called = true
			if !slices.Equal(args, []string{"auth", "status", "--json"}) || env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" {
				t.Fatalf("unexpected auth query: %v %v", env, args)
			}
			return []byte(tc.output), tc.err
		}
		got, err := (Adapter{}).Examine(agent.CLIQuery{Run: run})
		if err != nil || got.Version != tc.version || called != tc.wantAuth || (got.SignedIn != nil) != tc.known ||
			got.SignedIn != nil && *got.SignedIn != tc.signedIn || (got.Unusable != "") != (tc.known && !tc.signedIn) {
			t.Errorf("%+v: got %+v, auth called %t, err %v", tc, got, called, err)
		}
	}
}
