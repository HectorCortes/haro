// Command codexsim is the fake of Codex CLI used by the end-to-end tests. It
// reads the settings that Haro gave with -c, with a reader of its own, and runs
// the hooks it finds there, as Codex does:
//   - a hook whose hash is not trusted is skipped, without notice;
//   - a tool runs when its hook fails, unless the hook says onFailure="block";
//   - without approvals_reviewer="user", a reviewer of Codex approves what no
//     hook answered;
//   - the usage of a resumed session is the one of the whole session.
//
// It also answers "app-server", with its own hash of each hook.
//
// CODEX_DO lists what the agent tries, one action per line:
//
//	run CMD          a command; outside CMD, one that the sandbox stops
//	workdir DIR      the folder of the next actions
//	patch P, delete P, move A B, shellpatch P
//	mcp SERVER TOOL, spawn, userhook REASON
//
// CODEX_SANDBOX=broken makes every command and patch need to leave the sandbox.
// CODEX_HOOK=broken makes the hooks fail, and ignored runs the tool although
// they do. CODEX_LINGER waits after the turn. CODEX_USAGE is "input cached write output" of the run; CODEX_FAIL,
// CODEX_TEXT, CODEX_SLEEP and CODEX_NO_USAGE do what they say. The file
// $FAKE/codex-app-server chooses what app-server does wrong.
// $FAKE/codex-quota.json overrides the account rate limits result.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type obj = map[string]any

func emit(v any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, "codexsim: "+message)
	os.Exit(2)
}

// toml reads one value.
type toml struct {
	s string
	i int
}

func (t *toml) space() {
	for t.i < len(t.s) && strings.IndexByte(" \t\n", t.s[t.i]) >= 0 {
		t.i++
	}
}

func (t *toml) eat(c byte) bool {
	t.space()
	if t.i < len(t.s) && t.s[t.i] == c {
		t.i++
		return true
	}
	return false
}

func (t *toml) text() string {
	var b strings.Builder
	for ; t.i < len(t.s); t.i++ {
		switch c := t.s[t.i]; c {
		case '"':
			t.i++
			return b.String()
		case '\\':
			t.i++
			switch t.s[t.i] {
			case 'u':
				n, err := strconv.ParseInt(t.s[t.i+1:t.i+5], 16, 32)
				if err != nil {
					fatal("bad escape")
				}
				b.WriteRune(rune(n))
				t.i += 4
			case '"', '\\':
				b.WriteByte(t.s[t.i])
			default:
				fatal("unknown escape")
			}
		default:
			if c < ' ' {
				fatal("control character in a string")
			}
			b.WriteByte(c)
		}
	}
	fatal("unclosed string")
	return ""
}

func (t *toml) value() any {
	switch {
	case t.eat('"'):
		return t.text()
	case t.eat('['):
		list := []any{}
		for !t.eat(']') {
			list = append(list, t.value())
			t.eat(',')
		}
		return list
	case t.eat('{'):
		table := obj{}
		for !t.eat('}') {
			var key string
			if t.eat('"') {
				key = t.text()
			} else {
				from := t.i
				for t.i < len(t.s) && t.s[t.i] != '=' && t.s[t.i] != ' ' {
					t.i++
				}
				key = t.s[from:t.i]
			}
			if !t.eat('=') {
				fatal("expected =")
			}
			table[key] = t.value()
			t.eat(',')
		}
		return table
	}
	from := t.i
	for t.i < len(t.s) && strings.IndexByte(",]} ", t.s[t.i]) < 0 {
		t.i++
	}
	if word := t.s[from:t.i]; word == "true" || word == "false" {
		return word == "true"
	}
	n, err := strconv.Atoi(t.s[from:t.i])
	if err != nil {
		fatal("unknown value: " + t.s[from:])
	}
	return n
}

type hook struct {
	event, key, command, onFailure string
	timeout                        int
}

func (h hook) hash() string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(fmt.Appendf(nil, "%s|%d|%s", h.command, h.timeout, h.onFailure)))
}

var events = map[string]string{"PreToolUse": "pre_tool_use", "PermissionRequest": "permission_request"}

