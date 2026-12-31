package antigravity

import "github.com/HectorCortes/haro/internal/agent"

func (Adapter) Versions() agent.Versions { return agent.Versions{Tested: "1.6.5"} }

func (Adapter) Examine(q agent.CLIQuery) (agent.Condition, error) {
	return q.Version()
}
