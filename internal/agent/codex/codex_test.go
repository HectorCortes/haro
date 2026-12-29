package codex

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func TestPrices(t *testing.T) {
	// input, cached input, cache write (0 for none) and output
	for model, want := range map[string][4]float64{
		"gpt-5.6-sol": {5, 0.5, 6.25, 30}, "gpt-5.6-terra": {2, 0.2, 2.5, 12}, "gpt-5.6-luna": {0.2, 0.02, 0.25, 1.2},
		"gpt-5.5": {5, 0.5, 0, 30}, "gpt-5.4": {2.5, 0.25, 0, 15}, "gpt-5.4-mini": {0.75, 0.075, 0, 4.5},
		"gpt-6.3-astra": {8, 0.4, 10, 40}, "gpt-6.2-astra": {8, 0.4, 10, 40}, "gpt-6-astra": {10, 1, 12.5, 50},
		"gpt-6.2-sol": {2, 0.1, 2.5, 10}, "gpt-6.1-sol": {2, 0.1, 2.5, 10}, "gpt-6-sol": {2, 0.2, 2.5, 10},
		"gpt-6.1-terra": {1, 0.05, 1.25, 5}, "gpt-6-luna": {0.1, 0.01, 0.125, 0.5},
	} {
		p, ok := Adapter{}.Price(model, nil)
		write := 0.0
		if p.CacheWrite != nil {
			write = *p.CacheWrite
		}
		if got := [4]float64{p.Input, p.CacheRead, write, p.Output}; !ok || got != want {
			t.Errorf("%s: %v %v", model, got, ok)
		}
		if limit := p.LongRequest; (limit == 272_000) == (model == "gpt-5.4-mini") {
			t.Errorf("%s: limit %d", model, limit)
		}
		cost, _ := p.Cost(agent.Tokens{agent.InputTokens: 1e6, agent.OutputTokens: 0, agent.CacheReadTokens: 0, agent.CacheWriteTokens: 1e6})
		if write == 0 {
			write = p.Input
		}
		if math.Abs(cost-p.Input-write) > 1e-9 {
			t.Errorf("%s: cost %g", model, cost)
		}
	}
	if len(prices) != 14 {
		t.Errorf("%d models", len(prices))
	}
	for _, unknown := range []string{"", "gpt-5.6-luna-high", "gpt-9"} {
		if _, ok := (Adapter{}).Price(unknown, nil); ok {
			t.Errorf("%q has a price", unknown)
		}
	}
	over := map[string]agent.Price{"gpt-5.6-luna": {Input: 1}}
	if p, ok := (Adapter{}).Price("gpt-5.6-luna", over); !ok || p.Input != 1 || p.LongRequest != 272_000 {
		t.Errorf("override %+v", p)
	}
}

func TestCheckAndArgs(t *testing.T) {
	a := Adapter{}
	for _, ok := range []string{"apply_patch", "Bash(go test *)", "mcp__x__*"} {
		if err := a.Check(agent.Invocation{Allow: []string{ok}}); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"Edit", "Bash", "Bash()", "Read(*)", "command(ls)"} {
		if a.Check(agent.Invocation{Allow: []string{bad}}) == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	if a.Check(agent.Invocation{Agent: "build"}) == nil {
		t.Error("agent was accepted")
	}
	args := strings.Join(a.Args(agent.Invocation{Session: "s-1", Haro: "/a b/it's", Env: nil,
		Access: []agent.Access{{Path: `/q"\x`, Mode: agent.Write}, {Path: "/r", Mode: agent.Read}}}), "\n")
	for _, part := range []string{"exec\nresume\n--json\n", "\ns-1\n-", `writable_roots=["/q\"\\x"]`, `'/a b/it'\\''s' hook codex `, "\napprovals_reviewer=\"user\"\n", "\nsandbox_workspace_write.network_access=false\n"} {
		if !strings.Contains(args, part) {
			t.Errorf("missing %q in %s", part, args)
		}
	}
	for _, part := range []string{"dangerously", "danger-full-access", "hooks.state"} {
		if strings.Contains(args, part) {
			t.Errorf("%q in %s", part, args)
		}
	}
	// A configuration of rg can name programs to run.
	if env := a.Env(agent.Invocation{}); !slices.Contains(env, "RIPGREP_CONFIG_PATH=") {
		t.Errorf("env %q", env)
	}
	if len(a.Usable([]agent.Access{{Path: "/a\nb"}, {Path: "/a\xff"}, {Path: "/a*"}, {Command: "x\ny"}})) != 2 {
		t.Error("usable")
	}
}

func TestVersion(t *testing.T) {
	for agentName, ok := range map[string]bool{"haro/0.180.0 (Linux)": true, "codex_cli_rs/1.0.0 (x)": true, "haro/0.179.9": false, "haro/0.152.1": false, "haro": false} {
		if (checkVersion(agentName) == nil) != ok {
			t.Errorf("%s", agentName)
		}
	}
}
