package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
)

type rateLimitInfo struct {
	Status   string `json:"status"`
	Type     string `json:"rateLimitType"`
	ResetsAt int64  `json:"resetsAt"`
	Windows  map[string]struct {
		Utilization *float64 `json:"utilization"`
		ResetsAt    int64    `json:"resetsAt"`
	} `json:"unifiedWindows"`
}

func (info rateLimitInfo) rejectedReset() time.Time {
	if info.Status != "rejected" {
		return time.Time{}
	}
	if window, ok := info.Windows[info.Type]; ok && info.Type != "" {
		if reset := agent.QuotaReset(window.ResetsAt); !reset.IsZero() {
			return reset
		}
	}
	return agent.QuotaReset(info.ResetsAt)
}

// ReportedQuota reads complete stream-json events. Rate limit events have
// no timestamp, so use the last reported time or the start of the attempt.
func (Adapter) ReportedQuota(output io.Reader, started time.Time) (latest agent.Quota, found bool) {
	lines := bufio.NewScanner(output)
	lines.Buffer(nil, 20<<20)
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF {
			return 0, nil, bufio.ErrFinalToken
		}
		return 0, nil, nil
	})
	at := started
	for lines.Scan() {
		var event struct {
			Type      string        `json:"type"`
			Timestamp time.Time     `json:"timestamp"`
			Info      rateLimitInfo `json:"rate_limit_info"`
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		if event.Type != "rate_limit_event" {
			if !event.Timestamp.IsZero() {
				at = event.Timestamp.UTC()
			}
			continue
		}
		q := agent.Quota{ObtainedAt: at}
		usable := false
		for _, name := range []string{"five_hour", "seven_day"} {
			report, ok := event.Info.Windows[name]
			if !ok {
				continue
			}
			var used *float64
			if report.Utilization != nil {
				percent := *report.Utilization * 100
				used = &percent
			}
			w := agent.NewQuotaWindow("", agent.QuotaWindowName(name), used, agent.QuotaReset(report.ResetsAt))
			if w.ResetsAt.IsZero() {
				w.UsedPercent, w.Reason, w.Message = nil, "not_understood", "Claude Code did not report a usable reset time."
			}
			usable = usable || w.UsedPercent != nil
			q.Windows = append(q.Windows, w)
		}
		if usable {
			latest, found = q, true
		}
	}
	return latest, found
}
