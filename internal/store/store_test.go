package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStateOfThePreviousVersionIsKept(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), "haro.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	err = s.Update(ctx, func(tx *Tx) {
		tx.CreateExecution(Execution{ID: "e"}, []string{"a"})
		tx.CreateAttempt("e", &Attempt{Step: "a", Number: 1, Status: "running"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE attempts DROP COLUMN result; PRAGMA user_version = 1;"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(ctx, path); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err := s.Attempts(ctx, "e", "a")
	if err != nil || len(list) != 1 || list[0].Result != nil {
		t.Fatalf("%+v %v", list, err)
	}
	list[0].Status, list[0].Result = "succeeded", &Result{Outcome: "pass", Summary: "ok"}
	if err := s.Update(ctx, func(tx *Tx) { tx.FinishAttempt("e", &list[0]) }); err != nil {
		t.Fatal(err)
	}
	if list, err = s.Attempts(ctx, "e", "a"); err != nil || list[0].Result == nil || list[0].Result.Summary != "ok" {
		t.Fatalf("%+v %v", list, err)
	}
}
