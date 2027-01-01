//go:build !windows

package e2e

import (
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // to take the state back to an earlier version
)

// oneTurn is what OpenCode prints for a turn that is not the last one.
const oneTurn = `echo '{"type":"step_finish","sessionID":"o-1","part":{"reason":"tool-calls","cost":0.04,"tokens":{"total":111,"input":1,"output":10,"reasoning":0,"cache":{"read":100,"write":0}}}}'`

const (
	claudeTokens   = "map[cache_read:1000 cache_write:200 input:10 output:100]"
	openCodeTokens = "map[cache_read:1100 cache_write:0 input:5 output:80 reasoning:15]"
	allUnknown     = "map[cost:1 tokens:1]"
)

func number(t *testing.T, v any, path string) float64 {
	t.Helper()
	n, err := strconv.ParseFloat(get(v, path), 64)
	if err != nil {
		t.Fatalf("%s: %v in %s", path, err, dump(v))
	}
	return n
}

func seconds(t *testing.T, v any, path string) float64 {
	t.Helper()
	return number(t, v, path+"duration_seconds")
}

func wantSameUsageTotals(t *testing.T, what string, got, expected obj) {
	t.Helper()
	want(t, what+" models", dump(got["models"]), dump(expected["models"]))
	want(t, what+" total", dump(got["total"]), dump(expected["total"]))
}

func (p *proj) showUsage() {
	p.t.Helper()
	p.write(".haro/config.yaml", p.read(p.dir+"/.haro/config.yaml")+"\nshow_usage: true\n")
}

