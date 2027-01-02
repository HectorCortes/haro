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
