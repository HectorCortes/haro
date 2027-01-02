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
	"reflect"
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
	Include = "workflow"
	// Group repeats its steps for each item of a list. The file does not say
	// this type: a group is what has for_each.
	Group = "group"
)

const (
	maxFile   = 256 * 1024
	maxSkills = 1024 * 1024
)

// Candidate is one agent CLI, and optionally a model, able to run a step.
type Candidate struct {
	Account string `yaml:"-" json:"-"`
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
	ID        string   `yaml:"id" json:"id"`
	Type      string   `yaml:"type" json:"type"`
	DependsOn []string `yaml:"depends_on" json:"depends_on"`
	Requires  []string `yaml:"requires" json:"requires"`
	// Uses is like Requires, but the step that produces it can be skipped.
	Uses           []string          `yaml:"uses" json:"uses,omitempty"`
	Produces       []string          `yaml:"produces" json:"produces"`
	TimeoutSeconds int               `yaml:"timeout_seconds" json:"timeout_seconds,omitempty"`
	ReadOnly       bool              `yaml:"read_only" json:"read_only,omitempty"`
	Run            string            `yaml:"run" json:"run,omitempty"`
	Env            map[string]string `yaml:"env" json:"env,omitempty"`
	Agents         []Candidate       `yaml:"agents" json:"agents,omitempty"`
	Instructions   string            `yaml:"instructions" json:"instructions,omitempty"`
	SkillPaths     []string          `yaml:"skills" json:"-"`
	// Folders lists what an agent step uses outside the worktree. Relative
	// paths start at the user's checkout.
	Folders []agent.Access `yaml:"folders" json:"folders,omitempty"`
	// ForEach names the artifact with the list of a group, and Steps are the
	// ones repeated for each of its items.
	ForEach     string            `yaml:"for_each" json:"for_each,omitempty"`
	Parallel    bool              `yaml:"parallel" json:"parallel,omitempty"`
	Consolidate *Consolidation    `yaml:"consolidate" json:"consolidate,omitempty"`
	Steps       []Step            `yaml:"steps" json:"steps,omitempty"`
	Workflow    string            `yaml:"workflow" json:"workflow,omitempty"`
	With        map[string]string `yaml:"with" json:"with,omitempty"`
	From        string            `yaml:"-" json:"from,omitempty"`

	// Contents loaded with the definition, so an execution never depends on
	// files that can change while it runs.
	InstructionsText string  `yaml:"-" json:"instructions_text,omitempty"`
	Skills           []Skill `yaml:"-" json:"skills,omitempty"`

	// Set by Repeat in the steps of an item: their group and the item.
	Group string `yaml:"-" json:"-"`
	Item  *Item  `yaml:"-" json:"-"`
	// After orders included workflows and items without creating dependencies.
	After       []string `yaml:"-" json:"after,omitempty"`
	Parts       []string `yaml:"-" json:"parts,omitempty"`
	ClosesAfter []string `yaml:"-" json:"closes_after,omitempty"`
	InOrder     bool     `yaml:"-" json:"in_order,omitempty"`
	// Set by Repeat in a group: the steps of the items in its list.
	Repeated []string `yaml:"-" json:"-"`
	// Compare is set only in the stored definition of a comparison. A
	// workflow.yaml cannot use it.
	Compare *CompareStep `yaml:"-" json:"compare,omitempty"`
	// Consolidator marks the generated step in a stored workflow.
	Consolidator bool `yaml:"-" json:"consolidator,omitempty"`
}

// Workflow is a loaded definition.
type Workflow struct {
	Version     int               `yaml:"version" json:"version"`
	Name        string            `yaml:"-" json:"name"`
	Description string            `yaml:"description" json:"description"`
	Inputs      []string          `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Outputs     []string          `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	Given       map[string]string `yaml:"-" json:"given,omitempty"`
	needed      map[string]inputNeed
	// Guide is the text of instructions.md, addressed to the orchestrator.
	Guide          string `yaml:"-" json:"instructions,omitempty"`
	ownGuide       string
	hasGuide       bool
	includedGuides []includedGuide
	Steps          []Step `yaml:"steps" json:"steps"`
	// Compare is set only in the stored definition of a comparison. A
	// workflow.yaml cannot use it.
	Compare *Comparison `yaml:"-" json:"compare,omitempty"`
	// Since is set only in stored executions started with --since and their comparisons.
	Since *Since `yaml:"-" json:"since,omitempty"`
}

// Since records the ref and the common ancestor selected when the execution began.
type Since struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}

