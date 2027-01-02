package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/store"
)

func migrationProject(t *testing.T) (string, string, func(...string) map[string]any) {
	t.Helper()
	// Git reports the real path: Windows runners have a short name in TEMP.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "owner's project")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("git", "init", dir)
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	state := filepath.Join(dir, ".haro", "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".haro", "config.yaml"), []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(state, "haro.db"), func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		app := App{Dir: dir, Stdout: &out}
		app.Run(context.Background(), args)
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatalf("%v: %v: %s", args, err, &out)
		}
		return result
	}
}

func changeStateVersion(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		t.Fatal(err)
	}
}

func TestStateMigrationWaitsForLocks(t *testing.T) {
	for _, name := range []string{"lock", "steps/nested/check.lock", "../../worktrees.lock"} {
		t.Run(name, func(t *testing.T) {
			_, path, run := migrationProject(t)
			s, err := store.Open(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Update(context.Background(), func(tx *store.Tx) {
				tx.CreateExecution(store.Execution{ID: "execution", Definition: `{"name":"test","steps":[{"id":"check","type":"agent"}]}`}, []string{"check"})
				tx.SaveStep("execution", &store.Step{ID: "check", Status: "running"})
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()
			runDir := filepath.Join(filepath.Dir(path), "runs", "execution")
			if err := os.MkdirAll(runDir, 0o700); err != nil {
				t.Fatal(err)
			}
			lockPath := filepath.Join(runDir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
				t.Fatal(err)
			}
			l, ok, err := lock.Try(lockPath)
			if err != nil || !ok {
				t.Fatalf("hold lock: %v", err)
			}
			released := false
			defer func() {
				if !released {
					l.Release()
				}
			}()
			if got := run("status"); got["error"] != nil {
				t.Fatalf("current data with a live lock: %v", got)
			}
			changeStateVersion(t, path, 10)
			if name == "lock" {
				// A live step can be writing when a new command arrives. Its
				// lock must be reported without waiting on SQLite's writer.
				dsn := url.URL{Scheme: "file", Opaque: (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath(), RawQuery: "_txlock=immediate"}
				db, err := sql.Open("sqlite", dsn.String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				if got := run("step", "wait", "execution", "check", "--timeout", "0"); !strings.Contains(fmt.Sprint(got), "state_in_use") {
					t.Fatalf("wait during an older write: %v", got)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			got := run("status")
			if !strings.Contains(fmt.Sprint(got), "state_in_use") || !strings.Contains(fmt.Sprint(got), "next") {
				t.Fatalf("status with a live lock: %v", got)
			}
			if !strings.HasSuffix(name, "worktrees.lock") && !strings.Contains(fmt.Sprint(got), "check") {
				t.Fatalf("status did not identify the step: %v", got)
			}
			if got := run("step", "wait", "execution", "check", "--timeout", "0"); !strings.Contains(fmt.Sprint(got), "state_in_use") {
				t.Fatalf("wait with an expired timeout: %v", got)
			}
			if _, err := os.Stat(path + ".v10"); !os.IsNotExist(err) {
				t.Fatalf("migration made a copy while a lock was held: %v", err)
			}
			timer := time.AfterFunc(100*time.Millisecond, l.Release)
			released = true
			got = run("step", "wait", "execution", "check", "--timeout", "1s")
			if timer.Stop() {
				l.Release()
				t.Fatal("wait returned before the lock was released")
			}
			if got["error"] != nil {
				t.Fatalf("wait after lock release: %v", got)
			}
			if _, err := os.Stat(path + ".v10"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStateTooNewOffersUsableCopy(t *testing.T) {
	_, path, run := migrationProject(t)
	if got := run("status"); got["error"] != nil {
		t.Fatal(got)
	}
	changeStateVersion(t, path, 12)
	got := run("status")
	if text := fmt.Sprint(got); !strings.Contains(text, "state_too_new") || !strings.Contains(text, "no usable copy") {
		t.Fatalf("newer state without a copy: %v", got)
	}
	copyPath := path + ".v11"
	if err := os.WriteFile(copyPath, []byte("invalid database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run("status"); !strings.Contains(fmt.Sprint(got), "no usable copy") {
		t.Fatalf("invalid copy was offered: %v", got)
	}
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), copyPath)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	got = run("status")
	for _, part := range []string{"state_too_new", copyPath, "copy_at", "haro.db-wal", "haro.db-shm", ".newer", "branches", "next"} {
		if !strings.Contains(fmt.Sprint(got), part) {
			t.Fatalf("recovery answer lacks %q: %v", part, got)
		}
	}
	command := got["error"].(map[string]any)["details"].(map[string]any)["restore_command"].(string)
	restore := func() ([]byte, error) {
		if runtime.GOOS == "windows" {
			return exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command).CombinedOutput()
		}
		return exec.Command("sh", "-c", command).CombinedOutput()
	}
	for _, file := range []string{path + "-wal", path + "-shm", path + ".newer"} {
		if err := os.WriteFile(file, []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := restore(); err == nil {
		t.Fatalf("recovery overwrote an existing .newer file: %s", out)
	}
	if err := os.Rename(path+".newer", path+".earlier-restore"); err != nil {
		t.Fatal(err)
	}
	if out, err := restore(); err != nil {
		t.Fatalf("restore command: %v: %s", err, out)
	}
	for _, file := range []string{path + "-wal.newer", path + "-shm.newer", path + ".earlier-restore"} {
		if data, err := os.ReadFile(file); err != nil || string(data) != "preserve" {
			t.Fatalf("preserved file %s: %q, %v", file, data, err)
		}
	}
	if got := run("status"); got["error"] != nil {
		t.Fatalf("restored copy could not be opened: %v", got)
	}
}

func TestStateCopyFailureHasStructuredError(t *testing.T) {
	_, path, run := migrationProject(t)
	if got := run("status"); got["error"] != nil {
		t.Fatal(got)
	}
	changeStateVersion(t, path, 10)
	if err := os.Mkdir(path+".v10", 0o700); err != nil {
		t.Fatal(err)
	}
	if got := run("status"); !strings.Contains(fmt.Sprint(got), "state_copy_failed") {
		t.Fatalf("copy failure: %v", got)
	}
}
