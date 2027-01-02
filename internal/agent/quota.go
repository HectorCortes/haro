package agent

import (
	"context"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// QuotaUsedUp is evidence from the CLI's terminal failure. A relative reset
// is converted using the end of this attempt before it is recorded.
type QuotaUsedUp struct {
	ResetsAt   time.Time     `json:"resets_at,omitzero"`
	ResetAfter time.Duration `json:"-"`
}

type QuotaResetter interface {
	ResetFrom(model, failure string) func([]QuotaWindow) time.Time
}

var quotaWords = regexp.MustCompile(`\b(?:usage limit|quota (?:exceeded|exhausted|reached)|exceeded your (?:current )?quota|insufficient quota)\b`)
var unrelatedLimit = regexp.MustCompile(`\b(?:disk quota|per[ -](?:minute|second))\b`)
var billing = regexp.MustCompile(`(?i)\bbilling\b`)
var resetsIn = regexp.MustCompile(`(?i)\bresets in\b`)
var durationText = regexp.MustCompile(`(?i)^[ \t]+(?:([0-9]+)d)?[ \t]*(?:([0-9]+)h)?[ \t]*(?:([0-9]+)m)?[ \t]*(?:([0-9]+)s)?(?:[.)][.,;!?)]*(?:[ \t\r\n]|$)|$)`)

// QuotaBillingError identifies messages that direct the user to billing.
func QuotaBillingError(message string) bool {
	return billing.MatchString(message)
}

// TerminalQuota recognizes account quota errors in terminal OpenCode and
// Antigravity messages. A duration includes one unit for CLI rounding.
func TerminalQuota(message string) *QuotaUsedUp {
	lower := strings.ToLower(message)
	if !quotaWords.MatchString(lower) || unrelatedLimit.MatchString(lower) || QuotaBillingError(message) {
		return nil
	}
	q := &QuotaUsedUp{}
	if at := resetsIn.FindStringIndex(message); at != nil {
		q.ResetAfter = roundedResetDelay(strings.TrimRight(message[at[1]:], " \t\r\n"))
	}
	return q
}

func roundedResetDelay(text string) time.Duration {
	// The space in the pattern separates the phrase from the duration. The
	// caller preserves that separator so that "resets in3h" cannot match.
	m := durationText.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	var total, smallest time.Duration
	for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
		if m[i+1] == "" {
			continue
		}
		n, err := strconv.ParseInt(m[i+1], 10, 64)
		if err != nil || n > int64((math.MaxInt64-total)/unit) {
			return 0
		}
		total += time.Duration(n) * unit
		smallest = unit
	}
	if total > math.MaxInt64-smallest {
		return 0
	}
	return total + smallest
}

// ExhaustedReset returns the common reset of all exhausted limits, after
// accounting for every exhausted window within a limit.
func ExhaustedReset(windows []QuotaWindow, now time.Time) time.Time {
	limits := map[string]time.Time{}
	for _, w := range windows {
		if w.UsedPercent == nil || *w.UsedPercent < 100 {
			continue
		}
		if w.ResetsAt.IsZero() {
			return time.Time{}
		}
		if w.ResetsAt.After(limits[w.Limit]) {
			limits[w.Limit] = w.ResetsAt
		}
	}
	var reset time.Time
	for _, at := range limits {
		if !at.After(now) || !reset.IsZero() && !at.Equal(reset) {
			return time.Time{}
		}
		reset = at
	}
	return reset
}

// Quota describes the account windows a CLI can report.
type Quota struct {
	Harness    string        `json:"harness"`
	Account    string        `json:"account,omitempty"`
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
