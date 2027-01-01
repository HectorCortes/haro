package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAttemptPatchWithoutHardLinks(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "patches.lock")
	first := filepath.Join(dir, "changes.patch")
	if err := os.WriteFile(first, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	noLinks := func(_, _ string) error { return errors.ErrUnsupported }
	patch := strings.Repeat("complete patch\n", 4096)
	for _, tc := range []struct {
		body, name string
	}{
		{"existing", "changes.patch"},
		{patch, "changes-2.patch"},
		{patch, "changes-2.patch"},
	} {
		got, err := writeAttemptPatchWithLink(t.Context(), lockPath, dir, "changes", tc.body, noLinks)
		if err != nil || filepath.Base(got) != tc.name {
			t.Fatalf("patch = %q, %v, want %q", got, err, tc.name)
		}
	}
	const writers = 12
	var group sync.WaitGroup
	for i := range writers {
		group.Go(func() {
			body := fmt.Sprintf("%d\n%s", i, patch)
			link := noLinks
			if i%2 == 0 {
				link = os.Link
			}
			file, err := writeAttemptPatchWithLink(t.Context(), lockPath, dir, "changes", body, link)
			if err != nil {
				t.Error(err)
				return
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != body {
				t.Errorf("patch %d in %s was incomplete or replaced: %v", i, file, err)
			}
		})
	}
	group.Wait()
	for n := 1; n <= writers+2; n++ {
		file := first
		if n > 1 {
			file = filepath.Join(dir, fmt.Sprintf("changes-%d.patch", n))
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if n == 1 && string(data) != "existing" || n == 2 && string(data) != patch {
			t.Fatalf("pre-existing patch %s was replaced", file)
		}
	}
}
