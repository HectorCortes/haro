// Package workflow reads and validates workflow definitions.
package workflow

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/HectorCortes/haro/internal/agent"
)

// Version is the only supported workflow version.
const Version = 1

// Files in the artifacts folder that Haro manages. No step can produce them.
const (
	ResultFile  = "result.json"  // where agents report the result of a step
	ChangesFile = "changes.diff" // what earlier steps changed, for agents to read
)

// Step types.
const (
	Command = "command"
	Agent   = "agent"
)

const (
	maxFile   = 256 * 1024
	maxSkills = 1024 * 1024
)

// Candidate is one agent CLI, and optionally a model, able to run a step.
type Candidate struct {
	Harness string `yaml:"harness" json:"harness"`
	Model   string `yaml:"model" json:"model,omitempty"`
	Effort  string `yaml:"effort" json:"effort,omitempty"`
}

// Skill is reusable knowledge given to an agent.
type Skill struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Step is one unit of work.
type Step struct {
	ID             string            `yaml:"id" json:"id"`
	Type           string            `yaml:"type" json:"type"`
	DependsOn      []string          `yaml:"depends_on" json:"depends_on"`
	Requires       []string          `yaml:"requires" json:"requires"`
	Produces       []string          `yaml:"produces" json:"produces"`
	TimeoutSeconds int               `yaml:"timeout_seconds" json:"timeout_seconds,omitempty"`
	Run            string            `yaml:"run" json:"run,omitempty"`
	Env            map[string]string `yaml:"env" json:"env,omitempty"`
	Agents         []Candidate       `yaml:"agents" json:"agents,omitempty"`
	Instructions   string            `yaml:"instructions" json:"instructions,omitempty"`
	SkillPaths     []string          `yaml:"skills" json:"-"`
	// Folders lists what an agent step uses outside the worktree. Relative
	// paths start at the user's checkout.
	Folders []agent.Access `yaml:"folders" json:"folders,omitempty"`

	// Contents loaded with the definition, so an execution never depends on
	// files that can change while it runs.
	InstructionsText string  `yaml:"-" json:"instructions_text,omitempty"`
	Skills           []Skill `yaml:"-" json:"skills,omitempty"`
}

// Workflow is a loaded definition.
type Workflow struct {
	Version     int    `yaml:"version" json:"version"`
	Name        string `yaml:"-" json:"name"`
	Description string `yaml:"description" json:"description"`
	// Guide is the text of instructions.md, addressed to the orchestrator.
	Guide string `yaml:"-" json:"instructions,omitempty"`
	Steps []Step `yaml:"steps" json:"steps"`
}

// Step returns a step by id.
func (w *Workflow) Step(id string) *Step {
	for i := range w.Steps {
		if w.Steps[i].ID == id {
			return &w.Steps[i]
		}
	}
	return nil
}

// Ancestors returns every step that id depends on, directly or not.
func (w *Workflow) Ancestors(id string) map[string]bool {
	seen := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if s := w.Step(id); s != nil {
			for _, d := range s.DependsOn {
				if !seen[d] {
					seen[d] = true
					visit(d)
				}
			}
		}
	}
	visit(id)
	return seen
}

