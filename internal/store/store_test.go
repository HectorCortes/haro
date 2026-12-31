package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestStateOfPreviousVersionsIsKept(t *testing.T) {
	if schemaVersion <= 9 {
		t.Fatalf("schemaVersion is %d; this test needs one above 9", schemaVersion)
	}
	for name, downgrade := range map[string]string{
		"1":  "ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; ALTER TABLE attempts DROP COLUMN models_used; ALTER TABLE attempts DROP COLUMN result; PRAGMA user_version = 1;",
		"2":  "ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; ALTER TABLE attempts DROP COLUMN models_used; PRAGMA user_version = 2;",
		"3":  "ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; DROP TABLE approvals; ALTER TABLE attempts DROP COLUMN access; PRAGMA user_version = 3;",
		"4":  "ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; PRAGMA user_version = 4;",
		"5":  "ALTER TABLE steps DROP COLUMN item; PRAGMA user_version = 5;",
		"6":  "PRAGMA user_version = 6;",
		"7":  "PRAGMA user_version = 7;",
		"8":  "PRAGMA user_version = 8;",
		"9":  "PRAGMA user_version = 9;",
		"10": "PRAGMA user_version = 10;",
	} {
		t.Run(name, func(t *testing.T) {
			if name != "7" && name != "8" && name != "9" && name != "10" {
				downgrade = "DROP TABLE approved_commands; " + downgrade
			}
			testUpgrade(t, downgrade)
		})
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
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != schemaVersion {
		t.Fatalf("state version after opening is %d, want the current version %d", version, schemaVersion)
	}
	if steps, err := s.Steps(ctx, "e"); err != nil || len(steps) != 1 || steps[0].Item != nil {
		t.Fatalf("%+v %v", steps, err)
	}
	list, err := s.Attempts(ctx, "e", "a")
	if err != nil || len(list) != 1 || list[0].Result != nil || list[0].Usage != nil {
		t.Fatalf("%+v %v", list, err)
	}
	list[0].Status, list[0].Result, list[0].ModelsUsed = "succeeded", &Result{Outcome: "pass", Summary: "ok"}, []string{"m"}
	list[0].Usage = &Usage{CostReported: true, Models: []agent.Usage{{Model: "m", Tokens: agent.Tokens{agent.InputTokens: 0}}}}
	if err := s.Update(ctx, func(tx *Tx) { tx.FinishAttempt("e", &list[0]) }); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{agent.Write, agent.Read} {
		if err := s.Update(ctx, func(tx *Tx) { tx.Approve("e", "a", agent.Access{Path: "/x", Mode: mode}) }); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Approvals(ctx, "e"); err != nil || len(got) != 1 || got[0].Mode != agent.Read {
		t.Fatalf("%+v %v", got, err)
	}
	command := agent.Access{Command: "a && b", Mode: agent.Run, Parts: []string{"a", "b"}}
	if err := s.Update(ctx, func(tx *Tx) { tx.Approve("e", "a", command); tx.Approve("e", "a", command) }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Approvals(ctx, "e"); err != nil || len(got) != 2 || got[1].Command != "a && b" || len(got[1].Parts) != 2 || got[1].Mode != agent.Run {
		t.Fatalf("%+v %v", got, err)
	}
	if list, err = s.Attempts(ctx, "e", "a"); err != nil || list[0].Result == nil || list[0].Result.Summary != "ok" || len(list[0].ModelsUsed) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	if u := list[0].Usage; u == nil || !u.CostReported || u.Partial || len(u.Models) != 1 || u.Models[0].CostUSD != nil || len(u.Models[0].Tokens) != 1 {
		t.Fatalf("%+v", u)
	}
}

// Nothing used is not the same as nothing reported.
func TestEmptyUsageIsNotUnknown(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "haro.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, models := range [][]agent.Usage{nil, {}} {
		id := string(rune('a' + i))
		a := &Attempt{Step: "s", Number: 1, Status: "running"}
		if err := s.Update(ctx, func(tx *Tx) {
			tx.CreateExecution(Execution{ID: id}, []string{"s"})
			tx.CreateAttempt(id, a)
			a.Status, a.Usage = "succeeded", &Usage{Models: models}
			tx.FinishAttempt(id, a)
		}); err != nil {
			t.Fatal(err)
		}
		list, err := s.Attempts(ctx, id, "s")
		if err != nil || (list[0].Usage.Models == nil) != (models == nil) {
			t.Errorf("%v: %+v %v", models, list, err)
		}
	}
}
