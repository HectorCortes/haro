package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const invalidConsolidate = `consolidate: must be "ask" or "author", or have agents, instructions or both`
const misplacedConsolidate = "consolidate: only a group or an included workflow with parallel: true can have it"

// ConsolidationFolder holds the diffs given to the conflict solver.
const ConsolidationFolder = "_consolidate"

// Consolidation is the conflict policy of a parallel group.
type Consolidation struct {
	Ask          bool        `yaml:"-" json:"ask,omitempty"`
	Author       bool        `yaml:"-" json:"author,omitempty"`
	Agents       []Candidate `yaml:"agents" json:"agents,omitempty"`
	Instructions string      `yaml:"instructions" json:"instructions,omitempty"`
	problem      string
}

func (c *Consolidation) UnmarshalJSON(data []byte) error {
	if string(data) == `"ask"` {
		c.Ask = true
		return nil
	}
	type fields Consolidation
	return json.Unmarshal(data, (*fields)(c))
}

func (c *Consolidation) UnmarshalYAML(node *yaml.Node) error {
	c.problem = invalidConsolidate
	if node.Kind == yaml.ScalarNode && (node.Value == "ask" || node.Value == "author") {
		c.Ask, c.Author, c.problem = node.Value == "ask", node.Value == "author", ""
		return nil
	}
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key, val := node.Content[i].Value, node.Content[i+1]
		if seen[key] {
			return nil
		}
		seen[key] = true
		switch key {
		case "agents":
			if err := val.Decode(&c.Agents); err != nil || len(c.Agents) == 0 {
				c.problem = "consolidate.agents: at least one is required"
				return nil
			}
			// Node.Decode keeps YAML aliases but does not inherit KnownFields.
			var candidates []map[string]yaml.Node
			if err := val.Decode(&candidates); err != nil {
				return err
			}
			for _, candidate := range candidates {
				for field := range candidate {
					switch field {
					case "harness", "model", "effort":
					default:
						c.problem = fmt.Sprintf("consolidate.agents: field %s not found in type workflow.Candidate", field)
						return nil
					}
				}
			}
		case "instructions":
			if val.Tag != "!!str" || strings.TrimSpace(val.Value) == "" {
				c.problem = "consolidate.instructions: required for agent steps"
				return nil
			}
			c.Instructions = val.Value
		default:
			return nil
		}
	}
	c.problem = ""
	return nil
}

func (c *Consolidation) validate(knownHarness func(string) bool) error {
	if c.problem != "" {
		return errors.New(c.problem)
	}
	for _, candidate := range c.Agents {
		if err := candidate.Validate(knownHarness); err != nil {
			return fmt.Errorf("consolidate.agents: %w", err)
		}
	}
	return nil
}

func checkConsolidationArtifact(name string) error {
	if slices.Contains(strings.Split(strings.ToLower(path.Clean(name)), "/"), ConsolidationFolder) {
		return fmt.Errorf("%q uses the folder %q reserved for consolidation", name, ConsolidationFolder)
	}
	return nil
}

func (w *Workflow) addConsolidators(base *os.Root, dir string) error {
	groups := 0
	for _, group := range w.Steps {
		if group.Type == Group && group.Parallel {
			groups++
		}
	}
	if groups == 0 {
		return nil
	}
	for _, name := range w.Inputs {
		if err := checkConsolidationArtifact(name); err != nil {
			return fmt.Errorf("inputs: %w", err)
		}
	}
	for _, step := range w.All() {
		for _, name := range step.Produces {
			if err := checkConsolidationArtifact(name); err != nil {
				return fmt.Errorf("steps.%s.produces: %w", step.ID, err)
			}
		}
	}
	for _, group := range w.Steps {
		if group.Type != Group || !group.Parallel {
			continue
		}
		name := "consolidate"
		if groups > 1 {
			name += "_" + group.ID
		}
		for _, step := range w.All() {
			if step.ID == "consolidate" || step.ID == name {
				return fmt.Errorf("steps.%s.id: %q is the name of the step that solves the conflicts of %s; use another name", step.ID, step.ID, group.ID)
			}
		}
	}
	for i := range w.Steps {
		group := &w.Steps[i]
		if group.Type != Group || !group.Parallel {
			continue
		}
		k := Step{ID: "consolidate", Type: Agent, Consolidator: true}
		if groups > 1 {
			k.ID += "_" + group.ID
		}
		if err := prepareConsolidator(base, dir, group.ID, group.Consolidate, &k); err != nil {
			return err
		}
		group.Steps = insertConsolidator(group.Steps, k, partWriter, false)
	}
	return nil
}

