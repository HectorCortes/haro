//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"testing"
)

// The example of the documentation is valid as it is.
func TestExampleWorkflow(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	if err := os.CopyFS(filepath.Join(p.dir, ".haro/workflows/complete"), os.DirFS("../docs/examples/complete")); err != nil {
		t.Fatal(err)
	}
	p.commit("example")
	p.ok("run", "complete", "--task", "x")
}
