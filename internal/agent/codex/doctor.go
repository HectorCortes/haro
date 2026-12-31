package codex

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"

	"github.com/HectorCortes/haro/internal/agent"
)

// 0.180.0 is the first version with hooks that block a tool on failure.
func (Adapter) Versions() agent.Versions {
	return agent.Versions{Minimum: "0.180.0", Tested: "0.180.0"}
}

func (Adapter) Examine(q agent.CLIQuery) (agent.Condition, error) {
	c, err := q.Version()
	if err != nil || c.Version == "" {
		return c, err
	}
	if err := checkVersion("codex-cli/" + c.Version); err != nil {
		c.Unusable, c.Do = err.Error(), "Update Codex CLI."
		return c, nil
	}
	_, err = q.Run(nil, []string{"login", "status"}, nil)
	if err == nil {
		in := true
		c.SignedIn = &in
		return c, nil
	}
	var exit *exec.ExitError
	_, projectKey := q.Env["CODEX_API_KEY"]
	_, envKey := os.LookupEnv("CODEX_API_KEY")
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || projectKey || envKey {
		return c, nil
	}
	data, err := q.Run(nil, []string{"app-server"}, accountConversation)
	var status struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err == nil && json.Unmarshal(data, &status) == nil && string(status.Account) == "null" && status.RequiresOpenAIAuth {
		in := false
		c.SignedIn = &in
		c.Unusable, c.Do = "signed out", "Sign in to Codex CLI."
	}
	return c, nil
}

func accountConversation(r io.Reader, w io.Writer) ([]byte, error) {
	rpc := newClient(r, w)
	if _, err := rpc.initialize(); err != nil {
		return nil, err
	}
	if err := rpc.send(map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	return rpc.ask(2, "account/read", map[string]bool{"refreshToken": false})
}