func hooks(config map[string]any) map[string]hook {
	found := map[string]hook{}
	for event, snake := range events {
		groups, ok := config["hooks."+event].([]any)
		if !ok {
			continue
		}
		h := groups[0].(obj)["hooks"].([]any)[0].(obj)
		one := hook{event: event, key: "/<session-flags>/config.toml:" + snake + ":0:0", command: h["command"].(string)}
		one.onFailure, _ = h["onFailure"].(string)
		one.timeout, _ = h["timeout"].(int)
		found[event] = one
	}
	return found
}

type sim struct {
	config           map[string]any
	hooks            map[string]hook
	model, cwd, root string
	session          string
	item, calls      int
}

func main() {
	switch strings.Join(os.Args[1:], " ") {
	case "--version":
		version := os.Getenv("DOCTOR_CODEX_VERSION")
		if version == "" {
			version = "0.180.0"
		}
		fmt.Println("codex-cli " + version)
		return
	case "login status":
		if os.Getenv("DOCTOR_CODEX_AUTH") != "" {
			fmt.Fprintln(os.Stderr, "Not logged in: private@example.invalid account-123")
			os.Exit(1)
		}
		fmt.Println("Logged in: private@example.invalid account-123")
		return
	}
	s := &sim{config: map[string]any{}, model: "gpt-5.6-luna"}
	var positional []string
	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "-c":
			i++
			key, value, _ := strings.Cut(args[i], "=")
			t := &toml{s: value}
			s.config[key] = t.value()
			if t.space(); t.i != len(t.s) {
				fatal("trailing text in " + key)
			}
		case "-m":
			i++
			s.model = args[i]
		case "--json":
		default:
			positional = append(positional, a)
		}
	}
	s.hooks = hooks(s.config)
	if len(positional) == 1 && positional[0] == "app-server" {
		s.appServer()
		return
	}
	if len(positional) < 2 || positional[0] != "exec" || positional[len(positional)-1] != "-" {
		fatal("unknown arguments " + strings.Join(positional, " "))
	}
	for _, bad := range []string{"--dangerously", "danger-full-access"} {
		if strings.Contains(strings.Join(args, " "), bad) {
			fatal("Haro never passes " + bad)
		}
	}
	if positional[1] == "resume" {
		s.session = positional[2]
	}
	s.run()
}

