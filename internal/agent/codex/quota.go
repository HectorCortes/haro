package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

func (Adapter) AskQuota(_ context.Context, q agent.QuotaQuery) (agent.Quota, error) {
	data, err := q.Run([]string{"app-server"}, quotaConversation)
	if err != nil {
		return agent.Quota{}, err
	}
	return readQuota(data)
}

func quotaConversation(r io.Reader, w io.Writer) ([]byte, error) {
	rpc := newClient(r, w)
	if _, err := rpc.initialize(); err != nil {
		return nil, err
	}
	if err := rpc.send(map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	data, err := rpc.ask(2, "account/rateLimits/read", nil)
	var refused *rpcError
	if errors.As(err, &refused) {
		var detail struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(refused.data, &detail)
		switch {
		case strings.Contains(strings.ToLower(detail.Message), "authentication required"):
			return nil, agent.NewQuotaError("not_signed_in", "Sign in to Codex CLI to read account quota.")
		case detail.Code == -32601:
			return nil, agent.NewQuotaError("unsupported_version", "This Codex CLI version does not offer account quota.")
		}
	}
	return data, err
}

type rateWindow struct {
	UsedPercent *float64 `json:"usedPercent"`
	Minutes     int      `json:"windowDurationMins"`
	ResetsAt    int64    `json:"resetsAt"`
}

type rateLimit struct {
	ID        string      `json:"limitId"`
	Name      string      `json:"limitName"`
	Primary   *rateWindow `json:"primary"`
	Secondary *rateWindow `json:"secondary"`
}

func readQuota(data []byte) (agent.Quota, error) {
	var result struct {
		Limits rateLimit            `json:"rateLimits"`
		ByID   map[string]rateLimit `json:"rateLimitsByLimitId"`
	}
	var q agent.Quota
	if json.Unmarshal(data, &result) == nil {
		if len(result.ByID) == 0 {
			q.Windows = result.Limits.windows(result.Limits.ID)
		} else {
			for _, id := range slices.Sorted(maps.Keys(result.ByID)) {
				q.Windows = append(q.Windows, result.ByID[id].windows(id)...)
			}
		}
	}
	if len(q.Windows) == 0 {
		return q, agent.NewQuotaError("not_understood", "Codex CLI did not report recognizable quota windows.")
	}
	return q, nil
}

func (l rateLimit) windows(id string) (windows []agent.QuotaWindow) {
	if l.Name != "" {
		id = l.Name
	}
	for i, w := range []*rateWindow{l.Primary, l.Secondary} {
		if w == nil {
			continue
		}
		name := []string{"primary", "secondary"}[i]
		switch w.Minutes {
		case 300:
			name = "5h"
		case 10080:
			name = "weekly"
		case 43200:
			name = "monthly"
		default:
			if w.Minutes > 0 {
				name = strconv.Itoa(w.Minutes) + "m"
			}
		}
		windows = append(windows, agent.NewQuotaWindow(id, name, w.UsedPercent, agent.QuotaReset(w.ResetsAt)))
	}
	return windows
}
