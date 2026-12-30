package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
)

const quotaURL = "https://opencode.ai/inference/go/v1/usage"
const quotaKey = "HARO_KEY_OPENCODE_GO"

func (Adapter) AskQuota(ctx context.Context, q agent.QuotaQuery) (agent.Quota, error) {
	if q.Models != nil && !slices.ContainsFunc(q.Models, func(model string) bool {
		return model == "" || strings.HasPrefix(model, "opencode-go/") // without a model, OpenCode chooses it
	}) {
		return agent.Quota{}, agent.NewQuotaError("other_provider", "Haro can only read quota for the OpenCode Go provider.")
	}
	key := os.Getenv(quotaKey)
	if key == "" {
		return agent.Quota{}, agent.NewQuotaError("no_key", "Set "+quotaKey+" in the environment that starts Haro or its driving agent. That agent can read it.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, quotaURL, nil)
	if err != nil {
		return agent.Quota{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return agent.Quota{}, err
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return agent.Quota{}, agent.NewQuotaError("key_rejected", "OpenCode Go rejected the supplied key.")
	case http.StatusForbidden:
		return agent.Quota{}, agent.NewQuotaError("no_plan", "The supplied key has no OpenCode Go plan.")
	default:
		return agent.Quota{}, agent.NewQuotaError("failed", "OpenCode Go could not report account quota.")
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return agent.Quota{}, err
	}
	if len(data) == limit {
		return agent.Quota{}, agent.NewQuotaError("not_understood", "OpenCode Go returned a quota response at the size limit.")
	}
	return readQuota(data)
}

func readQuota(data []byte) (agent.Quota, error) {
	var result struct {
		Usage map[string]struct {
			Percent  *float64  `json:"percent"`
			ResetsAt time.Time `json:"resetsAt"`
		} `json:"usage"`
	}
	var q agent.Quota
	if json.Unmarshal(data, &result) == nil {
		for _, name := range []string{"rolling", "weekly", "monthly"} {
			if w, ok := result.Usage[name]; ok {
				q.Windows = append(q.Windows, agent.NewQuotaWindow("", name, w.Percent, w.ResetsAt))
			}
		}
	}
	if len(q.Windows) == 0 {
		return q, agent.NewQuotaError("not_understood", "OpenCode Go did not report recognizable quota windows.")
	}
	return q, nil
}
