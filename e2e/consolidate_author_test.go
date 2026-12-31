//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const authorPolicy = "\n    consolidate: author"

func includedWalkPolicy(author bool, flow string) string {
	if author {
		return strings.Replace(flow, "workflow: first, parallel: true", "workflow: first, parallel: true, consolidate: author", 1)
	}
	return flow
}

func checkAuthorContinuation(t *testing.T, p *proj, id, step, writer string, run obj) {
	t.Helper()
	if writer == "" {
		contains(t, "repair warning", get(run, "attempts.0.warning"), "the repair works in a new folder")
		return
	}
	history := getStepHistory(p.ok("report", id), writer)
	if len(history) == 0 {
		t.Fatalf("missing history for %s", writer)
	}
	session := get(history[len(history)-1], "session_id")
	for i := 0; ; i++ {
		attempt, ok := getAttempt(run, i)
		if !ok {
			break
		}
		if get(attempt, "warning") == "" {
			want(t, "continued writer session", get(attempt, "session_id"), session)
		} else {
			contains(t, "fallback warning", get(attempt, "warning"), "did not continue the session that wrote "+writer)
		}
	}
	// An invocation that resumes must target this writer, even if its result
	// includes a fallback warning from a different attempt.
	entries, err := os.ReadDir(filepath.Join(p.fake, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		name := entry.Name()
		if !strings.HasSuffix(name, "-claude-"+step+".args") {
			continue
		}
		args := strings.Split(p.args(strings.TrimSuffix(name, ".args")), "\n")
		for i, arg := range args[:len(args)-1] {
			if arg == "--resume" && args[i+1] != session {
				t.Fatalf("%s resumed another writer: %s", step, args[i+1])
			}
		}
		break
	}
}

func getAttempt(run obj, index int) (any, bool) {
	attempts, _ := run["attempts"].([]any)
	if index >= len(attempts) {
		return nil, false
	}
	return attempts[index], true
}

func TestAuthorConsolidationContinuesAcrossAttempts(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, authorPolicy)
	const step = "consolidate@t2"
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	dir := get(conflict, "error.details.worktree")
	p.agent(step, `RESULT='{"outcome":"fail","summary":"still working","findings":[]}'`)
	for range 2 {
		run := p.step("failed", id, step)
		want(t, "writer session", get(run, "attempts.0.session_id"), "c-1")
		want(t, "no warning", get(run, "attempts.0.warning"), "")
		contains(t, "full prompt", p.prompt(step), "You wrote implement@t2 in this session", "# Part: implement@t1", "# Part: implement@t2")
	}
	p.fails("attempts_used", "step", "run", id, step)
	p.ok("step", "allow", id, step)
	p.agent(step, `test "$PWD" = "`+dir+`" || exit 3; echo solution > app.txt`)
	p.step("awaiting_close", id, step)
	p.ok("step", "complete", id, step)
	p.step("completed", id, "test@t2")
	want(t, "joined solution", p.read(filepath.Join(main, "app.txt")), "solution\n")
}

func TestAuthorConsolidationFallbackAndRepair(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, authorPolicy)
	const step = "consolidate@t2"
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(step, `for arg; do if [ "$arg" = --resume ]; then FAIL=gone; fi; done; [ -n "$FAIL" ] || { echo solution > app.txt; touch broken; }`)
	run := p.step("awaiting_close", id, step)
	want(t, "resume failed", get(run, "attempts.0.reason"), "agent_failed")
	want(t, "new session with same agent", get(run, "attempts.1.harness"), "claude")
	want(t, "fallback warning", get(run, "attempts.1.warning"), step+" did not continue the session that wrote implement@t2: it could not continue. A new session was started.")
	want(t, "one attempt charged", get(getStep(p.ok("status", id), step), "consolidation.attempts_used"), "1")
	p.ok("step", "complete", id, step)
	p.step("failed", id, "test@t2")
	p.ok("step", "reopen", id, step, "--cascade", "--feedback", "remove broken")
	p.agent(step, `test "$PWD" != "`+get(conflict, "error.details.worktree")+`" || exit 3; rm broken`)
	run = p.step("awaiting_close", id, step)
	want(t, "repair agent", get(run, "attempts.0.harness"), "claude")
	contains(t, "repair warning", get(run, "attempts.0.warning"), "the repair works in a new folder")
	p.ok("step", "complete", id, step)
	p.step("completed", id, "test@t2")
}

