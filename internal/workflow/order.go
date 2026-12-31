package workflow

import (
	"fmt"
	"slices"
	"strings"
)

// ParallelWarnings lists writers whose joined code has no dependent check.
func (w *Workflow) ParallelWarnings() []string {
	check := func(step Step) bool {
		return step.Type == Command || step.Type == Agent && step.ReadOnly
	}
	var warnings []string
	unchecked := map[string][]string{}
	var nodes []string
	for _, writer := range w.Steps {
		if len(writer.Parts) == 0 || !partWriter(writer) {
			continue
		}
		if slices.ContainsFunc(w.Steps, func(step Step) bool {
			return check(step) && w.Ancestors(step.ID)[writer.ID]
		}) {
			continue
		}
		node := writer.Parts[len(writer.Parts)-1]
		if len(unchecked[node]) == 0 {
			nodes = append(nodes, node)
		}
		unchecked[node] = append(unchecked[node], writer.ID)
	}
	for _, node := range nodes {
		warnings = append(warnings, fmt.Sprintf("no step checks the joined code of %s after %s: add a command or a read-only step that depends on them, in the included workflow or after it",
			node, strings.Join(unchecked[node], ", ")))
	}
	for _, group := range w.Steps {
		if group.Type != Group || !group.Parallel {
			continue
		}
		if slices.ContainsFunc(w.Steps, func(step Step) bool {
			return check(step) && w.Ancestors(step.ID)[group.ID]
		}) {
			continue
		}
		edges := make(map[string][]string, len(group.Steps))
		for _, step := range group.Steps {
			edges[step.ID] = step.DependsOn
		}
		dependsOn := transitiveOrder(edges)
		var writers []string
		for _, writer := range group.Steps {
			if writer.Type != Agent || writer.ReadOnly || writer.Consolidator {
				continue
			}
			if !slices.ContainsFunc(group.Steps, func(step Step) bool {
				return check(step) && dependsOn[step.ID][writer.ID]
			}) {
				writers = append(writers, writer.ID)
			}
		}
		if len(writers) > 0 {
			warnings = append(warnings, fmt.Sprintf("no step checks the joined code of %s after %s: add a command or a read-only step that depends on them, in the group or after it",
				group.ID, strings.Join(writers, ", ")))
		}
	}
	return warnings
}

// ConcurrentStep names a step and the steps that can run with it.
type ConcurrentStep struct {
	Step string   `json:"step"`
	With []string `json:"with"`
}

// ConcurrentItems lists steps that can overlap between items of a group.
type ConcurrentItems struct {
	Group string   `json:"group"`
	Steps []string `json:"steps"`
}

// Concurrency describes the normal order of the loaded definition. Group
// members are described for one item, and a dependency on the group waits
// for every member.
func (w *Workflow) Concurrency() (together []ConcurrentStep, alone []string, items []ConcurrentItems) {
	var leaves []Step
	parallel := map[string]bool{}
	dependencies := make(map[string][]string)
	order := make(map[string][]string)
	key := func(id, group string) string {
		if group != "" && w.Step(id) != nil {
			return ItemStep(id, "")
		}
		return id
	}
	for _, s := range w.Steps {
		for _, member := range s.Steps {
			member.Group, member.Parts, member.InOrder = s.ID, s.Parts, s.InOrder
			leaves = append(leaves, member)
		}
		if s.Type != Group {
			leaves = append(leaves, s)
		}
		dependencies[s.ID] = slices.Clone(s.DependsOn)
		var across []string
		for _, member := range s.Steps {
			id := key(member.ID, s.ID)
			parallel[id] = s.Parallel
			if s.Parallel && !s.InOrder && member.Type == Agent {
				across = append(across, member.ID)
			}
			dependencies[s.ID] = append(dependencies[s.ID], id)
			dependencies[id] = slices.Clone(s.DependsOn)
			for _, d := range member.DependsOn {
				dependencies[id] = append(dependencies[id], key(d, s.ID))
			}
			order[id] = slices.Concat(s.After, member.After)
		}
		if len(across) > 0 {
			items = append(items, ConcurrentItems{Group: s.ID, Steps: across})
		}
		order[s.ID] = s.After
	}
	scheduled := make(map[string][]string, len(dependencies))
	for id, deps := range dependencies {
		scheduled[id] = slices.Concat(deps, order[id])
	}
	dependsOn := transitiveOrder(dependencies)
	comesAfter := transitiveOrder(scheduled)
	for _, s := range leaves {
		var with []string
		id := key(s.ID, s.Group)
		shared := s.ReadOnly || parallel[id] || s.Parallel
		for _, other := range leaves {
			otherID := key(other.ID, other.Group)
			if id == otherID {
				continue
			}
			if !shared && !dependsOn[id][otherID] && !dependsOn[otherID][id] {
				alone = append(alone, s.ID)
				break
			}
			otherShared := other.ReadOnly || parallel[otherID] || other.Parallel
			writersShareFolder := !s.ReadOnly && !other.ReadOnly && !WritersMayOverlap(s, other)
			if shared && otherShared && !writersShareFolder && !comesAfter[id][otherID] && !comesAfter[otherID][id] {
				with = append(with, other.ID)
			}
		}
		if len(with) > 0 {
			together = append(together, ConcurrentStep{Step: s.ID, With: with})
		}
	}
	return together, alone, items
}

