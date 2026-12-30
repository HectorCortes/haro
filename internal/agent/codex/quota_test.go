package codex

import "testing"

func TestReadQuotaWithoutLimitsByID(t *testing.T) {
	data := []byte(`{"rateLimits":{"limitName":"Codex","primary":{"usedPercent":0,"windowDurationMins":300,"resetsAt":1798614636},"secondary":{"usedPercent":null,"windowDurationMins":10080}},"accountId":"private","email":"private@example.invalid"}`)
	q, err := readQuota(data)
	if err != nil || len(q.Windows) != 2 {
		t.Fatalf("unexpected quota: %+v, %v", q, err)
	}
	if w := q.Windows[0]; w.Window != "5h" || w.Limit != "Codex" || w.UsedPercent == nil || *w.UsedPercent != 0 || w.ResetsAt.Unix() != 1798614636 {
		t.Fatalf("primary window: %+v", w)
	}
	if w := q.Windows[1]; w.Window != "weekly" || w.UsedPercent != nil || w.Reason != "not_understood" {
		t.Fatalf("secondary window: %+v", w)
	}
}
