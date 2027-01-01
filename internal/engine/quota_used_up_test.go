package engine

import (
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func TestQuotaUsedUpView(t *testing.T) {
	reset := time.Now().UTC().Add(time.Hour)
	first := store.Attempt{Number: 1, Harness: "codex", Status: failed, GaveWay: true, QuotaUsedUp: &agent.QuotaUsedUp{ResetsAt: reset}}
	retry := first
	retry.Number = 2
	second := store.Attempt{Number: 3, Harness: "claude", Status: failed, QuotaUsedUp: &agent.QuotaUsedUp{}}
	for _, tc := range []struct {
		name, status, reason string
		attempts             []store.Attempt
		count, takeover      int
		earliest             time.Time
	}{
		{"all exhausted", failed, "agent_failed", []store.Attempt{first, retry, second}, 2, 3, reset},
		{"still running", running, "", []store.Attempt{first, {Number: 2, Harness: "claude", Status: running}}, 1, 2, time.Time{}},
		{"other failure", failed, "agent_failed", []store.Attempt{first, {Number: 2, Harness: "claude", Status: failed}}, 1, 2, time.Time{}},
		{"interrupted before next agent", failed, interrupted, []store.Attempt{first}, 1, 0, time.Time{}},
		{"next run", succeeded, "", []store.Attempt{second, {Number: 4, Harness: "claude", Status: succeeded}}, 0, 0, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := quotaUsedUp(tc.attempts, tc.status, tc.reason)
			if tc.count == 0 {
				if got != nil {
					t.Fatalf("unexpected quota: %+v", got)
				}
				return
			}
			if got == nil || len(got.Agents) != tc.count || !got.EarliestReset.Equal(tc.earliest) {
				t.Fatalf("unexpected quota: %+v", got)
			}
			takeover := got.Agents[0].TookOver
			if tc.takeover == 0 && takeover != nil || tc.takeover != 0 && (takeover == nil || takeover.Attempt != tc.takeover) {
				t.Fatalf("unexpected quota: %+v", got)
			}
		})
	}
}

func TestQuotaAttemptInterruptedBetweenAgents(t *testing.T) {
	events := []store.Event{
		{Step: "implement", Type: "attempt_failed", Detail: []byte(`{"attempt":1,"gave_way":true,"quota_used_up":{}}`)},
		{Step: "implement", Type: "attempt_interrupted", Detail: []byte(`{"attempt":1}`)},
		{Step: "verify", Type: "attempt_failed", Detail: []byte(`{"attempt":1,"gave_way":true,"agent_exited":true}`)},
		{Step: "verify", Type: "attempt_interrupted", Detail: []byte(`{"attempt":1}`)},
	}
	attempts := []store.Attempt{
		{Step: "implement", Number: 1, Status: failed, Harness: "codex"},
		{Step: "verify", Number: 1, Status: failed, Harness: "codex"},
	}
	applyAttemptDetails(attempts, readAttemptDetails(events))
	if attempts[0].QuotaUsedUp == nil || attempts[0].GaveWay {
		t.Fatalf("unexpected interrupted attempt: %+v", attempts[0])
	}
	if !attempts[1].AgentExited || attempts[1].GaveWay {
		t.Fatalf("runner interruption lost the completed CLI exit: %+v", attempts[1])
	}
}

func TestStillWithoutQuotaView(t *testing.T) {
	now := time.Now().UTC()
	stamp := func(delta time.Duration) string { return now.Add(delta).Format(time.RFC3339Nano) }
	exhausted := store.Attempt{Step: "old", Harness: "codex", Model: "m", Status: failed, EndedAt: stamp(-time.Minute), QuotaUsedUp: &agent.QuotaUsedUp{}}
	for _, tc := range []struct {
		name, status, reason string
		start                time.Duration
		reset                time.Time
		first                string
		want                 int
		cliExited            bool
	}{
		{"unknown reset", "", "", 0, time.Time{}, "codex", 1, false},
		{"expired", "", "", 0, now, "codex", 0, false},
		{"success", succeeded, "", -time.Second, time.Time{}, "codex", 0, true},
		{"another failure", failed, "agent_failed", -time.Second, time.Time{}, "codex", 0, true},
		{"agent stopped before exit", failed, "agent_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"permission needed", failed, accessNeeded, -time.Second, time.Time{}, "codex", 0, true},
		{"permission denied", failed, permissionDenied, -time.Second, time.Time{}, "codex", 0, true},
		{"reported failure", failed, reportedFailure, -time.Second, time.Time{}, "codex", 0, true},
		{"invalid result", failed, "invalid_result", -time.Second, time.Time{}, "codex", 0, true},
		{"invalid verdict", failed, "invalid_verdict", -time.Second, time.Time{}, "codex", 0, true},
		{"invalid items", failed, "invalid_items", -time.Second, time.Time{}, "codex", 0, true},
		{"unresolved conflicts", failed, "unresolved_conflicts", -time.Second, time.Time{}, "codex", 0, true},
		{"snapshot failed", failed, "snapshot_failed", -time.Second, time.Time{}, "codex", 0, true},
		{"future failure reason", failed, "another_reason", -time.Second, time.Time{}, "codex", 0, true},
		{"cancelled", cancelled, cancelled, -time.Second, time.Time{}, "codex", 1, false},
		{"interrupted", interrupted, interrupted, -time.Second, time.Time{}, "codex", 1, false},
		{"preparation failure", failed, "setup_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"scratch failure", failed, "scratch_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"start failure", failed, "start_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"worktree failure", failed, "worktree_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"missing input", failed, "missing_artifact", -time.Second, time.Time{}, "codex", 1, false},
		{"changed input", failed, "artifact_changed", -time.Second, time.Time{}, "codex", 1, false},
		{"invalid artifact folder", failed, "invalid_artifacts", -time.Second, time.Time{}, "codex", 1, false},
		{"command failure", failed, "command_failed", -time.Second, time.Time{}, "codex", 1, false},
		{"timeout", failed, "timeout", -time.Second, time.Time{}, "codex", 1, false},
		{"parallel earlier start", succeeded, "", -time.Hour, time.Time{}, "codex", 1, true},
		{"first agent is fine", "", "", 0, time.Time{}, "claude", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := exhausted
			a.QuotaUsedUp = &agent.QuotaUsedUp{ResetsAt: tc.reset}
			attempts := []store.Attempt{a}
			if tc.status != "" {
				attempts = append(attempts, store.Attempt{Harness: "codex", Model: "m", Status: tc.status, Reason: tc.reason, AgentExited: tc.cliExited, StartedAt: stamp(tc.start), EndedAt: stamp(0)})
			}
			got := stillWithoutQuota(attempts, []quotaStep{{"next", []workflow.Candidate{{Harness: tc.first, Model: "m"}, {Harness: "codex", Model: "m"}}}}, now)
			if len(got) != tc.want {
				t.Fatalf("unexpected quota: %+v", got)
			}
			if len(got) != 0 && (len(got[0].Steps) != 1 || got[0].Steps[0] != "next" || got[0].RanOutAt != a.EndedAt) {
				t.Fatalf("unexpected quota: %+v", got)
			}
		})
	}
}
