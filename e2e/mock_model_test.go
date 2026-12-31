//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

type toolCall struct {
	Tool string `json:"tool"`
	Args obj    `json:"args"`
}

var artifactLine = regexp.MustCompile(`(?m)^\s*- (/.*/\.haro/artifacts/.+)$`)

var resultPath = regexp.MustCompile(`/.*/\.haro/artifacts/result\.json`)

// plan decides what the mock model does for a prompt: its work and, when
// Haro asks for it, the result of the step.
func plan(prompt string) []toolCall {
	calls := work(prompt)
	if file := resultPath.FindString(prompt); file != "" {
		end := func(outcome string) toolCall {
			return toolCall{"write", obj{"filePath": file, "content": `{"outcome":"` + outcome + `","summary":"scripted","findings":[]}`}}
		}
		if strings.Contains(prompt, "NEEDS-IT") { // it stops, and repeats its work when it continues
			calls = append(slices.Clone(calls), end("needs_access"))
			if strings.Contains(prompt, "You stopped because") {
				return append(append(calls, work(prompt)...), end("pass"))
			}
			return calls
		}
		calls = append(calls, end("pass"))
	}
	return calls
}

// work returns the calls after the word SCRIPT, or what the real scenarios
// ask for. In a script, SCRATCH is the scratch folder that the prompt names.
func work(prompt string) []toolCall {
	if _, script, ok := strings.Cut(prompt, "SCRIPT "); ok {
		if m := scratchLine.FindStringSubmatch(prompt); m != nil {
			script = strings.ReplaceAll(script, "SCRATCH", m[1])
		}
		var calls []toolCall
		_ = json.NewDecoder(strings.NewReader(script)).Decode(&calls)
		return calls
	}
	write := func(path, content string) []toolCall {
		return []toolCall{{"write", obj{"filePath": path, "content": content}}}
	}
	if m := artifactLine.FindStringSubmatch(prompt); m != nil {
		return write(m[1], "PASS\n")
	}
	if strings.Contains(prompt, "two.txt") {
		return write("two.txt", "two\n") // relative, to prove where the CLI works
	}
	greet := "echo \"Hello, $1\"\n"
	if strings.Contains(prompt, "Goodbye") {
		greet += "echo \"Goodbye, $1\"\n"
	}
	return write("greet.sh", greet)
}

