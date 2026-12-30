package antigravity

import "testing"

func TestReadQuotaValidatesRemainingFraction(t *testing.T) {
	data := []byte(`{"command":{"data":{"email":"private@example.invalid","groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.551,"reset_time":"2027-01-04T02:33:40Z"},{"window":"monthly","remaining_fraction":null},{"window":"custom","remaining_fraction":-0.01}]}]}}}`)
	q, err := readQuota(data)
	if err != nil || len(q.Windows) != 3 {
		t.Fatalf("unexpected quota: %+v, %v", q, err)
	}
	if w := q.Windows[0]; w.Window != "weekly" || w.Limit != "Gemini Models" || w.UsedPercent == nil || *w.UsedPercent != 44.9 {
		t.Fatalf("weekly window: %+v", w)
	}
	for _, w := range q.Windows[1:] {
		if w.UsedPercent != nil || w.Reason != "not_understood" {
			t.Fatalf("invalid percentage: %+v", w)
		}
	}
}
