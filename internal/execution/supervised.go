package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
	"github.com/google/uuid"
)

const defaultSupervisedTimeout = 300 * time.Second

// SupervisedTimeouts are deliberately independent: provider inactivity and a
// pending decision are different failure domains. Heartbeat is separate from
// both watchdogs so a healthy idle session can keep its lease alive.
type SupervisedTimeouts struct {
	Inactivity time.Duration
	Decision   time.Duration
	Heartbeat  time.Duration
}

func defaultSupervisedTimeouts() SupervisedTimeouts {
	return SupervisedTimeouts{
		Inactivity: defaultSupervisedTimeout,
		Decision:   defaultSupervisedTimeout,
		Heartbeat:  30 * time.Second,
	}
}

type supervisedRun struct {
	attempt      *store.Attempt
	session      adapter.Session
	managedID    string
	leaseToken   int64
	harness      string
	instructions string
	settled      bool
}

// SupervisedCoordinator owns the one managed ACP session for each active
// attempt. It is kept beside the existing asynchronous command path so a
// supervised attempt cannot silently enter the headless fallback loop.
type SupervisedCoordinator struct {
	engine      *Engine
	mu          sync.Mutex
	runs        map[string]*supervisedRun
	timeouts    SupervisedTimeouts
	hostFactory func(attemptID string) adapter.SessionHost
}

// SetSessionHostFactory installs the broker-owned reverse permission channel.
// The coordinator keeps a fail-closed local host until a broker supplies one.
func (c *SupervisedCoordinator) SetSessionHostFactory(factory func(attemptID string) adapter.SessionHost) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.hostFactory = factory
	c.mu.Unlock()
}

// NewSupervisedCoordinator creates a coordinator for an engine. A nil engine
// is accepted for construction seams but cannot start an attempt.
func NewSupervisedCoordinator(engine *Engine) *SupervisedCoordinator {
	return &SupervisedCoordinator{
		engine:   engine,
		runs:     make(map[string]*supervisedRun),
		timeouts: defaultSupervisedTimeouts(),
	}
}

func (c *SupervisedCoordinator) SetTimeouts(timeouts SupervisedTimeouts) {
	defaults := defaultSupervisedTimeouts()
	if timeouts.Inactivity <= 0 {
		timeouts.Inactivity = defaults.Inactivity
	}
	if timeouts.Decision <= 0 {
		timeouts.Decision = defaults.Decision
	}
	if timeouts.Heartbeat <= 0 {
		timeouts.Heartbeat = defaults.Heartbeat
	}
	c.mu.Lock()
	c.timeouts = timeouts
	c.mu.Unlock()
}

func (c *SupervisedCoordinator) timeoutValues() SupervisedTimeouts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.timeouts
}

func (c *SupervisedCoordinator) Has(attemptID string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.runs[attemptID]
	return ok
}

func (c *SupervisedCoordinator) get(attemptID string) *supervisedRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs[attemptID]
}

func (c *SupervisedCoordinator) put(run *supervisedRun) {
	c.mu.Lock()
	c.runs[run.attempt.ID] = run
	c.mu.Unlock()
}

func (c *SupervisedCoordinator) remove(attemptID string) {
	c.mu.Lock()
	delete(c.runs, attemptID)
	c.mu.Unlock()
}

