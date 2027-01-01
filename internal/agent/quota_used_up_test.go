package agent

import (
	"testing"
	"time"
)

func TestQuotaTerminalDuration(t *testing.T) {
	for _, tc := range []struct {
		message string
		quota   bool
		delay   time.Duration
	}{
		{"Individual quota reached. Resets in 150h34m3s.", true, 150*time.Hour + 34*time.Minute + 4*time.Second},
		{"Usage limit reached (5-hour, resets in 3h 29m). Use balance.", true, 3*time.Hour + 30*time.Minute},
		{"Quota exhausted. Resets in 1d 2h", true, 27 * time.Hour},
		{"Quota exhausted. Resets in 0s", true, time.Second},
		{"Quota exhausted. Resets in 3 days", true, 0},
		{"Quota exhausted. Resets in 3h 29ms", true, 0},
		{"Quota exhausted. Resets in 3h 29m later", true, 0},
		{"Quota exhausted. Resets in 3.5h", true, 0},
		{"Quota exhausted. Resets in 999999999999999999999999d", true, 0},
		{"Disk quota exceeded", false, 0},
		{"Usage limit reached per second", false, 0},
		{"Insufficient Balance", false, 0},
	} {
		t.Run(tc.message, func(t *testing.T) {
			q := TerminalQuota(tc.message)
			if (q != nil) != tc.quota || q != nil && q.ResetAfter != tc.delay {
				t.Fatalf("got %+v, want quota=%t, delay=%s", q, tc.quota, tc.delay)
			}
		})
	}
}