func partWriter(step Step) bool {
	return step.Type == Agent && !step.ReadOnly && !step.Consolidator
}

func prepareConsolidator(base *os.Root, dir, node string, config *Consolidation, step *Step) error {
	if config == nil {
		return nil
	}
	step.Agents, step.Instructions = config.Agents, config.Instructions
	if step.Instructions == "" {
		return nil
	}
	body, err := readText(base, dir+step.Instructions)
	if err != nil {
		return fmt.Errorf("steps.%s.consolidate.instructions: %w", node, err)
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("steps.%s.consolidate.instructions: %s is empty", node, step.Instructions)
	}
	step.InstructionsText = body
	return nil
}

func insertConsolidator(steps []Step, k Step, writer func(Step) bool, include bool) []Step {
	edges := make(map[string][]string, len(steps))
	last := -1
	for i, step := range steps {
		edges[step.ID] = step.DependsOn
		if include {
			edges[step.ID] = slices.Concat(step.DependsOn, step.After)
		}
		if writer(step) {
			last = i
			k.DependsOn = append(k.DependsOn, step.ID)
		}
	}
	if last < 0 {
		return steps
	}
	ancestors := transitiveOrder(edges)
	for i := range steps {
		step := &steps[i]
		if writer(*step) || slices.ContainsFunc(k.DependsOn, func(id string) bool { return ancestors[id][step.ID] }) {
			continue
		}
		if i > last || ancestors[step.ID][steps[last].ID] {
			step.DependsOn = append(slices.Clone(step.DependsOn), k.ID)
		}
	}
	return slices.Insert(steps, last+1, k)
}

func (w *Workflow) includedConsolidators(base *os.Root, dir string, node Step, leaves []Step) ([]Step, error) {
	create := func(name, unit string, steps []Step, writer func(Step) bool) ([]Step, error) {
		if !slices.ContainsFunc(steps, writer) {
			return steps, nil
		}
		if err := checkIncludedName(name); err != nil {
			return nil, err
		}
		for _, leaf := range leaves {
			if leaf.ID == name || slices.ContainsFunc(leaf.Steps, func(step Step) bool { return step.ID == name && !step.Consolidator }) {
				return nil, fmt.Errorf("steps.%s.id: %q is the name of the step that solves the conflicts of %s; use another name", name, name, unit)
			}
		}
		k := Step{ID: name, Type: Agent, Parallel: true, Consolidator: true, Parts: []string{node.ID}, From: w.Name, Consolidate: node.Consolidate}
		if err := prepareConsolidator(base, dir, node.ID, node.Consolidate, &k); err != nil {
			return nil, err
		}
		return insertConsolidator(steps, k, writer, true), nil
	}
	for i := range leaves {
		leaf := &leaves[i]
		if leaf.Type == Group && !leaf.Parallel {
			leaf.Steps = slices.Clone(leaf.Steps)
			name := leaf.ArtifactDir()
			if name != "" {
				name = strings.ReplaceAll(name, "/", ".") + "."
			}
			id := strings.TrimPrefix(leaf.ID, name)
			members, err := create(name+"consolidate_"+id, leaf.ID, leaf.Steps, partWriter)
			if err != nil {
				return nil, err
			}
			leaf.Steps, leaf.InOrder = members, true
		}
		for j := range leaf.Steps {
			leaf.Steps[j].Parts = leaf.Parts
		}
		leaf.Parallel = true
	}
	return create(node.ID+".consolidate", node.ID, leaves, func(step Step) bool {
		return partWriter(step) && len(step.Parts) == 1
	})
}
