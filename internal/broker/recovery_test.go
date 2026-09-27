package broker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/execution"
	"github.com/HectorCortes/haro/internal/store"
)

func TestRecoveryFencesRestartAndProvidesGuidance(t *testing.T) {
	fixture := newRecoveryFixture(t)
	service := NewRecoveryService(fixture.store, "broker-after-restart")

	guides, err := service.Recover(context.Background())
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(guides) != 1 {
		t.Fatalf("guides=%d, want one", len(guides))
	}
	guide := guides[0]
	if guide.Status != "orphaned" || guide.State != store.ManagedSessionOrphaned {
		t.Fatalf("guide=%+v, want orphaned", guide)
	}
	for _, action := range []string{
		RecoveryActionInspectEvidence,
		RecoveryActionResumeWithProof,
		RecoveryActionReopenStep,
	} {
		if !hasRecoveryAction(guide.NextActions, action) {
			t.Fatalf("guide actions=%+v, missing %q", guide.NextActions, action)
		}
	}
	if !guide.NextActions[0].RequiresConfirmation {
		t.Fatal("recovery actions must require explicit human confirmation")
	}
	events, err := fixture.store.Events().ListAttemptEvents(context.Background(), fixture.session.AttemptID, guide.EvidenceCursor, 1)
	if err != nil || len(events) != 1 || events[0].Payload == nil || !strings.Contains(*events[0].Payload, RecoveryActionReopenStep) {
		t.Fatalf("persisted recovery guidance=%+v err=%v", events, err)
	}

	managed, err := fixture.store.ManagedSessions().Get(context.Background(), fixture.session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if managed.State != store.ManagedSessionOrphaned {
		t.Fatalf("managed session state=%q, want orphaned", managed.State)
	}
	lease, err := fixture.store.Leases().Get(context.Background(), fixture.executionID, fixture.stepID)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Holder == fixture.oldHolder || lease.FencingToken <= fixture.oldToken {
		t.Fatalf("recovery lease=%+v, want a newer owner and token", lease)
	}

	stale := execution.NewFencedStore(fixture.store, fixture.executionID, fixture.stepID, fixture.oldHolder, fixture.oldToken)
	if err := stale.ManagedSessions().UpdateState(context.Background(), fixture.session.ID, store.ManagedSessionCompleted, nil); !errors.Is(err, execution.ErrStaleLease) {
		t.Fatalf("stale managed-session write=%v, want ErrStaleLease", err)
	}
	managed, err = fixture.store.ManagedSessions().Get(context.Background(), fixture.session.ID)
	if err != nil || managed.State != store.ManagedSessionOrphaned {
		t.Fatalf("stale write changed managed session=%+v err=%v", managed, err)
	}
}

func TestRecoveryResumeRequiresNegotiatedIdentity(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*SessionIdentity)
		negotiated bool
		idempotent bool
		want       error
	}{
		{
			name:       "native session mismatch",
			mutate:     func(identity *SessionIdentity) { identity.NativeSessionID = "other-session" },
			negotiated: true,
			idempotent: true,
			want:       ErrRecoveryIdentityMismatch,
		},
		{
			name:       "resume capability not negotiated",
			negotiated: false,
			idempotent: true,
			want:       ErrRecoveryUnsafe,
		},
		{
			name:       "resume is not idempotent",
			negotiated: true,
			idempotent: false,
			want:       ErrRecoveryUnsafe,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecoveryFixture(t)
			service := NewRecoveryService(fixture.store, "broker-after-restart")
			if _, err := service.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			refreshRecoveryIdentity(t, &fixture)
			expected := fixture.identity
			if tc.mutate != nil {
				tc.mutate(&expected)
			}
			session := &recoverySession{identity: fixture.identity}
			proof := ResumeProof{
				Session: session, Identity: expected,
				Negotiated: tc.negotiated, Idempotent: tc.idempotent,
			}
			_, err := service.Resume(context.Background(), fixture.session.ID, expected, proof)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Resume error=%v, want %v", err, tc.want)
			}
			if session.loadCalls != 0 {
				t.Fatalf("unsafe resume called LoadPrevious %d times", session.loadCalls)
			}
			managed, getErr := fixture.store.ManagedSessions().Get(context.Background(), fixture.session.ID)
			if getErr != nil || managed.State != store.ManagedSessionOrphaned {
				t.Fatalf("unsafe resume changed state=%+v err=%v", managed, getErr)
			}
		})
	}
}

