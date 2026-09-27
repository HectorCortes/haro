package broker

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/HectorCortes/haro/internal/ipc/jsonrpc"
	"github.com/HectorCortes/haro/internal/store"
)

type stepOutputParams struct {
	ExecutionID string `json:"execution_id"`
	StepID      string `json:"step_id"`
	Tail        int    `json:"tail,omitempty"`
	Full        bool   `json:"full,omitempty"`
	Terminal    bool   `json:"terminal,omitempty"`
}

type stepOutputResult struct {
	AttemptID string `json:"attempt_id"`
	Output    string `json:"output"`
	Lines     int    `json:"lines"`
	Bytes     int64  `json:"bytes"`
	Truncated bool   `json:"truncated"`
}

func (d *Daemon) handleStepOutput(ctx context.Context, raw json.RawMessage) (any, *jsonrpc.RPCError) {
	var params stepOutputParams
	if err := DecodeParams(raw, &params, "execution_id", "step_id"); err != nil {
		return nil, invalidParamsError(err)
	}
	if params.Full && !params.Terminal {
		return nil, invalidParamsError(&ParamError{Message: "--full requires terminal output", Field: "full"})
	}
	if params.Tail == 0 {
		params.Tail = 50
	}
	if params.Tail < 1 {
		return nil, invalidParamsError(&ParamError{Message: "invalid value", Field: "tail"})
	}
	if d.st == nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.InternalErrorCode, Message: "internal error"}
	}
	attempt, err := d.st.Attempts().CurrentByStep(ctx, params.ExecutionID, params.StepID)
	if err != nil {
		return nil, referenceRPCError(err, "step_id")
	}
	var output *store.RetainedOutput
	if params.Full {
		output, err = d.st.Output().Full(ctx, attempt.ID)
	} else {
		output, err = d.st.Output().Tail(ctx, attempt.ID, params.Tail)
	}
	if err != nil {
		if err != store.ErrNotFound {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.InternalErrorCode, Message: "internal error"}
		}
		return stepOutputResult{AttemptID: attempt.ID, Output: "", Lines: 0}, nil
	}
	return stepOutputResult{
		AttemptID: attempt.ID,
		Output:    output.Content,
		Lines:     countOutputLines(output.Content),
		Bytes:     output.Bytes,
		Truncated: output.Truncated,
	}, nil
}

func countOutputLines(output string) int {
	if output == "" {
		return 0
	}
	lines := strings.Count(output, "\n")
	if !strings.HasSuffix(output, "\n") {
		lines++
	}
	return lines
}
