//go:build !windows

package e2e

import (
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAttemptCLIVersion(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	for i, version := range []string{"2.1.400", "unknown", "hang"} {
		p.env = append(p.env, "DOCTOR_CLAUDE_VERSION="+version)
		start := time.Now()
		p.step("awaiting_close", id, "design")
		if i == 2 && time.Since(start) > 5*time.Second {
			t.Fatal("the version probe held up the step")
		}
	}
	history := getStepHistory(p.ok("report", id), "design")
	for i, version := range []string{"2.1.358", "2.1.400", "", ""} {
		want(t, "attempt version", get(history[i], "cli_version"), version)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(p.read(p.fake + "/version-pid")))
	if err != nil || pid <= 0 {
		t.Fatalf("missing version probe PID: %v", err)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("version probe %d was not reaped: %v", pid, err)
	}
}

func getStepHistory(report obj, step string) []any {
	for _, entry := range report["steps"].([]any) {
		if get(entry, "id") == step {
			return entry.(obj)["history"].([]any)
		}
	}
	return nil
}
