package claude

import (
	"strings"
	"testing"
	"time"
)

func TestReportedQuotaUsesLastUsableCompleteEvent(t *testing.T) {
	start := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	lines := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.04,"resetsAt":1798614636}}}}
{"type":"assistant","timestamp":"2026-12-30T04:10:00Z","email":"private@example.invalid"}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.15},"seven_day":{"utilization":0.1395,"resetsAt":1798614636}}}}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day":{"utilization":-1,"resetsAt":1798614636}}}}
{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day":{"utilization":0.55,"resetsAt":1798614636}}}}`
	q, ok := (Adapter{}).ReportedQuota(strings.NewReader(lines), start)
	if !ok || !q.ObtainedAt.Equal(start.Add(10*time.Minute)) || len(q.Windows) != 2 {
		t.Fatalf("unexpected quota: %+v", q)
	}
	if w := q.Windows[0]; w.UsedPercent != nil || w.Reason != "not_understood" {
		t.Fatalf("window without reset time: %+v", w)
	}
	if w := q.Windows[1]; w.Window != "weekly" || w.UsedPercent == nil || *w.UsedPercent != 14 {
		t.Fatalf("weekly window: %+v", w)
	}
	first, _, _ := strings.Cut(lines, "\n")
	q, ok = (Adapter{}).ReportedQuota(strings.NewReader(first+"\n"), start)
	if !ok || !q.ObtainedAt.Equal(start) {
		t.Fatalf("expected the attempt start as fallback: %+v", q)
	}
}
