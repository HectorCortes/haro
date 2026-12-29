package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/opencode"
	"github.com/HectorCortes/haro/internal/store"
)

func TestOtherToolsCountsUnknownAdapterAndUnreadableLog(t *testing.T) {
	root := t.TempDir()
	s := &session{
		Engine: &Engine{root: root, agents: map[string]agent.Adapter{"opencode": opencode.Adapter{}}},
		exec:   &store.Execution{ID: "cmp"},
	}
	logPath := filepath.Join(root, ".haro/state/runs/cmp/attempts/implement@a/1/stdout.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.otherToolsOf("implement@a", []store.Attempt{{Number: 1, Harness: "mystery"}}); got == nil || got.Status != "unknown" {
		t.Errorf("unknown adapter: want unknown, got %+v", got)
	}

	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("stdout.log", logPath); err != nil {
		t.Fatal(err)
	}
	if got := s.otherToolsOf("implement@a", []store.Attempt{{Number: 1, Harness: "opencode"}}); got == nil || got.Status != "unknown" {
		t.Errorf("unreadable log: want unknown, got %+v", got)
	}

	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	if got := s.otherToolsOf("implement@a", []store.Attempt{{Number: 1, Harness: "opencode"}}); got != nil {
		t.Errorf("an attempt whose CLI never started should not count, got %+v", got)
	}
}