func TestAuthorConsolidationHarnesses(t *testing.T) {
	t.Parallel()
	for _, trial := range []struct{ harness, binary, flag string }{
		{"claude", "claude", "--resume"}, {"codex", "codex", "resume"},
		{"opencode", "opencode", "--session"}, {"antigravity", "agy", "--conversation"},
	} {
		t.Run(trial.harness, func(t *testing.T) {
			t.Parallel()
			flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
			p := newProject(t, flow)
			p.showUsage()
			p.list(items("t1", "t2"))
			p.writer("t1", "echo first > app.txt")
			p.writer("t2", `echo second > app.txt; CODEX_USAGE='100 0 0 2'`)
			id, _, _ := p.startParts()
			flags := []string{"--harness", trial.harness}
			if trial.harness == "codex" {
				flags = append(flags, "--model", "gpt-5.6-luna", "--effort", "low")
			}
			writer := p.step("awaiting_close", id, "implement@t2", flags...)
			session := get(writer, "attempts.0.session_id")
			p.item(id, "t1")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `echo solution > app.txt; CODEX_USAGE='200 0 0 3'`)
			run := p.step("awaiting_close", id, "consolidate@t2")
			want(t, "session", get(run, "attempts.0.session_id"), session)
			want(t, "no warning", get(run, "attempts.0.warning"), "")
			args := p.args("03-" + trial.binary + "-consolidate@t2")
			contains(t, "session flag", args, trial.flag+"\n")
			contains(t, "session argument", args, "\n"+session+"\n")
			if trial.harness == "codex" {
				want(t, "model and effort", get(run, "attempts.0.model")+" "+get(run, "attempts.0.effort"), "gpt-5.6-luna low")
				want(t, "usage in the run answer", get(run, "usage.total.tokens.input"), "320")
				// Status recovers Codex's next cumulative report after Haro dies.
				p.agent("consolidate@t2", `CODEX_USAGE='50 0 0 1'; CODEX_LINGER=30`)
				cmd := p.cmd("step", "run", id, "consolidate@t2")
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if cmd.ProcessState == nil {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
					}
				})
				waitFor(t, "Codex usage before interruption", func() bool {
					data, _ := os.ReadFile(filepath.Join(p.run(id), "attempts", "consolidate@t2", "2", "stdout.log"))
					return strings.Contains(string(data), "turn.completed")
				})
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = cmd.Wait()
				want(t, "status recovers interrupted attempt", get(getStep(p.ok("status", id), "consolidate@t2"), "reason"), "interrupted")
				usage := p.ok("usage", id)
				want(t, "writer and consolidator counted once", get(usage, "total.tokens.input"), "370")
				report := p.ok("report", id)
				want(t, "report cost", get(report, "cost_usd"), get(usage, "total.cost_usd"))
				wantCost(t, getStepHistory(report, "consolidate@t2")[0], "estimated_cost_usd", (200*0.20+3*1.20)/1e6)
				p.ok("step", "allow", id, "consolidate@t2")
				p.agent("consolidate@t2", `CODEX_USAGE='25 0 0 1'`)
				p.step("awaiting_close", id, "consolidate@t2")
				p.ok("step", "complete", id, "consolidate@t2")
				stats := p.ok("stats")
				var input float64
				for _, step := range stats["workflows"].([]any)[0].(obj)["steps"].([]any) {
					for _, model := range step.(obj)["models"].([]any) {
						input += number(t, model, "usage.tokens.input")
					}
				}
				if input != 395 {
					t.Fatalf("stats counted %g input tokens, want 395", input)
				}
			}
		})
	}
}

