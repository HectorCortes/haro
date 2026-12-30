package antigravity

import "github.com/HectorCortes/haro/internal/agent"

func (Adapter) Examine(q agent.CLIQuery) (agent.Condition, error) {
	return q.Version()
}
