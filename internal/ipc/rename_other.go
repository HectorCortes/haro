//go:build !windows && !linux

package ipc

import "os"

// renameNoReplace renames oldpath to newpath without replacing an existing
// destination. Non-Linux Unix systems expose no atomic no-replace rename in
// the portable syscall surface, so this checks and then renames. The check is
// not atomic, but the destination is an endpoint only one daemon should
// install; the fallback still keeps the final path private at all times.
func renameNoReplace(oldpath, newpath string) error {
	if _, err := os.Lstat(newpath); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(oldpath, newpath)
}
