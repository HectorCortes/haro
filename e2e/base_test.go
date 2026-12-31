//go:build !windows

package e2e

import (
	"encoding/json"
	"flag"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var baseBin = flag.String("base", "", "path of another build of haro, whose answers must be the same")

var executionID = regexp.MustCompile(`"execution_id": "(\w+)"`)

// varying is what differs between two runs of the same build.
var varying = regexp.MustCompile(`\d{4}-\d\d-\d\dT[\d:.]+Z|\b[0-9a-f]{40}\b|my-repo-[0-9a-f]{8}|"duration_seconds": [\d.]+`)
var cliVersionField = regexp.MustCompile(`(?m)^ + "cli_version": "[\d.]+",\n`)

// TestSameAnswersAsAnotherBuild compares every answer and prompt of a workflow
// that uses nothing new. Run it with -base after changing how executions work.
func TestSameAnswersAsAnotherBuild(t *testing.T) {
	if *baseBin == "" {
		t.Skip("set -base")
	}
	// Help lists new commands. Compare the existing fields in other answers.
	withoutHelp := func(list []string) []string {
		var out []string
		for _, text := range list {
			if !strings.HasPrefix(text, "help\n") {
				out = append(out, text)
			}
		}
		return out
	}
	now, before := withoutHelp(transcript(t, haroBin)), withoutHelp(transcript(t, *baseBin))
	if len(now) != len(before) {
		t.Fatalf("%d answers, and %d before", len(now), len(before))
	}
	for i := range now {
		expected := before[i]
		if strings.HasPrefix(expected, "workflows list\n") || strings.HasPrefix(expected, "workflows describe bad\n") {
			// v0.6.0 predates workflow steps. This diagnostic is the only
			// accepted difference in the existing answers and prompts.
			expected = strings.Replace(expected, `steps.a.type: must be \"command\" or \"agent\", found \"\"`, `steps.a.type: must be \"command\", \"agent\" or \"workflow\", found \"\"`, 1)
		}
		if now[i] != expected {
			t.Errorf("before:\n%s\nnow:\n%s", before[i], now[i])
		}
	}
	t.Logf("%d answers and prompts compared", len(now))
}

// An execution that another build started goes on with this one.
func TestExecutionOfAnotherBuildContinues(t *testing.T) {
	if *baseBin == "" {
		t.Skip("set -base")
	}
	p := newFlowWith(t, *baseBin)
	old := func(args ...string) string {
		cmd := exec.Command(*baseBin, args...)
		cmd.Dir, cmd.Env = p.dir, p.env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	id := executionID.FindStringSubmatch(old("run", "flow"))[1]
	old("step", "run", id, "design")
	p.ok("step", "complete", id, "design")
	p.closed(id, "implement")
	p.step("completed", id, "check")
	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// Run with a v0.7.0 build to check that new events leave state format 10 readable.
func TestExecutionContinuesWithPreviousBuild(t *testing.T) {
	if *baseBin == "" {
		t.Skip("set -base to a v0.7.0 build")
	}
	p := newFlowWith(t, *baseBin)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	old := func(args ...string) string {
		cmd := exec.Command(*baseBin, args...)
		cmd.Dir, cmd.Env = p.dir, p.env
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	contains(t, "old report preserves event detail", old("report", id), `"cli_version": "2.1.358"`)
	old("step", "complete", id, "design")
	old("step", "run", id, "implement")
	var before obj
	if err := json.Unmarshal([]byte(old("report", id)), &before); err != nil {
		t.Fatal(err)
	}
	older := getStepHistory(before, "implement")
	after := getStepHistory(p.ok("report", id), "implement")
	if len(older) != 1 || len(after) != 1 {
		t.Fatalf("expected one attempt in both reports, got %d and %d", len(older), len(after))
	}
	want(t, "previous build's attempt version", get(after[0], "cli_version"), get(older[0], "cli_version"))
}

func transcript(t *testing.T, bin string) []string {
	p := newFlowWith(t, *baseBin)
	p.showUsage()
	p.write(".haro/workflows/simple/workflow.yaml", one)
	p.write(".haro/workflows/bad/workflow.yaml", "version: 1\nsteps:\n  - {id: a, run: x}\n")
	p.write(".haro/workflows/cycle/workflow.yaml", "version: 1\nsteps:\n  - {id: a, type: command, run: x, depends_on: [b]}\n  - {id: b, type: command, run: x, depends_on: [a]}\n")
	p.write(".haro/workflows/fails/workflow.yaml", "version: 1\nsteps:\n  - {id: a, type: command, run: 'echo out; exit 3', produces: [x.md]}\n  - {id: b, type: command, run: 'true', depends_on: [a], requires: [x.md]}\n")
	p.commit("workflows")
	var all []string
	id := "none"
	tidy := func(text string) string {
		text = cliVersionField.ReplaceAllString(text, "")
		return varying.ReplaceAllString(strings.NewReplacer(id, "ID", filepath.Dir(p.dir), "BASE").Replace(text), "*")
	}
	run := func(args ...string) string {
		for i := range args {
			args[i] = strings.Replace(args[i], "ID", id, 1)
		}
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = p.dir, p.env
		out, _ := cmd.Output()
		if len(out) == 0 {
			t.Fatalf("haro %v answered nothing", args)
		}
		comparable := out
		var answer obj
		if json.Unmarshal(out, &answer) == nil {
			if usage, ok := answer["usage"].(obj); ok {
				delete(usage, "quota")
				comparable, _ = json.MarshalIndent(answer, "", "  ")
			}
		}
		all = append(all, tidy(strings.Join(args, " ")+"\n"+string(comparable)))
		return string(out)
	}
	begin := func(workflow string) {
		out := run("run", workflow, "--task", "Do it")
		id = executionID.FindStringSubmatch(out)[1]
		all[len(all)-1] = tidy(all[len(all)-1])
	}
	prompt := func(step string) { all = append(all, tidy(p.prompt(step))) }

	run("help")
	run("workflows", "list")
	run("workflows", "describe", "flow")
	run("workflows", "describe", "bad")
	run("run", "cycle")
	begin("flow")
	run("status", "ID")
	run("steps", "next", "ID")
	run("step", "run", "ID", "verify")
	run("step", "run", "ID", "nothing")
	run("step", "complete", "ID", "design")
	run("step", "wait", "ID", "design")
	run("step", "run", "ID", "design")
	prompt("design")
	run("step", "run", "ID", "design", "--feedback", "SHORTER")
	prompt("design")
	run("step", "output", "ID", "design")
	run("step", "skip", "ID", "design", "--reason", "x")
	run("step", "run", "ID", "implement")
	run("step", "complete", "ID", "design")
	p.agent("implement", `sleep 2; echo feature > feature.txt`)
	run("step", "run", "ID", "implement", "--detach")
	run("status", "ID")
	run("step", "run", "ID", "implement")
	run("step", "wait", "ID", "implement")
	prompt("implement")
	run("step", "complete", "ID", "implement", "--message", "feat: it")
	run("step", "run", "ID", "check")
	p.agent("verify", `RESULT='`+reported+`'`)
	run("step", "run", "ID", "verify")
	prompt("verify")
	run("step", "reopen", "ID", "implement")
	run("step", "reopen", "ID", "implement", "--feedback", "BUG")
	run("step", "reopen", "ID", "implement", "--feedback", "BUG", "--cascade")
	p.agent("implement", `echo half > half.txt; sleep 60`)
	run("step", "run", "ID", "implement", "--detach")
	waitFor(t, "partial work", func() bool {
		found, _ := filepath.Glob(filepath.Dir(p.dir) + "/data/haro/worktrees/*/" + id + "/half.txt")
		return len(found) > 0
	})
	run("step", "cancel", "ID", "verify")
	run("step", "cancel", "ID", "implement")
	run("cancel", "ID")
	run("step", "run", "ID", "implement")
	run("resume", "ID")
	p.agent("implement", `rm half.txt; echo fixed > feature.txt`)
	run("step", "run", "ID", "implement")
	prompt("implement")
	run("step", "complete", "ID", "implement")
	run("step", "run", "ID", "check")
	p.agent("verify", `DENY_READ=/etc/x/y`+needsAccess)
	run("step", "run", "ID", "verify")
	run("step", "allow", "ID", "verify")
	p.agent("verify", `echo V > .haro/artifacts/verification.md`)
	run("step", "run", "ID", "verify")
	prompt("verify")
	run("step", "complete", "ID", "verify")
	run("report", "ID")
	run("usage", "ID")
	begin("simple")
	run("step", "skip", "ID", "a", "--reason", "no")
	run("step", "run", "ID", "b")
	run("report", "ID")
	begin("fails")
	run("step", "run", "ID", "a")
	run("step", "reopen", "ID", "a", "--feedback", "x")
	run("cancel", "ID")
	run("usage", "ID")
	run("report", "none")
	return all
}
