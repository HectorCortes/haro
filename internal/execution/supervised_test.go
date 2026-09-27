package execution

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/store"
)

func TestSupervisedStepWaitsForReadySession(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	workflowPath := filepath.Join(root, "workflow.yaml")
	workflowYAML := `version: 2
name: supervised
steps:
  - id: agent
    type: agent
    harness: [acp-generic]
    instructions: inspect the workspace
    mode: supervised
`
	if err := os.WriteFile(workflowPath, []byte(workflowYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	s := store.NewFakeStore()
	if err := s.Projects().Create(ctx, root, root); err != nil {
		t.Fatal(err)
	}
	if err := s.Executions().Create(ctx, &store.Execution{
		ID: "execution-supervised", ProjectID: root, WorkflowSource: workflowPath,
		Status: "running", WorkspaceMode: "shared", WorkspaceRoot: root,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Steps().Create(ctx, &store.ExecutionStep{
		ExecutionID: "execution-supervised", StepID: "agent", Type: "agent", Status: "pending",
		DependsOn: "[]", Requires: "[]", Produces: "[]", WorkspaceMode: "shared",
	}); err != nil {
		t.Fatal(err)
	}

	fakeAdapter := newFakeHarnessAdapter(true, "completed", "ready")
	mgr := adapter.NewManager(map[string]adapter.Adapter{"acp-generic": fakeAdapter})
	if _, err := mgr.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Initialize(ctx, "acp-generic", adapter.Capabilities{ProtocolVersion: 1, Permission: true}); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(s, &FakeRunner{}, root)
	eng.SetAdapterManager(mgr)
	attempt, err := eng.StartStep(ctx, "execution-supervised", "agent", "supervised")
	if err != nil {
		t.Fatalf("StartStep(supervised): %v", err)
	}
	if attempt == nil || attempt.ID == "" {
		t.Fatal("supervised StartStep returned no attempt")
	}

	sessions, err := s.ManagedSessions().ListByState(ctx, store.ManagedSessionReady)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ready managed sessions = %d, want 1", len(sessions))
	}
	if sessions[0].AttemptID != attempt.ID {
		t.Fatalf("ready session attempt = %q, want %q", sessions[0].AttemptID, attempt.ID)
	}
	if got, err := s.Steps().Get(ctx, "execution-supervised", "agent"); err != nil || got.Status != "running" {
		t.Fatalf("step status = %v, want running", got)
	}
	if err := eng.ExecuteAttempt(ctx, attempt.ID); err != nil {
		t.Fatalf("ExecuteAttempt(supervised): %v", err)
	}
	completed, err := s.ManagedSessions().ListByState(ctx, store.ManagedSessionCompleted)
	if err != nil {
		t.Fatal(err)
	}
	if len(completed) != 1 {
		t.Fatalf("completed managed sessions = %d, want 1", len(completed))
	}
}

func TestSupervisedCancelClosesManagedSession(t *testing.T) {
	ctx := context.Background()
	s := store.NewFakeStore()
	const (
		projectID = "project-supervised-cancel"
		execID    = "execution-supervised-cancel"
		stepID    = "step-supervised-cancel"
	)
	root := t.TempDir()
	workflowPath := filepath.Join(root, "workflow.yaml")
	if err := os.WriteFile(workflowPath, []byte(`version: 2
name: supervised-cancel
steps:
  - id: step-supervised-cancel
    type: agent
    harness: [acp-generic]
    instructions: wait
    mode: supervised
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Projects().Create(ctx, projectID, root); err != nil {
		t.Fatal(err)
	}
	if err := s.Executions().Create(ctx, &store.Execution{
		ID: execID, ProjectID: projectID, Status: "running", WorkspaceMode: "shared",
		WorkspaceRoot: root, WorkflowSource: workflowPath,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Steps().Create(ctx, &store.ExecutionStep{
		ExecutionID: execID, StepID: stepID, Type: "agent", Status: "pending",
		DependsOn: "[]", Requires: "[]", Produces: "[]", WorkspaceMode: "shared",
	}); err != nil {
		t.Fatal(err)
	}

	fakeAdapter := newFakeHarnessAdapter(true, "completed", "")
	mgr := adapter.NewManager(map[string]adapter.Adapter{"acp-generic": fakeAdapter})
	if _, err := mgr.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Initialize(ctx, "acp-generic", adapter.Capabilities{ProtocolVersion: 1}); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(s, &FakeRunner{}, root)
	eng.SetAdapterManager(mgr)
	attempt, err := eng.StartStep(ctx, execID, stepID, "supervised")
	if err != nil {
		t.Fatalf("StartStep(supervised): %v", err)
	}
	if err := eng.CancelAttempt(ctx, attempt.ID); err != nil {
		t.Fatalf("CancelAttempt(supervised): %v", err)
	}
	sessions, err := s.ManagedSessions().ListByState(ctx, store.ManagedSessionCancelled)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("cancelled managed sessions = %d, want 1", len(sessions))
	}
}

func TestSupervisedModeDoesNotUseHeadlessFallback(t *testing.T) {
	ctx := context.Background()
	s := store.NewFakeStore()
	if err := s.Projects().Create(ctx, "project", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := s.Executions().Create(ctx, &store.Execution{ID: "execution", ProjectID: "project", Status: "running", WorkspaceMode: "shared"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Steps().Create(ctx, &store.ExecutionStep{
		ExecutionID: "execution", StepID: "terminal", Type: "agent", Status: "pending",
		DependsOn: "[]", Requires: "[]", Produces: "[]", WorkspaceMode: "shared",
	}); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(s, &FakeRunner{}, t.TempDir())
	if _, err := eng.StartStep(ctx, "execution", "terminal", "terminal"); err == nil {
		t.Fatal("terminal mode must remain rejected")
	}
}
