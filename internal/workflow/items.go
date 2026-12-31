package workflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

const (
	maxItems  = 50
	maxItemID = 40
)

// Item is one entry of the list of a group.
type Item struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Details string   `json:"details"`
	After   []string `json:"after,omitempty"`
}

// SameWork reports whether the item's instructions are unchanged.
func (it Item) SameWork(other Item) bool {
	return it.ID == other.ID && it.Title == other.Title && it.Details == other.Details
}

// ParseItems reads the list of a group. An item with only its id stays as it is
// in last, the last closed list. An unknown field is an error, so that nothing
// is lost without notice. It also returns the list with every item complete:
// data itself if nothing was missing.
func ParseItems(data []byte, last []Item, parallel bool) ([]Item, []byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil, errors.New("it is missing or empty")
	}
	var list struct {
		Items []struct {
			ID      string          `json:"id"`
			Title   *string         `json:"title"` // nil when absent
			Details *string         `json:"details"`
			After   json.RawMessage `json:"after"`
		} `json:"items"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return nil, nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("there is something after the list")
	}
	if n := len(list.Items); n < 1 || n > maxItems {
		return nil, nil, fmt.Errorf("it must have from 1 to %d items, found %d", maxItems, n)
	}
	var items []Item
	seen := map[string]bool{}
	short := false
	for i, it := range list.Items {
		at := slices.IndexFunc(last, func(l Item) bool { return l.ID == it.ID })
		var after []string
		if it.After != nil {
			if !parallel {
				return nil, nil, errors.New("json: unknown field \"after\"")
			}
			if err := json.Unmarshal(it.After, &after); err != nil {
				return nil, nil, fmt.Errorf("items[%d].after: %w", i, err)
			}
		}
		onlyID := it.Title == nil && it.Details == nil
		switch {
		case !idPattern.MatchString(it.ID) || len(it.ID) > maxItemID:
			return nil, nil, fmt.Errorf("items[%d].id: %q must use lowercase letters, digits, '-' and '_', and at most %d characters", i, it.ID, maxItemID)
		case seen[it.ID]:
			return nil, nil, fmt.Errorf("items[%d].id: %q is repeated", i, it.ID)
		case onlyID && at < 0:
			return nil, nil, fmt.Errorf("items[%d]: %q has only its id, and it is not in the last closed list: write also its title and details", i, it.ID)
		case onlyID:
			item := last[at]
			if it.After != nil {
				item.After = after
			}
			items, short = append(items, item), true
		case it.Title == nil || strings.TrimSpace(*it.Title) == "":
			return nil, nil, fmt.Errorf("items[%d].title is required", i)
		case it.Details == nil || strings.TrimSpace(*it.Details) == "":
			return nil, nil, fmt.Errorf("items[%d].details is required", i)
		default:
			items = append(items, Item{ID: it.ID, Title: *it.Title, Details: *it.Details, After: after})
		}
		for _, earlier := range items[len(items)-1].After {
			if !seen[earlier] {
				return nil, nil, fmt.Errorf("items[%d].after: %q must be an earlier item of the list", i, earlier)
			}
		}
		seen[it.ID] = true
	}
	if !short {
		return items, data, nil
	}
	var complete bytes.Buffer
	enc := json.NewEncoder(&complete)
	enc.SetEscapeHTML(false) // agents read it
	enc.SetIndent("", "  ")
	err := enc.Encode(map[string][]Item{"items": items})
	return items, complete.Bytes(), err
}

// ItemStep names a step of a group for one item. No step of a definition can
// have that name.
func ItemStep(step, item string) string { return step + "@" + item }

// Repetition is a step of a group created for an item.
type Repetition struct {
	ID   string
	Item *Item
	// Removed is true when the item is no longer in the list.
	Removed bool
}

// Repeat adds the steps created for each item after their group. They come in
// the order of the list.
func (w *Workflow) Repeat(created []Repetition) {
	var steps []Step
	for _, g := range w.Steps {
		at := len(steps)
		steps = append(steps, g)
		for _, c := range created {
			name, _, _ := strings.Cut(c.ID, "@")
			i := slices.IndexFunc(g.Steps, func(s Step) bool { return s.ID == name })
			if i < 0 {
				continue
			}
			s := g.repeat(g.Steps[i], c.Item)
			if !c.Removed {
				if (!g.Parallel || g.InOrder) && len(g.Steps[i].DependsOn) == 0 {
					earlier := slices.DeleteFunc(slices.Clone(steps[at].Repeated), func(id string) bool { return strings.HasSuffix(id, ItemStep("", c.Item.ID)) })
					s.After = slices.Concat(s.After, earlier)
				}
				if g.Parallel && !g.InOrder {
					for _, earlier := range steps[at].Repeated {
						_, id, _ := strings.Cut(earlier, "@")
						if id != c.Item.ID && (s.Type == Command || s.Consolidator || slices.Contains(c.Item.After, id)) {
							s.After = append(s.After, earlier)
						}
					}
				}
				steps[at].Repeated = append(steps[at].Repeated, s.ID)
			}
			steps = append(steps, s)
		}
	}
	w.Steps = steps
}

// repeat returns a step of the group for an item.
func (g Step) repeat(s Step, it *Item) Step {
	var deps []string
	for _, d := range s.DependsOn {
		deps = append(deps, ItemStep(d, it.ID))
	}
	// What the steps of the group produce has a place for each item.
	folder := g.ArtifactDir()
	group := strings.ReplaceAll(g.ID, ".", "/")
	place := func(names []string) []string {
		names = slices.Clone(names)
		for i, a := range names {
			if slices.ContainsFunc(g.Steps, func(s Step) bool { return slices.Contains(s.Produces, a) }) {
				names[i] = path.Join(group, it.ID, strings.TrimPrefix(a, folder+"/"))
			}
		}
		return names
	}
	s.ID, s.Group, s.Item, s.DependsOn = ItemStep(s.ID, it.ID), g.ID, it, append(deps, g.DependsOn...)
	s.Parallel = g.Parallel
	s.InOrder = g.InOrder
	s.After = slices.Concat(s.After, g.After)
	s.ClosesAfter = slices.Concat(s.ClosesAfter, g.ClosesAfter)
	s.Parts = g.Parts
	s.Requires, s.Uses, s.Produces = place(s.Requires), place(s.Uses), place(s.Produces)
	return s
}
