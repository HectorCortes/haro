package codex

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestExamineCodexVersionAndLogin(t *testing.T) {
	for _, version := range []string{"0.173.0", "0.180.0"} {
		asked := false
		run := func(_ map[string]string, args []string, _ func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
			switch {
			case slices.Equal(args, []string{"--version"}):
				return []byte("codex-cli " + version), nil
			case slices.Equal(args, []string{"login", "status"}):
				asked = true
				return []byte("Logged in: private@example.invalid"), nil
			default:
				t.Fatalf("unexpected CLI query %v", args)
				return nil, nil
			}
		}
		c, err := (Adapter{}).Examine(agent.CLIQuery{Run: run})
		wantLogin := version == "0.180.0"
		if err != nil || c.Version != version || asked != wantLogin ||
			(c.Unusable == "") != wantLogin || (c.SignedIn != nil && *c.SignedIn) != wantLogin {
			t.Errorf("%s: got %+v, login asked %t, err %v", version, c, asked, err)
		}
	}
}

func TestAccountConversationDoesNotRefresh(t *testing.T) {
	replies := strings.NewReader("{\"id\":1,\"result\":{\"userAgent\":\"codex-cli/0.180.0\"}}\n" +
		"{\"id\":2,\"result\":{\"account\":null,\"requiresOpenaiAuth\":true}}\n")
	var requests bytes.Buffer
	out, err := accountConversation(replies, &requests)
	if err != nil || string(out) != `{"account":null,"requiresOpenaiAuth":true}` ||
		!strings.Contains(requests.String(), `"method":"account/read","params":{"refreshToken":false}`) {
		t.Fatalf("account conversation: %s, %v; requests %s", out, err, &requests)
	}
}
