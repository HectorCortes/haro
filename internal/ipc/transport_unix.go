//go:build !windows

package ipc

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// unixTransport implements Transport over Unix domain sockets.
type unixTransport struct{}

func defaultTransport() Transport { return unixTransport{} }

func (unixTransport) Endpoint(root string) (string, error) { return SocketPath(root) }

// Listen binds endpoint privately and atomically. net.Listen creates a Unix
// socket with the process umask (e.g. 0775 under umask 0002) and only a later
// chmod makes it private. Binding directly at endpoint would expose that
// non-private mode on the final path for a short window; a concurrent
// SocketPath derivation that observes the window sees an occupied-but-not-
// reusable entry, extends the hash prefix, and diverges from the endpoint the
// daemon actually binds (the F-02/F-05 lazy-startup race). Binding at a
// unique temp path, chmodding it, then installing it with an atomic
// rename-no-replace makes the final path either absent or a private socket, so
// every concurrent caller derives the same endpoint. The rename never
// replaces an existing entry, preserving exclusive bind. Note that the
// returned listener was created at the temp path, so its Close unlinks that
// temp path, not endpoint: callers that own the endpoint must remove it on
// shutdown (the daemon already does).
func (unixTransport) Listen(endpoint string) (net.Listener, error) {
	tmp, err := privateSocketTemp(endpoint)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("unix", tmp)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", tmp, err)
	}
	// Broker endpoints are private to the user: enforce 0600 before the socket
	// becomes reachable under its final name.
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = l.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("chmod socket %q: %w", tmp, err)
	}
	if err := renameNoReplace(tmp, endpoint); err != nil {
		_ = l.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("install socket %q: %w", endpoint, err)
	}
	return l, nil
}

// privateSocketTemp returns a unique path in endpoint's directory (same
// filesystem, so the later rename is atomic) whose full length stays within
// the 108-byte Unix socket bound, NUL included.
func privateSocketTemp(endpoint string) (string, error) {
	dir := filepath.Dir(endpoint)
	budget := 107 - len(dir) - 1
	if budget < 2 {
		return "", fmt.Errorf("endpoint directory too long for a private temp socket: %q", endpoint)
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", fmt.Errorf("socket temp entropy: %w", err)
	}
	name := ".haro-" + hex.EncodeToString(rnd[:]) + ".tmp"
	if len(name) > budget {
		name = name[:budget]
	}
	return filepath.Join(dir, name), nil
}

func (unixTransport) Dial(endpoint string) (net.Conn, error) {
	return net.Dial("unix", endpoint)
}

func (unixTransport) DialTimeout(endpoint string, d time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", endpoint, d)
}

// SocketMetadataSafe reports whether an existing endpoint file is a usable
// stale socket: regular or socket file with 0600 metadata. Foreign or
// world-readable files are never removed or reused as broker endpoints.
func socketMetadataSafe(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Mode&0o777 != 0o600 {
			return false
		}
	} else if info.Mode().Perm() != 0o600 {
		return false
	}
	return info.Mode().IsRegular() || info.Mode()&os.ModeSocket != 0
}

// RemoveStaleEndpoint removes endpoint only when it exists, has safe 0600
// metadata, and refuses connections (zombie socket recovery).
func RemoveStaleEndpoint(tr Transport, endpoint string) {
	if conn, err := tr.DialTimeout(endpoint, 250*time.Millisecond); err == nil {
		_ = conn.Close()
		return // live endpoint: never remove
	}
	if !socketMetadataSafe(endpoint) {
		return
	}
	_ = os.Remove(endpoint)
}