// mockModel is an OpenAI-compatible server that follows plan.
func mockModel(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools    []any `json:"tools"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		prompt, results := "", 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				results++
			}
			if m.Role != "user" {
				continue
			}
			var text string
			var parts []struct{ Text string }
			if json.Unmarshal(m.Content, &text) != nil {
				_ = json.Unmarshal(m.Content, &parts)
				for _, p := range parts {
					text += p.Text
				}
			}
			prompt += text + "\n"
		}
		if strings.Contains(prompt, "REJECT-REQUEST") {
			http.Error(w, `{"error":{"message":"scripted refusal"}}`, http.StatusUnauthorized)
			return
		}
		if strings.Contains(prompt, "NEVER-ANSWER") {
			http.Error(w, `{"error":{"message":"scripted usage limit"}}`, http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(delta obj, finish any) {
			chunk := obj{"id": "x", "object": "chat.completion.chunk", "created": 1, "model": "m",
				"choices": []any{obj{"index": 0, "delta": delta, "finish_reason": finish}}}
			if finish != nil {
				chunk["usage"] = obj{"prompt_tokens": 1000, "completion_tokens": 100, "total_tokens": 1100,
					"prompt_tokens_details": obj{"cached_tokens": 400}, "completion_tokens_details": obj{"reasoning_tokens": 30}}
			}
			data, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		calls := plan(prompt)
		if len(req.Tools) > 0 && results < len(calls) {
			args, _ := json.Marshal(calls[results].Args)
			send(obj{"role": "assistant", "tool_calls": []any{obj{"index": 0, "id": fmt.Sprintf("call_%d", results),
				"type": "function", "function": obj{"name": calls[results].Tool, "arguments": string(args)}}}}, nil)
			send(obj{}, "tool_calls")
		} else {
			if len(req.Tools) > 0 && strings.Contains(prompt, "Then write a story of 3000 words") {
				select {
				case <-r.Context().Done():
				case <-time.After(15 * time.Second):
				}
			} else if len(req.Tools) > 0 && strings.Contains(prompt, "two.txt") {
				time.Sleep(2 * time.Second) // leaves time to interrupt it
			}
			send(obj{"role": "assistant", "content": "scripted answer"}, nil)
			send(obj{}, "stop")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

// TestOpenCodeWithMockModel runs the OpenCode found in PATH against a
// mock model: no account, cost or limits, and the user's OpenCode
// data is not used. It checks what Haro assumes about each new version.
func TestOpenCodeWithMockModel(t *testing.T) {
	if os.Getenv("HARO_MOCK_MODEL") != "1" {
		t.Skip("set HARO_MOCK_MODEL=1 to run the installed OpenCode against a mock model")
	}
	version, err := exec.Command("opencode", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("opencode %s", version)
	env := mockEnv(t)
	const agent = "{harness: opencode, model: local/m}"
	t.Run("flow", func(t *testing.T) { realFlow(t, [3]string{agent, agent, agent}, env(nil)...) })
	t.Run("mixed", func(t *testing.T) {
		if os.Getenv("HARO_REAL") != "1" {
			t.Skip("set also HARO_REAL=1 to mix it with the real Claude Code")
		}
		claude, _, _, _ := realAgents()
		realFlow(t, [3]string{claude, agent, claude}, env(nil)...)
	})
	t.Run("interruption", func(t *testing.T) { realInterruption(t, agent, env(nil)...) })
	mockPermissions(t, agent, env)
}

func mockEnv(t *testing.T) func(obj) []string {
	url := mockModel(t)
	// One warm-up per environment would download the same files many times.
	home := t.TempDir()
	// In a new configuration folder, OpenCode installs a package inside its own
	// process, which can take more than 1 GB and stall it. It skips it if it
	// cannot write there.
	settings := home + "/CONFIG/opencode"
	if err := os.MkdirAll(settings, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings+"/.gitignore", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(settings, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(settings, 0o755) })
	return func(extra obj) []string {
		cfg := obj{"provider": obj{"local": obj{"npm": "@ai-sdk/openai-compatible", "name": "local",
			"options": obj{"baseURL": url, "apiKey": "none"},
			"models": obj{"m": obj{"name": "m", "tool_call": true, "limit": obj{"context": 100000, "output": 10000},
				"cost": obj{"input": 1, "output": 10, "cache_read": 0.1}}}}}} // for each million tokens
		for k, v := range extra {
			cfg[k] = v
		}
		data, _ := json.Marshal(cfg)
		list := []string{"OPENCODE_CONFIG_CONTENT=" + string(data), "OPENCODE_DISABLE_AUTOUPDATE=1"}
		for _, name := range []string{"DATA", "CONFIG", "CACHE", "STATE"} {
			list = append(list, "XDG_"+name+"_HOME="+home+"/"+name)
		}
		return list
	}
}

func mockPermissions(t *testing.T, agent string, env func(obj) []string) {
	run := func(t *testing.T, script string, seconds int, cfg obj) (obj, string) {
		t.Helper()
		p := realProject(t, fmt.Sprintf(`version: 1
steps:
  - {id: implement, type: agent, agents: [%s], instructions: steps/implement.md, timeout_seconds: %d}
`, agent, seconds), env(cfg)...)
		p.write(".haro/workflows/flow/steps/implement.md", script)
		id, wt, _ := p.start()
		return p.ok("step", "run", id, "implement"), wt
	}
	const work = `SCRIPT [{"tool":"write","args":{"filePath":"w.txt","content":"x"}},{"tool":"bash","args":{"command":"touch s.txt","description":"d"}}]`
	const delegated = `SCRIPT [{"tool":"task","args":{"description":"d","subagent_type":"general","prompt":"SCRIPT [{\"tool\":\"bash\",\"args\":{\"command\":\"touch s.txt\",\"description\":\"d\"}}]"}}]`
	rules := func(action string) obj { return obj{"edit": obj{"*": action}, "bash": obj{"*": action}} }

	t.Run("allowed", func(t *testing.T) {
		v, wt := run(t, work, 60, nil)
		want(t, "status", get(v, "status"), "awaiting_close")
		if !isThere(wt+"/w.txt") || !isThere(wt+"/s.txt") {
			t.Fatal("the work is not in the worktree")
		}
	})
	for name, c := range map[string]struct {
		script string
		cfg    obj
		reason string
	}{
		"ask":                      {work, obj{"permission": rules("ask")}, "permission_denied"}, // nor can it write its result
		"deny":                     {work, obj{"permission": rules("deny")}, "permission_denied"},
		"subagent that needs it":   {"NEEDS-IT " + delegated, obj{"permission": obj{"bash": "ask"}}, "access_needed"},
		"subagent that carries on": {delegated, obj{"permission": obj{"bash": "ask"}}, ""},
		"permissive default agent": {work, obj{"permission": rules("deny"), "default_agent": "mine", "agent": obj{
			"mine": obj{"mode": "primary", "tools": obj{"bash": true, "edit": true, "write": true}}}}, "permission_denied"},
	} {
		t.Run(name, func(t *testing.T) {
			v, wt := run(t, c.script, 60, c.cfg)
			want(t, "reason, from "+printed(t, v), get(v, "reason"), c.reason)
			if get(v, "attempts.0.denied_permissions") == "" {
				t.Error("the denial is not shown")
			}
			if isThere(wt+"/w.txt") || isThere(wt+"/s.txt") {
				t.Fatal("a denied action was done")
			}
		})
	}
	t.Run("reads the changes without a shell", func(t *testing.T) {
		p := realProject(t, `version: 1
steps:
  - {id: change, type: command, run: "echo CHANGED-LINE > app.txt"}
  - {id: verify, type: agent, depends_on: [change], agents: [`+agent+`], instructions: steps/verify.md, timeout_seconds: 60}
`, env(obj{"permission": obj{"bash": obj{"*": "deny"}}})...)
		id, wt, _ := p.start()
		p.step("completed", id, "change")
		v := p.step("awaiting_close", id, "verify", "--feedback", `SCRIPT [{"tool":"read","args":{"filePath":"`+wt+`/.haro/artifacts/changes.diff"}}]`)
		contains(t, "what it read", printed(t, v), "+CHANGED-LINE")
	})
	for name, call := range map[string]string{
		"read":  `{"tool":"read","args":{"filePath":"CHECKOUT/app.txt"}}`,
		"write": `{"tool":"write","args":{"filePath":"CHECKOUT/new.txt","content":"x"}}`,
	} {
		t.Run("asks to "+name+" the checkout", func(t *testing.T) {
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
			p.write("app.txt", "USER-CONTENT")
			id, _, _ := p.start()
			v := p.step("awaiting_approval", id, "implement", "--feedback", "NEEDS-IT SCRIPT ["+strings.ReplaceAll(call, "CHECKOUT", p.dir)+"]")
			want(t, "reason, from "+printed(t, v), get(v, "reason"), "access_needed")
			if isThere(p.dir+"/new.txt") || strings.Contains(printed(t, v), "USER-CONTENT") {
				t.Fatal("the agent reached the checkout")
			}
		})
	}
	// Each case has the opencode.json of the project and what the agent does.
	// SCRATCH and EXT, another folder, are replaced in both lists.
	scratchProject := func(t *testing.T, rules, script string) (p *proj, id, ext string, v obj) {
		t.Helper()
		p = realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
		if rules != "" {
			p.write("opencode.json", rules)
			p.commit("rules")
		}
		ext = p.folder("ext")
		id, _, _ = p.start()
		return p, id, ext, p.ok("step", "run", id, "implement", "--feedback", strings.Replace("SCRIPT "+strings.ReplaceAll(script, "EXT", ext), "SCRIPT NEEDS-IT", "NEEDS-IT SCRIPT", 1))
	}
	scratchOf := func(t *testing.T, p *proj, v obj) string {
		t.Helper()
		m := scratchLine.FindStringSubmatch(p.read(get(v, "attempts.0.evidence") + "/prompt.md"))
		if m == nil {
			t.Fatal("the prompt names no scratch folder")
		}
		return m[1]
	}
	const sampleRepository = `{"tool":"bash","args":{"workdir":"SCRATCH","description":"d","command":"git init -q repo && cd repo && echo x > a.txt && git add a.txt && git -c user.name=T -c user.email=t@example.invalid commit -q -m first"}}`
	for name, c := range map[string]struct {
		rules, script, reason string
		files, ext            []string // that must exist
	}{
		"scratch folder": {"", `[{"tool":"write","args":{"filePath":"SCRATCH/src/n.txt","content":"one"}},{"tool":"read","args":{"filePath":"SCRATCH/src/n.txt"}},` +
			`{"tool":"glob","args":{"pattern":"**/*.txt","path":"SCRATCH"}},` + sampleRepository + `]`, "", []string{"src/n.txt", "repo/a.txt", "repo/.git/logs/HEAD"}, nil},
		// If this fails, adding the scratch folder replaces the rule of the project.
		"scratch folder and a project that allows any other": {`{"permission":{"external_directory":"allow"}}`,
			`[{"tool":"write","args":{"filePath":"SCRATCH/a","content":"x"}},{"tool":"write","args":{"filePath":"EXT/b","content":"x"}}]`, "", []string{"a"}, []string{"b"}},
		"scratch folder used by a subagent": {"", `[{"tool":"task","args":{"description":"d","subagent_type":"general","prompt":"SCRIPT [{\"tool\":\"write\",\"args\":{\"filePath\":\"SCRATCH/a\",\"content\":\"x\"}}]"}}]`, "", []string{"a"}, nil},
		"scratch folder and a project that denies any other": {`{"permission":{"external_directory":"deny"}}`,
			`[{"tool":"write","args":{"filePath":"SCRATCH/a","content":"x"}}]`, "", []string{"a"}, nil},
		"edit rules apply to the scratch folder": {`{"permission":{"edit":{"*":"deny","src/**":"allow"}}}`,
			`[{"tool":"write","args":{"filePath":"SCRATCH/a","content":"x"}}]`, "permission_denied", nil, nil},
		"the scratch folder does not allow edits": {`{"permission":{"edit":"deny"}}`,
			`[{"tool":"write","args":{"filePath":"w.txt","content":"x"}}]`, "permission_denied", nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, ext, v := scratchProject(t, c.rules, c.script)
			want(t, "reason, from "+printed(t, v), get(v, "reason"), c.reason)
			s := scratchOf(t, p, v)
			for _, f := range c.files {
				if !isThere(s + "/" + f) {
					t.Errorf("missing in the scratch folder: %s", f)
				}
			}
			for _, f := range c.ext {
				if !isThere(ext + "/" + f) {
					t.Errorf("missing in the other folder: %s", f)
				}
			}
		})
	}
	t.Run("scratch folder after an approval", func(t *testing.T) {
		p, id, ext, v := scratchProject(t, "", `NEEDS-IT [{"tool":"write","args":{"filePath":"EXT/a","content":"x"}},{"tool":"write","args":{"filePath":"SCRATCH/b","content":"x"}},{"tool":"write","args":{"filePath":"EXT/c","content":"x"}}]`)
		want(t, "reason, from "+printed(t, v), get(v, "reason"), "access_needed")
		p.ok("step", "allow", id, "implement")
		p.step("awaiting_close", id, "implement")
		if !isThere(scratchOf(t, p, v)+"/b") || !isThere(ext+"/c") {
			t.Fatal("the session that continued could not write")
		}
	})
	// The project decides with a single word, which an approval must not replace.
	t.Run("approved command", func(t *testing.T) {
		p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
		p.write("opencode.json", `{"permission":{"bash":"ask"},"agent":{"build":{"permission":{"bash":{"*":"ask","unlink *":"deny"}}}}}`)
		p.commit("rules")
		id, wt, _ := p.start()
		const line = `echo "a, b" > one.txt && ls *.txt | cat\nprintf '%s' '*' > two.txt`
		v := p.step("awaiting_approval", id, "implement", "--feedback", `NEEDS-IT SCRIPT [{"tool":"bash","args":{"command":"`+strings.ReplaceAll(line, `"`, `\"`)+`","description":"d"}},{"tool":"bash","args":{"command":"touch no.txt","description":"d"}}]`)
		command := strings.ReplaceAll(line, `\n`, "\n")
		contains(t, "request, from "+printed(t, v), get(v, "attempts.0.access_requested"), "command:"+command, "command:touch no.txt")
		p.ok("step", "allow", id, "implement", "--command", command)
		v = p.step("awaiting_close", id, "implement") // it could do without the other
		if !isThere(wt+"/one.txt") || p.read(wt+"/two.txt") != "*" || isThere(wt+"/no.txt") {
			t.Fatal("only the approved command must run, from " + printed(t, v))
		}
	})
	t.Run("any command", func(t *testing.T) {
		p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
		p.write(".haro/config.yaml", "version: 1\ncommands: {allow: all}\n")
		p.write("opencode.json", `{"permission":{"bash":"ask"},"agent":{"build":{"permission":{"bash":{"*":"ask","unlink *":"deny"}}}}}`)
		p.commit("rules")
		id, wt, _ := p.start()
		v := p.step("awaiting_approval", id, "implement", "--feedback", `NEEDS-IT SCRIPT [{"tool":"bash","args":{"command":"echo a > a.txt && cp a.txt b.txt","description":"d"}},{"tool":"bash","args":{"command":"unlink a.txt","description":"d"}},{"tool":"bash","args":{"command":"git push","description":"d"}}]`)
		want(t, "requests, from "+printed(t, v), get(v, "attempts.0.access_requested"), "[map[access:run command:unlink a.txt parts:[unlink a.txt]] map[access:run command:git push parts:[git push]]]")
		if !isThere(wt+"/a.txt") || !isThere(wt+"/b.txt") {
			t.Fatal("the other command did not run")
		}
		p.ok("step", "allow", id, "implement", "--command", "unlink a.txt")
		p.step("awaiting_close", id, "implement")
		if isThere(wt + "/a.txt") {
			t.Fatal("the approved command did not run")
		}
	})
	t.Run("temporary folder of the project", func(t *testing.T) {
		p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
		tmp := p.folder("tmp")
		p.write(".haro/config.yaml", "version: 1\nharnesses:\n  opencode:\n    env: {TMPDIR: '"+tmp+"'}\n")
		id, wt, _ := p.start()
		p.step("awaiting_close", id, "implement", "--feedback", `SCRIPT [{"tool":"bash","args":{"command":"echo $TMPDIR > tmp.txt","description":"d"}}]`)
		want(t, "TMPDIR", p.read(wt+"/tmp.txt"), tmp+"\n")
	})
	// The step takes three turns: the work, its result and the answer. Haro
	// assumes that the turns of a subagent are not among the ones printed.
	for name, c := range map[string]struct{ script, incomplete string }{
		"usage":               {`SCRIPT [{"tool":"write","args":{"filePath":"w.txt","content":"x"}}]`, ""},
		"usage of a subagent": {delegated, allUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [`+agent+`], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
			id, _, _ := p.start()
			v := p.step("awaiting_close", id, "implement", "--feedback", c.script)
			u := p.ok("usage", id)
			want(t, "tokens, from "+printed(t, v), get(u, "total.tokens"), "map[cache_read:1200 cache_write:0 input:1800 output:210 reasoning:90]")
			want(t, "incomplete", get(u, "total.incomplete"), c.incomplete)
			if cost := number(t, u, "total.cost_usd"); math.Abs(cost-0.00492) > 1e-9 {
				t.Fatalf("cost %v", cost)
			}
		})
	}
	t.Run("missing model", func(t *testing.T) {
		p := realProject(t, `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: opencode, model: local/absent}], instructions: steps/implement.md, timeout_seconds: 60}
`, env(nil)...)
		id, _, _ := p.start()
		v := p.step("failed", id, "implement")
		want(t, "reason", get(v, "reason"), "agent_failed")
		contains(t, "message", get(v, "attempts.0.message"), "does not offer the model local/absent")
	})
	t.Run("provider error", func(t *testing.T) {
		v, _ := run(t, "REJECT-REQUEST", 60, nil)
		want(t, "reason", get(v, "reason"), "agent_failed")
		contains(t, "message", get(v, "attempts.0.message"), "scripted refusal")
	})
	t.Run("usage limit", func(t *testing.T) {
		v, _ := run(t, "NEVER-ANSWER", 60, nil)
		want(t, "reason", get(v, "reason"), "agent_failed")
		contains(t, "message", get(v, "attempts.0.message"), "scripted usage limit")
	})
}

// printed returns what the CLI printed in the first attempt.
func printed(t *testing.T, v obj) string {
	t.Helper()
	data, err := os.ReadFile(get(v, "attempts.0.evidence") + "/stdout.log")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
