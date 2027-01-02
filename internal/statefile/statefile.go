// Package statefile reads and replaces small files that another process of Haro can
// be reading or replacing at the same time.
package statefile

import (
	"os"
	"time"
)

// patience is how long to insist. A rename takes much less.
const patience = 2 * time.Second

// Read is os.ReadFile. On Windows it waits for a rename of the file that is
// under way, because until it ends the system refuses to open it.
func Read(path string) ([]byte, error) {
	var data []byte
	err := insist(readBlocked, func() (err error) {
		data, err = os.ReadFile(path)
		return err
	})
	return data, err
}

// Rename is os.Rename. On Windows it waits for who is reading the file that it
// replaces.
func Rename(from, to string) error {
	return insist(renameBlocked, func() error { return os.Rename(from, to) })
}

// RenameDurable publishes a file whose contents have already been flushed.
func RenameDurable(from, to string) error {
	return insist(renameBlocked, func() error { return renameDurable(from, to) })
}

func insist(blocked func(error) bool, do func() error) error {
	for end := time.Now().Add(patience); ; time.Sleep(5 * time.Millisecond) {
		if err := do(); !blocked(err) || time.Now().After(end) {
			return err
		}
	}
}
