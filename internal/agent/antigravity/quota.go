package antigravity

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
)

var quotaVersion = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

func (Adapter) AskQuota(_ context.Context, q agent.QuotaQuery) (agent.Quota, error) {
	if q.Quick {
		return agent.Quota{}, agent.NewQuotaError("slow", "Run haro quota to check Antigravity quota.")
	}
	version, err := q.Run([]string{"--version"}, nil)
	if err != nil {
		return agent.Quota{}, err
	}
	parts := quotaVersion.FindStringSubmatch(strings.TrimSpace(string(version)))
	unsupported := agent.NewQuotaError("unsupported_version", "Haro needs Antigravity CLI 1.6.5 or later to check quota.")
	if parts == nil {
		return agent.Quota{}, unsupported
	}
	var found [3]int
	for i := range found {
		found[i], err = strconv.Atoi(parts[i+1])
		if err != nil {
			return agent.Quota{}, unsupported
		}
	}
	if slices.Compare(found[:], []int{1, 6, 5}) < 0 {
		return agent.Quota{}, unsupported
	}
	data, err := q.Run([]string{"usage", "--json"}, nil)
	if err != nil {
		if strings.Contains(strings.ToLower(string(data)), "sign in to view account usage") {
			return agent.Quota{}, agent.NewQuotaError("not_signed_in", "Sign in to Antigravity CLI to read account quota.")
		}
		return agent.Quota{}, err
	}
	return readQuota(data)
}

func readQuota(data []byte) (agent.Quota, error) {
	var result struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Window    string    `json:"window"`
						Remaining *float64  `json:"remaining_fraction"`
						ResetTime time.Time `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	var q agent.Quota
	if json.Unmarshal(data, &result) == nil {
		for _, group := range result.Command.Data.Groups {
			for _, bucket := range group.Buckets {
				var used *float64
				if bucket.Remaining != nil && *bucket.Remaining >= 0 {
					p := (1 - *bucket.Remaining) * 100
					used = &p
				}
				q.Windows = append(q.Windows, agent.NewQuotaWindow(group.Name, agent.QuotaWindowName(bucket.Window), used, bucket.ResetTime))
			}
		}
	}
	if len(q.Windows) == 0 {
		return q, agent.NewQuotaError("not_understood", "Antigravity CLI did not report recognizable quota windows.")
	}
	return q, nil
}
