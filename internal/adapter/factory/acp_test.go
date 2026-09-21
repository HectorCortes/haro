package factory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
	"github.com/HectorCortes/haro/internal/project"
)

func TestFactoryRegistersACPGenericFromDirectLaunchConfig(t *testing.T) {
	binary := writeFactoryACPFixture(t)
	cfg := &project.Config{Version: 2, Harnesses: map[string]project.HarnessConfig{
		"acp-generic": {
			Executable:     binary,
			Argv:           []string{"factory", "ordered"},
			Env:            map[string]string{"ACP_FACTORY_ENV": "configured"},
			TimeoutSeconds: 5,
		},
	}}
	mgr, err := NewManager(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	probes, err := mgr.Probe(context.Background())
	if err != nil || !probes["acp-generic"].Available {
		t.Fatalf("ACP probe = %+v, err=%v", probes["acp-generic"], err)
	}
	sess, err := mgr.NewSession(context.Background(), "acp-generic", adapter.SessionBundle{}, acpFactoryHost{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	ch, err := sess.Prompt(context.Background(), adapter.PromptInput{Text: "go"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case ev := <-ch:
		if ev.Type == "failed" {
			t.Fatalf("session failed: %s", ev.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session update not received")
	}
	if err := sess.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	log := readFactoryLog(t, binary)
	if !strings.Contains(log, "factory") || !strings.Contains(log, "ordered") || !strings.Contains(log, "configured") {
		t.Fatalf("direct ACP launch did not preserve argv/env: %q", log)
	}
}

func writeFactoryACPFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "acp-factory.sh")
	script := `#!/bin/sh
log="$(dirname "$0")/invocations.log"
printf 'argv:%s env:%s\n' "$*" "$ACP_FACTORY_ENV" >> "$log"
read_frame() {
  length=""
  while IFS= read -r line; do
    line=${line%%"$(printf '\r')"}
    [ -z "$line" ] && break
    case "$line" in Content-Length:*) length=${line##Content-Length: } ;; esac
  done
  dd bs=1 count="$length" 2>/dev/null
}
send() { body=$1; printf 'Content-Length: %s\r\n\r\n%s' "${#body}" "$body"; }
read_frame >/dev/null
send '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}'
read_frame >/dev/null
send '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"factory"}}'
read_frame >/dev/null
send '{"jsonrpc":"2.0","id":3,"result":{}}'
send '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"factory","cursor":1,"delta":{"type":"output","text":"ok"}}}'
read_frame >/dev/null
send '{"jsonrpc":"2.0","id":4,"result":{}}'
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFactoryLog(t *testing.T, binary string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "invocations.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type acpFactoryHost struct{}

func (acpFactoryHost) RequestPermission(context.Context, adapter.PermissionRequest) (adapter.PermissionDecision, error) {
	return adapter.PermissionDecision{}, adapter.ErrUnsupportedCapability
}