// Start admits and starts one supervised session, returning only after the
// provider session has a real transport identity and the durable state is
// ready. It never tries another harness after a supervised admission failure.
func (c *SupervisedCoordinator) Start(ctx context.Context, executionID, stepID string) (*store.Attempt, error) {
	if c == nil || c.engine == nil {
		return nil, errors.New("supervised coordinator is not configured")
	}
	e := c.engine
	if e.adapterMgr == nil {
		return nil, errors.New("supervised proof missing: adapter manager is not configured")
	}
	if err := e.verifyDAGHash(ctx, executionID); err != nil {
		return nil, err
	}
	step, err := e.store.Steps().Get(ctx, executionID, stepID)
	if err != nil {
		return nil, fmt.Errorf("get step: %w", err)
	}
	if step.Type != "agent" {
		return nil, fmt.Errorf("supervised mode not supported: requires an agent step")
	}
	if step.Status != "pending" {
		return nil, fmt.Errorf("step %q not pending (status=%s)", stepID, step.Status)
	}
	if err := e.checkStepInputs(ctx, executionID, step); err != nil {
		return nil, err
	}

	workflowStep, err := supervisedWorkflowStep(ctx, e.store, executionID, stepID)
	if err != nil {
		return nil, err
	}
	if len(workflowStep.Harness) == 0 {
		return nil, errors.New("supervised proof missing: no ACP harness")
	}
	harness := workflowStep.Harness[0]
	if harness != "acp-generic" {
		return nil, fmt.Errorf("supervised mode not supported: requires acp-generic; got %q", harness)
	}
	probes := e.adapterMgr.ProbeResults()
	probe, ok := probes[harness]
	if !ok || !probe.Available {
		return nil, errors.New("supervised proof missing: ACP harness unavailable")
	}
	if _, ok := e.adapterMgr.Negotiated(harness); !ok {
		return nil, errors.New("supervised proof missing: ACP harness is not initialized")
	}

	workspaceRoot := e.effectiveWorktreeRoot(ctx, executionID)
	var requires []string
	if err := json.Unmarshal([]byte(step.Requires), &requires); err != nil {
		return nil, fmt.Errorf("invalid requires: %w", err)
	}
	input := BundleInput{
		ID:           uuid.NewString(),
		Root:         workspaceRoot,
		Instructions: &BundleSource{Name: "instructions", Bytes: []byte(workflowStep.Instructions)},
	}
	for _, required := range requires {
		input.RequiredArtifacts = append(input.RequiredArtifacts, BundleSource{
			Name: required,
			Path: filepath.Join(".haro", "artifacts", filepath.FromSlash(required)),
		})
	}
	bundle, err := FreezeBundle(input)
	if err != nil {
		return nil, err
	}
	receipt := NewBundleReceipt(bundle)
	if err := VerifyBundleAdmissionAt(workspaceRoot, bundle, receipt); err != nil {
		return nil, err
	}

	claims, err := e.acquireClaims(ctx, executionID, stepID)
	if err != nil {
		return nil, err
	}
	leaseToken, err := e.store.Leases().Acquire(ctx, executionID, stepID, e.leaseHolder)
	if err != nil {
		e.releaseClaims(ctx, executionID, stepID, claims)
		return nil, err
	}
	lease, leaseErr := e.store.Leases().Get(ctx, executionID, stepID)
	if leaseErr != nil {
		_ = e.store.Leases().Release(context.WithoutCancel(ctx), executionID, stepID, e.leaseHolder, leaseToken)
		e.releaseClaims(ctx, executionID, stepID, claims)
		return nil, leaseErr
	}

	now := time.Now().UTC().Format(time.RFC3339)
	gen := &store.Generation{ID: uuid.NewString(), ExecutionID: executionID, StepID: stepID, Number: step.CurrentGeneration + 1, CreatedAt: now}
	attempt := &store.Attempt{ID: uuid.NewString(), ExecutionID: executionID, StepID: stepID, GenerationID: gen.ID, Status: "running", StartedAt: now}
	managed := &store.ManagedSession{
		ID: uuid.NewString(), AttemptID: attempt.ID, BundleID: bundle.ID, AdapterName: harness,
		State: store.ManagedSessionStarting, EndpointGeneration: int64(gen.Number),
		LeaseHolder: e.leaseHolder, FencingToken: leaseToken, LeaseAcquiredAt: lease.AcquiredAt,
		LeaseExpiresAt: lease.ExpiresAt, CreatedAt: now,
	}
	setupStore := NewFencedStore(e.store, executionID, stepID, e.leaseHolder, leaseToken)
	if err := setupStore.WithTx(ctx, func(tx store.Store) error {
		if err := tx.Bundles().Put(ctx, bundle); err != nil {
			return err
		}
		if err := tx.Bundles().Admit(ctx, receipt); err != nil {
			return err
		}
		if err := tx.Steps().UpdateStatus(ctx, executionID, stepID, "running"); err != nil {
			return err
		}
		cursor, err := tx.Events().NextTransitionCursor(ctx, executionID, stepID)
		if err != nil {
			return err
		}
		from := "pending"
		if err := tx.Events().CreateTransition(ctx, &store.StepTransitionEvent{ExecutionID: executionID, StepID: stepID, Cursor: cursor, FromStatus: &from, ToStatus: "running"}); err != nil {
			return err
		}
		if err := tx.Generations().Create(ctx, gen); err != nil {
			return err
		}
		if err := tx.Steps().UpdateGeneration(ctx, executionID, stepID, gen.Number); err != nil {
			return err
		}
		if err := tx.Attempts().Create(ctx, attempt); err != nil {
			return err
		}
		return tx.ManagedSessions().Create(ctx, managed)
	}); err != nil {
		_ = e.store.Leases().Release(context.WithoutCancel(ctx), executionID, stepID, e.leaseHolder, leaseToken)
		e.releaseClaims(context.WithoutCancel(ctx), executionID, stepID, claims)
		return nil, err
	}
	e.trackAttemptClaims(attempt.ID, executionID, stepID, claims)
	e.trackAttemptLease(attempt.ID, executionID, stepID, leaseToken)

	bundleForSession := adapter.SessionBundle{Instructions: workflowStep.Instructions, WorkspaceRoot: workspaceRoot}
	bundleForSession.Requires = make(map[string]string, len(requires))
	for _, required := range requires {
		bundleForSession.Requires[required] = required
	}
	c.mu.Lock()
	hostFactory := c.hostFactory
	c.mu.Unlock()
	var host adapter.SessionHost = &supervisedSessionHost{}
	if hostFactory != nil {
		host = hostFactory(attempt.ID)
		if host == nil {
			return nil, c.failStart(ctx, attempt, managed, "supervised permission host is unavailable")
		}
	}
	session, err := e.adapterMgr.NewSession(ctx, harness, bundleForSession, host)
	if err != nil {
		return nil, c.failStart(ctx, attempt, managed, "session start failed: "+err.Error())
	}
	provider, ok := session.(adapter.TransportProvider)
	identity, identityOK := adapter.SessionTransport{}, false
	if ok {
		identity, identityOK = provider.SessionTransport()
	}
	if !identityOK || identity.NativeSessionID == "" {
		_ = session.Cancel(context.WithoutCancel(ctx))
		return nil, c.failStart(ctx, attempt, managed, "session transport identity missing")
	}
	extra := "{}"
	if identity.Extra != nil {
		encoded, marshalErr := json.Marshal(identity.Extra)
		if marshalErr != nil {
			_ = session.Cancel(context.WithoutCancel(ctx))
			return nil, c.failStart(ctx, attempt, managed, "session transport metadata invalid")
		}
		extra = string(encoded)
	}
	if err := setupStore.ManagedSessions().SetIdentity(ctx, managed.ID, identity.NativeSessionID, identity.ProtocolVersion, extra); err != nil {
		_ = session.Cancel(context.WithoutCancel(ctx))
		return nil, c.failStart(ctx, attempt, managed, err.Error())
	}
	if err := setupStore.ManagedSessions().UpdateState(ctx, managed.ID, store.ManagedSessionReady, nil); err != nil {
		_ = session.Cancel(context.WithoutCancel(ctx))
		return nil, c.failStart(ctx, attempt, managed, err.Error())
	}
	c.put(&supervisedRun{attempt: attempt, session: session, managedID: managed.ID, leaseToken: leaseToken, harness: harness, instructions: workflowStep.Instructions})
	return attempt, nil
}