// Producer returns the step that produces an artifact.
func (w *Workflow) Producer(artifact string) *Step {
	for i := range w.Steps {
		if slices.Contains(w.Steps[i].Produces, artifact) {
			return &w.Steps[i]
		}
	}
	return nil
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ErrNotFound means there is no workflow with that name.
var ErrNotFound = errors.New("workflow not found")

// List returns the names of the workflows under root, sorted.
func List(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, ".haro", "workflows"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(root, ".haro", "workflows", e.Name(), "workflow.yaml")); err == nil {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// Load reads, validates and completes a workflow. knownHarness reports
// whether an agent CLI is supported.
func Load(root, name string, knownHarness func(string) bool) (*Workflow, error) {
	if !idPattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	// os.Root rejects paths and symlinks that leave .haro.
	base, err := os.OpenRoot(filepath.Join(root, ".haro"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	dir := "workflows/" + name + "/"
	data, err := readText(base, dir+"workflow.yaml")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	if err != nil {
		return nil, err
	}
	w := &Workflow{}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(data)))
	dec.KnownFields(true)
	if err := dec.Decode(w); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("workflow.yaml: %w", err)
	}
	w.Name = name
	if err := w.validate(knownHarness); err != nil {
		return nil, err
	}
	if w.Guide, err = readText(base, dir+"instructions.md"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for i := range w.Steps {
		s := &w.Steps[i]
		if s.Type != Agent {
			continue
		}
		if s.InstructionsText, err = readText(base, dir+s.Instructions); err != nil {
			return nil, fmt.Errorf("steps.%s.instructions: %w", s.ID, err)
		}
		if strings.TrimSpace(s.InstructionsText) == "" {
			return nil, fmt.Errorf("steps.%s.instructions: %s is empty", s.ID, s.Instructions)
		}
		total := 0
		for _, p := range s.SkillPaths {
			text, err := readText(base, p)
			if err != nil {
				return nil, fmt.Errorf("steps.%s.skills: %w", s.ID, err)
			}
			if total += len(text); total > maxSkills {
				return nil, fmt.Errorf("steps.%s.skills: more than %d bytes in total", s.ID, maxSkills)
			}
			s.Skills = append(s.Skills, Skill{p, text})
		}
	}
	return w, nil
}

func readText(base *os.Root, name string) (string, error) {
	f, err := base.Open(filepath.FromSlash(name))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	if len(data) > maxFile {
		return "", fmt.Errorf("%s: larger than %d bytes", name, maxFile)
	}
	return string(data), nil
}

func (w *Workflow) validate(knownHarness func(string) bool) error {
	if w.Version != Version {
		return fmt.Errorf("version: must be %d, found %d", Version, w.Version)
	}
	if len(w.Steps) == 0 {
		return errors.New("steps: at least one step is required")
	}
	ids, producers := map[string]bool{}, map[string]string{}
	for i, s := range w.Steps {
		if !idPattern.MatchString(s.ID) {
			return fmt.Errorf("steps[%d].id: %q must use lowercase letters, digits, '-' and '_'", i, s.ID)
		}
		if ids[s.ID] {
			return fmt.Errorf("steps.%s: duplicate id", s.ID)
		}
		ids[s.ID] = true
		if err := s.validate(knownHarness); err != nil {
			return fmt.Errorf("steps.%s.%w", s.ID, err)
		}
		for _, a := range s.Produces {
			if !filepath.IsLocal(filepath.FromSlash(a)) || filepath.ToSlash(filepath.Clean(a)) != a || a == "." {
				return fmt.Errorf("steps.%s.produces: %q must be a relative path without '..'", s.ID, a)
			}
			if strings.EqualFold(a, ResultFile) || strings.EqualFold(a, ChangesFile) {
				return fmt.Errorf("steps.%s.produces: %q is reserved for Haro", s.ID, a)
			}
			if other := producers[a]; other != "" {
				return fmt.Errorf("steps.%s.produces: %q is already produced by %s", s.ID, a, other)
			}
			producers[a] = s.ID
		}
	}
	for _, s := range w.Steps {
		for _, d := range s.DependsOn {
			if !ids[d] {
				return fmt.Errorf("steps.%s.depends_on: unknown step %q", s.ID, d)
			}
		}
	}
	if cycle := w.cycle(); cycle != nil {
		return fmt.Errorf("steps: dependency cycle: %s", strings.Join(cycle, " -> "))
	}
	for _, s := range w.Steps {
		ancestors := w.Ancestors(s.ID)
		for _, a := range s.Requires {
			if producers[a] == "" {
				return fmt.Errorf("steps.%s.requires: no step produces %q", s.ID, a)
			}
			if !ancestors[producers[a]] {
				return fmt.Errorf("steps.%s.requires: %q comes from %s, which is not in depends_on", s.ID, a, producers[a])
			}
		}
	}
	return nil
}

func (s Step) validate(knownHarness func(string) bool) error {
	if s.TimeoutSeconds < 0 {
		return errors.New("timeout_seconds: must be positive")
	}
	switch s.Type {
	case Command:
		if strings.TrimSpace(s.Run) == "" {
			return errors.New("run: required for command steps")
		}
		if len(s.Agents) > 0 || s.Instructions != "" || len(s.SkillPaths) > 0 || len(s.Folders) > 0 {
			return errors.New("type: agents, instructions, skills and folders only apply to agent steps")
		}
	case Agent:
		if s.Run != "" || len(s.Env) > 0 {
			return errors.New("type: run and env only apply to command steps")
		}
		if s.Instructions == "" {
			return errors.New("instructions: required for agent steps")
		}
		if len(s.Agents) == 0 {
			return errors.New("agents: at least one is required")
		}
		for _, c := range s.Agents {
			if err := c.Validate(knownHarness); err != nil {
				return fmt.Errorf("agents: %w", err)
			}
		}
		for _, f := range s.Folders {
			if f.Path == "" || filepath.Clean(f.Path) == filepath.Dir(filepath.Clean(f.Path)) && f.Path != "." {
				return fmt.Errorf("folders: %q is not a folder that can be used", f.Path)
			}
			if f.Mode != agent.Read && f.Mode != agent.Write {
				return fmt.Errorf("folders: access to %s must be %q or %q, found %q", f.Path, agent.Read, agent.Write, f.Mode)
			}
		}
	default:
		return fmt.Errorf("type: must be %q or %q, found %q", Command, Agent, s.Type)
	}
	return nil
}

// Validate checks that a candidate can be turned into a command safely.
func (c Candidate) Validate(knownHarness func(string) bool) error {
	if !knownHarness(c.Harness) {
		return fmt.Errorf("unsupported harness %q", c.Harness)
	}
	if strings.HasPrefix(c.Model, "-") || strings.HasPrefix(c.Effort, "-") {
		return fmt.Errorf("invalid model or effort for %s", c.Harness)
	}
	return nil
}

func (w *Workflow) cycle() []string {
	const visiting, done = 1, 2
	state := map[string]int{}
	var stack, cycle []string
	var visit func(string) bool
	visit = func(id string) bool {
		state[id] = visiting
		stack = append(stack, id)
		for _, d := range w.Step(id).DependsOn {
			if state[d] == visiting {
				cycle = append(slices.Clone(stack[slices.Index(stack, d):]), d)
				return true
			}
			if state[d] == 0 && visit(d) {
				return true
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = done
		return false
	}
	for _, s := range w.Steps {
		if state[s.ID] == 0 && visit(s.ID) {
			return cycle
		}
	}
	return nil
}
