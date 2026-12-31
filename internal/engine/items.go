package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/redact"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	// removedFromList is the reason of a step whose item is no longer in the list.
	removedFromList = "removed_from_list"
	// wasClosed is the reason of a step that was completed when the step that
	// makes its list was reopened. It is completed again if its item stays the
	// same.
	wasClosed = "was_closed"
)

const itemsText = `
- %s is a list: later steps are repeated for each of its items, in order. Write it as JSON with exactly these fields, all of them required:
  {"items": [{"id": "t1", "title": "a few words", "details": "what to do and what it must satisfy"}]}
  - id: lowercase letters, digits, '-' and '_', at most 40 characters, different for each item. The list has from 1 to 50 items.
  - details: another agent works on each item. Of the other items it only sees the title.`

// lastListText is for an agent that makes a list again.
const lastListText = `
  - The last closed list has these items: %s. If one stays as it was there, write only its id, as in {"id": %q}: Haro fills in the rest, and work already done on it is not repeated. If one changes, keep its id and write its title and details again.`

// ItemView is the public state of an item: the one of its steps, together.
type ItemView struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// ItemChanges lists the items affected by closing the step that makes the list.
type ItemChanges struct {
	Added   []string `json:"added,omitempty"`
	Changed []string `json:"changed,omitempty"`
	// Kept has the ones that did not change and whose closed steps stay closed.
	Kept    []string `json:"kept,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// read loads the steps of the execution, with the ones created for each item.
func (s *session) read(ctx context.Context) error {
	flow := &workflow.Workflow{}
	if err := json.Unmarshal([]byte(s.exec.Definition), flow); err != nil {
		return err
	}
	steps, err := s.st.Steps(ctx, s.exec.ID)
	if err != nil {
		return err
	}
	var created []workflow.Repetition
	for _, st := range steps {
		if st.Item != nil {
			created = append(created, workflow.Repetition{ID: st.ID, Item: st.Item, Removed: st.Reason == removedFromList})
		}
	}
	flow.Repeat(created)
	s.flow, s.steps = flow, steps
	return nil
}

// work returns a step that can run: a group is only the steps of its items.
func (s *session) work(id string) (*store.Step, *workflow.Step, error) {
	if err := s.joinErrors[id]; err != nil {
		return nil, nil, err
	}
	st, def, err := s.step(id)
	if err == nil && def.Type == workflow.Group {
		return nil, nil, groupError(def)
	}
	return st, def, err
}

func groupError(def *workflow.Step) *Error {
	if len(def.Repeated) == 0 {
		return fail("invalid_state", "%s repeats its steps for each item of %s, and there is no list yet; until then it can only be skipped", def.ID, def.ForEach)
	}
	return fail("invalid_state", "%s repeats its steps for each item of %s; name one of them: %s", def.ID, def.ForEach, brief(def.Repeated)).with("steps", def.Repeated)
}

// stateOf returns the public status of a step. The one of a group comes from the
// steps of its items.
func (s *session) stateOf(st store.Step) string {
	if def := s.flow.Step(st.ID); len(def.Repeated) > 0 {
		return s.together(def.Repeated)
	}
	return shown(st)
}

// together returns the status of several steps as if they were one.
func (s *session) together(ids []string) string {
	var all []string
	for _, st := range s.steps {
		if slices.Contains(ids, st.ID) {
			all = append(all, shown(st))
		}
	}
	for _, status := range []string{running, awaitingClose, failed, awaitingApproval, pending, completed} {
		if slices.Contains(all, status) {
			return status
		}
	}
	return skipped
}

// items returns the items in the list of a group.
func (s *session) items(group *workflow.Step) []ItemView {
	var list []ItemView
	if len(group.Repeated) > 0 {
		for ids := range slices.Chunk(group.Repeated, len(group.Steps)) {
			it := s.flow.Step(ids[0]).Item
			list = append(list, ItemView{it.ID, redact.Visible(it.Title), s.together(ids)})
		}
	}
	return list
}

// itemContext is what the agent of a step repeated for an item needs to know
// about it.
func (s *session) itemContext(def *workflow.Step) (title, body string) {
	list := s.items(s.flow.Step(def.Group))
	body = def.Item.Details + "\n\nThis step is repeated for each item of a list. Do only this one: the others have their own turn."
	at := 0
	var others []string
	for i, it := range list {
		if it.ID == def.Item.ID {
			at = i + 1
			continue
		}
		others = append(others, fmt.Sprintf("- %s - %s (%s)", it.ID, it.Title, it.Status))
	}
	if len(others) > 0 {
		body += "\n\nThe others:\n\n" + strings.Join(others, "\n")
	}
	return fmt.Sprintf("Item: %s - %s (%d of %d)", def.Item.ID, def.Item.Title, at, len(list)), body
}

// repeats reports whether an artifact is the list of some group.
func (s *session) repeats(artifact string) bool {
	return slices.ContainsFunc(s.flow.Steps, func(d workflow.Step) bool { return d.ForEach == artifact })
}

// lastList returns the items of a list as it was closed the last time, or none.
func (s *session) lastList(name string) []workflow.Item {
	var list []workflow.Item
	for _, g := range s.flow.Steps {
		if g.ForEach != name {
			continue
		}
		for _, id := range g.Repeated {
			if it := *s.flow.Step(id).Item; !slices.ContainsFunc(list, it.SameWork) {
				list = append(list, it)
			}
		}
	}
	return list
}

// lists checks the lists among the files that a step produced, and returns them
// by name. In files, it completes the items that have only their id.
func (s *session) lists(def *workflow.Step, files map[string][]byte) (map[string][]workflow.Item, error) {
	lists := map[string][]workflow.Item{}
	for _, name := range def.Produces {
		if !s.repeats(name) {
			continue
		}
		items, complete, err := workflow.ParseItems(files[name], s.lastList(name), s.parallelList(name))
		if err == nil && len(complete) > maxArtifact {
			err = fmt.Errorf("with all its items complete it is larger than %d bytes", maxArtifact)
		}
		if err != nil {
			return nil, fail("invalid_items", "%s is not a valid list of items: %v", name, err)
		}
		lists[name], files[name] = items, complete
	}
	return lists, nil
}

func (s *session) parallelList(name string) bool {
	return slices.ContainsFunc(s.flow.Steps, func(group workflow.Step) bool {
		return group.ForEach == name && group.Parallel && !group.InOrder
	})
}

// relist returns the steps of the execution, in order, as some new lists leave
// them.
func (s *session) relist(ctx context.Context, lists map[string][]workflow.Item) ([]store.Step, ItemChanges, error) {
	var steps []store.Step
	var changes ItemChanges
	relisted := map[string]bool{}
	for _, st := range s.steps {
		def := s.flow.Step(st.ID)
		if relisted[def.Group] {
			continue
		}
		steps = append(steps, st)
		if items, ok := lists[def.ForEach]; ok && st.Status != skipped {
			relisted[st.ID] = true
			steps = append(steps, s.relistGroup(def, items, &changes)...)
		}
	}
	if len(relisted) == 0 {
		return steps, changes, nil
	}
	projected := make(map[string]store.Step, len(steps))
	for _, st := range steps {
		projected[st.ID] = st
	}
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return nil, changes, err
	}
	for i, next := range steps {
		old, def, err := s.step(next.ID)
		if err != nil || !def.Consolidator || !relisted[def.Group] {
			continue
		}
		if next.Reason == removedFromList {
			steps[i] = decideConsolidation(next, consolidationFacts{omitted: removedFromList}, false)
			continue
		}
		repair := repairRequested(events, next.ID)
		facts, err := s.consolidationFacts(events, def, projected, "", nil, repair)
		if err != nil {
			return nil, changes, err
		}
		// A skipped repair can still have a writer closed by the consolidator.
		keptSkip := old.Status == skipped && facts.solved
		keep := old.Item.SameWork(*next.Item) && old.Reason != removedFromList &&
			(facts.repair.Writer != "" || facts.conflict != "" || keptSkip)
		steps[i] = decideConsolidation(next, facts, keep)
	}
	return steps, changes, nil
}

func (s *session) retireRelistedParts(steps []store.Step) error {
	for _, next := range steps {
		if next.Item == nil || next.Status != pending && next.Reason != removedFromList {
			continue
		}
		old, def, err := s.step(next.ID)
		if err != nil || !isPart(def) {
			continue
		}
		if !next.Item.SameWork(*old.Item) || (next.Reason == removedFromList) != (old.Reason == removedFromList) {
			if err := s.retirePart(old); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *session) placeRelistedSteps(tx *store.Tx, steps []store.Step) {
	tx.PlaceSteps(s.exec.ID, steps)
	for _, st := range steps {
		if def := s.flow.Step(st.ID); def != nil && def.Consolidator {
			tx.SaveStep(s.exec.ID, &st)
		}
	}
}

func (s *session) relistGroup(group *workflow.Step, items []workflow.Item, changes *ItemChanges) []store.Step {
	note := func(list *[]string, item string) {
		if !slices.Contains(*list, item) {
			*list = append(*list, item)
		}
	}
	var steps []store.Step
	current := map[string]bool{}
	for _, it := range items {
		for _, def := range group.Steps {
			st := store.Step{ID: workflow.ItemStep(def.ID, it.ID), Status: pending}
			if old, _, err := s.step(st.ID); err == nil {
				st = *old
			}
			switch {
			case st.Item == nil || st.Reason == removedFromList:
				st.Status, st.Reason = pending, ""
				note(&changes.Added, it.ID)
			case !st.Item.SameWork(it):
				st.Status, st.Reason = pending, ""
				note(&changes.Changed, it.ID)
			case st.Status == pending && st.Reason == wasClosed:
				st.Status, st.Reason = completed, ""
				note(&changes.Kept, it.ID)
			}
			st.Item = &it
			current[st.ID] = true
			steps = append(steps, st)
		}
	}
	for _, st := range s.steps {
		if s.flow.Step(st.ID).Group != group.ID || current[st.ID] {
			continue
		}
		if st.Reason != removedFromList {
			st.Status, st.Reason = skipped, removedFromList
			note(&changes.Removed, st.Item.ID)
		}
		steps = append(steps, st)
	}
	return steps
}

// listMaker returns the step that makes the list a step is repeated for, or "".
func (s *session) listMaker(id string) string {
	def := s.flow.Step(id)
	if def.Group == "" {
		return ""
	}
	return s.flow.Producer(s.flow.Step(def.Group).ForEach).ID
}

// remakesList reports whether reopening a step means that the list another one
// is repeated for will be closed again.
func (s *session) remakesList(reopened, id string) bool {
	maker := s.listMaker(id)
	if maker == "" || maker == reopened {
		return maker != ""
	}
	st, _, err := s.step(maker)
	return err == nil && st.Status != skipped && s.flow.Ancestors(maker)[reopened]
}