func TestUsageCountsEveryAttemptByStepAndModel(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	want(t, "nothing ran", get(p.ok("usage", id), "total"), "map[attempts:0]")

	p.agent("design", `echo D > .haro/artifacts/design.md; sleep 1
USED=',"total_cost_usd":0.5,"modelUsage":{"claude-opus":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4,"costUSD":0.4},"claude-haiku":{"inputTokens":10,"outputTokens":20,"cacheReadInputTokens":30,"cacheCreationInputTokens":40,"costUSD":0.1}}'`)
	p.step("awaiting_close", id, "design")
	p.step("awaiting_close", id, "design", "--feedback", "again")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `[ "$1" = run ] && { `+oneTurn+`; FAIL=boom; }; echo x > feature.txt`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")

	v := p.ok("usage", id)
	want(t, "execution", get(v, "execution_id")+" "+get(v, "status"), id+" running")
	want(t, "design", get(v, "steps.0.id")+" "+get(v, "steps.0.type")+" "+get(v, "steps.0.status")+" "+get(v, "steps.0.attempts")+" "+get(v, "steps.0.cost_usd"), "design agent completed 2 1")
	want(t, "design tokens", get(v, "steps.0.tokens"), "map[cache_read:66 cache_write:88 input:22 output:44]")
	want(t, "everything is known", get(v, "steps.0.incomplete"), "")
	want(t, "first model", get(v, "steps.0.models.0.model")+" "+get(v, "steps.0.models.0.attempts")+" "+get(v, "steps.0.models.0.cost_usd"), "claude-haiku 2 0.2")
	want(t, "its tokens", get(v, "steps.0.models.0.tokens"), "map[cache_read:60 cache_write:80 input:20 output:40]")
	want(t, "second model", get(v, "steps.0.models.1.model")+" "+get(v, "steps.0.models.1.cost_usd"), "claude-opus 0.8")
	want(t, "the CLI said which", get(v, "steps.0.models.0.requested_model"), "")
	if d := seconds(t, v, "steps.0."); d < 2 || d != seconds(t, v, "steps.0.models.0.") || d != seconds(t, v, "steps.0.models.1.") {
		t.Fatalf("both models worked in both attempts: %s", dump(v))
	}

	want(t, "implement", get(v, "steps.1.attempts")+" "+get(v, "steps.1.cost_usd"), "2 0.54")
	want(t, "implement tokens", get(v, "steps.1.tokens"), "map[cache_read:1100 cache_write:200 input:11 output:110 reasoning:0]")
	want(t, "a minimum", get(v, "steps.1.incomplete"), allUnknown)
	want(t, "failed alternative", get(v, "steps.1.models.0.harness")+" "+get(v, "steps.1.models.0.model")+" "+get(v, "steps.1.models.0.requested_model")+" "+get(v, "steps.1.models.0.cost_usd"), "opencode  p/m2 0.04")
	want(t, "it is a minimum", get(v, "steps.1.models.0.incomplete"), allUnknown)
	want(t, "the one that worked", get(v, "steps.1.models.1.harness")+" "+get(v, "steps.1.models.1.model")+" "+get(v, "steps.1.models.1.incomplete"), "claude claude-exact-1 ")

	want(t, "command", get(v, "steps.2.type")+" "+get(v, "steps.2.attempts")+get(v, "steps.2.cost_usd")+get(v, "steps.2.tokens")+get(v, "steps.2.incomplete")+get(v, "steps.2.models"), "command 1")
	seconds(t, v, "steps.2.")
	want(t, "never ran", get(v, "steps.3.attempts")+get(v, "steps.3.duration_seconds")+get(v, "steps.3.incomplete"), "0")

	want(t, "total", get(v, "total.attempts")+" "+get(v, "total.cost_usd")+" "+get(v, "total.incomplete"), "5 1.54 "+allUnknown)
	for _, path := range []string{"steps.0.estimated_cost_usd", "steps.1.estimated_cost_usd", "total.estimated_cost_usd", "steps.0.models.0.estimated_cost_usd"} {
		want(t, "no estimate in "+path, get(v, path), "")
	}
	r := p.ok("report", id)
	want(t, "same as the report", get(v, "total.cost_usd"), get(r, "cost_usd"))
	want(t, "no estimate in report", get(r, "estimated_cost_usd"), "")
	want(t, "total tokens", get(v, "total.tokens"), "map[cache_read:1166 cache_write:288 input:33 output:154 reasoning:0]")
	want(t, "models", get(v, "models.0.model")+" "+get(v, "models.1.model")+" "+get(v, "models.2.requested_model")+" "+get(v, "models.3.model")+get(v, "models.4"), "claude-haiku claude-opus p/m2 claude-exact-1")
	if sum := seconds(t, v, "steps.0.") + seconds(t, v, "steps.1.") + seconds(t, v, "steps.2."); math.Abs(sum-seconds(t, v, "total.")) > 0.01 {
		t.Fatalf("the total must be the sum of the steps: %s", dump(v))
	}
	p.fails("execution_not_found", "usage", "nope")
	p.fails("invalid_argument", "usage")
}

