package opencode

import "testing"

func TestReadQuotaNormalizesGoWindows(t *testing.T) {
	data := []byte(`{"usage":{"rolling":{"status":"ok","percent":30,"resetsAt":"2027-01-02T00:00:00Z"},"monthly":{"status":"ok","percent":-1}},"email":"private@example.invalid"}`)
	q, err := readQuota(data)
	if err != nil || len(q.Windows) != 2 {
		t.Fatalf("unexpected quota: %+v, %v", q, err)
	}
	if w := q.Windows[0]; w.Window != "rolling" || w.UsedPercent == nil || *w.UsedPercent != 30 || w.ResetsAt.IsZero() {
		t.Fatalf("rolling window: %+v", w)
	}
	if w := q.Windows[1]; w.Window != "monthly" || w.UsedPercent != nil || w.Reason != "not_understood" {
		t.Fatalf("monthly window: %+v", w)
	}
}
