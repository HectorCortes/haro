// Command agysim is the fake of Antigravity CLI used by the end-to-end tests.
// It decides tools with the rules Haro wrote in --settings.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent/antigravity"
)

type usage struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	Thinking  int64 `json:"thinking_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
	Total     int64 `json:"total_tokens"`
}

type action struct {
	Action      string `json:"action"`
	DisplayName string `json:"display_name"`
}

func emit(v any) {
	data, _ := json.Marshal(v)
	fmt.Println(string(data))
}

func stepUpdate(conv string, index int, fields map[string]any) {
	fields["conversation_id"] = conv
	fields["step_index"] = index
	emit(map[string]any{"event": "step_update", "step_update": fields})
}

func main() {
	var settings, conv, model string
	for i := 1; i < len(os.Args); i++ {
		arg := os.Args[i]
		value := func() string {
			if i+1 < len(os.Args) {
				i++
				return os.Args[i]
			}
			return ""
		}
		switch {
		case arg == "--settings":
			settings = value()
		case strings.HasPrefix(arg, "--settings="):
			settings = strings.TrimPrefix(arg, "--settings=")
		case arg == "--conversation" || arg == "--resume":
			conv = value()
		case strings.HasPrefix(arg, "--conversation="):
			conv = strings.TrimPrefix(arg, "--conversation=")
		case arg == "--model":
			model = value()
		case strings.HasPrefix(arg, "--model="):
			model = strings.TrimPrefix(arg, "--model=")
		}
	}
	continued := conv != ""
	if !continued {
		conv = "ag-1"
	}
	if model == "" {
		model = "gemini-helium-low"
	}
	cwd, _ := os.Getwd()
	init := map[string]any{"cwd": cwd, "tools": []string{}}
	if os.Getenv("AGY_NO_MODEL") == "" {
		init["model"] = model
	}
	emit(map[string]any{"event": "init", "conversation_id": conv, "init": init})
	text := os.Getenv("AGY_TEXT")
	if text == "" {
		text = "done"
	}
	total := usage{Input: 10, Output: 20, Thinking: 5, CacheRead: 30, Total: 30}
	raw := os.Getenv("AGY_USAGE")
	if raw == "" {
		raw = os.Getenv("USED")
	}
	if strings.HasPrefix(strings.TrimSpace(raw), "{") {
		_ = json.Unmarshal([]byte(raw), &total)
	}
	perResponse := usage{Input: 4, Output: 8, Thinking: 2, CacheRead: 3, Total: 12}
	index := 0
	if continued {
		// As the real CLI: the steps go on from the previous ones, and the result
		// has the usage of the whole session.
		index = 5
		perResponse = usage{Input: total.Input / 2, Output: total.Output / 2, Thinking: total.Thinking / 2, CacheRead: total.CacheRead / 2, Total: total.Total / 2}
		total.Input *= 2
		total.Output *= 2
		total.Thinking *= 2
		total.CacheRead *= 2
		total.Total *= 2
	}
	stepUpdate(conv, index, map[string]any{"state": "DONE", "step_type": "user_input"})
	if fail := os.Getenv("AGY_FAIL"); fail != "" {
		emit(map[string]any{"event": "result", "result": map[string]any{
			"conversation_id": conv, "status": "ERROR", "response": "", "error": fail,
			"num_turns": 1, "usage": total,
		}})
		os.Exit(1)
	}
	index++
	stepUpdate(conv, index, map[string]any{"state": "DONE", "step_type": "agent_response", "usage": perResponse})
	if v := os.Getenv("AGY_SLEEP"); v != "" {
		seconds, err := strconv.ParseFloat(v, 64)
		if err != nil || seconds <= 0 {
			seconds = 60
		}
		// Listen before saying that the tool runs: a test interrupts it then.
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		index++
		stepUpdate(conv, index, map[string]any{
			"state": "ACTIVE", "step_type": "tool", "tool_name": "run_command",
			"tool_info": map[string]any{"name": "run_command", "parameters": map[string]any{"CommandLine": "sleep 60"}},
		})
		timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
		select {
		case <-interrupt:
			signal.Stop(interrupt)
			timer.Stop()
			emit(map[string]any{"event": "result", "result": map[string]any{
				"conversation_id": conv, "status": "ERROR", "response": "", "error": "interrupted",
				"num_turns": 1, "usage": total,
			}})
			return
		case <-timer.C:
			signal.Stop(interrupt)
		}
	}

	type attempt struct {
		tool, target string
	}
	var attempts []attempt
	if v := os.Getenv("AGY_DENY_RULE"); v != "" {
		index++
		msg := fmt.Sprintf("permission check failed for unsandboxed %q: Permission denied for unsandboxed(%s). Matches user-configured deny rule.", v, v)
		stepUpdate(conv, index, map[string]any{
			"state": "ACTIVE", "step_type": "tool", "tool_name": "run_command",
			"tool_info": map[string]any{"name": "run_command", "parameters": map[string]any{"CommandLine": v}},
		})
		stepUpdate(conv, index, map[string]any{
			"state": "ERROR", "step_type": "tool", "tool_name": "run_command",
			"tool_info": map[string]any{"name": "run_command", "parameters": map[string]any{"CommandLine": v},
				"error": map[string]any{"type": "TOOL_ERROR", "message": msg}},
		})
	}
	if v := os.Getenv("AGY_DENY"); v != "" {
		attempts = append(attempts, attempt{"run_command", v})
	}
	if v := os.Getenv("AGY_DENY_READ"); v != "" {
		attempts = append(attempts, attempt{"read_file", v})
	}
	if v := os.Getenv("AGY_DENY_WRITE"); v != "" {
		tool := os.Getenv("AGY_TOOL")
		if tool == "" {
			tool = "write_file"
		}
		attempts = append(attempts, attempt{tool, v})
	}
	var denial *action
	for _, a := range attempts {
		index++
		target := a.target
		decisionKind := "command"
		params := map[string]any{"CommandLine": target}
		if a.tool != "run_command" {
			decisionKind = a.tool
			params = map[string]any{"Path": target}
			if !filepath.IsAbs(target) {
				target = filepath.Join(cwd, target)
			}
		}
		decision := antigravity.Simulate(settings, decisionKind, target)
		stepUpdate(conv, index, map[string]any{
			"state": "ACTIVE", "step_type": "tool", "tool_name": a.tool,
			"tool_info": map[string]any{"name": a.tool, "parameters": params},
		})
		switch decision {
		case "allow":
			stepUpdate(conv, index, map[string]any{
				"state": "DONE", "step_type": "tool", "tool_name": a.tool,
				"tool_info": map[string]any{"name": a.tool, "parameters": params, "output": "ok"},
			})
		case "deny":
			msg := fmt.Sprintf("permission check failed for %s %q: Permission denied for %s(%s). Matches user-configured deny rule.",
				a.tool, a.target, map[string]string{"run_command": "unsandboxed", "read_file": "read_file", "write_file": "write_file", "edit_file": "write_file"}[a.tool], a.target)
			stepUpdate(conv, index, map[string]any{
				"state": "ERROR", "step_type": "tool", "tool_name": a.tool,
				"tool_info": map[string]any{"name": a.tool, "parameters": params,
					"error": map[string]any{"type": "TOOL_ERROR", "message": msg}},
			})
		default:
			var msg string
			var act action
			switch a.tool {
			case "run_command":
				msg = fmt.Sprintf("permission check failed for unsandboxed %q: user denied permission to run command:\n%s\nDo not attempt to circumvent this denial.", a.target, a.target)
				act = action{"command", "Bash"}
			case "read_file":
				msg = fmt.Sprintf("permission check failed for read_file %q: user denied permission for read_file(%s)\nDo not attempt to circumvent this denial.", a.target, a.target)
				act = action{"read_file", "Read"}
			default:
				msg = fmt.Sprintf("permission check failed for write_file %q: user denied permission for write_file(%s)\nDo not attempt to circumvent this denial.", a.target, a.target)
				act = action{"write_file", "Edit"}
			}
			stepUpdate(conv, index, map[string]any{
				"state": "ERROR", "step_type": "tool", "tool_name": a.tool,
				"tool_info": map[string]any{"name": a.tool, "parameters": params,
					"error": map[string]any{"type": "TOOL_ERROR", "message": msg}},
			})
			denial = &act
		}
		if denial != nil {
			break
		}
	}
	if denial != nil {
		emit(map[string]any{"event": "result", "result": map[string]any{
			"conversation_id": conv, "status": "SUCCESS", "response": "",
			"num_turns": 1, "usage": total, "denied_actions": []action{*denial},
		}})
		return
	}
	index++
	stepUpdate(conv, index, map[string]any{"state": "DONE", "step_type": "agent_response", "text_delta": text, "usage": perResponse})
	emit(map[string]any{"event": "result", "result": map[string]any{
		"conversation_id": conv, "status": "SUCCESS", "response": text,
		"num_turns": 1, "usage": total,
	}})
}
