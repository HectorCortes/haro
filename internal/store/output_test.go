package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestAttemptOutputRetentionStoreExists(t *testing.T) {
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "output.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	rows, err := s.QueryForTest(context.Background(), "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='attempt_output'")
	if err != nil {
		t.Fatalf("query output table: %v", err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatal("output table query returned no row")
	}
	var count int
	if err := rows.Scan(&count); err != nil {
		t.Fatalf("scan output table count: %v", err)
	}
	if count != 1 {
		t.Fatalf("attempt_output table count=%d, want one", count)
	}
}

func TestOutputRepositoryAppendsAndProjectsTailWithoutCursorMovement(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "output-content.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.ExecForTest(ctx, `
		INSERT INTO projects(id, root_path, created_at) VALUES ('project-output', '/workspace', '2025-01-01T00:00:00Z');
		INSERT INTO executions(id, project_id, workflow_source, status, workspace_mode, workspace_root, started_at) VALUES ('execution-output', 'project-output', 'workflow.yaml', 'running', 'isolated', '/workspace', '2025-01-01T00:00:00Z');
		INSERT INTO execution_steps(execution_id, step_id, type, status, workspace_mode) VALUES ('execution-output', 'step', 'agent', 'running', 'isolated');
		INSERT INTO generations(id, execution_id, step_id, number, created_at) VALUES ('generation-output', 'execution-output', 'step', 1, '2025-01-01T00:00:00Z');
		INSERT INTO attempts(id, execution_id, step_id, generation_id, status, started_at) VALUES ('attempt-output', 'execution-output', 'step', 'generation-output', 'running', '2025-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Output().Append(ctx, "attempt-output", "line-1\nline-2\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.Output().Append(ctx, "attempt-output", "line-3\n"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Output().Tail(ctx, "attempt-output", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "line-2\nline-3\n" || got.Bytes != int64(len(got.Content)) {
		t.Fatalf("tail=%+v", got)
	}
	full, err := s.Output().Full(ctx, "attempt-output")
	if err != nil || full.Content != "line-1\nline-2\nline-3\n" {
		t.Fatalf("full=%+v err=%v", full, err)
	}
	removed, err := s.Output().Prune(ctx, time.Date(2028, time.January, 1, 0, 0, 0, 0, time.UTC), RetentionPolicy{Days: 1})
	if err != nil || removed != 1 {
		t.Fatalf("prune removed=%d err=%v", removed, err)
	}
}
