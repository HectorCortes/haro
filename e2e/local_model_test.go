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

// plan decides what the scripted model does for a prompt: its work and, when
// Haro asks for it, the result of the step.
func plan(prompt string) []toolCall {
	calls := work(prompt)
	if file := resultPath.FindString(prompt); file != "" {
		calls = append(calls, toolCall{"write", obj{"filePath": file, "content": `{"outcome":"pass","summary":"scripted","findings":[]}`}})
	}
	return calls
}

// work returns the calls after the word SCRIPT, or what the real scenarios
// ask for.
func work(prompt string) []toolCall {
	if _, script, ok := strings.Cut(prompt, "SCRIPT "); ok {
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

// scriptedModel is an OpenAI-compatible server that follows plan.
func scriptedModel(t *testing.T) string {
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
			if len(req.Tools) > 0 && strings.Contains(prompt, "two.txt") {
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

// TestOpenCodeWithLocalModel runs the OpenCode found in PATH against a
// scripted local model: no account, cost or limits, and the user's OpenCode
// data is not used. It checks what Haro assumes about each new version.
func TestOpenCodeWithLocalModel(t *testing.T) {
	if os.Getenv("HARO_REAL_LOCAL") != "1" {
		t.Skip("set HARO_REAL_LOCAL=1 to run the installed OpenCode against a local model")
	}
	version, err := exec.Command("opencode", "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("opencode %s", version)
	url := scriptedModel(t)
	// One warm-up per environment would download the same files many times.
	home := t.TempDir()
	env := func(extra obj) []string {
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
	const agent = "{harness: opencode, model: local/m}"

	t.Run("flow", func(t *testing.T) { realFlow(t, [3]string{agent, agent, agent}, env(nil)...) })
	t.Run("mixed", func(t *testing.T) {
		if os.Getenv("HARO_REAL") != "1" {
			t.Skip("set also HARO_REAL=1 to mix it with the real Claude Code")
		}
		claude, _ := realAgents()
		realFlow(t, [3]string{claude, agent, claude}, env(nil)...)
	})
	t.Run("interruption", func(t *testing.T) { realInterruption(t, agent, env(nil)...) })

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
	}{
		"ask":      {work, obj{"permission": rules("ask")}},
		"deny":     {work, obj{"permission": rules("deny")}},
		"subagent": {delegated, obj{"permission": rules("ask")}},
		"permissive default agent": {work, obj{"permission": rules("deny"), "default_agent": "mine", "agent": obj{
			"mine": obj{"mode": "primary", "tools": obj{"bash": true, "edit": true, "write": true}}}}},
	} {
		t.Run(name, func(t *testing.T) {
			v, wt := run(t, c.script, 60, c.cfg)
			want(t, "reason, from "+printed(t, v), get(v, "reason"), "permission_denied")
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
			v := p.step("awaiting_approval", id, "implement", "--feedback", "SCRIPT ["+strings.ReplaceAll(call, "CHECKOUT", p.dir)+"]")
			want(t, "reason, from "+printed(t, v), get(v, "reason"), "access_needed")
			if isThere(p.dir+"/new.txt") || strings.Contains(printed(t, v), "USER-CONTENT") {
				t.Fatal("the agent reached the checkout")
			}
		})
	}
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
