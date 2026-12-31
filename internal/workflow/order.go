package workflow

import "slices"

// ConcurrentStep names a read-only step and the steps that can run with it.
type ConcurrentStep struct {
	Step string   `json:"step"`
	With []string `json:"with"`
}

// Concurrency describes the normal order of the loaded definition. Group
// members are described for one item, and a dependency on the group waits
// for every member.
func (w *Workflow) Concurrency() (together []ConcurrentStep, alone []string) {
	var leaves []Step
	dependencies := make(map[string][]string)
	order := make(map[string][]string)
	for _, s := range w.Steps {
		leaves = append(leaves, s.Steps...)
		if s.Type != Group {
			leaves = append(leaves, s)
		}
		dependencies[s.ID] = slices.Clone(s.DependsOn)
		for _, member := range s.Steps {
			dependencies[s.ID] = append(dependencies[s.ID], member.ID)
			dependencies[member.ID] = slices.Concat(s.DependsOn, member.DependsOn)
			order[member.ID] = slices.Concat(s.After, member.After)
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
		for _, other := range leaves {
			if s.ID == other.ID {
				continue
			}
			if !s.ReadOnly && !dependsOn[s.ID][other.ID] && !dependsOn[other.ID][s.ID] {
				alone = append(alone, s.ID)
				break
			}
			if s.ReadOnly && other.ReadOnly && !comesAfter[s.ID][other.ID] && !comesAfter[other.ID][s.ID] {
				with = append(with, other.ID)
			}
		}
		if len(with) > 0 {
			together = append(together, ConcurrentStep{Step: s.ID, With: with})
		}
	}
	return together, alone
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
