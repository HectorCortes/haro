//go:build !windows

package engine

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestParallelPartEvidenceSpecialPaths(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	destination := t.TempDir()
	t.Chdir(dir) // Use a short relative Unix socket address.
	socket, err := net.Listen("unix", "socket")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = socket.Close() }()
	if saved, err := saveSmallPath(root, "socket", destination, "socket", nil, false); saved || err == nil {
		t.Fatalf("socket evidence returned saved=%v, err=%v", saved, err)
	}
	if err := os.Symlink(destination, "absolute-link"); err != nil {
		t.Fatal(err)
	}
	if saved, err := saveSmallPath(root, "absolute-link", destination, "absolute-link", nil, false); saved || err != nil {
		t.Fatalf("link evidence returned saved=%v, err=%v", saved, err)
	}
	for _, name := range []string{"file", "dir"} {
		t.Run(name, func(t *testing.T) {
			var err error
			if name == "file" {
				err = os.WriteFile(name, []byte("unreadable"), 0)
			} else {
				err = os.Mkdir(name, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, name), 0700) })
			f, err := os.Open(name)
			if err == nil {
				_ = f.Close()
				t.Skip("current user can read mode 000")
			}
			if !errors.Is(err, fs.ErrPermission) {
				t.Fatal(err)
			}
			if saved, err := saveSmallPath(root, name, destination, name, nil, false); saved || !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("unreadable evidence returned saved=%v, err=%v", saved, err)
			}
		})
	}
}
