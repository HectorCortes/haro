//go:build !windows

package ipc

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tempSocketLeftovers reports any private temp sockets left in dir.
func tempSocketLeftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %q: %v", dir, err)
	}
	var leftovers []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".haro-") && strings.HasSuffix(name, ".tmp") {
			leftovers = append(leftovers, filepath.Join(dir, name))
		}
	}
	return leftovers
}

// TestListenInstallsPrivateEndpoint verifies the final endpoint is only ever
// observable as a 0600 socket and that no temp path leaks.
func TestListenInstallsPrivateEndpoint(t *testing.T) {
	dir := t.TempDir()
	ep := filepath.Join(dir, "broker.sock")
	l, err := DefaultTransport().Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = l.Close() }()

	info, err := os.Stat(ep)
	if err != nil {
		t.Fatalf("stat endpoint: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("endpoint %q is not a socket: %v", ep, info.Mode())
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("endpoint %q perm = %o, want 0600", ep, got)
	}
	if leftovers := tempSocketLeftovers(t, dir); len(leftovers) != 0 {
		t.Fatalf("temp sockets leaked after install: %v", leftovers)
	}
}

// TestListenNeverClobbersExistingEndpoint covers the exclusive-bind invariant:
// a second bind on the same endpoint fails and leaves the live endpoint and
// its temp cleanup untouched.
func TestListenNeverClobbersExistingEndpoint(t *testing.T) {
	dir := t.TempDir()
	ep := filepath.Join(dir, "broker.sock")
	first, err := net.Listen("unix", ep)
	if err != nil {
		t.Fatalf("first bind: %v", err)
	}
	defer func() { _ = first.Close() }()

	tr := DefaultTransport()
	if _, err := tr.Listen(ep); err == nil {
		t.Fatal("second Listen on a live endpoint succeeded, want exclusive-bind error")
	}
	if leftovers := tempSocketLeftovers(t, dir); len(leftovers) != 0 {
		t.Fatalf("temp sockets leaked after failed install: %v", leftovers)
	}
	// The original endpoint must still be the live one.
	conn, err := tr.DialTimeout(ep, time.Second)
	if err != nil {
		t.Fatalf("original endpoint no longer dialable: %v", err)
	}
	_ = conn.Close()
}

// TestRemoveStaleEndpointKeepsForeignNonPrivateSocket proves W-02's no-clobber
// guarantee also holds for sockets: a refused non-0600 entry is never unlinked
// by stale-endpoint recovery, so a foreign occupant is preserved.
func TestRemoveStaleEndpointKeepsForeignNonPrivateSocket(t *testing.T) {
	dir := t.TempDir()
	ep := filepath.Join(dir, "foreign.sock")
	ln, err := net.Listen("unix", ep)
	if err != nil {
		t.Fatalf("bind foreign socket: %v", err)
	}
	aside := filepath.Join(dir, "aside.sock")
	if err := os.Rename(ep, aside); err != nil {
		t.Fatalf("rename aside: %v", err)
	}
	_ = ln.Close()
	if err := os.Rename(aside, ep); err != nil {
		t.Fatalf("restore foreign socket: %v", err)
	}
	if err := os.Chmod(ep, 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(ep) }()

	RemoveStaleEndpoint(DefaultTransport(), ep)
	if _, err := os.Stat(ep); err != nil {
		t.Fatalf("foreign non-private socket was removed: %v", err)
	}
}

// TestListenRestartsAfterStaleOwnSocket covers crash recovery: a refused 0600
// socket left by a dead broker is removed and a fresh private endpoint binds.
func TestListenRestartsAfterStaleOwnSocket(t *testing.T) {
	dir := t.TempDir()
	ep := filepath.Join(dir, "broker.sock")

	// Bind, then drop the endpoint from the listener without unlinking it to
	// simulate a crashed owner: rename the bound socket aside and close, then
	// move it back as a refused socket file.
	stale, err := DefaultTransport().Listen(ep)
	if err != nil {
		t.Fatalf("initial Listen: %v", err)
	}
	aside := filepath.Join(dir, "aside.sock")
	if err := os.Rename(ep, aside); err != nil {
		t.Fatalf("rename aside: %v", err)
	}
	_ = stale.Close()
	if err := os.Rename(aside, ep); err != nil {
		t.Fatalf("restore stale: %v", err)
	}
	defer func() { _ = os.Remove(ep) }()

	tr := DefaultTransport()
	RemoveStaleEndpoint(tr, ep)
	l, err := tr.Listen(ep)
	if err != nil {
		t.Fatalf("restart after stale socket: %v", err)
	}
	defer func() { _ = l.Close() }()
	conn, err := tr.DialTimeout(ep, time.Second)
	if err != nil {
		t.Fatalf("restarted endpoint not dialable: %v", err)
	}
	_ = conn.Close()
}
