package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/HectorCortes/haro/internal/store"
)

func TestManagedSessionRepositoryPersistsIdentityStateAndLeaseParity(t *testing.T) {
	for _, name := range []string{"fake", "sqlite"} {
		t.Run(name, func(t *testing.T) {
			s, cleanup := newStoreBackend(t, name)
			defer cleanup()
			ctx := context.Background()
			if err := createManagedSessionFixture(ctx, s, "bundle-session"); err != nil {
				t.Fatalf("fixture: %v", err)
			}
			session := &store.ManagedSession{
				ID: "session-1", AttemptID: "attempt-session", BundleID: "bundle-session", AdapterName: "acp-generic",
				NativeSessionID: "native-1", ProtocolVersion: 1, TransportExtra: `{"transport":"stdio"}`,
				State: store.ManagedSessionStarting, EndpointGeneration: 7, LeaseHolder: "broker-a", FencingToken: 11,
				LeaseAcquiredAt: "2025-01-01T00:00:00Z", LeaseExpiresAt: "2025-01-01T00:01:00Z",
				HeartbeatAt: "2025-01-01T00:00:30Z", CreatedAt: "2025-01-01T00:00:00Z",
			}
			if err := s.ManagedSessions().Create(ctx, session); err != nil {
				t.Fatalf("Create: %v", err)
			}
			got, err := s.ManagedSessions().Get(ctx, session.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.NativeSessionID != "native-1" || got.State != store.ManagedSessionStarting || got.EndpointGeneration != 7 || got.FencingToken != 11 {
				t.Fatalf("identity = %+v", got)
			}
			if err := s.ManagedSessions().UpdateState(ctx, session.ID, store.ManagedSessionReady, nil); err != nil {
				t.Fatalf("UpdateState: %v", err)
			}
			if err := s.ManagedSessions().SetLease(ctx, session.ID, "broker-b", 12, "2025-01-01T00:02:00Z", "2025-01-01T00:03:00Z"); err != nil {
				t.Fatalf("SetLease: %v", err)
			}
			if err := s.ManagedSessions().Heartbeat(ctx, session.ID, "broker-b", 12, "2025-01-01T00:02:30Z"); err != nil {
				t.Fatalf("Heartbeat: %v", err)
			}
			got, err = s.ManagedSessions().Get(ctx, session.ID)
			if err != nil {
				t.Fatalf("Get after update: %v", err)
			}
			if got.State != store.ManagedSessionReady || got.LeaseHolder != "broker-b" || got.FencingToken != 12 || got.HeartbeatAt != "2025-01-01T00:02:30Z" {
				t.Fatalf("updated session = %+v", got)
			}
			ready, err := s.ManagedSessions().ListByState(ctx, store.ManagedSessionReady)
			if err != nil || len(ready) != 1 || ready[0].ID != session.ID {
				t.Fatalf("ready sessions = %#v, err=%v", ready, err)
			}
			if err := s.ManagedSessions().UpdateState(ctx, session.ID, "unknown", nil); !errors.Is(err, store.ErrCheckViolation) {
				t.Fatalf("invalid state error = %v, want ErrCheckViolation", err)
			}
		})
	}
}

func newStoreBackend(t *testing.T, name string) (store.Store, func()) {
	t.Helper()
	if name == "fake" {
		return store.NewFakeStore(), func() {}
	}
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s, func() { _ = s.Close() }
}

func createManagedSessionFixture(ctx context.Context, s store.Store, bundleID string) error {
	if err := s.Projects().Create(ctx, "project-session", "/tmp/project-session"); err != nil {
		return err
	}
	if err := s.Executions().Create(ctx, &store.Execution{ID: "execution-session", ProjectID: "project-session", WorkflowSource: "workflow.yaml", Status: "pending", WorkspaceMode: "isolated", WorkspaceRoot: "/tmp/workspace", StartedAt: "2025-01-01T00:00:00Z"}); err != nil {
		return err
	}
	if err := s.Steps().Create(ctx, &store.ExecutionStep{ExecutionID: "execution-session", StepID: "step-session", Type: "agent", Status: "pending", DependsOn: "[]", Requires: "[]", Produces: "[]", WorkspaceMode: "isolated"}); err != nil {
		return err
	}
	if err := s.Generations().Create(ctx, &store.Generation{ID: "generation-session", ExecutionID: "execution-session", StepID: "step-session", Number: 1, CreatedAt: "2025-01-01T00:00:00Z"}); err != nil {
		return err
	}
	if err := s.Attempts().Create(ctx, &store.Attempt{ID: "attempt-session", ExecutionID: "execution-session", StepID: "step-session", GenerationID: "generation-session", Status: "running", StartedAt: "2025-01-01T00:00:00Z"}); err != nil {
		return err
	}
	bundle := &store.Bundle{ID: bundleID, CreatedAt: "2025-01-01T00:00:00Z"}
	bundle.ManifestSHA256 = store.BundleManifestSHA256(bundle.Entries)
	if _, err := s.Bundles().Get(ctx, bundleID); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := s.Bundles().Put(ctx, bundle); err != nil {
			return err
		}
	}
	return nil
}
