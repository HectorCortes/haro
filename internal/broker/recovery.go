package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/store"
)

var (
	ErrRecoveryNotConfigured    = errors.New("recovery service is not configured")
	ErrRecoveryIdentityMismatch = errors.New("recovery identity mismatch")
	ErrRecoveryUnsafe           = errors.New("recovery proof is unsafe")
)

const (
	RecoveryActionInspectEvidence = "inspect_evidence"
	RecoveryActionResumeWithProof = "resume_with_proof"
	RecoveryActionReopenStep      = "reopen_step"
)

// RecoveryAction is a human-directed action. Recovery never performs one of
// these actions implicitly after a broker restart.
type RecoveryAction struct {
	Action               string `json:"action"`
	Description          string `json:"description"`
	RequiresConfirmation bool   `json:"requires_confirmation"`
}

// RecoveryGuide is the bounded, provider-neutral recovery projection for one
// managed session. Evidence remains in the event and output repositories.
type RecoveryGuide struct {
	ManagedSessionID string           `json:"managed_session_id"`
	AttemptID        string           `json:"attempt_id"`
	ExecutionID      string           `json:"execution_id"`
	StepID           string           `json:"step_id"`
	State            string           `json:"state"`
	Status           string           `json:"status"`
	Reason           string           `json:"reason"`
	EvidenceCursor   int              `json:"evidence_cursor"`
	ResumeEligible   bool             `json:"resume_eligible"`
	NextActions      []RecoveryAction `json:"next_actions"`
}

// SessionIdentity is the identity negotiated and persisted for a managed
// session. Every field is checked before a provider resume is attempted.
type SessionIdentity struct {
	ManagedSessionID     string `json:"managed_session_id"`
	AttemptID            string `json:"attempt_id"`
	BundleID             string `json:"bundle_id"`
	BundleManifestSHA256 string `json:"bundle_manifest_sha256"`
	AdapterName          string `json:"adapter_name"`
	NativeSessionID      string `json:"native_session_id"`
	ProtocolVersion      int    `json:"protocol_version"`
	TransportExtra       string `json:"transport_extra"`
	EndpointGeneration   int64  `json:"endpoint_generation"`
	FencingToken         int64  `json:"fencing_token"`
}

// ResumeProof is supplied by the adapter boundary only after capability
// negotiation proves that loading a prior session is idempotent.
type ResumeProof struct {
	Session    adapter.Session
	Identity   SessionIdentity
	Negotiated bool
	Idempotent bool
}

type RecoveryResult struct {
	ManagedSession *store.ManagedSession
	Lease          *store.Lease
	Session        adapter.Session
}

// RecoveryService fences stale managed sessions and exposes the explicit
// resume seam used by a broker after restart.
type RecoveryService struct {
	store  store.Store
	holder string
}

func NewRecoveryService(s store.Store, holder string) *RecoveryService {
	return &RecoveryService{store: s, holder: holder}
}

// RecoverSupervisedSessions is the daemon startup hook. It is intentionally
// separate from headless attempt recovery: only managed ACP sessions carry a
// provider transport that can become orphaned across broker death.
func (d *Daemon) RecoverSupervisedSessions(ctx context.Context) ([]RecoveryGuide, error) {
	if d == nil {
		return nil, ErrRecoveryNotConfigured
	}
	return NewRecoveryService(d.st, d.ownerID).Recover(ctx)
}

// RecoveryGuide returns the human-facing recovery projection for a managed
// session owned by this daemon's store.
func (d *Daemon) RecoveryGuide(ctx context.Context, managedID string) (RecoveryGuide, error) {
	if d == nil {
		return RecoveryGuide{}, ErrRecoveryNotConfigured
	}
	return NewRecoveryService(d.st, d.ownerID).Guide(ctx, managedID)
}

var recoverableManagedSessionStates = []string{
	store.ManagedSessionStarting,
	store.ManagedSessionReady,
	store.ManagedSessionRunning,
	store.ManagedSessionAwaitingInteraction,
	store.ManagedSessionCancelling,
}

