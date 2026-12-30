package agent

import (
	"context"
	"io"
	"math"
	"time"
)

// Quota describes the account windows a CLI can report.
type Quota struct {
	Harness    string        `json:"harness"`
	Source     string        `json:"source,omitempty"`
	ObtainedAt time.Time     `json:"obtained_at,omitzero"`
	AgeSeconds *int64        `json:"age_seconds,omitempty"`
	Windows    []QuotaWindow `json:"windows,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Message    string        `json:"message,omitempty"`
}

type QuotaWindow struct {
	Limit       string    `json:"limit,omitempty"`
	Window      string    `json:"window,omitempty"`
	UsedPercent *float64  `json:"used_percent,omitempty"`
	ResetsAt    time.Time `json:"resets_at,omitzero"`
	Reason      string    `json:"reason,omitempty"`
	Message     string    `json:"message,omitempty"`
}

// QuotaQuery lets adapters use their CLI without making an agent request.
type QuotaQuery struct {
	Run    func(args []string, talk func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error)
	Models []string // requested models, nil for a whole CLI
	Quick  bool
}

type QuotaAsker interface {
	AskQuota(context.Context, QuotaQuery) (Quota, error)
}

type QuotaReporter interface {
	ReportedQuota(io.Reader, time.Time) (Quota, bool)
}

// QuotaError carries a stable reason and a message written by Haro.
type QuotaError struct {
	Reason  string
	Message string
}

func (e *QuotaError) Error() string { return e.Message }

func NewQuotaError(reason, message string) *QuotaError {
	return &QuotaError{Reason: reason, Message: message}
}

// NewQuotaWindow validates and rounds a percentage already expressed as used.
func NewQuotaWindow(limit, window string, used *float64, reset time.Time) QuotaWindow {
	w := QuotaWindow{Limit: limit, Window: window, ResetsAt: reset.UTC()}
	if window == "" {
		w.Reason, w.Message = "not_understood", "The CLI did not name this quota window."
	} else if used == nil || math.IsNaN(*used) || *used < 0 || *used > 200 {
		w.Reason, w.Message = "not_understood", "No usable percentage was reported for this window."
	} else {
		percent := math.Round(max(0, min(*used, 100))*10) / 10
		w.UsedPercent = &percent
	}
	return w
}

// QuotaReset converts a Unix timestamp, leaving an absent reset unknown.
func QuotaReset(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	t := time.Unix(seconds, 0).UTC()
	if t.Year() > 9999 || t.Year() < 1970 {
		return time.Time{}
	}
	return t
}

func QuotaWindowName(name string) string {
	switch name {
	case "five_hour", "5h":
		return "5h"
	case "seven_day", "weekly":
		return "weekly"
	case "thirty_day", "monthly":
		return "monthly"
	default:
		return name
	}
}
