package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestStateOfPreviousVersionsIsKept(t *testing.T) {
	for name, downgrade := range map[string]string{
		"1": "DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; ALTER TABLE attempts DROP COLUMN models_used; ALTER TABLE attempts DROP COLUMN result; PRAGMA user_version = 1;",
		"2": "DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; ALTER TABLE attempts DROP COLUMN models_used; PRAGMA user_version = 2;",
		"3": "DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; PRAGMA user_version = 3;",
	} {
		t.Run(name, func(t *testing.T) { testUpgrade(t, downgrade) })
	}
}

func testUpgrade(t *testing.T, downgrade string) {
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
	if _, err := s.db.ExecContext(ctx, downgrade); err != nil {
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
	list[0].Status, list[0].Result, list[0].ModelsUsed = "succeeded", &Result{Outcome: "pass", Summary: "ok"}, []string{"m"}
	if err := s.Update(ctx, func(tx *Tx) { tx.FinishAttempt("e", &list[0]) }); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{agent.Write, agent.Read} {
		if err := s.Update(ctx, func(tx *Tx) { tx.Approve("e", "a", agent.Access{Path: "/x", Mode: mode}) }); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Approvals(ctx, "e"); err != nil || len(got) != 1 || got[0].Mode != agent.Write {
		t.Fatalf("%+v %v", got, err)
	}
	if list, err = s.Attempts(ctx, "e", "a"); err != nil || list[0].Result == nil || list[0].Result.Summary != "ok" || len(list[0].ModelsUsed) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
}