func transitiveOrder(edges map[string][]string) map[string]map[string]bool {
	result := make(map[string]map[string]bool, len(edges))
	for id := range edges {
		seen := map[string]bool{}
		var visit func(string)
		visit = func(step string) {
			for _, before := range edges[step] {
				if !seen[before] {
					seen[before] = true
					visit(before)
				}
			}
		}
		visit(id)
		result[id] = seen
	}
	return result
}

// orderIncludes uses a stable topological order to serialize independent
// writers when at least one of them is an included workflow.
func (w *Workflow) orderIncludes(parts map[string][]Step) {
	placed := make(map[string]bool, len(w.Steps))
	var writers []Step
	for range w.Steps {
		i := slices.IndexFunc(w.Steps, func(s Step) bool {
			return !placed[s.ID] && !slices.ContainsFunc(s.DependsOn, func(d string) bool { return !placed[d] })
		})
		s := w.Steps[i] // dependencies were already validated
		placed[s.ID] = true
		parallel := s.Type == Include && s.Parallel
		writes := slices.ContainsFunc(parts[s.ID], changesCode)
		if !writes && !parallel {
			continue
		}
		ancestors := w.Ancestors(s.ID)
		for _, earlier := range writers {
			if ancestors[earlier.ID] || s.Type != Include && earlier.Type != Include {
				continue
			}
			for j := range parts[s.ID] {
				leaf := &parts[s.ID][j]
				for _, before := range parts[earlier.ID] {
					if parallel && earlier.Type == Include && earlier.Parallel {
						if waitsForEarlierInclude(*leaf) {
							leaf.After = append(leaf.After, before.ID)
						}
						for j := range leaf.Steps {
							member := &leaf.Steps[j]
							if waitsForEarlierInclude(*member) {
								member.After = append(member.After, before.ID)
							}
						}
						if leaf.Type == Group || partWriter(*leaf) || leaf.Consolidator {
							leaf.ClosesAfter = append(leaf.ClosesAfter, before.ID)
						}
					} else if writes && slices.ContainsFunc(parts[earlier.ID], changesCode) {
						leaf.After = append(leaf.After, before.ID)
					}
				}
			}
		}
		writers = append(writers, s)
	}
}

func waitsForEarlierInclude(step Step) bool {
	return step.Type == Command && !step.ReadOnly || step.Consolidator
}

// WritersMayOverlap checks whether writers belong to independently writable
// units. Their dependencies and ordering constraints are checked separately.
func WritersMayOverlap(a, b Step) bool {
	if a.Type == Command && b.Type == Command {
		return false
	}
	for i := range min(len(a.Parts), len(b.Parts)) {
		if a.Parts[i] != b.Parts[i] {
			return true
		}
	}
	if a.Group != "" && b.Group != "" && !a.InOrder && !b.InOrder {
		return a.Group != b.Group || a.Item != nil && b.Item != nil && a.Item.ID != b.Item.ID
	}
	return (len(a.Parts) == 0 || len(b.Parts) == 0) && a.Group != b.Group
}

func (w *Workflow) validateParallelIncludes(parts map[string][]Step, children map[string]*Workflow) error {
	var nodes []string
	for _, leaf := range w.Steps {
		if len(leaf.Parts) == 0 || children[leaf.Parts[0]] == nil {
			continue
		}
		node := leaf.Parts[0]
		if !slices.Contains(nodes, node) {
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	if len(nodes) == 1 {
		return fmt.Errorf("steps.%s.parallel: only %s has it; another included workflow that can run at the same time needs parallel: true too", nodes[0], nodes[0])
	}
	count := len(w.Steps)
	for _, group := range w.Steps {
		if len(group.Parts) == 0 {
			continue
		}
		for _, member := range group.Steps {
			if member.Consolidator {
				count++
			}
		}
	}
	if count > maxIncludedSteps {
		return fmt.Errorf("steps: with the included workflows there are %d; the limit is %d", count, maxIncludedSteps)
	}
	edges := make(map[string][]string, len(w.Steps))
	for _, leaf := range w.Steps {
		edges[leaf.ID] = slices.Concat(leaf.DependsOn, leaf.After)
	}
	before := transitiveOrder(edges)
	for _, id := range nodes {
		overlaps := slices.ContainsFunc(nodes, func(other string) bool {
			return other != id && slices.ContainsFunc(parts[id], func(a Step) bool {
				return slices.ContainsFunc(parts[other], func(b Step) bool {
					return !a.Consolidator && !b.Consolidator && !before[a.ID][b.ID] && !before[b.ID][a.ID]
				})
			})
		})
		if !overlaps {
			return fmt.Errorf("steps.%s.parallel: %s never runs at the same time as another included workflow with parallel: true; remove it, or change depends_on or the order of the steps between them", id, id)
		}
	}
	return nil
}

func changesCode(s Step) bool {
	if s.Type == Group {
		return slices.ContainsFunc(s.Steps, changesCode)
	}
	return !s.ReadOnly
}
