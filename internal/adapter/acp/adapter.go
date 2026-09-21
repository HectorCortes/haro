package acp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HectorCortes/haro/internal/adapter"
)

// ProtocolVersion is the ACP protocol version implemented by this adapter.
const ProtocolVersion = 1

// MaxFrameSize bounds one framed JSON-RPC message, including neither headers
// nor the framing delimiter.
const MaxFrameSize = 1 << 20

// MaxMessageSize is kept as a descriptive alias for callers that reason about
// ACP messages rather than their wire frame.
const MaxMessageSize = MaxFrameSize

// Adapter is the direct, stdio ACP adapter. The executable and argv are kept
// separate so no shell command can be assembled accidentally.
type Adapter struct {
	executable string
	argv       []string
	env        map[string]string
	timeout    time.Duration
	neg        adapter.Capabilities
	initd      bool
	client     *client
	mu         sync.Mutex
	initMu     sync.Mutex
}

// NewAdapter creates an ACP adapter with a direct executable, ordered argv,
// explicit environment, and bounded initialization/session timeout.
func NewAdapter(executable string, argv []string, env map[string]string, timeout time.Duration) *Adapter {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	return &Adapter{
		executable: executable,
		argv:       append([]string(nil), argv...),
		env:        cloneEnv(env),
		timeout:    timeout,
	}
}

// Probe only inspects the configured launch target. It never starts a
// provider process.
func (a *Adapter) Probe(_ context.Context) (adapter.ProbeResult, error) {
	return adapter.ProbeResult{
		Available: isExecutableProgram(a.executable),
		Version:   "acp",
		Capabilities: adapter.Capabilities{
			ProtocolVersion: ProtocolVersion,
		},
	}, nil
}

// Initialize starts one provider subprocess and performs exactly one ACP
// initialize exchange before any session method is sent.
func (a *Adapter) Initialize(ctx context.Context, core adapter.Capabilities) (adapter.Capabilities, error) {
	a.initMu.Lock()
	defer a.initMu.Unlock()
	a.mu.Lock()
	if a.initd {
		neg := a.neg
		a.mu.Unlock()
		return neg, nil
	}
	a.mu.Unlock()
	if !isExecutableProgram(a.executable) {
		return adapter.Capabilities{}, errors.New("process_start_failed: executable is not a valid executable program")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	initCtx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	c, err := startClient(ctx, a.executable, a.argv, explicitEnv(a.env))
	if err != nil {
		return adapter.Capabilities{}, err
	}
	result, err := c.request(initCtx, "initialize", TranslateInitialize(core))
	if err != nil {
		c.close()
		return adapter.Capabilities{}, fmt.Errorf("initialize: %w", err)
	}
	var response struct {
		ProtocolVersion   int            `json:"protocolVersion"`
		AgentCapabilities map[string]any `json:"agentCapabilities"`
	}
	if err := unmarshalExact(result, &response, "protocolVersion", "agentCapabilities"); err != nil {
		c.close()
		return adapter.Capabilities{}, fmt.Errorf("protocol: invalid initialize result: %w", err)
	}
	if response.ProtocolVersion != ProtocolVersion || response.AgentCapabilities == nil {
		c.close()
		return adapter.Capabilities{}, errors.New("protocol: invalid or unsupported initialize capabilities")
	}
	agent := FromACP(response.AgentCapabilities)
	if err := validateCapabilities(response.AgentCapabilities); err != nil {
		c.close()
		return adapter.Capabilities{}, fmt.Errorf("protocol: invalid agent capabilities: %w", err)
	}
	if _, present := response.AgentCapabilities["protocolVersion"]; !present {
		agent.ProtocolVersion = response.ProtocolVersion
	}
	if agent.ProtocolVersion != core.ProtocolVersion {
		c.close()
		return adapter.Capabilities{}, fmt.Errorf("protocol: version mismatch: core %d provider %d", core.ProtocolVersion, agent.ProtocolVersion)
	}
	neg, err := adapter.Negotiate(core, agent)
	if err != nil {
		c.close()
		return adapter.Capabilities{}, fmt.Errorf("protocol: %w", err)
	}
	c.mu.Lock()
	a.client = c
	a.neg = neg
	a.initd = true
	c.mu.Unlock()
	c.mu.Lock()
	c.permission = neg.Permission
	c.mu.Unlock()
	return neg, nil
}

// NewSession creates the provider session only after Initialize succeeded.
func (a *Adapter) NewSession(ctx context.Context, bundle adapter.SessionBundle, host adapter.SessionHost) (adapter.Session, error) {
	a.mu.Lock()
	initialized, c, neg := a.initd, a.client, a.neg
	a.mu.Unlock()
	if !initialized || c == nil {
		return nil, adapter.ErrNotInitialized
	}
	return newSession(ctx, c, bundle, host, neg, a.timeout)
}

// Close ends the owned provider process. It is intentionally not part of the
// generic adapter contract; brokers normally close through Session.Cancel.
func (a *Adapter) Close() {
	a.mu.Lock()
	c := a.client
	a.mu.Unlock()
	if c != nil {
		c.close()
	}
}

func isExecutableProgram(path string) bool {
	if path == "" || filepath.Base(path) == "README.sh" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(path))
	if base == "requirements.txt" || base == "cmakelists.txt" || strings.HasSuffix(base, ".md") || strings.HasSuffix(base, ".mdx") {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	header := make([]byte, 4)
	n, err := f.Read(header)
	if err != nil && n == 0 {
		return false
	}
	return (n == 4 && string(header) == "\x7fELF") || (n >= 2 && string(header[:2]) == "#!")
}

func cloneEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = value
	}
	return out
}

func explicitEnv(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}

func validateCapabilities(capabilities map[string]any) error {
	for key, value := range capabilities {
		switch key {
		case "protocolVersion":
			number, ok := value.(float64)
			if !ok || number < 0 || number != math.Trunc(number) {
				if _, ok := value.(int); !ok {
					return fmt.Errorf("protocolVersion must be an integer")
				}
			}
		case "permission", "terminal", "loadSession":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("%s must be boolean", key)
			}
		default:
			if !strings.HasPrefix(key, "_") {
				return fmt.Errorf("unknown capability %q", key)
			}
		}
	}
	return nil
}
