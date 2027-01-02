//go:build !windows

package statefile

import (
	"errors"
	"os"
	"path/filepath"
)

func readBlocked(error) bool { return false }

func renameBlocked(error) bool { return false }

func renameDurable(from, to string) error {
	dir, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		_ = dir.Close()
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