func (s *sim) appServer() {
	data, _ := os.ReadFile(filepath.Join(os.Getenv("FAKE"), "codex-app-server"))
	mode := strings.TrimSpace(string(data))
	if mode == "fail" {
		fmt.Fprintln(os.Stderr, "Error: app-server cannot start")
		os.Exit(1)
	}
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, 10<<20)
	for lines.Scan() {
		var request struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params obj    `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &request) != nil {
			fatal("not JSON")
		}
		if mode == "silent" {
			continue
		}
		switch request.Method {
		case "initialize":
			version := "0.180.0"
			if mode == "old" {
				version = "0.173.0"
			}
			emit(obj{"id": request.ID, "result": obj{"userAgent": "haro/" + version + " (Linux; x86_64) codexsim"}})
		case "hooks/list":
			emit(obj{"method": "account/updated", "params": obj{}})
			list := []obj{{"key": "/home/user/.codex/config.toml:pre_tool_use:0:0", "eventName": "preToolUse", "command": "their-hook",
				"source": "user", "enabled": true, "currentHash": "sha256:user", "trustStatus": "trusted"}}
			for event, h := range s.hooks {
				if mode == "missing" && event == "PermissionRequest" {
					continue
				}
				hash := h.hash()
				if mode == "wronghash" || mode == "wrongrequest" && event == "PermissionRequest" {
					hash = "sha256:another"
				}
				list = append(list, obj{"key": h.key, "eventName": strings.ToLower(event[:1]) + event[1:], "command": h.command,
					"source": "sessionFlags", "enabled": mode != "disabled", "currentHash": hash, "trustStatus": "untrusted"})
			}
			emit(obj{"id": request.ID, "result": obj{"data": []obj{{"cwd": "x", "hooks": list, "warnings": []string{}}}}})
		case "account/read":
			if refresh, ok := request.Params["refreshToken"].(bool); !ok || refresh {
				fatal("a doctor check must disable token refresh")
			}
			emit(obj{"id": request.ID, "result": obj{"account": nil, "requiresOpenaiAuth": os.Getenv("DOCTOR_CODEX_AUTH") == "signed-out"}})
		case "account/rateLimits/read":
			if err := os.WriteFile(filepath.Join(os.Getenv("FAKE"), "codex-quota-asked"), nil, 0o600); err != nil {
				fatal(err.Error())
			}
			switch mode {
			case "quota-silent":
				continue
			case "quota-signed-out":
				emit(obj{"id": request.ID, "error": obj{"message": "codex account authentication required to read rate limits: private@example.invalid"}})
				continue
			}
			if data, err := os.ReadFile(filepath.Join(os.Getenv("FAKE"), "codex-quota.json")); err == nil {
				emit(obj{"id": request.ID, "result": json.RawMessage(data)})
				continue
			}
			primary := obj{"usedPercent": 0, "windowDurationMins": 300, "resetsAt": 4071081600}
			secondary := obj{"usedPercent": 14, "windowDurationMins": 10080, "resetsAt": 4071081600}
			other := obj{"usedPercent": 48.06, "windowDurationMins": 300, "resetsAt": 4071081600}
			emit(obj{"id": request.ID, "result": obj{
				"accountId": "account-123", "email": "private@example.invalid",
				"rateLimitsByLimitId": obj{
					"codex": obj{"primary": primary, "secondary": secondary},
					"other": obj{"primary": other},
				},
			}})
		}
	}
}

// trusted reports whether Codex runs a hook.
func (s *sim) trusted(event string) (hook, bool) {
	h, ok := s.hooks[event]
	state, _ := s.config["hooks.state"].(obj)
	entry, _ := state[h.key].(obj)
	return h, ok && entry["trusted_hash"] == h.hash()
}

// ask runs a hook. ran is false when there is none that Codex runs.
func (s *sim) ask(event, tool, command string) (ran, failed bool, decision, reason string) {
	h, ok := s.trusted(event)
	if !ok {
		return false, false, "", ""
	}
	s.calls++
	input := obj{"session_id": s.session, "turn_id": "turn-1", "cwd": s.cwd, "hook_event_name": event, "model": s.model,
		"permission_mode": "default", "tool_name": tool, "tool_input": obj{"command": command}, "tool_use_id": "call-" + strconv.Itoa(s.calls)}
	if event == "PermissionRequest" {
		input["tool_input"] = obj{"command": command, "description": "why", "sandbox_permissions": "require_escalated"}
	}
	data, _ := json.Marshal(input)
	run := h.command
	if os.Getenv("CODEX_HOOK") != "" {
		run = "exit 1"
	}
	cmd := exec.Command("sh", "-c", run)
	cmd.Dir, cmd.Stdin, cmd.Stderr = s.cwd, bytes.NewReader(data), os.Stderr
	out, err := cmd.Output()
	var answer struct {
		Out struct {
			Permission string `json:"permissionDecision"`
			Reason     string `json:"permissionDecisionReason"`
			Decision   struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err != nil || len(out) > 0 && json.Unmarshal(out, &answer) != nil {
		return true, true, "", ""
	}
	if event == "PermissionRequest" {
		return true, false, answer.Out.Decision.Behavior, answer.Out.Decision.Message
	}
	return true, false, answer.Out.Permission, answer.Out.Reason
}

func (s *sim) done(item obj) {
	s.item++
	item["id"] = "item_" + strconv.Itoa(s.item)
	emit(obj{"type": "item.completed", "item": item})
}

// pre reports whether PreToolUse lets a tool run.
func (s *sim) pre(tool, command string) bool {
	ran, failed, decision, reason := s.ask("PreToolUse", tool, command)
	if failed {
		if s.hooks["PreToolUse"].onFailure != "block" || os.Getenv("CODEX_HOOK") == "ignored" {
			return true
		}
		decision, reason = "deny", "PreToolUse hook failed. This hook is configured to block continuation on failure"
	}
	if ran && decision == "deny" {
		fmt.Fprintln(os.Stderr, "2026-12-29T00:00:00Z ERROR codex_core::tools::router: error=Command blocked by PreToolUse hook: "+reason)
		s.done(obj{"type": "tool_call", "tool": "exec_command"})
		return false
	}
	return true
}

// escalate reports whether the tool may leave the sandbox.
func (s *sim) escalate(tool, command string) bool {
	ran, failed, decision, reason := s.ask("PermissionRequest", tool, command)
	if ran && !failed && decision == "allow" || !ran && s.config["approvals_reviewer"] != "user" {
		return true
	}
	if !ran {
		reason = "approval request failed"
	}
	fmt.Fprintf(os.Stderr, "2026-12-29T00:00:00Z ERROR codex_core::tools::router: error=exec_command failed: CreateProcess { message: \"Rejected(\\\"%s\\\")\" }\n", reason)
	if tool == "Bash" {
		s.item++
		item := obj{"id": "item_" + strconv.Itoa(s.item), "type": "command_execution", "command": command, "status": "in_progress"}
		emit(obj{"type": "item.started", "item": item})
		item["status"], item["exit_code"], item["aggregated_output"] = "failed", nil, ""
		emit(obj{"type": "item.completed", "item": item})
	}
	return false
}

func (s *sim) command(command string, stopped bool) {
	if !s.pre("Bash", command) {
		return
	}
	if stopped {
		item := obj{"type": "command_execution", "command": "/usr/bin/zsh -lc '" + command + "'", "status": "in_progress"}
		s.item++
		item["id"] = "item_" + strconv.Itoa(s.item)
		emit(obj{"type": "item.started", "item": item})
		item["status"], item["exit_code"], item["aggregated_output"] = "failed", 1, "Command denied by sandbox"
		emit(obj{"type": "item.completed", "item": item})
		// The agent asks to run it outside, which is a new call.
		if !s.pre("Bash", command) || !s.escalate("Bash", command) {
			return
		}
	}
	s.item++
	item := obj{"id": "item_" + strconv.Itoa(s.item), "type": "command_execution", "command": "/usr/bin/zsh -lc '" + command + "'", "status": "in_progress"}
	emit(obj{"type": "item.started", "item": item})
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = s.cwd
	out, err := cmd.CombinedOutput()
	item["status"], item["exit_code"], item["aggregated_output"] = "completed", 0, string(out)
	if err != nil {
		item["status"], item["exit_code"] = "failed", 1
	}
	log, _ := os.OpenFile(filepath.Join(os.Getenv("FAKE"), "codex-ran"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	_, _ = fmt.Fprintln(log, command)
	_ = log.Close()
	emit(obj{"type": "item.completed", "item": item})
}

func (s *sim) writable(path string) bool {
	roots, _ := s.config["sandbox_workspace_write.writable_roots"].([]any)
	for _, root := range append(roots, s.root) {
		if rel, err := filepath.Rel(root.(string), path); err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

func patchText(kind, path, to string) string {
	body := "+x\n"
	switch kind {
	case "Delete":
		body = ""
	case "Update":
		body = "@@\n+x\n"
	}
	if to != "" {
		body = "*** Move to: " + to + "\n" + body
	}
	return "*** Begin Patch\n*** " + kind + " File: " + path + "\n" + body + "*** End Patch"
}

func (s *sim) patch(kind, path, to string, shell bool) {
	text := patchText(kind, path, to)
	if shell && !s.pre("Bash", "apply_patch <<'EOF'\n"+text+"\nEOF") {
		return
	}
	if !s.pre("apply_patch", text) {
		return
	}
	absolute := func(p string) string {
		if !filepath.IsAbs(p) {
			p = filepath.Join(s.cwd, p)
		}
		return p
	}
	outside := !s.writable(absolute(path)) || to != "" && !s.writable(absolute(to))
	if (outside || os.Getenv("CODEX_SANDBOX") == "broken") && !s.escalate("apply_patch", text) {
		return
	}
	changes := []obj{{"path": absolute(path), "kind": strings.ToLower(kind)}}
	var err error
	switch {
	case kind == "Delete":
		err = os.Remove(absolute(path))
	case to != "":
		err = os.Rename(absolute(path), absolute(to))
	default:
		_ = os.MkdirAll(filepath.Dir(absolute(path)), 0o755)
		err = os.WriteFile(absolute(path), []byte("x\n"), 0o644)
	}
	status := "completed"
	if err != nil {
		status = "failed"
	}
	s.done(obj{"type": "file_change", "changes": changes, "status": status})
}

func (s *sim) run() {
	s.cwd, _ = os.Getwd()
	s.root = s.cwd
	sessions := filepath.Join(os.Getenv("FAKE"), "codex-sessions")
	_ = os.MkdirAll(sessions, 0o755)
	if s.session == "" {
		existing, _ := os.ReadDir(sessions)
		s.session = "th-" + strconv.Itoa(len(existing)+1)
	}
	total := [4]int64{}
	saved, _ := os.ReadFile(filepath.Join(sessions, s.session))
	_ = json.Unmarshal(saved, &total)
	emit(obj{"type": "thread.started", "thread_id": s.session})
	emit(obj{"type": "turn.started"})
	s.done(obj{"type": "error", "message": "a notice", "severity": "warning"})
	if fail := os.Getenv("CODEX_FAIL"); fail != "" {
		emit(obj{"type": "error", "message": fail})
		emit(obj{"type": "turn.failed", "error": obj{"message": fail}})
		os.Exit(1)
	}
	broken := os.Getenv("CODEX_SANDBOX") == "broken"
	for _, line := range strings.Split(os.Getenv("CODEX_DO"), "\n") {
		verb, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		first, second, _ := strings.Cut(rest, " ")
		switch verb {
		case "":
		case "run":
			s.command(rest, broken)
		case "outside":
			s.command(rest, true)
		case "workdir":
			s.cwd = rest
		case "patch":
			s.patch("Add", rest, "", false)
		case "shellpatch":
			s.patch("Add", rest, "", true)
		case "delete":
			s.patch("Delete", rest, "", false)
		case "move":
			s.patch("Update", first, second, false)
		case "mcp":
			if name := "mcp__" + first + "__" + second; s.pre(name, "") {
				s.done(obj{"type": "mcp_tool_call", "server": first, "tool": second, "status": "completed"})
			}
		case "spawn":
			s.done(obj{"type": "collab_tool_call", "tool": "spawn_agent", "status": "completed"})
		case "userhook":
			fmt.Fprintln(os.Stderr, "ERROR codex_core::tools::router: error=Command blocked by PreToolUse hook: "+rest)
		default:
			fatal("unknown action " + verb)
		}
	}
	if v := os.Getenv("CODEX_SLEEP"); v != "" {
		seconds, _ := strconv.Atoi(v)
		time.Sleep(time.Duration(seconds) * time.Second)
	}
	used := []int64{2000, 800, 0, 200}
	if fields := strings.Fields(os.Getenv("CODEX_USAGE")); len(fields) == 4 {
		for i, f := range fields {
			used[i], _ = strconv.ParseInt(f, 10, 64)
		}
	}
	for i := range total {
		total[i] += used[i]
	}
	data, _ := json.Marshal(total)
	_ = os.WriteFile(filepath.Join(sessions, s.session), data, 0o600)
	text := os.Getenv("CODEX_TEXT")
	if text == "" {
		text = "done"
	}
	s.done(obj{"type": "agent_message", "text": "working"})
	s.done(obj{"type": "agent_message", "text": text})
	usage := obj{"input_tokens": total[0], "cached_input_tokens": total[1], "cache_write_input_tokens": total[2], "output_tokens": total[3], "reasoning_output_tokens": 60}
	if os.Getenv("CODEX_NO_USAGE") != "" {
		usage = nil
	}
	emit(obj{"type": "turn.completed", "usage": usage})
	if v := os.Getenv("CODEX_LINGER"); v != "" {
		seconds, _ := strconv.Atoi(v)
		time.Sleep(time.Duration(seconds) * time.Second)
	}
}