func TestUsageTellsUnknownFromZero(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	const design = `echo D > .haro/artifacts/design.md; `
	for _, c := range []struct{ name, harness, script, cost, tokens, incomplete string }{
		{"claude", "claude", ``, "0.5", claudeTokens, ""},
		{"opencode", "opencode", ``, "0.25", openCodeTokens, ""},
		{"nothing used", "claude", `USED=',"total_cost_usd":0,"modelUsage":{}'`, "0", "map[cache_read:0 cache_write:0 input:0 output:0]", ""},
		{"no tokens", "claude", `USED=',"total_cost_usd":0.5'`, "0.5", "", "map[tokens:1]"},
		{"no cost", "claude", `USED=',"modelUsage":{"m":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4}}'`, "", "map[cache_read:3 cache_write:4 input:1 output:2]", "map[cost:1]"},
		{"a kind is missing", "claude", `USED=',"total_cost_usd":0.5,"modelUsage":{"m":{"inputTokens":1,"costUSD":0.5}}'`, "0.5", "map[input:1]", "map[tokens:1]"},
		{"another shape in claude", "claude", `USED=',"total_cost_usd":0.5,"modelUsage":"x"'`, "0.5", "", "map[tokens:1]"},
		{"another shape in opencode", "opencode", `TURN=',"cost":0.1,"tokens":"x"'; LAST=',"cost":0.15,"tokens":[1]'`, "0.25", "", "map[tokens:1]"},
		{"a turn without figures", "opencode", `TURN=`, "0.15", "map[cache_read:600 cache_write:0 input:3 output:30 reasoning:10]", allUnknown},
	} {
		p.agent("design", design+c.script)
		id, _, _ := p.start()
		p.step("awaiting_close", id, "design", "--harness", c.harness)
		v := p.ok("usage", id)
		for _, path := range []string{"steps.0", "steps.0.models.0", "total"} {
			want(t, c.name+", cost of "+path, get(v, path+".cost_usd"), c.cost)
			want(t, c.name+", estimate of "+path, get(v, path+".estimated_cost_usd"), "")
			want(t, c.name+", tokens of "+path, get(v, path+".tokens"), c.tokens)
			want(t, c.name+", incomplete of "+path, get(v, path+".incomplete"), c.incomplete)
		}
		want(t, c.name+", report cost", get(p.ok("report", id), "cost_usd"), c.cost)
		want(t, c.name+", cost of the attempt", get(p.ok("step", "output", id, "design"), "attempts.0.cost_usd"), c.cost)
		want(t, c.name+", report estimate", get(p.ok("report", id), "estimated_cost_usd"), "")
	}

	for _, c := range []struct{ harness, script, cost, tokens string }{
		{"claude", `true`, "", ""},
		{"opencode", oneTurn, "0.04", "map[cache_read:100 cache_write:0 input:1 output:10 reasoning:0]"},
	} {
		p.agent("design", c.script+"; echo half > half.txt; sleep 60")
		id, wt, _ := p.start()
		p.ok("step", "run", id, "design", "--detach", "--harness", c.harness)
		waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
		v := p.ok("usage", id)
		want(t, "while it runs", get(v, "status")+" "+get(v, "steps.0.attempts")+" "+get(v, "steps.0.cost_usd")+get(v, "steps.0.incomplete"), "running 1 "+allUnknown)
		seconds(t, v, "steps.0.")
		p.ok("step", "cancel", id, "design")
		attempt := getStepHistory(p.ok("report", id), "design")[0]
		want(t, "cancelled attempt", get(attempt, "status"), "cancelled")
		want(t, "cancelled version", get(attempt, "cli_version"), map[string]string{"claude": "2.1.358", "opencode": "1.19.6"}[c.harness])
		v = p.ok("usage", id)
		want(t, "cancelled "+c.harness, get(v, "total.cost_usd")+" "+get(v, "total.tokens")+" "+get(v, "total.incomplete"), c.cost+" "+c.tokens+" "+allUnknown)
	}
}

func TestUsageAfterACrashDoesNotCountTheWait(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", `echo half > half.txt; sleep 60`)
	cmd := p.cmd("step", "run", id, "design")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	time.Sleep(3 * time.Second)
	v := p.ok("usage", id)
	want(t, "crashed", get(v, "steps.0.status")+" "+get(v, "steps.0.attempts")+get(v, "steps.0.duration_seconds")+get(v, "steps.0.cost_usd"), "failed 1")
	want(t, "unknown", get(v, "steps.0.incomplete"), "map[cost:1 duration:1 tokens:1]")
	want(t, "the model too", get(v, "steps.0.models.0.incomplete"), "map[cost:1 duration:1 tokens:1]")

	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	v = p.ok("usage", id)
	want(t, "both attempts", get(v, "total.attempts")+" "+get(v, "total.cost_usd")+" "+get(v, "total.tokens")+" "+get(v, "total.incomplete"), "2 0.5 "+claudeTokens+" map[cost:1 duration:1 tokens:1]")
	if d := seconds(t, v, "total."); d > 3 {
		t.Fatalf("the wait was counted: %v", d)
	}
}

