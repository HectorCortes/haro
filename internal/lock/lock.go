// Package lock provides a cross-process lock that the operating system
// releases when its holder dies.
package lock

import (
	"context"
	"os"
	"time"
)

// Lock is a held lock.
type Lock struct{ f *os.File }

// Try takes the lock at path. It reports false when another process holds it.
func Try(path string) (*Lock, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	ok, err := tryLock(f)
	if err != nil || !ok {
		_ = f.Close()
		return nil, false, err
	}
	return &Lock{f: f}, true, nil
}

// Wait takes the lock at path, waiting while another process holds it.
func Wait(ctx context.Context, path string) (*Lock, error) {
	for {
		l, ok, err := Try(path)
		if ok || err != nil {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Release frees the lock.
func (l *Lock) Release() { _ = l.f.Close() }
