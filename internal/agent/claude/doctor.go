package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"

	"github.com/HectorCortes/haro/internal/agent"
)

func (Adapter) Versions() agent.Versions { return agent.Versions{Tested: "2.1.358"} }

const authMinimum = "2.1.317"

func (Adapter) Examine(q agent.CLIQuery) (agent.Condition, error) {
	c, err := q.Version()
	if err != nil || !agent.VersionAtLeast(c.Version, authMinimum) {
		return c, err
	}
	out, err := q.Run(map[string]string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}, []string{"auth", "status", "--json"}, nil)
	var exit *exec.ExitError
	if err == nil || errors.As(err, &exit) && exit.ExitCode() == 1 {
		var status struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		// After a failure, what it wrote to its error output follows the answer.
		if json.NewDecoder(bytes.NewReader(out)).Decode(&status) == nil {
			c.SignedIn = status.LoggedIn
		}
	}
	if c.SignedIn != nil && !*c.SignedIn {
		c.Unusable, c.Do = "signed out", "Sign in to Claude Code."
	}
	return c, nil
}
