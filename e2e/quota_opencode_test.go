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
	"strings"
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

func TestQuotaOpenCodeKeyFile(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	home := filepath.Dir(p.dir)
	path := filepath.Join(home, ".config", "haro", "opencode-go.key")
	writeKey := func(path, value string, mode os.FileMode) {
		t.Helper()
		p.write(path, value)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	baseEnv := p.env
	p.env = nil
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "HOME=") {
			p.env = append(p.env, kv)
		}
	}
	quotaProxy(t, p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testQuotaKey {
			t.Error("unexpected authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"usage":{"rolling":{"percent":42}}}`)
	}))
	check := func(reason, message string) {
		t.Helper()
		v := p.ok("quota")
		want(t, "key reason", get(v, "clis.3.reason"), reason)
		if message != "" {
			contains(t, "key message", get(v, "clis.3.message"), message)
		}
		if reason == "" {
			want(t, "usage", get(v, "clis.3.windows.0.used_percent"), "42")
		}
		lacks(t, "answer", dump(v), testQuotaKey)
	}
	check("no_key", path)
	writeKey(path, " \t\n", 0o600)
	check("no_key", "is empty")
	writeKey(path, strings.Repeat("x", 4097), 0o600)
	check("key_unusable", "does not hold one key")
	writeKey(path, "x\ny", 0o600)
	check("key_unusable", "does not hold one key")
	writeKey(path, testQuotaKey+"\r\n", 0o644)
	check("key_unusable", "chmod 600")
	baseEnv = p.env
	p.env = append(p.env, "HARO_KEY_OPENCODE_GO=  "+testQuotaKey+" ")
	check("", "")
	p.env = baseEnv
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	check("", "")
	writeKey(path, "different-invented-key", 0o600)
	p.env = append(baseEnv, "HARO_KEY_OPENCODE_GO="+testQuotaKey)
	check("", "")
	writeKey(path, testQuotaKey, 0o600)
	p.env = append(baseEnv, "XDG_CONFIG_HOME=relative")
	check("", "")
	config := filepath.Join(home, "xdg")
	p.env = append(baseEnv, "XDG_CONFIG_HOME="+config)
	xdgKey := filepath.Join(config, "haro", "opencode-go.key")
	check("no_key", xdgKey)
	if err := os.MkdirAll(filepath.Dir(xdgKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".missing", xdgKey); err != nil {
		t.Fatal(err)
	}
	check("no_key", xdgKey)
	writeKey(path+".missing", testQuotaKey, 0o644)
	check("key_unusable", "chmod 600 '"+xdgKey+"'")
	if err := os.Chmod(xdgKey, 0o600); err != nil {
		t.Fatal(err)
	}
	check("", "")
	p.env = append(baseEnv, "XDG_CONFIG_HOME="+filepath.Dir(p.dir)+"/my repo")
	writeKey(filepath.Join(p.dir, "haro"), "file in place of a folder", 0o600)
	check("key_unusable", "cannot read")
	if err := os.Remove(xdgKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(xdgKey, 0o700); err != nil {
		t.Fatal(err)
	}
	p.env = append(baseEnv, "XDG_CONFIG_HOME="+config)
	check("key_unusable", "is not a file")
	p.env = append(baseEnv, "HOME=")
	check("no_key", "cannot find your home folder")
}

func TestQuotaKeyStaysInHaro(t *testing.T) {
	t.Parallel()
	for _, file := range []bool{false, true} {
		t.Run(fmt.Sprintf("file=%t", file), func(t *testing.T) {
			t.Parallel()
			testQuotaKeyStaysInHaro(t, file)
		})
	}
}

func testQuotaKeyStaysInHaro(t *testing.T, file bool) {
	t.Helper()
	p := newProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode, model: opencode-go/model}], instructions: steps/implement.md}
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
	quotaProxy(t, p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testQuotaKey {
			t.Error("unexpected authorization")
		}
		_, _ = io.WriteString(w, `{"usage":{"rolling":{"percent":42}}}`)
	}))
	p.env = append(p.env, "OPENCODE_API_KEY=existing-key")
	if file {
		path := filepath.Join(filepath.Dir(p.dir), ".config", "haro", "opencode-go.key")
		p.write(path, testQuotaKey)
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		p.env = append(p.env, "HARO_KEY_OPENCODE_GO="+testQuotaKey)
	}
	id, wt, _ := p.start()
	lacks(t, "detached output", dump(p.ok("step", "run", id, "implement", "--detach")), testQuotaKey)
	v := p.ok("step", "wait", id, "implement")
	want(t, "agent's key environment", get(v, "status"), "awaiting_close")
	want(t, "quota obtained", get(v, "usage.quota.0.windows.0.used_percent"), "42")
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
