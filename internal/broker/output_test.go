package broker

import (
	"context"
	"testing"
)

func TestStepOutputHandlerIsRegistered(t *testing.T) {
	d, _, executionID, _ := newInteractionDaemon(t)
	result, rpcErr := d.rpc.Dispatcher().Dispatch(context.Background(), "step.output", mustJSON(t, map[string]any{
		"execution_id": executionID,
		"step_id":      "one",
		"tail":         10,
	}))
	if rpcErr != nil {
		t.Fatalf("step.output error=%+v", rpcErr)
	}
	if result == nil {
		t.Fatal("step.output returned nil result")
	}
}

func TestStepOutputReturnsBoundedPathFreeTail(t *testing.T) {
	d, s, executionID, attemptID := newInteractionDaemon(t)
	if err := s.Output().Append(context.Background(), attemptID, "token=secret\nline-2\nline-3\n"); err != nil {
		t.Fatal(err)
	}
	result, rpcErr := d.handleStepOutput(context.Background(), mustJSON(t, map[string]any{
		"execution_id": executionID,
		"step_id":      "one",
		"tail":         2,
	}))
	if rpcErr != nil {
		t.Fatalf("step.output error=%+v", rpcErr)
	}
	output := result.(stepOutputResult)
	if output.Output != "line-2\nline-3\n" || output.Lines != 2 || output.Bytes != int64(len(output.Output)) {
		t.Fatalf("output=%+v", output)
	}
	if output.Output == "token=secret" {
		t.Fatal("tail returned output outside requested line range")
	}
	_, rpcErr = d.handleStepOutput(context.Background(), mustJSON(t, map[string]any{
		"execution_id": executionID,
		"step_id":      "one",
		"full":         true,
	}))
	if rpcErr == nil {
		t.Fatal("full output without terminal proof was accepted")
	}
}
