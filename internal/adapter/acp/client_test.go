package acp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
)

func writeACPFixture(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "acp-fixture.sh")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func cycleFixture(t *testing.T, marker string) string {
	t.Helper()
	// The fixture speaks the wire protocol with fixed request ids. It records
	// every request body before returning the corresponding response.
	body := fmt.Sprintf(`
log=%q
printf 'argv:%%s explicit:%%s secret:%%s\n' "$*" "$ACP_EXPLICIT" "$ACP_SECRET_SHOULD_NOT_BE_INHERITED" >> "$log"
read_frame() {
  length=""
  while IFS= read -r line; do
    line=${line%%"$(printf '\r')"}
    [ -z "$line" ] && break
    case "$line" in Content-Length:*) length=${line##Content-Length: } ;; esac
  done
  body=$(dd bs=1 count="$length" 2>/dev/null)
  printf '%%s\n' "$body" >> "$log"
}
send_frame() { body=$1; printf 'Content-Length: %%s\r\n\r\n%%s' "${#body}" "$body"; }
read_frame
send_frame '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"permission":true}}}'
read_frame
send_frame '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"fixture-session"}}'
read_frame
send_frame '{"jsonrpc":"2.0","id":3,"result":{}}'
send_frame '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"fixture-session","cursor":1,"delta":{"type":"output","text":"hello"}}}'
read_frame
send_frame '{"jsonrpc":"2.0","id":4,"result":{}}'
`, marker)
	return writeACPFixture(t, body)
}

