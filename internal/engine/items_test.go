package engine

import (
	"slices"
	"testing"

	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// A list closed while a cancellation waits puts new steps between the others.
func TestStepsThatRanAreFoundByName(t *testing.T) {
	before := []store.Step{{ID: "list", Status: running, Attempt: 1}, {ID: "do@b", Attempt: 2}, {ID: "end", Attempt: 1}}
	s := &session{steps: []store.Step{{ID: "list", Status: completed, Attempt: 1}, {ID: "do@a"}, {ID: "do@b", Attempt: 2}, {ID: "end", Attempt: 1}}}
	s.flow = &workflow.Workflow{}
	if got := s.ran(before); !slices.Equal(got, []string{"list"}) {
		t.Errorf("got %v", got)
	}
}
