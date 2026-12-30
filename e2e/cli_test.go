//go:build !windows

package e2e

import (
	"strings"
	"testing"
)

func TestHelpOfACommand(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	help := func(args ...string) string {
		t.Helper()
		out, err := p.cmd(args...).Output()
		if err != nil {
			t.Fatalf("haro %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	const wait = "  haro step wait <execution> <step>... [--timeout SECONDS|5m]\n"
	for _, args := range [][]string{{"step", "wait", "--help"}, {"step", "wait", "x", "design", "-h"}} {
		want(t, strings.Join(args, " "), help(args...), wait)
	}
	run := help("run", "feature", "--help")
	contains(t, "run", run, "  haro run <workflow>", "[--base REF]")
	if strings.Count(run, "haro ") != 1 {
		t.Fatalf("other commands: %s", run)
	}
	contains(t, "every line", help("step", "run", "--help"), "[--model M]", "[--detach]")
	group := help("step", "--help")
	contains(t, "a group", group, wait, "haro step cancel")
	if strings.Contains(group, "haro steps next") || strings.Contains(group, "haro report") {
		t.Fatalf("other commands: %s", group)
	}
	want(t, "all of it", help("nope", "--help"), help("help"))
	want(t, "without arguments", help("init", "--help"), "  haro init\n")
	want(t, "add workflow", help("workflows", "add", "--help"), "  haro workflows add <workflow>                add an included workflow: complete or feature\n")
	p.fails("unknown_command", "nope")
	p.fails("invalid_argument", "step", "wait")
}

func TestTimeoutUnits(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	for _, limit := range []string{"0", "0s", "1ms", "1", "1m"} {
		want(t, limit, get(p.ok("step", "wait", id, "design", "--timeout", limit), "status"), "pending")
	}
	contains(t, "message", dump(p.fails("invalid_argument", "step", "wait", id, "design", "--timeout", "soon")), "90s or 5m")
}