// Comparison describes how a stored agent step was compared with other models.
type Comparison struct {
	Execution     string            `json:"execution"`
	Step          string            `json:"step"`
	StartCommit   string            `json:"start_commit"`
	Checks        []string          `json:"checks"`
	NotChecked    []string          `json:"not_checked"`
	Inputs        []CompareInput    `json:"inputs,omitempty"`
	Feedback      string            `json:"feedback,omitempty"`
	FeedbackGiven []CompareFeedback `json:"feedback_given,omitempty"`
	Review        bool              `json:"review,omitempty"`
}

// CompareFeedback is the feedback an ancestor step had received before the
// compared step's first attempt, by step.
type CompareFeedback struct {
	Step  string   `json:"step"`
	Given []string `json:"given"`
}

// CompareInput records an artifact requested by the compared step at its first
// attempt. An empty Producer means an optional workflow input was not given.
type CompareInput struct {
	Name     string `json:"name"`
	Producer string `json:"producer,omitempty"`
	Skipped  string `json:"skipped,omitempty"`
}

// CompareStep marks a step of a comparison. A candidate has Original and no
// Candidate; a check has Candidate and the original id of the check in Original;
// a judge has Judge, its 1-based reading order.
type CompareStep struct {
	Original  string `json:"original,omitempty"`
	Candidate string `json:"candidate,omitempty"`
	Ref       string `json:"ref"`
	Judge     int    `json:"judge,omitempty"`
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

// All returns every step of a definition, also the ones inside groups.
func (w *Workflow) All() []*Step {
	var all []*Step
	for i := range w.Steps {
		all = append(all, &w.Steps[i])
		for j := range w.Steps[i].Steps {
			all = append(all, &w.Steps[i].Steps[j])
		}
	}
	return all
}

// MandatoryInput reports the first declared input needed to run the workflow.
func (w *Workflow) MandatoryInput() (name, reason, field string) {
	for _, name := range w.Inputs {
		if need, ok := w.needed[name]; ok {
			return name, need.reason, need.field
		}
	}
	return "", "", ""
}

// Ancestors returns every step that id depends on, directly or not.
func (w *Workflow) Ancestors(id string) map[string]bool {
	seen := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if s := w.Step(id); s != nil {
			for _, d := range slices.Concat(s.DependsOn, s.Repeated) {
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
	artifact = w.SourceArtifact(artifact)
	for i := range w.Steps {
		if slices.Contains(w.Steps[i].Produces, artifact) {
			return &w.Steps[i]
		}
	}
	return nil
}

// SourceArtifact returns the original name of a mapped input.
func (w *Workflow) SourceArtifact(name string) string {
	if source, ok := w.Given[name]; ok {
		return source
	}
	return name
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
	return load(base, name, "", nil, knownHarness)
}

func load(base *os.Root, name, node string, stack []string, knownHarness func(string) bool) (_ *Workflow, err error) {
	if !idPattern.MatchString(name) {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	dir := "workflows/" + name + "/"
	defer func() {
		var located *IncludeError
		if node != "" && err != nil && !errors.Is(err, ErrNotFound) && !errors.As(err, &located) {
			err = &IncludeError{File: ".haro/" + dir + "workflow.yaml", node: node, err: err}
		}
	}()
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
	// Validate which keys were written, including those with zero values.
	var syntax struct {
		Steps []map[string]yaml.Node `yaml:"steps"`
	}
	if err := yaml.Unmarshal([]byte(data), &syntax); err != nil {
		return nil, fmt.Errorf("workflow.yaml: %w", err)
	}
	if err := checkIncludeFields(w.Steps, syntax.Steps, false); err != nil {
		return nil, err
	}
	w.Name = name
	children := map[string]*Workflow{}
	stack = append(stack, name)
	if err := w.validate(knownHarness, children, func(s Step) (*Workflow, error) {
		return loadChild(base, node, stack, s, knownHarness)
	}); err != nil {
		return nil, err
	}
	if w.Guide, err = readText(base, dir+"instructions.md"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	w.ownGuide, w.hasGuide = w.Guide, err == nil
	for _, s := range w.All() {
		if s.ForEach != "" {
			s.Type = Group
		}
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
	if err := w.addConsolidators(base, dir); err != nil {
		return nil, err
	}
	if err := w.expand(base, dir, children); err != nil {
		return nil, err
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

func (w *Workflow) validate(knownHarness func(string) bool, children map[string]*Workflow, child func(Step) (*Workflow, error)) error {
	if w.Version != Version {
		return fmt.Errorf("version: must be %d, found %d", Version, w.Version)
	}
	if len(w.Steps) == 0 {
		return errors.New("steps: at least one step is required")
	}
	ids, producers := map[string]bool{}, map[string]string{}
	flat, groups := &Workflow{}, map[string]string{} // every step at the same level, and the group of the ones that have one
	add := func(at, group string, s Step) error {
		if !idPattern.MatchString(s.ID) {
			return fmt.Errorf("%s.id: %q must use lowercase letters, digits, '-' and '_'", at, s.ID)
		}
		if ids[s.ID] {
			return fmt.Errorf("steps.%s: duplicate id", s.ID)
		}
		ids[s.ID] = true
		if group != "" {
			groups[s.ID] = group
			if s.ForEach != "" || len(s.Steps) > 0 {
				return fmt.Errorf("steps.%s.for_each: a group cannot be inside another", s.ID)
			}
		}
		flat.Steps = append(flat.Steps, s)
		if err := s.validate(knownHarness); err != nil {
			return fmt.Errorf("steps.%s.%w", s.ID, err)
		}
		for _, a := range s.Produces {
			if err := validateArtifactName(a); err != nil {
				return fmt.Errorf("steps.%s.produces: %w", s.ID, err)
			}
			if other := producers[a]; other != "" {
				return fmt.Errorf("steps.%s.produces: %q is already produced by %s", s.ID, a, other)
			}
			producers[a] = s.ID
		}
		return nil
	}
	for i, s := range w.Steps {
		if err := add(fmt.Sprintf("steps[%d]", i), "", s); err != nil {
			return err
		}
		for j, inner := range s.Steps {
			if err := add(fmt.Sprintf("steps.%s.steps[%d]", s.ID, j), s.ID, inner); err != nil {
				return err
			}
		}
	}
	for i := range flat.Steps {
		s := &flat.Steps[i]
		group := groups[s.ID]
		for _, d := range s.DependsOn {
			switch {
			case !ids[d]:
				if outer, _, nested := strings.Cut(d, "."); nested {
					if node := flat.Step(outer); node != nil && node.Type == Include {
						return fmt.Errorf("steps.%s.depends_on: %q is a step of an included workflow; depend on %s", s.ID, d, outer)
					}
				}
				return fmt.Errorf("steps.%s.depends_on: unknown step %q", s.ID, d)
			case groups[d] == group:
			case group != "":
				return fmt.Errorf("steps.%s.depends_on: %q is not in the same group; what %s depends on goes in the group", s.ID, d, group)
			default:
				return fmt.Errorf("steps.%s.depends_on: %q is repeated for each item; depend on %s", s.ID, d, groups[d])
			}
		}
		if group != "" {
			s.DependsOn = slices.Concat(s.DependsOn, flat.Step(group).DependsOn)
			continue
		}
		for _, a := range s.Produces {
			if err := flat.checkReservedFolder(a); err != nil {
				return fmt.Errorf("steps.%s.produces: %w", s.ID, err)
			}
		}
	}
	if cycle := flat.cycle(); cycle != nil {
		return fmt.Errorf("steps: dependency cycle: %s", strings.Join(cycle, " -> "))
	}
	count := len(w.Steps)
	for _, s := range w.Steps {
		if s.Type != Include {
			continue
		}
		included, err := child(s)
		if err != nil {
			return err
		}
		count += len(included.Steps) - 1
		if count > maxIncludedSteps {
			return fmt.Errorf("steps: with the included workflows there are %d; the limit is %d", count, maxIncludedSteps)
		}
		children[s.ID] = included
		for _, output := range included.Outputs {
			producers[s.ID+"/"+output] = s.ID
		}
	}
	for _, contract := range []struct {
		field string
		names []string
	}{{"inputs", w.Inputs}, {"outputs", w.Outputs}} {
		if err := validateContractNames(contract.names); err != nil {
			return fmt.Errorf("%s: %w", contract.field, err)
		}
	}
	for _, a := range w.Inputs {
		if err := flat.checkReservedFolder(a); err != nil {
			return fmt.Errorf("inputs: %w", err)
		}
		if from := producers[a]; from != "" {
			return fmt.Errorf("inputs: %q is also produced by %s", a, from)
		}
	}
	for _, a := range w.Outputs {
		from := producers[a]
		if from == "" {
			return fmt.Errorf("outputs: no step produces %q", a)
		}
		if group := groups[from]; group != "" {
			return fmt.Errorf("outputs: %q is produced once for each item of %s, so it cannot be an output", a, group)
		}
	}
	usedInputs := map[string]bool{}
	w.needed = make(map[string]inputNeed)
	for _, s := range flat.Steps {
		ancestors := flat.Ancestors(s.ID)
		field, names := "requires", slices.Concat(s.Requires, s.Uses)
		if s.ForEach != "" {
			field, names = "for_each", []string{s.ForEach}
		}
		if included := children[s.ID]; included != nil {
			field, names = "with", nil
			for _, input := range included.Inputs {
				if source, ok := s.With[input]; ok {
					names = append(names, source)
					if need, ok := included.needed[input]; ok {
						reason := fmt.Sprintf("its step %s gives it to %s as %q, and there the %s", s.ID, included.Name, input, strings.TrimPrefix(need.reason, "its "))
						w.recordNeed(source, inputNeed{reason, need.field})
					}
				}
			}
		}
		for i, a := range names {
			if s.Type != Include && s.ForEach == "" && i >= len(s.Requires) {
				field = "uses"
				if slices.Contains(s.Requires, a) {
					return fmt.Errorf("steps.%s.uses: %q is already in requires", s.ID, a)
				}
			}
			from := producers[a]
			if from == "" {
				if slices.Contains(w.Inputs, a) {
					usedInputs[a] = true
					if field == "requires" || field == "for_each" {
						w.recordNeed(a, inputNeed{fmt.Sprintf("its step %s has it in %s", s.ID, field), field})
					}
					continue
				}
				if node, _, _ := strings.Cut(a, "/"); children[node] != nil {
					child := children[node]
					return fmt.Errorf("steps.%s.%s: %q is not in the outputs of %s (%s)", s.ID, field, a, child.Name, listed(child.Outputs))
				}
				return fmt.Errorf("steps.%s.%s: no step produces %q", s.ID, field, a)
			}
			if groups[from] != "" && groups[from] != groups[s.ID] {
				return fmt.Errorf("steps.%s.%s: %q is produced once for each item of %s, so only its steps can use it", s.ID, field, a, groups[from])
			}
			if !ancestors[from] {
				return fmt.Errorf("steps.%s.%s: %q comes from %s, which is not in depends_on", s.ID, field, a, from)
			}
		}
	}
	for _, a := range w.Inputs {
		if !usedInputs[a] {
			return fmt.Errorf("inputs: no step uses %q", a)
		}
	}
	return nil
}

func validateArtifactName(name string) error {
	if !filepath.IsLocal(filepath.FromSlash(name)) || filepath.ToSlash(filepath.Clean(name)) != name || name == "." {
		return fmt.Errorf("%q must be a relative path without '..'", name)
	}
	if strings.EqualFold(name, ResultFile) || strings.EqualFold(name, ChangesFile) {
		return fmt.Errorf("%q is reserved for Haro", name)
	}
	return nil
}

func validateContractNames(names []string) error {
	seen := map[string]bool{}
	for _, a := range names {
		if err := validateArtifactName(a); err != nil {
			return err
		}
		if seen[a] {
			return fmt.Errorf("%q is repeated", a)
		}
		seen[a] = true
	}
	return nil
}

func (w *Workflow) checkReservedFolder(name string) error {
	top, _, _ := strings.Cut(name, "/")
	if s := w.Step(top); s != nil {
		if s.ForEach != "" {
			return fmt.Errorf("%q is in a folder reserved for the items of %s", name, top)
		}
		if s.Type == Include {
			return fmt.Errorf("%q is in a folder reserved for the files of %s", name, top)
		}
	}
	return nil
}

func (s Step) validate(knownHarness func(string) bool) error {
	if s.Consolidate != nil {
		if err := s.Consolidate.validate(knownHarness); err != nil {
			return err
		}
		if !s.Parallel || s.ForEach == "" && s.Type != Include {
			return errors.New(misplacedConsolidate)
		}
	}
	if s.Type == Include {
		if s.Workflow == "" {
			return errors.New("workflow: required; it is the name of a folder in .haro/workflows")
		}
		return nil
	}
	if s.ForEach != "" || len(s.Steps) > 0 {
		if s.ForEach == "" || len(s.Steps) == 0 {
			return errors.New("for_each: a group needs for_each and steps")
		}
		if !reflect.DeepEqual(s, Step{ID: s.ID, DependsOn: s.DependsOn, ForEach: s.ForEach, Parallel: s.Parallel, Consolidate: s.Consolidate, Steps: s.Steps}) {
			return errors.New("for_each: a group has only id, depends_on, for_each, parallel, consolidate and steps")
		}
		return nil
	}
	if s.Parallel {
		return errors.New("parallel: only a group with for_each or an included workflow can have it")
	}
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
		return fmt.Errorf("type: must be %q, %q or %q, found %q", Command, Agent, Include, s.Type)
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
