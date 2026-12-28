package antigravity

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/HectorCortes/haro/internal/agent"
)

func settingsFor(t *testing.T, in agent.Invocation) (string, permissions) {
	t.Helper()
	perms, err := buildPermissions(in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := perms.settingsJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(data), perms
}

func TestArgs(t *testing.T) {
	in := agent.Invocation{Model: "gemini-helium-low", Effort: "low", Session: "conv-1", Worktree: "/w", Checkout: "/c", Git: []string{"log"}}
	args := (Adapter{}).Args(in)
	for _, bad := range []string{"-p", "--dangerously-skip-permissions", "--dangerously-bypass-approvals-and-sandbox"} {
		if strings.Contains(strings.Join(args, " "), bad) {
			t.Errorf("arguments contain %q: %v", bad, args)
		}
	}
	want := []string{"--output-format", "stream-json", "--no-server", "--mode", "accept-edits", "--model", "gemini-helium-low", "--effort", "low", "--conversation", "conv-1"}
	if got := strings.Join(args[:len(want)], "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("want %v\ngot %v", want, args)
	}
	settings := args[len(want)+1]
	if args[len(want)] != "--settings" || !json.Valid([]byte(settings)) {
		t.Fatalf("settings: %v", args)
	}
	for _, rule := range []string{`"command(git log)"`, `"read_file(/w)"`, `"write_file(/w)"`, `"read_file(/c)"`, `"write_file(/c)"`} {
		if !strings.Contains(settings, rule) {
			t.Errorf("settings missing %s: %s", rule, settings)
		}
	}
	// Without a model, effort or session, those arguments are absent.
	plain := strings.Join((Adapter{}).Args(agent.Invocation{}), " ")
	for _, arg := range []string{"--model", "--effort", "--conversation"} {
		if strings.Contains(plain, arg) {
			t.Errorf("unexpected %s: %s", arg, plain)
		}
	}
}

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		in   agent.Invocation
		want string
	}{
		{agent.Invocation{Agent: "build"}, "agent setting"},
		{agent.Invocation{Allow: []string{"-command(x)"}}, "invalid rule"},
		{agent.Invocation{Allow: []string{"command("}}, "invalid rule"},
		{agent.Invocation{Allow: []string{"command"}}, "needs a target"},
		{agent.Invocation{Allow: []string{"read_file"}}, ""},
		{agent.Invocation{Allow: []string{"write_file(*)"}}, ""},
		{agent.Invocation{Allow: []string{"command(regex:git (push|pull))"}}, ""},
		{agent.Invocation{Allow: []string{"command(regex:[)"}}, "error parsing regexp"},
		{agent.Invocation{Allow: []string{"command(regex:)"}}, "empty"},
		{agent.Invocation{Allow: []string{"read_url(https://example.com)"}}, ""},
		{agent.Invocation{Allow: []string{"mcp(server)"}}, ""},
		{agent.Invocation{Allow: []string{"unknown(x)"}}, "invalid rule"},
	} {
		err := (Adapter{}).Check(c.in)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: want %q, got %v", c.in, c.want, err)
		}
	}
}

