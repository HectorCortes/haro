//go:build !windows

package engine

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func worktreeFileID(file *os.File) string {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return ""
	}
	return fmt.Sprintf("%d/%d", stat.Dev, stat.Ino)
}