func (c *SupervisedCoordinator) failStart(ctx context.Context, attempt *store.Attempt, managed *store.ManagedSession, reason string) error {
	persistCtx := context.WithoutCancel(ctx)
	if managed != nil {
		_ = c.engine.store.ManagedSessions().UpdateState(persistCtx, managed.ID, store.ManagedSessionFailed, nil)
	}
	_ = c.engine.finishAttempt(persistCtx, attempt, "failed", &reason, nil)
	c.engine.releaseAttemptClaims(persistCtx, attempt)
	c.engine.releaseAttemptLease(persistCtx, attempt)
	return fmt.Errorf("supervised: %s", reason)
}

// Execute waits for provider events after the ready response. Every event is
// persisted through the fenced view before a caller can observe completion.
func (c *SupervisedCoordinator) Execute(ctx context.Context, attemptID string) error {
	run := c.get(attemptID)
	if run == nil {
		return fmt.Errorf("supervised attempt %q is not active", attemptID)
	}
	persistCtx := context.WithoutCancel(ctx)
	writeStore := NewFencedStore(c.engine.store, run.attempt.ExecutionID, run.attempt.StepID, c.engine.leaseHolder, run.leaseToken)
	if err := writeStore.ManagedSessions().UpdateState(persistCtx, run.managedID, store.ManagedSessionRunning, nil); err != nil {
		return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", err.Error())
	}
	events, err := run.session.Prompt(ctx, adapter.PromptInput{Text: run.instructions})
	if err != nil {
		return c.settle(ctx, run, store.ManagedSessionFailed, "failed", err.Error())
	}
	timeouts := c.timeoutValues()
	inactivity := time.NewTimer(timeouts.Inactivity)
	defer inactivity.Stop()
	decision := time.NewTimer(timeouts.Decision)
	if !decision.Stop() {
		<-decision.C
	}
	heartbeat := time.NewTicker(timeouts.Heartbeat)
	defer heartbeat.Stop()
	awaitingDecision := false
	for {
		select {
		case <-ctx.Done():
			return c.Cancel(context.WithoutCancel(ctx), attemptID)
		case <-inactivity.C:
			_ = run.session.Cancel(persistCtx)
			return c.settle(ctx, run, store.ManagedSessionFailed, "failed", "supervised inactivity timeout")
		case <-decision.C:
			_ = run.session.Cancel(persistCtx)
			return c.settle(ctx, run, store.ManagedSessionFailed, "failed", "supervised decision timeout")
		case <-heartbeat.C:
			now := time.Now().UTC().Format(time.RFC3339)
			if err := writeStore.Leases().Renew(persistCtx, run.attempt.ExecutionID, run.attempt.StepID, c.engine.leaseHolder, run.leaseToken); err != nil {
				return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", "supervised lease heartbeat lost")
			}
			if err := writeStore.ManagedSessions().Heartbeat(persistCtx, run.managedID, c.engine.leaseHolder, run.leaseToken, now); err != nil {
				return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", "supervised session heartbeat lost")
			}
		case event, ok := <-events:
			if !ok {
				return c.settle(ctx, run, store.ManagedSessionFailed, "failed", "supervised session ended without a terminal event")
			}
			if err := c.persistEvent(persistCtx, writeStore, run.attempt.ID, event); err != nil {
				return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", err.Error())
			}
			if !inactivity.Stop() {
				select {
				case <-inactivity.C:
				default:
				}
			}
			inactivity.Reset(timeouts.Inactivity)
			switch event.Type {
			case "permission_requested", "awaiting_interaction":
				awaitingDecision = true
				if !decision.Stop() {
					select {
					case <-decision.C:
					default:
					}
				}
				decision.Reset(timeouts.Decision)
				_ = writeStore.ManagedSessions().UpdateState(persistCtx, run.managedID, store.ManagedSessionAwaitingInteraction, nil)
			case "output_delta":
				if awaitingDecision {
					awaitingDecision = false
					if !decision.Stop() {
						select {
						case <-decision.C:
						default:
						}
					}
				}
				_ = writeStore.ManagedSessions().UpdateState(persistCtx, run.managedID, store.ManagedSessionRunning, nil)
			case "completed":
				return c.settle(ctx, run, store.ManagedSessionCompleted, "completed", "")
			case "failed":
				return c.settle(ctx, run, store.ManagedSessionFailed, "failed", string(event.Payload))
			default:
				return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", "unsupported supervised session event")
			}
		}
	}
}

