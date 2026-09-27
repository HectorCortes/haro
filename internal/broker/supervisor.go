package broker

import (
	"context"

	"github.com/HectorCortes/haro/internal/store"
)

// executeAttempt owns the broker-side worker boundary for both headless and
// supervised attempts. Supervised readiness is established by Engine.StartStep
// before the RPC response; the worker only drives the already-admitted session.
func (d *Daemon) executeAttempt(ctx context.Context, attempt *store.Attempt) {
	if d == nil || d.engine == nil || attempt == nil {
		return
	}
	_ = d.engine.ExecuteAttempt(ctx, attempt.ID)
	if d.st == nil {
		return
	}
	checkCtx := context.WithoutCancel(ctx)
	if step, err := d.st.Steps().Get(checkCtx, attempt.ExecutionID, attempt.StepID); err == nil && step.Status != "running" {
		d.broadcastStepStatus(checkCtx, attempt.ExecutionID, attempt.StepID, "running", step.Status)
	}
}