func TestRecoveryResumesOnlyMatchingNegotiatedSession(t *testing.T) {
	fixture := newRecoveryFixture(t)
	service := NewRecoveryService(fixture.store, "broker-after-restart")
	if _, err := service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	refreshRecoveryIdentity(t, &fixture)

	session := &recoverySession{identity: fixture.identity}
	result, err := service.Resume(context.Background(), fixture.session.ID, fixture.identity, ResumeProof{
		Session: session, Identity: fixture.identity, Negotiated: true, Idempotent: true,
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if result == nil || result.Session != session || result.ManagedSession.State != store.ManagedSessionReady {
		t.Fatalf("resume result=%+v, want ready session", result)
	}
	if session.loadCalls != 1 || session.loadedID != fixture.identity.NativeSessionID {
		t.Fatalf("LoadPrevious calls=%d id=%q", session.loadCalls, session.loadedID)
	}
	if result.Lease == nil || result.Lease.Holder != "broker-after-restart" || result.Lease.FencingToken <= fixture.oldToken {
		t.Fatalf("replacement lease=%+v, want a newer fenced lease", result.Lease)
	}

	stale := execution.NewFencedStore(fixture.store, fixture.executionID, fixture.stepID, fixture.oldHolder, fixture.oldToken)
	if err := stale.ManagedSessions().UpdateState(context.Background(), fixture.session.ID, store.ManagedSessionFailed, nil); !errors.Is(err, execution.ErrStaleLease) {
		t.Fatalf("old token write=%v, want ErrStaleLease", err)
	}
}

func TestRecoveryProviderDeathRemainsOrphanedAndActionable(t *testing.T) {
	fixture := newRecoveryFixture(t)
	service := NewRecoveryService(fixture.store, "broker-after-restart")
	if _, err := service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	refreshRecoveryIdentity(t, &fixture)
	session := &recoverySession{identity: fixture.identity, loadErr: errors.New("provider death is uncertain")}
	_, err := service.Resume(context.Background(), fixture.session.ID, fixture.identity, ResumeProof{
		Session: session, Identity: fixture.identity, Negotiated: true, Idempotent: true,
	})
	if !errors.Is(err, ErrRecoveryUnsafe) {
		t.Fatalf("Resume error=%v, want ErrRecoveryUnsafe", err)
	}
	guide, err := service.Guide(context.Background(), fixture.session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if guide.State != store.ManagedSessionOrphaned || guide.Status != "orphaned" || len(guide.NextActions) < 3 {
		t.Fatalf("uncertain recovery guide=%+v", guide)
	}
	attempt, err := fixture.store.Attempts().Get(context.Background(), fixture.session.AttemptID)
	if err != nil || attempt.Status != "running" {
		t.Fatalf("uncertain provider attempt=%+v err=%v, want non-terminal running", attempt, err)
	}
}

type recoveryFixture struct {
	store       store.Store
	session     *store.ManagedSession
	identity    SessionIdentity
	executionID string
	stepID      string
	oldHolder   string
	oldToken    int64
}

func newRecoveryFixture(t *testing.T) recoveryFixture {
	t.Helper()
	ctx := context.Background()
	s := store.NewFakeStore()
	executionID, stepID, holder := "execution-recovery", "step-recovery", "broker-before-restart"
	if err := s.Projects().Create(ctx, "project-recovery", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := s.Executions().Create(ctx, &store.Execution{ID: executionID, ProjectID: "project-recovery", Status: "running", WorkspaceMode: "shared"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Steps().Create(ctx, &store.ExecutionStep{ExecutionID: executionID, StepID: stepID, Type: "agent", Status: "running", WorkspaceMode: "shared"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Generations().Create(ctx, &store.Generation{ID: "generation-recovery", ExecutionID: executionID, StepID: stepID, Number: 3, CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Attempts().Create(ctx, &store.Attempt{ID: "attempt-recovery", ExecutionID: executionID, StepID: stepID, GenerationID: "generation-recovery", Status: "running", StartedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	bundle := &store.Bundle{ID: "bundle-recovery", ManifestSHA256: store.BundleManifestSHA256(nil)}
	if err := s.Bundles().Put(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	token, err := s.Leases().Acquire(ctx, executionID, stepID, holder)
	if err != nil {
		t.Fatal(err)
	}
	managed := &store.ManagedSession{
		ID: "managed-recovery", AttemptID: "attempt-recovery", BundleID: bundle.ID,
		AdapterName: "fixture", NativeSessionID: "native-recovery", ProtocolVersion: 1,
		TransportExtra: `{}`,
		State:          store.ManagedSessionRunning, EndpointGeneration: 3,
		LeaseHolder: holder, FencingToken: token,
		LeaseAcquiredAt: time.Now().UTC().Format(time.RFC3339),
		LeaseExpiresAt:  time.Now().UTC().Add(time.Minute).Format(time.RFC3339),
		CreatedAt:       time.Now().UTC().Format(time.RFC3339),
	}
	if err := s.ManagedSessions().Create(ctx, managed); err != nil {
		t.Fatal(err)
	}
	identity := SessionIdentity{
		ManagedSessionID: managed.ID, AttemptID: managed.AttemptID, BundleID: managed.BundleID,
		BundleManifestSHA256: bundle.ManifestSHA256, AdapterName: managed.AdapterName,
		NativeSessionID: managed.NativeSessionID, ProtocolVersion: managed.ProtocolVersion,
		TransportExtra: managed.TransportExtra, EndpointGeneration: managed.EndpointGeneration,
		FencingToken: managed.FencingToken,
	}
	return recoveryFixture{store: s, session: managed, identity: identity, executionID: executionID, stepID: stepID, oldHolder: holder, oldToken: token}
}

func hasRecoveryAction(actions []RecoveryAction, wanted string) bool {
	for _, action := range actions {
		if action.Action == wanted {
			return true
		}
	}
	return false
}

func refreshRecoveryIdentity(t *testing.T, fixture *recoveryFixture) {
	t.Helper()
	managed, err := fixture.store.ManagedSessions().Get(context.Background(), fixture.session.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.identity.FencingToken = managed.FencingToken
}

type recoverySession struct {
	identity  SessionIdentity
	loadErr   error
	loadCalls int
	loadedID  string
}

func (s *recoverySession) Prompt(context.Context, adapter.PromptInput) (<-chan adapter.SessionEvent, error) {
	return nil, errors.New("not used")
}
func (s *recoverySession) Cancel(context.Context) error { return nil }
func (s *recoverySession) LoadPrevious(_ context.Context, nativeSessionID string) error {
	s.loadCalls++
	s.loadedID = nativeSessionID
	return s.loadErr
}
func (s *recoverySession) Terminal(context.Context) (adapter.TerminalHandle, error) {
	return adapter.TerminalHandle{}, adapter.ErrUnsupportedCapability
}
func (s *recoverySession) SessionTransport() (adapter.SessionTransport, bool) {
	return adapter.SessionTransport{
		NativeSessionID: s.identity.NativeSessionID,
		ProtocolVersion: s.identity.ProtocolVersion,
		Extra:           map[string]any{},
	}, true
}
