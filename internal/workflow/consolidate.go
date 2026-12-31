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

const invalidConsolidate = `consolidate: must be "ask", or have agents, instructions or both`
const misplacedConsolidate = "consolidate: only a group with parallel: true can have it"

// ConsolidationFolder holds the diffs given to the conflict solver.
const ConsolidationFolder = "_consolidate"

// Consolidation is the conflict policy of a parallel group.
type Consolidation struct {
	Ask          bool        `yaml:"-" json:"ask,omitempty"`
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
	if node.Kind == yaml.ScalarNode && node.Value == "ask" {
		c.Ask, c.problem = true, ""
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

func (w *Workflow) addConsolidators(base *os.Root, dir string) error {
	groups := 0
	for _, group := range w.Steps {
		if group.Parallel {
			groups++
		}
	}
	if groups == 0 {
		return nil
	}
	checkName := func(name string) error {
		if slices.Contains(strings.Split(strings.ToLower(path.Clean(name)), "/"), ConsolidationFolder) {
			return fmt.Errorf("%q uses the folder %q reserved for consolidation", name, ConsolidationFolder)
		}
		return nil
	}
	for _, name := range w.Inputs {
		if err := checkName(name); err != nil {
			return fmt.Errorf("inputs: %w", err)
		}
	}
	for _, step := range w.All() {
		for _, name := range step.Produces {
			if err := checkName(name); err != nil {
				return fmt.Errorf("steps.%s.produces: %w", step.ID, err)
			}
		}
	}
	for _, group := range w.Steps {
		if !group.Parallel {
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
		if !group.Parallel {
			continue
		}
		k := Step{ID: "consolidate", Type: Agent, Consolidator: true}
		if groups > 1 {
			k.ID += "_" + group.ID
		}
		last := -1
		graph := &Workflow{Steps: group.Steps}
		beforeWriter := map[string]bool{}
		for j, writer := range group.Steps {
			if writer.Type == Agent && !writer.ReadOnly {
				last = j
				k.DependsOn = append(k.DependsOn, writer.ID)
				for before := range graph.Ancestors(writer.ID) {
					beforeWriter[before] = true
				}
			}
		}
		if config := group.Consolidate; config != nil {
			k.Agents, k.Instructions = config.Agents, config.Instructions
			if k.Instructions != "" {
				body, err := readText(base, dir+k.Instructions)
				if err != nil {
					return fmt.Errorf("steps.%s.consolidate.instructions: %w", group.ID, err)
				}
				if strings.TrimSpace(body) == "" {
					return fmt.Errorf("steps.%s.consolidate.instructions: %s is empty", group.ID, k.Instructions)
				}
				k.InstructionsText = body
			}
		}
		if last < 0 {
			continue
		}
		for j := range group.Steps {
			step := &group.Steps[j]
			if !slices.Contains(k.DependsOn, step.ID) && !beforeWriter[step.ID] && (j > last || graph.Ancestors(step.ID)[group.Steps[last].ID]) {
				step.DependsOn = append(step.DependsOn, k.ID)
			}
		}
		group.Steps = slices.Insert(group.Steps, last+1, k)
	}
	return nil
}
