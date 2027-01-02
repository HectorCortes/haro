// Package lock provides a cross-process lock that the operating system
// releases when its holder dies.
package lock

import (
	"context"
	"errors"
	"os"
	"time"
)

// Lock is a held lock.
type Lock struct{ f *os.File }

// Try takes the lock at path. It reports false when another process holds it.
func Try(path string) (*Lock, bool, error) {
	return try(path, os.O_CREATE|os.O_RDWR)
}

func try(path string, flags int) (*Lock, bool, error) {
	f, err := os.OpenFile(path, flags, 0o600)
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

// Held checks an existing lock without creating its file.
func Held(path string) (bool, error) {
	l, ok, err := try(path, os.O_RDWR)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if ok {
		l.Release()
	}
	return !ok && err == nil, err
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
