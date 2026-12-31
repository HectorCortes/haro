package gitrepo

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Git refreshes the index when it only reads, and takes its lock to do it. That
// makes another git that is writing there fail, such as the one that prepares
// the folder of a step while Haro is asked for its status.
func TestReadingDoesNotTouchTheIndex(t *testing.T) {
	r := Repo{Dir: t.TempDir()}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir, cmd.Env = r.Dir, CleanEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	file := filepath.Join(r.Dir, "file.txt")
	if err := os.WriteFile(file, []byte("same\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("init", "-q")
	run("add", "file.txt")
	run("commit", "-qm", "base")
	// The same content with another date makes git want to refresh the index.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(r.Dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := r.Changes(t.Context(), nil)
	if err != nil || len(changes) != 0 {
		t.Fatalf("changes: %v, %v", changes, err)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("reading the changes wrote the index")
	}
}
