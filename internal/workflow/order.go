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
	groups := map[string]string{}
	dependencies := make(map[string][]string)
	order := make(map[string][]string)
	for _, s := range w.Steps {
		leaves = append(leaves, s.Steps...)
		if s.Type != Group {
			leaves = append(leaves, s)
		}
		dependencies[s.ID] = slices.Clone(s.DependsOn)
		var across []string
		for _, member := range s.Steps {
			parallel[member.ID] = s.Parallel
			groups[member.ID] = s.ID
			if s.Parallel && member.Type == Agent {
				across = append(across, member.ID)
			}
			dependencies[s.ID] = append(dependencies[s.ID], member.ID)
			dependencies[member.ID] = slices.Concat(s.DependsOn, member.DependsOn)
			order[member.ID] = slices.Concat(s.After, member.After)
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
		shared := s.ReadOnly || parallel[s.ID]
		for _, other := range leaves {
			if s.ID == other.ID {
				continue
			}
			if !shared && !dependsOn[s.ID][other.ID] && !dependsOn[other.ID][s.ID] {
				alone = append(alone, s.ID)
				break
			}
			otherShared := other.ReadOnly || parallel[other.ID]
			writersShareFolder := !s.ReadOnly && !other.ReadOnly &&
				(groups[s.ID] == groups[other.ID] || s.Type == Command && other.Type == Command)
			if shared && otherShared && !writersShareFolder && !comesAfter[s.ID][other.ID] && !comesAfter[other.ID][s.ID] {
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
		if !slices.ContainsFunc(parts[s.ID], changesCode) {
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
					leaf.After = append(leaf.After, before.ID)
				}
			}
		}
		writers = append(writers, s)
	}
}

func changesCode(s Step) bool {
	if s.Type == Group {
		return slices.ContainsFunc(s.Steps, changesCode)
	}
	return !s.ReadOnly
}
