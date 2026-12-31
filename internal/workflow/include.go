package workflow

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	maxIncludedSteps = 200
	maxIncludedName  = 80
)

func checkIncludeFields(steps []Step, syntax []map[string]yaml.Node, inGroup bool) error {
	// YAML omits null entries when decoding a sequence of structs.
	syntax = slices.DeleteFunc(syntax, func(fields map[string]yaml.Node) bool { return fields == nil })
	for i, s := range steps {
		fields := syntax[i]
		if _, has := fields["consolidate"]; has {
			if s.Consolidate == nil {
				return fmt.Errorf("steps.%s.%s", s.ID, invalidConsolidate)
			}
			if !s.Parallel || s.ForEach == "" && s.Type != Include {
				return fmt.Errorf("steps.%s.%s", s.ID, misplacedConsolidate)
			}
		}
		if s.Type == Include {
			if inGroup {
				return fmt.Errorf("steps.%s.type: a workflow cannot be included inside a group", s.ID)
			}
			for field := range fields {
				switch field {
				case "id", "type", "depends_on", "workflow", "with", "parallel", "consolidate":
				default:
					return fmt.Errorf("steps.%s.type: a workflow step has only id, type, depends_on, workflow, with, parallel and consolidate", s.ID)
				}
			}
			continue
		}
		if _, has := fields["parallel"]; has && s.ForEach == "" {
			return fmt.Errorf("steps.%s.parallel: only a group with for_each or an included workflow can have it", s.ID)
		}
		_, hasWorkflow := fields["workflow"]
		_, hasWith := fields["with"]
		if hasWorkflow || hasWith {
			return fmt.Errorf(`steps.%s.type: workflow and with only apply to steps of type "workflow"`, s.ID)
		}
		if len(s.Steps) > 0 {
			var inner []map[string]yaml.Node
			node := fields["steps"]
			if err := node.Decode(&inner); err != nil {
				return fmt.Errorf("steps.%s.steps: %w", s.ID, err)
			}
			if err := checkIncludeFields(s.Steps, inner, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// IncludeError identifies the workflow file that could not be loaded.
type IncludeError struct {
	File string
	node string
	err  error
}

func (e *IncludeError) Error() string {
	return fmt.Sprintf("%s, included as %s: %v", e.File, e.node, e.err)
}

type inputNeed struct {
	reason string
	field  string
}

func (w *Workflow) recordNeed(name string, need inputNeed) {
	if _, exists := w.needed[name]; !exists && slices.Contains(w.Inputs, name) {
		w.needed[name] = need
	}
}

func loadChild(base *os.Root, node string, stack []string, step Step, knownHarness func(string) bool) (*Workflow, error) {
	at := "steps." + step.ID
	if start := slices.Index(stack, step.Workflow); start >= 0 {
		return nil, fmt.Errorf("%s.workflow: cycle: %s -> %s", at, strings.Join(stack[start:], " -> "), step.Workflow)
	}
	if node != "" {
		node += "."
	}
	child, err := load(base, step.Workflow, node+step.ID, stack, knownHarness)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%s.workflow: there is no workflow %q in .haro/workflows", at, step.Workflow)
	}
	if err != nil {
		return nil, err
	}
	for _, input := range slices.Sorted(maps.Keys(step.With)) {
		if !slices.Contains(child.Inputs, input) {
			return nil, fmt.Errorf("%s.with: %q is not in the inputs of %s (%s)", at, input, child.Name, listed(child.Inputs))
		}
	}
	for _, input := range child.Inputs {
		if need, required := child.needed[input]; required {
			if _, given := step.With[input]; !given {
				return nil, fmt.Errorf("%s.with: %s cannot work without %q: %s; say which file it is", at, child.Name, input, need.reason)
			}
		}
	}
	return child, nil
}

// listed writes the names that a workflow declares, for an error.
func listed(names []string) string {
	if len(names) == 0 {
		return "it has none"
	}
	return strings.Join(names, ", ")
}

type includedGuide struct {
	name string
	node string
	text string
}

func (w *Workflow) expand(base *os.Root, dir string, children map[string]*Workflow) error {
	if len(children) == 0 {
		return nil
	}
	parts := make(map[string][]Step, len(w.Steps))
	for _, s := range w.Steps {
		child := children[s.ID]
		if child == nil {
			parts[s.ID] = []Step{s}
			continue
		}
		for _, leaf := range child.Steps {
			leaf = prefixStep(s.ID, child.Name, leaf)
			if s.Parallel {
				leaf.Parts = append([]string{s.ID}, leaf.Parts...)
			}
			if err := checkIncludedName(leaf.ID); err != nil {
				return err
			}
			for _, inner := range leaf.Steps {
				if err := checkIncludedName(inner.ID); err != nil {
					return err
				}
			}
			// Expand the node's dependencies alongside the ordinary steps below.
			if len(leaf.DependsOn) == 0 {
				leaf.DependsOn = s.DependsOn
			}
			parts[s.ID] = append(parts[s.ID], leaf)
		}
		if s.Parallel {
			for _, name := range child.Inputs {
				if err := checkConsolidationArtifact(path.Join(s.ID, name)); err != nil {
					return fmt.Errorf("steps.%s.inputs: %w", s.ID, err)
				}
			}
			for _, leaf := range (&Workflow{Steps: parts[s.ID]}).All() {
				for _, name := range leaf.Produces {
					if err := checkConsolidationArtifact(name); err != nil {
						return fmt.Errorf("steps.%s.produces: %w", leaf.ID, err)
					}
				}
			}
			leaves, err := w.includedConsolidators(base, dir, s, parts[s.ID])
			if err != nil {
				return err
			}
			parts[s.ID] = leaves
		}
		w.includeInputs(s, child)
		if child.hasGuide {
			w.includedGuides = append(w.includedGuides, includedGuide{child.Name, s.ID, child.ownGuide})
		}
		for _, guide := range child.includedGuides {
			guide.node = s.ID + "." + guide.node
			w.includedGuides = append(w.includedGuides, guide)
		}
	}
	w.orderIncludes(parts)
	var steps []Step
	for _, s := range w.Steps {
		for _, leaf := range parts[s.ID] {
			var deps []string
			for _, d := range leaf.DependsOn {
				if children[d] == nil {
					deps = append(deps, d)
				} else {
					for _, dependency := range parts[d] {
						deps = append(deps, dependency.ID)
					}
				}
			}
			leaf.DependsOn = deps
			if leaf.ForEach != "" {
				leaf.ForEach = w.SourceArtifact(leaf.ForEach)
			}
			steps = append(steps, leaf)
		}
	}
	w.Steps = steps
	if err := w.validateParallelIncludes(parts, children); err != nil {
		return err
	}
	var guide strings.Builder
	guide.WriteString(w.ownGuide)
	for _, part := range w.includedGuides {
		if guide.Len() != 0 {
			if !strings.HasSuffix(guide.String(), "\n") {
				guide.WriteByte('\n')
			}
			guide.WriteByte('\n')
		}
		fmt.Fprintf(&guide, "# Included workflow: %s, as %s\n\nWhere this part names a step `x`, its full name is `%s.x`. Its files are in `%s/`.\n\n", part.name, part.node, part.node, strings.ReplaceAll(part.node, ".", "/"))
		guide.WriteString(part.text)
	}
	w.Guide = guide.String()
	return nil
}

func (w *Workflow) includeInputs(node Step, child *Workflow) {
	if len(node.With)+len(child.Given) == 0 {
		return
	}
	if w.Given == nil {
		w.Given = make(map[string]string)
	}
	for input, source := range node.With {
		w.Given[path.Join(node.ID, input)] = source
	}
	for input, source := range child.Given {
		if mapped, ok := node.With[source]; ok {
			w.Given[path.Join(node.ID, input)] = mapped
		} else {
			w.Given[path.Join(node.ID, input)] = path.Join(node.ID, source)
		}
	}
}

func prefixStep(node, child string, s Step) Step {
	prefix := func(names []string, sep string) []string {
		names = slices.Clone(names)
		for i, name := range names {
			names[i] = node + sep + name
		}
		return names
	}
	s.ID = node + "." + s.ID
	if s.From == "" {
		s.From = child
	}
	s.DependsOn, s.After = prefix(s.DependsOn, "."), prefix(s.After, ".")
	s.Parts, s.ClosesAfter = prefix(s.Parts, "."), prefix(s.ClosesAfter, ".")
	s.Requires, s.Uses, s.Produces = prefix(s.Requires, "/"), prefix(s.Uses, "/"), prefix(s.Produces, "/")
	if s.ForEach != "" {
		s.ForEach = path.Join(node, s.ForEach)
		s.Steps = slices.Clone(s.Steps)
		for i, inner := range s.Steps {
			s.Steps[i] = prefixStep(node, child, inner)
		}
	}
	return s
}

func checkIncludedName(id string) error {
	if len(id) > maxIncludedName {
		return fmt.Errorf("steps: %s is a name of %d characters; with included workflows the limit is %d", id, len(id), maxIncludedName)
	}
	return nil
}

// ArtifactDir returns the folder of a step's artifacts relative to .haro/artifacts.
func (s Step) ArtifactDir() string {
	if i := strings.LastIndexByte(s.ID, '.'); i >= 0 {
		return strings.ReplaceAll(s.ID[:i], ".", "/")
	}
	return ""
}
