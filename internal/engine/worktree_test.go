//go:build !windows

package engine

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMoveBetweenFileSystems(t *testing.T) {
	far, err := os.MkdirTemp("/dev/shm", "haro-move")
	if err != nil {
		t.Skip("no second file system: ", err)
	}
	defer func() { _ = os.RemoveAll(far) }()
	near := t.TempDir()
	from, to := filepath.Join(far, "f"), filepath.Join(near, "f")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// What a copy cut short leaves must not get in the way.
	write(from, "complete")
	write(to, "comp")
	write(to+".partial", "co")
	if err := move(from, to); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(to); string(data) != "complete" || exists(from) || exists(to+".partial") {
		t.Fatalf("got %q", data)
	}

	// Something that cannot be copied stays where it was, and only there.
	dir, dest := filepath.Join(far, "d"), filepath.Join(near, "d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "a"), "a")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := move(dir, dest); err == nil {
		t.Fatal("a pipe was copied")
	}
	if entries, _ := os.ReadDir(near); len(entries) != 1 || !exists(filepath.Join(dir, "a")) {
		t.Fatalf("left behind: %v", entries)
	}
}