// Claude Code only says what it used at the end, also if it is asked to stop.
func TestUsageOfAStoppedAgent(t *testing.T) {
	t.Parallel()
	const report = `trap 'echo "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true$USED}"; exit 0' INT; `
	for name, c := range map[string]struct{ script, cost, tokens string }{
		"reports":       {report + `echo half > half.txt; sleep 60 & wait`, "0.5", claudeTokens},
		"does not stop": {`trap '' INT; echo half > half.txt; sleep 60`, "", ""},
	} {
		for _, how := range []string{"cancel", "timeout", "signal"} {
			t.Run(name+" after a "+how, func(t *testing.T) {
				t.Parallel()
				limit := "60"
				if how == "timeout" {
					limit = "2"
				}
				p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}], instructions: steps/design.md, timeout_seconds: `+limit+`}
`)
				p.agent("design", c.script)
				id, wt, _ := p.start()
				cmd := p.cmd("step", "run", id, "design")
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
				began := time.Now()
				reason := how
				switch how {
				case "cancel":
					p.ok("step", "cancel", id, "design")
					reason = "cancelled"
				case "signal":
					_ = cmd.Process.Signal(os.Interrupt)
					reason = "interrupted"
				}
				_ = cmd.Wait()
				if d := time.Since(began); d > 10*time.Second {
					t.Fatalf("it took %s to stop", d)
				}
				v := p.ok("usage", id)
				want(t, "usage", get(v, "total.cost_usd")+" "+get(v, "total.tokens")+" "+get(v, "total.incomplete"), c.cost+" "+c.tokens+" "+allUnknown)
				want(t, "reason", get(p.ok("step", "output", id, "design"), "attempts.0.reason"), reason)
			})
		}
	}
}

// What the CLI had printed is not lost if Haro dies.
func TestUsageAfterACrash(t *testing.T) {
	t.Parallel()
	const answer = `echo '{"type":"assistant","message":{"id":"m1","model":"claude-exact-1","usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":2,"cache_creation_input_tokens":3}}}'`
	for _, c := range []struct{ harness, script, cost, tokens string }{
		{"claude", answer, "", "map[cache_read:2 cache_write:3 input:10]"},
		{"opencode", oneTurn, "0.04", "map[cache_read:100 cache_write:0 input:1 output:10 reasoning:0]"},
	} {
		t.Run(c.harness, func(t *testing.T) {
			t.Parallel()
			p := newFlow(t)
			p.agent("design", c.script+"; echo half > half.txt; sleep 60")
			id, wt, _ := p.start()
			cmd := p.cmd("step", "run", id, "design", "--harness", c.harness)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
			// Haro saves what it reads from the CLI: let it read the last line.
			waitFor(t, "the usage in the log", func() bool {
				log, _ := os.ReadFile(p.run(id) + "/attempts/design/1/stdout.log")
				return strings.Contains(string(log), `"input`)
			})
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			v := p.ok("usage", id)
			want(t, "usage", get(v, "total.cost_usd")+" "+get(v, "total.tokens")+" "+get(v, "total.incomplete"), c.cost+" "+c.tokens+" map[cost:1 duration:1 tokens:1]")
			wantSameUsageTotals(t, "again", p.ok("usage", id), v)
		})
	}
}