func initializedACP(t *testing.T, executable string, env map[string]string) *Adapter {
	t.Helper()
	a := NewAdapter(executable, []string{"--fixture", "ordered"}, env, 5*time.Second)
	if _, err := a.Initialize(context.Background(), adapter.Capabilities{ProtocolVersion: 1, Permission: true}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return a
}

func TestACPManagedSessionCycleUsesDirectLaunchAndInitializesOnce(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "requests.log")
	secret := "ACP_SECRET_SHOULD_NOT_BE_INHERITED"
	t.Setenv(secret, "ambient-secret")
	binary := cycleFixture(t, marker)
	a := initializedACP(t, binary, map[string]string{"ACP_EXPLICIT": "allowed"})

	sess, err := a.NewSession(context.Background(), adapter.SessionBundle{
		Instructions:  "instructions",
		WorkspaceRoot: t.TempDir(),
	}, &testHost{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	ch, err := sess.Prompt(context.Background(), adapter.PromptInput{Text: "prompt"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var sawUpdate bool
	select {
	case ev := <-ch:
		if ev.Type == "output_delta" && strings.Contains(string(ev.Payload), "hello") {
			sawUpdate = true
		}
		if ev.Type == "failed" {
			t.Fatalf("provider cycle failed: %s", ev.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session/update was not received")
	}
	if !sawUpdate {
		t.Fatalf("session/update was not translated into an output event")
	}
	if err := sess.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	for range ch {
	}
	if got := strings.Count(readFile(t, marker), `"method":"initialize"`); got != 1 {
		t.Fatalf("initialize count = %d, want 1", got)
	}
	if strings.Contains(readFile(t, marker), "ambient-secret") {
		t.Fatal("ambient secret reached the provider")
	}
	if !strings.Contains(readFile(t, marker), `--fixture`) || !strings.Contains(readFile(t, marker), `ordered`) {
		t.Fatalf("ordered argv was not passed directly: %q", readFile(t, marker))
	}
}

func TestACPPermissionRequestRequiresNegotiationAndUsesHostDecision(t *testing.T) {
	host := &permissionTestHost{called: make(chan adapter.PermissionRequest, 1)}
	binary := writeACPFixture(t, `
read_frame() { length=""; while IFS= read -r line; do line=${line%%"$(printf '\r')"}; [ -z "$line" ] && break; case "$line" in Content-Length:*) length=${line##Content-Length: } ;; esac; done; body=$(dd bs=1 count="$length" 2>/dev/null); }
send() { body=$1; printf 'Content-Length: %s\r\n\r\n%s' "${#body}" "$body"; }
read_frame
send '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"permission":true}}}'
read_frame
send '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"permission-session"}}'
read_frame
send '{"jsonrpc":"2.0","id":3,"result":{}}'
send '{"jsonrpc":"2.0","id":50,"method":"session/request_permission","params":{"sessionId":"permission-session","kind":"write","description":"write file","options":["allow","deny"]}}'
read_frame
send '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"permission-session","cursor":1,"delta":{"type":"output","text":"permission handled"}}}'
read_frame
send '{"jsonrpc":"2.0","id":4,"result":{}}'
`)
	a := initializedACP(t, binary, nil)
	sess, err := a.NewSession(context.Background(), adapter.SessionBundle{}, host)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	ch, err := sess.Prompt(context.Background(), adapter.PromptInput{Text: "prompt"})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case req := <-host.called:
		if req.Kind != "write" || len(req.Options) != 2 {
			t.Fatalf("unexpected permission request: %+v", req)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("permission request was not delivered to host")
	}
	select {
	case ev := <-ch:
		if ev.Type != "output_delta" {
			t.Fatalf("event type = %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("permission response did not allow provider to continue")
	}
	if err := sess.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
}

func TestACPRejectsMalformedAndOversizedFraming(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "malformed header",
			body: `printf 'Content-Length: nope\r\n\r\n{}'; sleep 1`,
			want: "protocol",
		},
		{
			name: "oversized body",
			body: fmt.Sprintf(`printf 'Content-Length: %d\r\n\r\n'; dd if=/dev/zero bs=1 count=%d 2>/dev/null`, MaxFrameSize+1, MaxFrameSize+1),
			want: "oversized",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := NewAdapter(writeACPFixture(t, tc.body), nil, nil, time.Second)
			_, err := a.Initialize(context.Background(), adapter.Capabilities{ProtocolVersion: 1})
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Fatalf("Initialize error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestACPProviderDeathIsUncertainAndProducesNoSession(t *testing.T) {
	binary := writeACPFixture(t, "exit 0")
	a := NewAdapter(binary, nil, nil, time.Second)
	_, err := a.Initialize(context.Background(), adapter.Capabilities{ProtocolVersion: 1})
	if err == nil || !strings.Contains(err.Error(), "provider_died") {
		t.Fatalf("provider death error = %v, want provider_died", err)
	}
	if _, err := a.NewSession(context.Background(), adapter.SessionBundle{}, &testHost{}); err == nil {
		t.Fatal("dead provider must not create a session")
	}
}

func TestACPSessionFailAfterCloseIsSafe(t *testing.T) {
	// Deterministically drives the provider-death path against an already
	// closed event channel: fail must not send on the closed channel.
	s := &session{events: make(chan adapter.SessionEvent, 1)}
	s.closeEvents()
	s.fail(errProviderDied)
	s.fail(errProviderDied)
	select {
	case _, ok := <-s.events:
		if ok {
			t.Fatal("closed session events must stay closed")
		}
	default:
		t.Fatal("session event channel was not closed")
	}
}

func TestACPSessionFailClosesEventsExactlyOnce(t *testing.T) {
	s := &session{events: make(chan adapter.SessionEvent, 1)}
	s.fail(errProviderDied)
	s.fail(errProviderDied)
	s.closeEvents()
	var got []adapter.SessionEvent
	for ev := range s.events {
		got = append(got, ev)
	}
	if len(got) != 1 || got[0].Type != "failed" {
		t.Fatalf("events = %+v, want exactly one failed event", got)
	}
}

func TestACPUnsupportedProviderTrafficFailsClosedBeforeSessionCreation(t *testing.T) {
	binary := writeACPFixture(t, `
send() { body=$1; printf 'Content-Length: %s\r\n\r\n%s' "${#body}" "$body"; }
send '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{}}}'
sleep 0.05
send '{"jsonrpc":"2.0","method":"session/unknown","params":{}}'
sleep 1
`)
	a := NewAdapter(binary, nil, nil, time.Second)
	if _, err := a.Initialize(context.Background(), adapter.Capabilities{ProtocolVersion: 1}); err != nil {
		t.Fatalf("Initialize should complete before unsupported traffic: %v", err)
	}
	if _, err := a.NewSession(context.Background(), adapter.SessionBundle{}, &testHost{}); err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("NewSession error = %v, want fail-closed protocol error", err)
	}
}

func TestACPProbeRejectsDisguisedAndNonExecutablePaths(t *testing.T) {
	cases := []struct {
		name    string
		content string
		mode    os.FileMode
	}{
		{"requirements.txt", "requests==2.0\n", 0o644},
		{"CMakeLists.txt", "project(foo)\n", 0o755},
		{"notes.md", "# notes\n", 0o755},
		{"notes.mdx", "# notes\n", 0o755},
		{"README.sh", "#!/bin/sh\necho no\n", 0o755},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.name)
			if err := os.WriteFile(path, []byte(tc.content), tc.mode); err != nil {
				t.Fatal(err)
			}
			pr, err := NewAdapter(path, nil, nil, time.Second).Probe(context.Background())
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if pr.Available {
				t.Fatal("documentation-like path must be unavailable")
			}
		})
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type testHost struct{}

func (testHost) RequestPermission(context.Context, adapter.PermissionRequest) (adapter.PermissionDecision, error) {
	return adapter.PermissionDecision{Option: "allow"}, nil
}

type permissionTestHost struct {
	called chan adapter.PermissionRequest
}

func (h *permissionTestHost) RequestPermission(_ context.Context, req adapter.PermissionRequest) (adapter.PermissionDecision, error) {
	h.called <- req
	return adapter.PermissionDecision{Option: "allow"}, nil
}
