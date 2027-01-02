package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMigrationCopiesOpenWALAndKeepsOnlyLatest(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "haro.db")
	old, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	copyPath := fmt.Sprintf("%s.v%d", path, schemaVersion-1)
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatalf("a fresh database made a copy: %v", err)
	}
	previous := fmt.Sprintf("%s.v%d", path, schemaVersion-2)
	if err := os.WriteFile(previous, []byte("previous copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := old.Update(ctx, func(tx *Tx) {
		tx.CreateExecution(Execution{ID: "from-wal"}, []string{"a"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := old.db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion-1)); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			s, err := Open(ctx, path)
			if err == nil {
				s.Close()
			}
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode is %o", info.Mode().Perm())
	}
	if _, err := os.Stat(previous); !os.IsNotExist(err) {
		t.Fatalf("previous copy is still present: %v", err)
	}
	copyDB, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copyDB.Close() }()
	var version int
	if err := copyDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion-1 {
		t.Fatalf("copy version %d: %v", version, err)
	}
	var id string
	if err := copyDB.QueryRowContext(ctx, "SELECT id FROM executions").Scan(&id); err != nil || id != "from-wal" {
		t.Fatalf("copied execution %q: %v", id, err)
	}
}

func TestMigrationCopyFailurePreservesStateAndPreviousCopy(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "haro.db")
	old, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	// Format 6 has no approved_commands table, so a partial migration is visible.
	if _, err := old.db.ExecContext(ctx, "DROP TABLE approved_commands; PRAGMA user_version = 6"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".v6", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".v5", []byte("previous copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err == nil {
		s.Close()
		t.Error("migration succeeded without a copy")
	}
	var version, added int
	if err := old.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 6 {
		t.Fatalf("state version %d: %v", version, err)
	}
	if err := old.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name='approved_commands'").Scan(&added); err != nil || added != 0 {
		t.Fatalf("migration changed the schema: %d, %v", added, err)
	}
	if content, err := os.ReadFile(path + ".v5"); err != nil || string(content) != "previous copy" {
		t.Fatalf("previous copy: %q, %v", content, err)
	}
}
