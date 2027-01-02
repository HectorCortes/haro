package claude

import "github.com/HectorCortes/haro/internal/agent"

func (Adapter) Versions() agent.Versions { return agent.Versions{Tested: "2.1.358"} }

const authMinimum = "2.1.317"

func (Adapter) Examine(q agent.CLIQuery) (agent.Condition, error) {
	c, err := q.Version()
	if err != nil || !agent.VersionAtLeast(c.Version, authMinimum) {
		return c, err
	}
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if err := readAuthStatus(q, &status); err == nil {
		c.SignedIn = status.LoggedIn
	}
	if c.SignedIn != nil && !*c.SignedIn {
		c.Unusable, c.Do = "signed out", "Sign in to Claude Code."
	}
	return c, nil
}