func TestAuthorConsolidationStartsNewSession(t *testing.T) {
	t.Parallel()
	for _, trial := range []struct{ name, reason string }{
		{"no session", "attempt 1 recorded no session"},
		{"CLI missing", "claude is not installed"},
		{"override", "another agent was chosen"},
		{"recreated folder", "the writer's folder was recreated"},
		{"CLI starts fresh", "it could not continue"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
			flow = strings.Replace(flow, "agents: [{harness: claude}], instructions: steps/implement.md", "agents: [{harness: claude}, {harness: opencode}], instructions: steps/implement.md", 1)
			p := newProject(t, flow)
			p.write(".haro/config.yaml", fmt.Sprintf("version: 1\nharnesses:\n  claude:\n    binary: %q\n", filepath.Join(p.bins, "claude")))
			p.env = append(p.env, "DISTINCT_CLAUDE_SESSIONS=1")
			p.list(items("t1", "t2"))
			p.writer("t1", "echo first > app.txt")
			work := "echo second > app.txt"
			if trial.name == "no session" {
				work += "; NO_CLAUDE_SESSION=1"
			}
			p.writer("t2", work)
			id, _, _ := p.startParts()
			writer := p.step("awaiting_close", id, "implement@t2")
			p.item(id, "t1")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			var flags []string
			switch trial.name {
			case "CLI missing":
				if err := os.Remove(filepath.Join(p.bins, "claude")); err != nil {
					t.Fatal(err)
				}
			case "override":
				flags = []string{"--model", "different"}
			case "recreated folder":
				dir := get(conflict, "error.details.worktree")
				app := p.read(filepath.Join(dir, "app.txt"))
				base := p.git("-C", dir, "rev-parse", "HEAD")
				p.git("worktree", "move", dir, dir+"-old")
				p.git("worktree", "add", "--detach", dir, base)
				p.write(filepath.Join(dir, "app.txt"), app)
			}
			script := "echo solution > app.txt"
			if trial.name == "CLI starts fresh" {
				script += "; NEW_CLAUDE_SESSION=1"
			}
			p.agent("consolidate@t2", script)
			run := p.step("awaiting_close", id, "consolidate@t2", flags...)
			want(t, "fallback warning", get(run, "attempts.0.warning"), "consolidate@t2 did not continue the session that wrote implement@t2: "+trial.reason+". A new session was started.")
			want(t, "warning in the report", get(getStepHistory(p.ok("report", id), "consolidate@t2"), "0.warning"), get(run, "attempts.0.warning"))
			if get(run, "attempts.0.session_id") == get(writer, "attempts.0.session_id") {
				t.Fatal("new session reused the writer's session")
			}
		})
	}
}

func TestAuthorConsolidationApproval(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, authorPolicy)
	const step = "consolidate@t2"
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	outside := p.folder("outside")
	p.agent(step, `DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
	p.step("awaiting_approval", id, step)
	p.ok("step", "allow", id, step, "--path", outside)
	p.agent(step, "echo solution > app.txt")
	run := p.step("awaiting_close", id, step)
	want(t, "continued session", get(run, "attempts.0.session_id"), "c-1")
	if !strings.HasPrefix(p.prompt(step), "You stopped because you needed something that was denied.") {
		t.Fatalf("approval did not use the short prompt: %s", p.prompt(step))
	}
	p.ok("step", "complete", id, step)
}

func TestAuthorConsolidationUsesWriterAlternative(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
	flow = strings.Replace(flow, "agents: [{harness: claude}], instructions: steps/implement.md", "agents: [{harness: claude}, {harness: opencode, model: provider/writer}], instructions: steps/implement.md", 1)
	p := newProject(t, flow)
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "NAME_FAIL=claude; echo second > app.txt")
	id, _, _ := p.startParts()
	written := p.step("awaiting_close", id, "implement@t2")
	want(t, "writer alternative", get(written, "attempts.1.harness"), "opencode")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", "FAIL=failed")
	run := p.step("failed", id, "consolidate@t2")
	want(t, "continued alternative", get(run, "attempts.0.model"), "provider/writer")
	want(t, "retry agent", get(run, "attempts.1.harness"), "opencode")
	want(t, "last alternative", get(run, "attempts.2.harness"), "claude")
	want(t, "budget after all fail", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.attempts_used"), "1")
	p.agent("consolidate@t2", "echo solution > app.txt")
	run = p.step("awaiting_close", id, "consolidate@t2")
	want(t, "next run tries author again", get(run, "attempts.0.warning"), "")
}

func TestAuthorConsolidationTimeout(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
	flow = strings.Replace(flow, "id: implement, type: agent", "id: implement, type: agent, timeout_seconds: 1", 1)
	p := newProject(t, flow)
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, _, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", "exec sleep 30")
	run := p.step("failed", id, "consolidate@t2")
	want(t, "timed out", get(run, "attempts.0.reason"), "timeout")
	want(t, "no restart", get(run, "attempts.1.harness"), "")
	want(t, "one attempt charged", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.attempts_used"), "1")
	p.agent("consolidate@t2", "echo solution > app.txt")
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2")
}