func TestUsageOfAnEarlierVersion(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo x > feature.txt; TURN=',"cost":0'; LAST=',"cost":0'`)
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")

	db, err := sql.Open("sqlite", p.dir+"/.haro/state/haro.db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DROP TABLE approved_commands; ALTER TABLE steps DROP COLUMN item; ALTER TABLE attempts DROP COLUMN usage; PRAGMA user_version = 4;"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	v := p.ok("usage", id)
	want(t, "cost kept, tokens unknown", get(v, "steps.0.cost_usd")+get(v, "steps.0.tokens")+" "+get(v, "steps.0.incomplete"), "0.5 map[tokens:1]")
	want(t, "its model", get(v, "steps.0.models.0.requested_model"), "m1")
	want(t, "zero was not told from unknown", get(v, "steps.1.cost_usd")+get(v, "steps.1.incomplete"), allUnknown)
	want(t, "commands", get(v, "steps.2.incomplete"), "")
	want(t, "total", get(v, "total.cost_usd")+" "+get(v, "total.incomplete"), "0.5 map[cost:1 tokens:2]")
	p.step("awaiting_close", id, "verify")
	want(t, "it goes on", get(p.ok("usage", id), "steps.3.tokens"), claudeTokens)
}

func TestUsageIsShownWhenAStepStopsIfTheProjectAsks(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.showUsage()
	id, wt, _ := p.start()
	quiet := func(args ...string) obj {
		t.Helper()
		v := p.ok(args...)
		if v["usage"] != nil {
			t.Fatalf("haro %v: no step stopped: %s", args, dump(v))
		}
		return v
	}
	quiet("step", "wait", id, "design")
	v := p.step("awaiting_close", id, "design")
	want(t, "step", get(v, "usage.step.id")+" "+get(v, "usage.step.status")+" "+get(v, "usage.step.cost_usd")+" "+get(v, "usage.step.tokens")+" "+get(v, "usage.step.models.0.model"), "design awaiting_close 0.5 "+claudeTokens+" claude-exact-1")
	v = p.step("awaiting_close", id, "design", "--feedback", "again")
	want(t, "all its attempts", get(v, "usage.step.attempts")+" "+get(v, "usage.step.cost_usd"), "2 1")
	quiet("status", id)
	quiet("step", "output", id, "design")
	quiet("step", "complete", id, "design")

	p.agent("implement", `echo half > half.txt; sleep 60`)
	want(t, "detached", get(quiet("step", "run", id, "implement", "--detach"), "status"), "running")
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	want(t, "timeout", get(quiet("step", "wait", id, "implement", "--timeout", "0"), "finished"), "false")
	v = p.ok("step", "wait", id, "design")
	want(t, "the step waited for, not the last one", get(v, "usage.step.id")+" "+get(v, "usage.step.attempts")+" "+get(v, "usage.total.attempts"), "design 2 3")
	v = p.ok("step", "cancel", id, "implement")
	want(t, "cancelled step", get(v, "execution_id")+" "+get(v, "usage.step.id")+" "+get(v, "usage.step.incomplete")+" "+get(v, "usage.total.cost_usd"), id+" implement "+allUnknown+" 1")

	p.ok("step", "run", id, "implement", "--detach")
	v = p.ok("cancel", id)
	want(t, "cancelled execution", get(v, "status")+" "+get(v, "usage.steps.0.id")+" "+get(v, "usage.steps.0.attempts")+get(v, "usage.steps.1")+" "+get(v, "usage.total.attempts"), "cancelled implement 2 4")
	quiet("resume", id)
	quiet("cancel", id)
	quiet("resume", id)

	p.agent("implement", `echo x > feature.txt; rm -f half.txt`)
	p.ok("step", "run", id, "implement", "--detach")
	v = p.ok("step", "wait", id, "implement", "--timeout", "30")
	want(t, "waited", get(v, "usage.step.id")+" "+get(v, "usage.step.attempts"), "implement 3")
	quiet("step", "complete", id, "implement")
	v = p.ok("step", "run", id, "check", "--detach") // relays the answer if it already ended
	if running := get(v, "status") == "running"; running != (get(v, "usage") == "") {
		t.Fatalf("usage only once it ends: %s", dump(v))
	}
	v = p.ok("step", "wait", id, "check", "--timeout", "30")
	want(t, "command", get(v, "usage.step.id")+" "+get(v, "usage.step.type")+" "+get(v, "usage.step.attempts"), "check command 1")
	quiet("step", "reopen", id, "check", "--feedback", "again")
	want(t, "its earlier attempts still count", get(p.step("completed", id, "check"), "usage.step.attempts"), "2")
	quiet("report", id)
	quiet("step", "skip", id, "verify", "--reason", "enough")
	want(t, "skipped steps have used nothing", get(p.ok("usage", id), "steps.3.attempts"), "0")
}

func TestUsageOfAStepStillBeingPrepared(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"cancel"}, {"step", "cancel"}} {
		p := newFlow(t)
		p.write(".haro/config.yaml", "version: 1\nshow_usage: true\nworktree:\n  setup: ['touch preparing; sleep 30']\n")
		id, wt, _ := p.start()
		cmd := p.cmd("step", "run", id, "design")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "preparation", func() bool { return isThere(wt + "/preparing") })
		if args = append(args, id); args[0] == "step" {
			args = append(args, "design")
		}
		want(t, "nothing ran", get(p.ok(args...), "usage"), "")
		_ = cmd.Wait()
	}
}

func TestUsageIsNotShownUnlessAsked(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	silent := func(args ...string) {
		t.Helper()
		if text := dump(p.ok(args...)); strings.Contains(text, `"usage"`) || strings.Contains(text, `"tokens"`) {
			t.Fatalf("haro %v: %s", args, text)
		}
	}
	silent("step", "run", id, "design")
	silent("step", "wait", id, "design")
	silent("step", "output", id, "design")
	silent("step", "complete", id, "design")
	p.agent("implement", `echo half > half.txt; sleep 60`)
	for _, args := range [][]string{{"step", "cancel", id, "implement"}, {"cancel", id}} {
		silent("step", "run", id, "implement", "--detach")
		waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
		silent(args...)
	}
	silent("status", id)
	silent("report", id)
	want(t, "but it can be consulted", get(p.ok("usage", id), "total.attempts"), "3")
}

func TestUsageAcrossAnApproval(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.showUsage()
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/note.txt"`+needsAccess)
	want(t, "it stopped", get(p.step("awaiting_approval", id, "design"), "usage.step.status"), "awaiting_approval")
	want(t, "nothing ran", get(p.ok("step", "allow", id, "design"), "usage"), "")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	v := p.step("awaiting_close", id, "design")
	want(t, "both count", get(v, "usage.step.attempts")+" "+get(v, "usage.step.cost_usd"), "2 1")
}

