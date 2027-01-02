package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/statefile"
)

// CopyError means a migration could not save a complete copy of the old state.
type CopyError struct {
	Path string
	Err  error
}

func (e *CopyError) Error() string { return fmt.Sprintf("could not save %s: %v", e.Path, e.Err) }
func (e *CopyError) Unwrap() error { return e.Err }

// IncompatibleState describes the copy this build can restore, when present.
type IncompatibleState struct {
	Path, Copy string
	CopyAt     time.Time
	Have, Want int
}

func (e *IncompatibleState) Error() string {
	return fmt.Sprintf("state version %d was written by another version of haro", e.Have)
}

func backupPath(path string, version int) string {
	return path + ".v" + strconv.Itoa(version)
}

// copyState runs on a separate connection while the migration transaction
// excludes writers. VACUUM reads committed pages, including those in the WAL.
func copyState(ctx context.Context, path string, version int) error {
	target := backupPath(path, version)
	tmp := target + ".new"
	// The migration transaction also serializes access to a staging file from
	// an interrupted migration.
	if info, err := os.Lstat(tmp); err == nil && info.Mode().IsRegular() {
		if err := os.Remove(tmp); err != nil {
			return err
		}
	}
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := errors.Join(file.Chmod(0o600), file.Close()); err != nil {
		return err
	}

	source, err := openDB(path, url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(10000)"}})
	if err != nil {
		return err
	}
	_, err = source.ExecContext(ctx, "VACUUM INTO ?", tmp)
	if err := errors.Join(err, source.Close()); err != nil {
		return err
	}

	file, err = os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return statefile.RenameDurable(tmp, target)
}

func pruneBackups(path string, saved int) {
	prefix := filepath.Base(path) + ".v"
	dir := filepath.Dir(path)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if suffix, ok := strings.CutPrefix(entry.Name(), prefix); ok && entry.Type().IsRegular() {
			version, err := strconv.Atoi(suffix)
			if err == nil && version >= 0 && version < saved && suffix == strconv.Itoa(version) {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
}

func incompatibleState(ctx context.Context, path string, version int) *IncompatibleState {
	result := &IncompatibleState{Path: path, Have: version, Want: schemaVersion}
	copyPath := backupPath(path, schemaVersion)
	info, err := os.Lstat(copyPath)
	if err != nil || !info.Mode().IsRegular() {
		return result
	}
	db, err := openDB(copyPath, url.Values{"mode": {"ro"}, "immutable": {"1"}})
	if err != nil {
		return result
	}
	defer func() { _ = db.Close() }()
	var format int
	var check string
	if db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&format) == nil && format == schemaVersion &&
		db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check) == nil && check == "ok" {
		result.Copy, result.CopyAt = copyPath, info.ModTime().UTC()
	}
	return result
}