func (c *SupervisedCoordinator) persistEvent(ctx context.Context, s store.Store, attemptID string, event adapter.SessionEvent) error {
	return s.WithTx(ctx, func(tx store.Store) error {
		cursor, err := tx.Events().NextAttemptCursor(ctx, attemptID)
		if err != nil {
			return err
		}
		payload := VisibleEvidence(string(event.Payload))
		if event.Type == "output_delta" {
			if err := tx.Output().Append(ctx, attemptID, payload); err != nil {
				return err
			}
		}
		return tx.Events().CreateAttemptEvent(ctx, &store.AttemptEvent{AttemptID: attemptID, Cursor: cursor, EventType: event.Type, Payload: &payload})
	})
}

func (c *SupervisedCoordinator) settle(ctx context.Context, run *supervisedRun, managedState, attemptState, reason string) error {
	c.mu.Lock()
	if run.settled {
		c.mu.Unlock()
		return nil
	}
	run.settled = true
	c.mu.Unlock()
	persistCtx := context.WithoutCancel(ctx)
	writeStore := NewFencedStore(c.engine.store, run.attempt.ExecutionID, run.attempt.StepID, c.engine.leaseHolder, run.leaseToken)
	_ = writeStore.ManagedSessions().UpdateState(persistCtx, run.managedID, managedState, nil)
	var digest *string
	if reason != "" {
		sum := sha256.Sum256([]byte(reason))
		value := hex.EncodeToString(sum[:])
		digest = &value
	}
	var finishErr error
	if attemptState == "cancelled" {
		finishErr = c.engine.finishAttempt(persistCtx, run.attempt, "cancelled", stringPtr(reason), digest)
	} else {
		finishErr = c.engine.finishAttempt(persistCtx, run.attempt, attemptState, stringPtrIfNonEmpty(reason), digest)
	}
	c.remove(run.attempt.ID)
	c.engine.releaseAttemptClaims(persistCtx, run.attempt)
	c.engine.releaseAttemptLease(persistCtx, run.attempt)
	return finishErr
}

func stringPtrIfNonEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// Cancel routes cancellation to the active provider session before settling
// durable state. A failed provider cancel is represented as orphaned.
func (c *SupervisedCoordinator) Cancel(ctx context.Context, attemptID string) error {
	run := c.get(attemptID)
	if run == nil {
		return nil
	}
	persistCtx := context.WithoutCancel(ctx)
	writeStore := NewFencedStore(c.engine.store, run.attempt.ExecutionID, run.attempt.StepID, c.engine.leaseHolder, run.leaseToken)
	if err := writeStore.ManagedSessions().UpdateState(persistCtx, run.managedID, store.ManagedSessionCancelling, nil); err != nil {
		return err
	}
	if err := run.session.Cancel(ctx); err != nil {
		return c.settle(ctx, run, store.ManagedSessionOrphaned, "failed", "supervised cancellation uncertain: "+err.Error())
	}
	return c.settle(ctx, run, store.ManagedSessionCancelled, "cancelled", "cancelled")
}

type supervisedSessionHost struct{}

func (*supervisedSessionHost) RequestPermission(context.Context, adapter.PermissionRequest) (adapter.PermissionDecision, error) {
	return adapter.PermissionDecision{}, errors.New("supervised permission handling is unavailable")
}

func supervisedWorkflowStep(ctx context.Context, s store.Store, executionID, stepID string) (*workflow.Step, error) {
	execution, err := s.Executions().Get(ctx, executionID)
	if err != nil {
		return nil, err
	}
	if execution.WorkflowSource == "" {
		return nil, errors.New("supervised proof missing: workflow source is unavailable")
	}
	file, err := os.Open(execution.WorkflowSource)
	if err != nil {
		return nil, fmt.Errorf("open workflow: %w", err)
	}
	defer func() { _ = file.Close() }()
	wf, err := workflow.Parse(file)
	if err != nil {
		return nil, err
	}
	for i := range wf.Steps {
		if wf.Steps[i].ID == stepID {
			return &wf.Steps[i], nil
		}
	}
	return nil, fmt.Errorf("step %q not found in workflow", stepID)
}
