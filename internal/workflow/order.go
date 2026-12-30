package workflow

import "slices"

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
