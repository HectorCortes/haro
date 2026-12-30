package codex

// Codex skips, without notice, a hook that the user has not reviewed. For one
// run it takes the state of a hook, so Haro vouches for its own two hooks, and
// only for them: this file is the only place that does it. It asks Codex for the
// hash of each, with "codex app-server". Without it Codex is not started, so
// that nothing runs only because a hook did not.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/policy"
)

// minimum is the first version in which codex exec runs the hooks of requests
// and a hook can block the tool when it fails.
var minimum = [3]int{0, 180, 0}

// sessionFlags is the source that Codex gives to what came in its arguments.
const sessionFlags = "sessionFlags"

// hookEntry is a hook as hooks/list describes it.
type hookEntry struct {
	Key     string `json:"key"`
	Hash    string `json:"currentHash"`
	Command string `json:"command"`
	Source  string `json:"source"`
	Event   string `json:"eventName"`
	Enabled bool   `json:"enabled"`
}

// trusted is what Codex answered, in Invocation.Rules.
type trusted struct {
	UserAgent string      `json:"userAgent"`
	Hooks     []hookEntry `json:"hooks"`
}

// hookCommand is what Codex runs, through a shell, for each hook.
func hookCommand(in agent.Invocation) string {
	data, _ := json.Marshal(policyFor(in))
	return "'" + strings.ReplaceAll(filepath.ToSlash(in.Haro), "'", `'\''`) + "' hook codex " + policy.Encode(data)
}

// hookArgs gives the two hooks for one run. A hook that fails, is missing or
// takes too long blocks the tool.
func hookArgs(in agent.Invocation) []string {
	value := `[{hooks=[{type="command",command=` + tomlString(hookCommand(in)) + `,timeout=10,onFailure="block"}]}]`
	return []string{"-c", "hooks." + preToolUse + "=" + value, "-c", "hooks." + permissionRequest + "=" + value}
}

// Inspect implements agent.Inspector. Codex needs it in every run.
func (Adapter) Inspect(in agent.Invocation) []string { return append(hookArgs(in), "app-server") }

// Talk implements agent.Conversation: it asks for the hash of the hooks.
func (Adapter) Talk(in agent.Invocation, r io.Reader, w io.Writer) ([]byte, error) {
	rpc := newClient(r, w)
	var t trusted
	userAgent, err := rpc.initialize()
	if err != nil {
		return nil, err
	}
	t.UserAgent = userAgent
	if err := checkVersion(t.UserAgent); err != nil {
		return nil, err
	}
	if err := rpc.send(map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	result, err := rpc.ask(2, "hooks/list", map[string]any{"cwds": []string{in.Worktree}})
	if err != nil {
		return nil, err
	}
	var list any
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, fmt.Errorf("codex app-server answered hooks/list with %w", err)
	}
	t.Hooks = hookEntries(list)
	return json.Marshal(t)
}

// hookEntries finds the hooks anywhere in an answer.
func hookEntries(v any) (found []hookEntry) {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			found = append(found, hookEntries(x)...)
		}
	case map[string]any:
		if _, ok := v["currentHash"]; ok {
			var h hookEntry
			data, _ := json.Marshal(v)
			if json.Unmarshal(data, &h) == nil {
				found = append(found, h)
			}
			return found
		}
		for _, x := range v {
			found = append(found, hookEntries(x)...)
		}
	}
	return found
}

var version = regexp.MustCompile(`/(\d+)\.(\d+)\.(\d+)`)

func checkVersion(userAgent string) error {
	m := version.FindStringSubmatch(userAgent)
	if m == nil {
		return errors.New("its version is unknown, and Haro needs Codex 0.180.0 or later")
	}
	var found [3]int
	for i := range found {
		found[i], _ = strconv.Atoi(m[i+1])
	}
	if slices.Compare(found[:], minimum[:]) < 0 {
		return fmt.Errorf("this is Codex %d.%d.%d and Haro needs 0.180.0 or later: update it", found[0], found[1], found[2])
	}
	return nil
}

// ownHooks returns the hooks that are Haro's own, one for each event, or why
// they cannot be trusted.
func ownHooks(in agent.Invocation) ([]hookEntry, error) {
	var t trusted
	if err := json.Unmarshal(in.Rules, &t); err != nil {
		return nil, errors.New("codex did not describe its hooks")
	}
	command := hookCommand(in)
	var own []hookEntry
	events := map[string]bool{}
	for _, h := range t.Hooks {
		if h.Source != sessionFlags || h.Command != command {
			continue
		}
		event := strings.ToLower(strings.ReplaceAll(h.Event, "_", ""))
		if !h.Enabled || h.Key == "" || h.Hash == "" || events[event] ||
			event != strings.ToLower(preToolUse) && event != strings.ToLower(permissionRequest) {
			return nil, errors.New("codex does not have the hooks of Haro as they were given, so it would not ask Haro")
		}
		events[event] = true
		own = append(own, h)
	}
	if len(own) != 2 {
		return nil, fmt.Errorf("codex listed %d of the 2 hooks of Haro, so it would not ask Haro: see that hooks are enabled", len(own))
	}
	return own, nil
}

// CheckRules implements agent.Inspector.
func (Adapter) CheckRules(in agent.Invocation) error {
	if in.Haro == "" {
		return errors.New("the path of the haro program is unknown, so codex could not ask it")
	}
	_, err := ownHooks(in)
	return err
}

// hookState vouches for the hooks of Haro, and returns "" when they cannot be
// trusted.
func hookState(in agent.Invocation) string {
	own, err := ownHooks(in)
	if err != nil {
		return ""
	}
	var states []string
	for _, h := range own {
		states = append(states, tomlString(h.Key)+"={trusted_hash="+tomlString(h.Hash)+"}")
	}
	return "{" + strings.Join(states, ",") + "}"
}