func TestScratchAndUsable(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a[b", "a-b"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a := Adapter{}
	if got := a.Usable([]agent.Access{{Path: dir + "/a*", Mode: agent.Read}, {Path: dir + "/a?", Mode: agent.Write}, {Path: dir + "/a-b", Mode: agent.Read}, {Command: "ls *", Mode: agent.Run}}); len(got) != 2 {
		t.Errorf("usable: %+v", got)
	}
	usable, note := a.Scratch(agent.Invocation{Worktree: "/w", Scratch: dir + "/a-b", Allow: []string{"read_file"}})
	if !usable || !strings.Contains(note, "read_file, write_file and edit_file") || !strings.Contains(note, "even if they are not in that list") {
		t.Errorf("usable %v, note %q", usable, note)
	}
	usable, note = a.Scratch(agent.Invocation{Scratch: dir + "/a*"})
	if usable || note == "" {
		t.Errorf("wildcard scratch: usable %v, note %q", usable, note)
	}
}

func TestPrice(t *testing.T) {
	a := Adapter{}
	builtin := map[string]agent.Price{
		"gemini-helium":     {Input: 1.50, Output: 7.50, CacheRead: 0.075},
		"gemini-4-hydrogen": {Input: 1.50, Output: 7.50, CacheRead: 0.075},
		"gemini-4-neon":     {Input: 3.00, Output: 15.00, CacheRead: 0.15},
		"gemini-4-carbon":   {Input: 4.00, Output: 20.00, CacheRead: 0.20},
		"gemini-4-argon":    {Input: 4.00, Output: 20.00, CacheRead: 0.20},
		"claude-opus-5-5":   {Input: 4.00, Output: 20.00, CacheRead: 0.20},
		"claude-sonnet-5-5": {Input: 2.00, Output: 10.00, CacheRead: 0.10},
		"gemini-3.8-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
		"gemini-3.7-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
		"gemini-3.6-flash":  {Input: 1.50, Output: 7.50, CacheRead: 0.15},
	}
	for model, want := range builtin {
		for _, suffix := range []string{"", "-low", "-medium", "-high", "-xhigh", "-max"} {
			got, ok := a.Price(model+suffix, nil)
			if !ok || got != want {
				t.Errorf("price %q: want %v, got %v (known %v)", model+suffix, want, got, ok)
			}
		}
	}
	for _, model := range []string{"gemini-3.1-pro-preview", "gemini-3.1-pro-preview-low", "gemini-pro-orchestrator", "gemini-pro-orchestrator-high", "unknown", "unknown-low", ""} {
		if got, ok := a.Price(model, nil); ok {
			t.Errorf("price %q: want unknown, got %v", model, got)
		}
	}
	base := agent.Price{Input: 1, Output: 2, CacheRead: 3}
	exact := agent.Price{Input: 4, Output: 5, CacheRead: 6}
	for _, c := range []struct {
		name, model string
		overrides   map[string]agent.Price
		want        agent.Price
		known       bool
	}{
		{"base override", "gemini-helium-low", map[string]agent.Price{"gemini-helium": base}, base, true},
		{"exact override wins", "gemini-helium-low", map[string]agent.Price{"gemini-helium": base, "gemini-helium-low": exact}, exact, true},
		{"other effort uses base override", "gemini-helium-high", map[string]agent.Price{"gemini-helium": base, "gemini-helium-low": exact}, base, true},
		{"built-in base with new exact", "gemini-helium", map[string]agent.Price{"gemini-helium-low": exact}, builtin["gemini-helium"], true},
		{"new model base override", "my-new-model-high", map[string]agent.Price{"my-new-model": base}, base, true},
		{"new model exact only", "my-new-model-high", map[string]agent.Price{"my-new-model-low": exact}, agent.Price{}, false},
		{"zero price", "zero-model-low", map[string]agent.Price{"zero-model": {}}, agent.Price{}, true},
		{"override unpriced model", "gemini-pro-orchestrator", map[string]agent.Price{"gemini-pro-orchestrator": exact}, exact, true},
	} {
		got, ok := a.Price(c.model, c.overrides)
		if ok != c.known || got != c.want {
			t.Errorf("%s: want %v known=%v, got %v known=%v", c.name, c.want, c.known, got, ok)
		}
	}
}

func TestPriceCost(t *testing.T) {
	p := agent.Price{Input: 1.50, Output: 7.50, CacheRead: 0.075}
	for _, tokens := range []agent.Tokens{
		{},
		{agent.InputTokens: 1, agent.OutputTokens: 2},
		{agent.InputTokens: 1, agent.CacheReadTokens: 3},
		{agent.OutputTokens: 2, agent.CacheReadTokens: 3},
	} {
		if cost, ok := p.Cost(tokens); ok {
			t.Errorf("cost of %v: want unknown, got %v", tokens, cost)
		}
	}
	cost, ok := p.Cost(agent.Tokens{agent.InputTokens: 1_000_000, agent.OutputTokens: 1_000_000, agent.CacheReadTokens: 1_000_000})
	if !ok || math.Abs(cost-(1.50+7.50+0.075)) > 1e-12 {
		t.Errorf("cost: want %v, got %v (known %v)", 1.50+7.50+0.075, cost, ok)
	}
	zero, ok := (agent.Price{}).Cost(agent.Tokens{agent.InputTokens: 0, agent.OutputTokens: 0, agent.CacheReadTokens: 0})
	if !ok || zero != 0 {
		t.Errorf("zero cost: want 0, got %v (known %v)", zero, ok)
	}
}

func TestNotWord(t *testing.T) {
	for _, word := range []string{"main", "m", `"a b"`, "ñandú", "a-b", "a]b"} {
		re, err := regexp.Compile("^(?:" + notWord(word) + ")$")
		if err != nil {
			t.Fatalf("%q: %v: %s", word, err, notWord(word))
		}
		if re.MatchString(word) {
			t.Errorf("notWord(%q) matched itself", word)
		}
		runes := []rune(word)
		for i := 1; i < len(runes); i++ {
			prefix := string(runes[:i])
			if !re.MatchString(prefix) {
				t.Errorf("notWord(%q) did not match prefix %q", word, prefix)
			}
		}
		if re.MatchString(word + " x") {
			t.Errorf("notWord(%q) matched it with more words", word)
		}
		for _, longer := range []string{word + "x", word + "é"} {
			if !re.MatchString(longer) {
				t.Errorf("notWord(%q) did not match longer %q", word, longer)
			}
		}
		// Every non-ASCII rune and another word must match when they differ.
		for _, other := range []string{"ñandó", "other", "a_b", "a]c"} {
			if other != word && !re.MatchString(other) {
				t.Errorf("notWord(%q) did not match other %q", word, other)
			}
		}
	}
}

func TestNotAnyAgreesWithSet(t *testing.T) {
	set := []string{"origin", "main", `"a b"`, "ñ"}
	re, err := regexp.Compile("^(?:" + notAny(set) + ")$")
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range set {
		if re.MatchString(word) {
			t.Errorf("matched excluded %q", word)
		}
	}
	for _, word := range []string{"orig", "origin2", "mainx", `"a c"`, "ñandú", "x"} {
		if !re.MatchString(word) {
			t.Errorf("did not match %q", word)
		}
	}
}

func TestRuleMatchingFollowsTheCLI(t *testing.T) {
	settings := func(allow, ask, deny []string) string {
		data, _ := permissions{Allow: allow, Ask: ask, Deny: deny}.settingsJSON()
		return string(data)
	}
	for _, c := range []struct {
		name, settings, target, want string
	}{
		{"plain is a prefix", settings([]string{"command(git status)"}, nil, nil), "git status -s", "allow"},
		{"plain needs the words", settings([]string{"command(git status)"}, nil, nil), "git statusx", "ask"},
		{"ask prevails", settings([]string{"command(git status)"}, []string{"command(regex:git status .*)"}, nil), "git status -s", "ask"},
		{"ask does not match shorter", settings([]string{"command(git status)"}, []string{"command(regex:git status .*)"}, nil), "git status", "allow"},
		{"compound part by part", settings([]string{`command(printf "a b")`, "command(git status)"}, nil, nil), `printf "a b" && git status`, "allow"},
		{"regex words from the start", settings(nil, []string{"command(regex:echo one.*)"}, nil), "echo onetwo", "ask"},
		{"regex does not need an end", settings([]string{"command(regex:^printf alpha$)"}, nil, nil), "printf alpha beta", "allow"},
		{"regex needs a word more", settings([]string{"command(git status)"}, []string{"command(regex:git status .*)"}, nil), "git status", "allow"},
		{"invalid regex is ignored", settings([]string{"command(regex:[)"}, nil, nil), "echo hi", "ask"},
		{"invalid regex in ask is ignored", settings([]string{"command(*)"}, []string{"command(regex:[)"}, nil), "echo hi", "allow"},
		{"quoted word", settings([]string{`command(regex:ls "a\sb")`}, nil, nil), `ls "a b"`, "allow"},
		{"deny before ask before allow", settings([]string{"command(*)"}, []string{"command(*)"}, []string{"command(rm)"}), "rm x", "deny"},
		{"plain wildcard allows all", settings([]string{"command(*)"}, nil, nil), "echo hi > f.txt", "allow"},
		{"exact text with redirection", settings([]string{"command(echo hi > f.txt)"}, nil, nil), "echo hi > f.txt", "allow"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Simulate(c.settings, "command", c.target); got != c.want {
				t.Errorf("command %q: want %s, got %s", c.target, c.want, got)
			}
		})
	}
	for _, c := range []struct{ name, setting, kind, file, want string }{
		{"read folder covers children", settings([]string{"read_file(/ext)"}, nil, nil), "read_file", "/ext/a/b", "allow"},
		{"read folder not sibling", settings([]string{"read_file(/ext)"}, nil, nil), "read_file", "/ext2/a", "ask"},
		{"write file covers edit_file", settings([]string{"write_file(/ext)"}, nil, nil), "edit_file", "/ext/a", "allow"},
		{"write does not cover read", settings([]string{"read_file(/ext)"}, nil, nil), "edit_file", "/ext/a", "ask"},
	} {
		if got := Simulate(c.setting, c.kind, c.file); got != c.want {
			t.Errorf("%s: want %s, got %s", c.name, c.want, got)
		}
	}
}
