package statefile

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// On Windows, without waiting, readers and writers of one file refuse each
// other now and then.
func TestReadWhileItIsReplaced(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "state")
	body := strings.Repeat("whole\n", 1000)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if data, err := Read(file); err != nil || string(data) != body {
					t.Errorf("read %d bytes: %v", len(data), err)
					return
				}
				// Readers without a pause would leave no moment to replace it.
				time.Sleep(2 * time.Millisecond)
			}
		})
	}
	for range 300 {
		next := filepath.Join(dir, "next")
		if err := os.WriteFile(next, []byte(body), 0o600); err != nil {
			t.Error(err)
			break
		}
		if err := Rename(next, file); err != nil {
			t.Error(err)
			break
		}
	}
	close(done)
	readers.Wait()
	if _, err := Read(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("a missing file: %v", err)
	}
}
