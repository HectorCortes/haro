package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestDescribeWriteToMissingFile(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "new-file")
	if got := describeAccess([]agent.Access{{Path: file, Mode: agent.Write}}); strings.Contains(got, "folder") {
		t.Fatalf("missing file described as a folder: %s", got)
	}
}
