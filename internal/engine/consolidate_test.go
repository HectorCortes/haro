package engine

import (
	"testing"

	"github.com/HectorCortes/haro/internal/store"
)

func TestConsolidationDecision(t *testing.T) {
	repair := consolidationRepair{Writer: "writer@item", Attempt: 1, Feedback: "fix the check"}
	for _, conflict := range []string{"", "other@item"} {
		for _, request := range []consolidationRepair{{}, repair} {
			for _, closes := range []struct {
				solved, manual, closed bool
				status, reason         string
			}{
				{false, false, false, pending, ""},
				{false, true, false, pending, ""},
				{false, false, true, skipped, cleanJoin},
				{false, true, true, skipped, manualJoin},
				{true, false, false, completed, ""},
				{true, true, false, completed, ""},
				{true, false, true, completed, ""},
				{true, true, true, completed, ""},
			} {
				status, reason, feedback := closes.status, closes.reason, ""
				if conflict != "" {
					status, reason = pending, joinConflict
				} else if request.Writer != "" {
					status, reason, feedback = pending, reopenedConsolidation, repair.Feedback
				}
				facts := consolidationFacts{conflict: conflict, repair: request, solved: closes.solved, manual: closes.manual, closed: closes.closed}
				for _, previous := range []string{pending, completed, skipped, failed, awaitingClose} {
					st := store.Step{Status: previous, Reason: accessNeeded, Feedback: "old feedback", Attempt: 2}
					got := decideConsolidation(st, facts, false)
					if got.Status != status || got.Reason != reason || got.Feedback != feedback || got.Attempt != st.Attempt {
						t.Errorf("facts %+v from %s: got %s %q %q, want %s %q %q", facts, previous, got.Status, got.Reason, got.Feedback, status, reason, feedback)
					}
				}
			}
		}
	}
}