// Recover fences every non-terminal managed session left by a dead broker.
// It deliberately does not create a replacement supervisor or replay a
// prompt. The returned guides require a human-selected recovery action.
func (r *RecoveryService) Recover(ctx context.Context) ([]RecoveryGuide, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	var sessions []*store.ManagedSession
	for _, state := range recoverableManagedSessionStates {
		items, err := r.store.ManagedSessions().ListByState(ctx, state)
		if err != nil {
			return nil, fmt.Errorf("list managed sessions in %s: %w", state, err)
		}
		sessions = append(sessions, items...)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	guides := make([]RecoveryGuide, 0, len(sessions))
	for _, session := range sessions {
		guide, err := r.fence(ctx, session.ID, "broker restart fenced the previous owner")
		if err != nil {
			return nil, err
		}
		guides = append(guides, guide)
	}
	return guides, nil
}

// Guide returns the current bounded recovery projection without changing
// state. It is safe to call repeatedly while a human reviews the evidence.
func (r *RecoveryService) Guide(ctx context.Context, managedID string) (RecoveryGuide, error) {
	if err := r.validate(); err != nil {
		return RecoveryGuide{}, err
	}
	if managedID == "" {
		return RecoveryGuide{}, fmt.Errorf("managed session id is required")
	}
	session, err := r.store.ManagedSessions().Get(ctx, managedID)
	if err != nil {
		return RecoveryGuide{}, err
	}
	attempt, err := r.store.Attempts().Get(ctx, session.AttemptID)
	if err != nil {
		return RecoveryGuide{}, err
	}
	nextCursor, err := r.store.Events().NextAttemptCursor(ctx, session.AttemptID)
	if err != nil {
		return RecoveryGuide{}, err
	}
	guide := recoveryGuide(session, attempt, nextCursor)
	if nextCursor > 0 {
		events, eventErr := r.store.Events().ListAttemptEvents(ctx, session.AttemptID, nextCursor-1, 1)
		if eventErr == nil && len(events) == 1 && events[0].EventType == "recovery_guidance" && events[0].Payload != nil {
			var payload struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal([]byte(*events[0].Payload), &payload) == nil && payload.Reason != "" {
				guide.Reason = payload.Reason
			}
		}
	}
	return guide, nil
}

// Resume reconnects only an orphaned session for which the adapter boundary
// proves negotiated, idempotent loading and returns the exact persisted
// transport identity. The old lease is never reused; acquiring a new one
// fences every stale writer before the resumed session is made ready.
func (r *RecoveryService) Resume(ctx context.Context, managedID string, expected SessionIdentity, proof ResumeProof) (*RecoveryResult, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	session, err := r.store.ManagedSessions().Get(ctx, managedID)
	if err != nil {
		return nil, err
	}
	if session.State != store.ManagedSessionOrphaned {
		return nil, fmt.Errorf("%w: session state is %s", ErrRecoveryUnsafe, session.State)
	}
	if session.LeaseHolder != r.holder {
		return nil, r.rejectResume(ctx, managedID, ErrRecoveryUnsafe)
	}
	identity, err := r.identity(ctx, session)
	if err != nil {
		return nil, err
	}
	if !sameSessionIdentity(identity, expected) || !sameSessionIdentity(identity, proof.Identity) {
		return nil, r.rejectResume(ctx, managedID, ErrRecoveryIdentityMismatch)
	}
	if !proof.Negotiated || !proof.Idempotent || proof.Session == nil {
		return nil, r.rejectResume(ctx, managedID, ErrRecoveryUnsafe)
	}
	if provider, ok := proof.Session.(adapter.TransportProvider); !ok {
		return nil, r.rejectResume(ctx, managedID, ErrRecoveryUnsafe)
	} else {
		transport, transportOK := provider.SessionTransport()
		if !transportOK || !sameTransport(identity, transport) {
			return nil, r.rejectResume(ctx, managedID, ErrRecoveryIdentityMismatch)
		}
	}

	attempt, err := r.store.Attempts().Get(ctx, session.AttemptID)
	if err != nil {
		return nil, err
	}
	token, err := r.store.Leases().Acquire(ctx, attempt.ExecutionID, attempt.StepID, r.holder)
	if err != nil {
		return nil, r.rejectResume(ctx, managedID, fmt.Errorf("%w: replacement lease: %v", ErrRecoveryUnsafe, err))
	}
	lease, err := r.store.Leases().Get(ctx, attempt.ExecutionID, attempt.StepID)
	if err != nil {
		_ = r.store.Leases().Release(context.WithoutCancel(ctx), attempt.ExecutionID, attempt.StepID, r.holder, token)
		return nil, r.rejectResume(ctx, managedID, fmt.Errorf("%w: replacement lease identity: %v", ErrRecoveryUnsafe, err))
	}
	if err := proof.Session.LoadPrevious(ctx, session.NativeSessionID); err != nil {
		_ = r.store.Leases().Release(context.WithoutCancel(ctx), attempt.ExecutionID, attempt.StepID, r.holder, token)
		return nil, r.rejectResume(ctx, managedID, fmt.Errorf("%w: load previous session: %v", ErrRecoveryUnsafe, err))
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if err := r.store.WithTx(ctx, func(tx store.Store) error {
		if err := tx.ManagedSessions().SetLease(ctx, managedID, r.holder, token, lease.AcquiredAt, lease.ExpiresAt); err != nil {
			return err
		}
		if err := tx.ManagedSessions().UpdateState(ctx, managedID, store.ManagedSessionReady, nil); err != nil {
			return err
		}
		cursor, err := tx.Events().NextAttemptCursor(ctx, session.AttemptID)
		if err != nil {
			return err
		}
		payload := fmt.Sprintf(`{"managed_session_id":%q,"reason":%q,"heartbeat_at":%q}`, managedID, "negotiated session resumed", now)
		return tx.Events().CreateAttemptEvent(ctx, &store.AttemptEvent{AttemptID: session.AttemptID, Cursor: cursor, EventType: "recovery_guidance", Payload: &payload})
	}); err != nil {
		_ = r.store.Leases().Release(context.WithoutCancel(ctx), attempt.ExecutionID, attempt.StepID, r.holder, token)
		return nil, r.rejectResume(ctx, managedID, fmt.Errorf("%w: persist resumed identity: %v", ErrRecoveryUnsafe, err))
	}
	updated, err := r.store.ManagedSessions().Get(ctx, managedID)
	if err != nil {
		return nil, err
	}
	return &RecoveryResult{ManagedSession: updated, Lease: lease, Session: proof.Session}, nil
}

func (r *RecoveryService) validate() error {
	if r == nil || r.store == nil || r.holder == "" {
		return ErrRecoveryNotConfigured
	}
	return nil
}

func (r *RecoveryService) fence(ctx context.Context, managedID, reason string) (RecoveryGuide, error) {
	session, err := r.store.ManagedSessions().Get(ctx, managedID)
	if err != nil {
		return RecoveryGuide{}, err
	}
	if !isRecoverableManagedSessionState(session.State) {
		return r.Guide(ctx, managedID)
	}
	attempt, err := r.store.Attempts().Get(ctx, session.AttemptID)
	if err != nil {
		return RecoveryGuide{}, err
	}
	lease, leaseErr := r.store.Leases().Get(ctx, attempt.ExecutionID, attempt.StepID)
	if leaseErr != nil && !errors.Is(leaseErr, store.ErrNotFound) {
		return RecoveryGuide{}, leaseErr
	}
	if leaseErr == nil && lease.Holder == session.LeaseHolder && lease.FencingToken == session.FencingToken {
		if err := r.store.Leases().Release(ctx, attempt.ExecutionID, attempt.StepID, lease.Holder, lease.FencingToken); err != nil && !errors.Is(err, store.ErrNotFound) {
			return RecoveryGuide{}, err
		}
	}
	newToken, err := r.store.Leases().Acquire(ctx, attempt.ExecutionID, attempt.StepID, r.holder)
	acquiredByUs := err == nil
	if err != nil {
		// A different recovery owner already fenced this session. Do not touch
		// that lease; marking the session orphaned remains fail-closed.
		if !errors.Is(err, store.ErrLeaseConflict) {
			return RecoveryGuide{}, err
		}
	}
	newLease, leaseGetErr := r.store.Leases().Get(ctx, attempt.ExecutionID, attempt.StepID)
	if leaseGetErr != nil && !errors.Is(leaseGetErr, store.ErrNotFound) {
		return RecoveryGuide{}, leaseGetErr
	}
	if newLease == nil {
		return RecoveryGuide{}, fmt.Errorf("recovery lease is unavailable")
	}
	if newToken == 0 {
		newToken = newLease.FencingToken
	}
	if err := r.store.WithTx(ctx, func(tx store.Store) error {
		if err := tx.ManagedSessions().SetLease(ctx, managedID, newLease.Holder, newToken, newLease.AcquiredAt, newLease.ExpiresAt); err != nil {
			return err
		}
		if err := tx.ManagedSessions().UpdateState(ctx, managedID, store.ManagedSessionOrphaned, nil); err != nil {
			return err
		}
		cursor, err := tx.Events().NextAttemptCursor(ctx, attempt.ID)
		if err != nil {
			return err
		}
		payload, err := recoveryGuidancePayload(managedID, reason)
		if err != nil {
			return err
		}
		return tx.Events().CreateAttemptEvent(ctx, &store.AttemptEvent{AttemptID: attempt.ID, Cursor: cursor, EventType: "recovery_guidance", Payload: &payload})
	}); err != nil {
		if acquiredByUs {
			_ = r.store.Leases().Release(context.WithoutCancel(ctx), attempt.ExecutionID, attempt.StepID, newLease.Holder, newToken)
		}
		return RecoveryGuide{}, err
	}
	return r.Guide(ctx, managedID)
}

func (r *RecoveryService) rejectResume(ctx context.Context, managedID string, reason error) error {
	if eventErr := r.recordGuidance(ctx, managedID, reason.Error()); eventErr != nil {
		return fmt.Errorf("%w: record guidance: %v", reason, eventErr)
	}
	return reason
}

func (r *RecoveryService) recordGuidance(ctx context.Context, managedID, reason string) error {
	return r.store.WithTx(ctx, func(tx store.Store) error {
		session, err := tx.ManagedSessions().Get(ctx, managedID)
		if err != nil {
			return err
		}
		cursor, err := tx.Events().NextAttemptCursor(ctx, session.AttemptID)
		if err != nil {
			return err
		}
		payload, err := recoveryGuidancePayload(managedID, reason)
		if err != nil {
			return err
		}
		return tx.Events().CreateAttemptEvent(ctx, &store.AttemptEvent{AttemptID: session.AttemptID, Cursor: cursor, EventType: "recovery_guidance", Payload: &payload})
	})
}

func (r *RecoveryService) identity(ctx context.Context, session *store.ManagedSession) (SessionIdentity, error) {
	bundle, err := r.store.Bundles().Get(ctx, session.BundleID)
	if err != nil {
		return SessionIdentity{}, err
	}
	return SessionIdentity{
		ManagedSessionID: session.ID, AttemptID: session.AttemptID, BundleID: session.BundleID,
		BundleManifestSHA256: bundle.ManifestSHA256, AdapterName: session.AdapterName,
		NativeSessionID: session.NativeSessionID, ProtocolVersion: session.ProtocolVersion,
		TransportExtra: session.TransportExtra, EndpointGeneration: session.EndpointGeneration,
		FencingToken: session.FencingToken,
	}, nil
}

func sameSessionIdentity(a, b SessionIdentity) bool {
	a.TransportExtra = canonicalTransportExtra(a.TransportExtra)
	b.TransportExtra = canonicalTransportExtra(b.TransportExtra)
	return a == b
}

func sameTransport(identity SessionIdentity, transport adapter.SessionTransport) bool {
	extra, err := json.Marshal(transport.Extra)
	if err != nil {
		return false
	}
	return identity.NativeSessionID == transport.NativeSessionID &&
		identity.ProtocolVersion == transport.ProtocolVersion &&
		canonicalTransportExtra(identity.TransportExtra) == canonicalTransportExtra(string(extra))
}

func canonicalTransportExtra(value string) string {
	if value == "" {
		value = "{}"
	}
	var decoded any
	if json.Unmarshal([]byte(value), &decoded) != nil {
		return value
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return value
	}
	return string(encoded)
}

func recoveryGuide(session *store.ManagedSession, attempt *store.Attempt, nextCursor int) RecoveryGuide {
	guide := RecoveryGuide{
		ManagedSessionID: session.ID, AttemptID: session.AttemptID,
		ExecutionID: attempt.ExecutionID, StepID: attempt.StepID,
		State: session.State, Status: session.State, EvidenceCursor: maxCursor(nextCursor),
		Reason: "managed session requires explicit recovery review",
	}
	if session.State == store.ManagedSessionOrphaned {
		guide.Status = "orphaned"
		guide.ResumeEligible = session.BundleID != "" && session.NativeSessionID != "" && session.ProtocolVersion > 0 && session.FencingToken > 0
		guide.NextActions = orphanRecoveryActions()
	} else if session.State == store.ManagedSessionCompleted || session.State == store.ManagedSessionFailed || session.State == store.ManagedSessionCancelled {
		guide.Status = "terminal"
		guide.NextActions = []RecoveryAction{{Action: RecoveryActionInspectEvidence, Description: "Inspect the terminal evidence.", RequiresConfirmation: true}}
	} else {
		guide.Status = "active"
		guide.NextActions = []RecoveryAction{{Action: RecoveryActionInspectEvidence, Description: "Inspect the active session evidence.", RequiresConfirmation: true}}
	}
	return guide
}

func orphanRecoveryActions() []RecoveryAction {
	return []RecoveryAction{
		{Action: RecoveryActionInspectEvidence, Description: "Inspect committed events and retained output before choosing a recovery path.", RequiresConfirmation: true},
		{Action: RecoveryActionResumeWithProof, Description: "Resume only with negotiated idempotent loading and exact persisted identities.", RequiresConfirmation: true},
		{Action: RecoveryActionReopenStep, Description: "Explicitly reopen the step to create a new generation instead of replaying this session.", RequiresConfirmation: true},
	}
}

func recoveryGuidancePayload(managedID, reason string) (string, error) {
	payload := struct {
		ManagedSessionID string           `json:"managed_session_id"`
		Reason           string           `json:"reason"`
		NextActions      []RecoveryAction `json:"next_actions"`
	}{ManagedSessionID: managedID, Reason: reason, NextActions: orphanRecoveryActions()}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func isRecoverableManagedSessionState(state string) bool {
	for _, candidate := range recoverableManagedSessionStates {
		if state == candidate {
			return true
		}
	}
	return false
}

func maxCursor(next int) int {
	if next <= 0 {
		return 0
	}
	return next - 1
}