func TestAntigravityUsageWithoutEstimateStaysUnknown(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	db, err := sql.Open("sqlite", p.dir+"/.haro/state/haro.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw string
	if err := db.QueryRow("SELECT usage FROM attempts WHERE step_id='design' AND number=1").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var u map[string]any
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	if _, ok := u["estimated_cost_usd"]; !ok {
		t.Fatalf("no estimate to strip: %s", raw)
	}
	delete(u, "estimated_cost_usd")
	for _, m := range u["models"].([]any) {
		delete(m.(map[string]any), "estimated_cost_usd")
	}
	data, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE attempts SET usage=? WHERE step_id='design' AND number=1", string(data)); err != nil {
		t.Fatal(err)
	}
	v := p.ok("usage", id)
	want(t, "cost unknown", get(v, "steps.0.cost_usd")+get(v, "steps.0.estimated_cost_usd"), "")
	contains(t, "incomplete", get(v, "steps.0.incomplete"), "cost:1")
	want(t, "model cost unknown", get(v, "steps.0.models.0.cost_usd")+get(v, "steps.0.models.0.estimated_cost_usd"), "")
	r := p.ok("report", id)
	want(t, "report omits cost", get(r, "cost_usd")+get(r, "estimated_cost_usd"), "")
	wantSameUsageTotals(t, "no backfill", p.ok("usage", id), v)
}

func TestSuggestedUsageSettingWorksOnceUncommented(t *testing.T) {
	t.Parallel()
	p := newProject(t, "")
	text := p.read(p.dir + "/.haro/config.yaml")
	contains(t, "initial configuration", text, "\n# show_usage: true\n")
	p.write(".haro/config.yaml", strings.Replace(text, "# show_usage", "show_usage", 1))
	p.ok("status")
}
