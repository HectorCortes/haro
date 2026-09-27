package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestCLIStepOutputUsesBrokerAndTail(t *testing.T) {
	previous := brokerCall
	t.Cleanup(func() { brokerCall = previous })
	var gotMethod string
	var gotParams map[string]any
	brokerCall = func(_ context.Context, _ string, method string, params any) (json.RawMessage, error) {
		gotMethod = method
		encoded, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &gotParams); err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(`{"attempt_id":"attempt-1","output":"line-2\nline-3\n","lines":2}`), nil
	}

	var out bytes.Buffer
	if code := Execute(context.Background(), []string{"step", "output", "exec-1", "one", "--tail", "2", "--json"}, t.TempDir(), &out, &bytes.Buffer{}); code != 0 {
		t.Fatalf("step output exit=%d output=%q", code, out.String())
	}
	if gotMethod != "step.output" || gotParams["execution_id"] != "exec-1" || gotParams["step_id"] != "one" || gotParams["tail"] != float64(2) {
		t.Fatalf("method=%q params=%v", gotMethod, gotParams)
	}
	var payload map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil || payload["output"] != "line-2\nline-3\n" {
		t.Fatalf("output=%q payload=%v err=%v", out.String(), payload, err)
	}
}
