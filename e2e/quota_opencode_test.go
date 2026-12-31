//go:build !windows

package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

const testQuotaKey = "private-test-opencode-go-key"

// quotaProxy routes the real OpenCode hostname to a test TLS server.
func quotaProxy(t *testing.T, p *proj, handler http.Handler) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"opencode.ai"},
		NotBefore:    time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := p.fake + "/opencode-test.pem"
	p.write(certFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	target := httptest.NewUnstartedServer(handler)
	target.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	target.StartTLS()
	t.Cleanup(target.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if r.Host != "opencode.ai:443" || len(r.Header.Values("Authorization")) > 0 {
			t.Errorf("proxy received an unexpected request: %s %s", r.Method, r.Host)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		upstream, err := net.DialTimeout("tcp", target.Listener.Addr().String(), time.Second)
		if err != nil {
			t.Error(err)
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		defer func() { _ = upstream.Close() }()
		client, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = client.Close() }()
		_, _ = buffered.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
		_ = buffered.Flush()
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		<-sent
	}))
	t.Cleanup(proxy.Close)
	// In macOS, a module that declares a Go before 1.27 ignores SSL_CERT_FILE by default.
	p.env = append(p.env, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=", "SSL_CERT_FILE="+certFile, "GODEBUG=x509sslcertoverrideplatform=1")
	return proxy.URL
}

func TestQuotaOpenCodeGo(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	var status, count atomic.Int32
	status.Store(http.StatusOK)
	proxyURL := quotaProxy(t, p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != http.MethodGet || r.Host != "opencode.ai" || r.URL.RequestURI() != "/inference/go/v1/usage" ||
			r.Header.Get("Authorization") != "Bearer "+testQuotaKey {
			t.Error("unexpected OpenCode request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Location", "https://opencode.ai/another")
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, `{"email":"private@example.invalid","usage":{"weekly":{"status":"ok","percent":120,"resetsAt":"2099-01-04T02:33:40Z"},"rolling":{"status":"ok","percent":30.12,"resetsAt":"2099-01-02T00:00:00Z"},"monthly":{"status":"ok","percent":201}}}`)
	}))
	probe := &http.Client{Transport: &http.Transport{}, Timeout: time.Second}
	defer probe.CloseIdleConnections()
	response, err := probe.Get(proxyURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	want(t, "plain probe is rejected", strconv.Itoa(response.StatusCode), strconv.Itoa(http.StatusBadRequest))
	want(t, "without key", get(p.ok("quota"), "clis.3.reason"), "no_key")
	want(t, "no request without key", fmt.Sprint(count.Load()), "0")
	p.env = append(p.env, "HARO_KEY_OPENCODE_GO="+testQuotaKey)
	p.showUsage()
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	want(t, "other provider", get(p.step("awaiting_close", id, "implement"), "usage.quota.0.reason"), "other_provider")
	want(t, "no request for other provider", fmt.Sprint(count.Load()), "0")
	want(t, "Go provider", get(p.step("awaiting_close", id, "implement", "--model", "opencode-go/model"), "usage.quota.0.windows.0.used_percent"), "30.1")
	for _, c := range []struct {
		status int
		reason string
	}{
		{http.StatusOK, ""}, {http.StatusUnauthorized, "key_rejected"}, {http.StatusForbidden, "no_plan"},
		{http.StatusInternalServerError, "failed"}, {http.StatusFound, "failed"},
	} {
		status.Store(int32(c.status))
		before := count.Load()
		v := p.ok("quota")
		want(t, strconv.Itoa(c.status), get(v, "clis.3.reason"), c.reason)
		want(t, "one request", fmt.Sprint(count.Load()-before), "1")
		lacks(t, "secrets", dump(v), testQuotaKey, "private@example.invalid")
		if c.status == http.StatusOK {
			want(t, "rolling with reset", get(v, "clis.3.windows.0.window")+" "+get(v, "clis.3.windows.0.resets_at"), "rolling 2099-01-02T00:00:00Z")
			want(t, "weekly clamped", get(v, "clis.3.windows.1.used_percent"), "100")
			want(t, "invalid monthly", get(v, "clis.3.windows.2.reason")+get(v, "clis.3.windows.2.used_percent"), "not_understood")
		}
	}
}

func TestQuotaKeyStaysInHaro(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode, model: p/m}], instructions: steps/implement.md}
  - {id: check, type: command, depends_on: [implement], run: 'test -z "${HARO_KEY_OPENCODE_GO+x}" && echo command-ok'}
`)
	p.write(".haro/config.yaml", `version: 1
show_usage: true
worktree:
  setup: ['test -z "${HARO_KEY_OPENCODE_GO+x}" && touch prepared']
`)
	p.write(".git/hooks/pre-commit", `#!/bin/sh
test -z "${HARO_KEY_OPENCODE_GO+x}" && touch "$FAKE/commit-hook-ran"
`)
	if err := os.Chmod(filepath.Join(p.dir, ".git/hooks/pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.agent("implement", `if [ -n "${HARO_KEY_OPENCODE_GO+x}" ] || [ "$OPENCODE_API_KEY" != existing-key ]; then
  FAIL=unexpected-key-environment
fi
echo content > feature.txt`)
	p.env = append(p.env, "HARO_KEY_OPENCODE_GO="+testQuotaKey, "OPENCODE_API_KEY=existing-key")
	id, wt, _ := p.start()
	lacks(t, "detached output", dump(p.ok("step", "run", id, "implement", "--detach")), testQuotaKey)
	v := p.ok("step", "wait", id, "implement")
	want(t, "agent's key environment", get(v, "status"), "awaiting_close")
	lacks(t, "wait output", dump(v), testQuotaKey)
	if !isThere(wt + "/prepared") {
		t.Fatal("setup did not run")
	}
	p.ok("step", "complete", id, "implement")
	if !isThere(p.fake + "/commit-hook-ran") {
		t.Fatal("commit hook did not run")
	}
	lacks(t, "command output", dump(p.step("completed", id, "check")), testQuotaKey)
	if err := filepath.WalkDir(filepath.Join(p.dir, ".haro/state"), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() {
			lacks(t, path, p.read(path), testQuotaKey)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
