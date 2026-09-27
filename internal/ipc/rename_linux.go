//go:build linux

package ipc

import "golang.org/x/sys/unix"

// renameNoReplace atomically renames oldpath to newpath, failing instead of
// replacing newpath when it already exists. RENAME_NOREPLACE preserves the
// exclusive-bind invariant: a second daemon can never clobber a live endpoint.
func renameNoReplace(oldpath, newpath string) error {
	return unix.Renameat2(unix.AT_FDCWD, oldpath, unix.AT_FDCWD, newpath, unix.RENAME_NOREPLACE)
}
