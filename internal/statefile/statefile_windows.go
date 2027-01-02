package statefile

import (
	"errors"

	"golang.org/x/sys/windows"
)

func readBlocked(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }

// Replacing a file that is open is refused as a lack of permission.
func renameBlocked(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func renameDurable(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
