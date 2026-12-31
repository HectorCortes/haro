package engine

import (
	"testing"

	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func TestChooseConsolidationSession(t *testing.T) {
	author := workflow.Candidate{Harness: "claude", Model: "writer", Effort: "low"}
	other := workflow.Candidate{Harness: "codex", Model: "other"}
	writer := &store.Attempt{Step: "write@part", Number: 2, Harness: author.Harness, Model: author.Model, Effort: author.Effort, SessionID: "author"}
	noSession := *writer
	noSession.SessionID = ""
	pause := &store.Attempt{Harness: other.Harness, Model: other.Model, Reason: accessNeeded, SessionID: "paused", Warning: "previous warning"}
	for _, trial := range []struct {
		name                                  string
		writer, pause                         *store.Attempt
		chosen                                workflow.Candidate
		repair, installed, sameFolder, failed bool
		overridden                            bool
		before                                *store.Attempt
		reason                                string
	}{
		{"conflict", writer, nil, author, false, true, true, false, false, writer, ""},
		{"repair", writer, nil, author, true, true, false, false, false, nil, "the repair works in a new folder"},
		{"no session", &noSession, nil, author, false, true, true, false, false, nil, "attempt 2 recorded no session"},
		{"missing record", nil, nil, author, false, true, true, false, false, nil, "attempt 2 recorded no session"},
		{"uninstalled", writer, nil, other, false, false, true, false, false, nil, "claude is not installed"},
		{"another candidate", writer, nil, other, false, true, true, false, false, nil, "another agent was chosen"},
		{"unavailable override falls back to author's agent", writer, nil, author, false, true, true, false, true, nil, "another agent was chosen"},
		{"recreated", writer, nil, author, false, true, false, false, false, nil, "the writer's folder was recreated"},
		{"resume failed", writer, nil, author, false, true, true, true, false, nil, "it could not continue"},
		{"next alternative", writer, nil, other, false, true, true, true, false, nil, "it could not continue"},
		{"approval", writer, pause, other, false, true, true, false, false, pause, "previous warning"},
		{"repair approval", writer, pause, other, true, true, false, false, false, pause, "previous warning"},
		{"approval resume failed", writer, pause, other, true, true, false, true, false, nil, "it could not continue"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			choice := consolidationSession{writer: "write@part", number: 2, attempt: trial.writer, repair: trial.repair, installed: trial.installed, sameFolder: trial.sameFolder, overridden: trial.overridden}
			invocation := choice.choose("solve@part", trial.chosen, trial.pause, trial.failed)
			want := trial.reason
			if want != "" && trial.before == nil {
				want = "solve@part did not continue the session that wrote write@part: " + want + ". A new session was started."
			}
			if invocation.agent != trial.chosen || invocation.before != trial.before || invocation.warning != want {
				t.Fatalf("got agent %+v, attempt %+v and warning %q, want %+v, %+v and %q", invocation.agent, invocation.before, invocation.warning, trial.chosen, trial.before, want)
			}
		})
	}
}
