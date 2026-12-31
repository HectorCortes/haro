package workflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParallelIncludeValidation(t *testing.T) {
	const b = "  - {id: b, type: workflow, workflow: writer, parallel: true}\n"
	const c = "  - {id: c, type: workflow, workflow: writer, parallel: true}\n"
	for _, trial := range []struct{ name, body, want string }{
		{"alone", b, "steps.b.parallel: only b has it; another included workflow that can run at the same time needs parallel: true too"},
		{"dependency", b + strings.Replace(c, "parallel: true", "parallel: true, depends_on: [b]", 1), "steps.b.parallel: b never runs at the same time as another included workflow with parallel: true; remove it, or change depends_on or the order of the steps between them"},
		{"intervening writer", b + "  - {id: middle, type: command, run: 'true'}\n" + c, "steps.b.parallel: b never runs at the same time as another included workflow with parallel: true; remove it, or change depends_on or the order of the steps between them"},
		{"policy without parallel", strings.Replace(b, "parallel: true", "parallel: false, consolidate: ask", 1), "steps.b." + misplacedConsolidate},
		{"ordinary step", "  - {id: ordinary, type: command, run: 'true', parallel: true}\n", "steps.ordinary.parallel: only a group with for_each or an included workflow can have it"},
		{"unsupported node field", strings.Replace(b, "parallel: true", "parallel: true, read_only: false", 1), "steps.b.type: a workflow step has only id, type, depends_on, workflow, with, parallel and consolidate"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			_, err := loadParallelFixture(t, trial.body)
			if err == nil || err.Error() != trial.want {
				t.Fatalf("got %v, want %q", err, trial.want)
			}
		})
	}
}

func TestParallelIncludeDefinition(t *testing.T) {
	const children = "  - {id: b, type: workflow, workflow: writer, parallel: true}\n" +
		"  - {id: c, type: workflow, workflow: writer, parallel: true, consolidate: ask}\n"
	flow, err := loadParallelFixture(t, children)
	if err != nil {
		t.Fatal(err)
	}
	c := flow.Step("c.write")
	if !c.Parallel || !slices.Equal(c.Parts, []string{"c"}) ||
		!slices.Equal(c.ClosesAfter, []string{"b.write", "b.consolidate", "b.test"}) || len(c.After) != 0 {
		t.Fatalf("unexpected order for c.write: %+v", c)
	}
	k := flow.Step("c.consolidate")
	if !k.Consolidate.Ask || !slices.Equal(k.DependsOn, []string{"c.write"}) ||
		!slices.Equal(flow.Step("c.test").DependsOn, []string{"c.write", "c.consolidate"}) {
		t.Fatalf("unexpected consolidation graph: %+v", flow.Steps)
	}
	together, _, _ := flow.Concurrency()
	if !slices.ContainsFunc(together, func(pair ConcurrentStep) bool {
		return pair.Step == "b.write" && slices.Contains(pair.With, "c.write")
	}) {
		t.Fatalf("writers should overlap: %v", together)
	}
	if warnings := flow.ParallelWarnings(); len(warnings) != 0 {
		t.Fatalf("both writers have a check: %v", warnings)
	}
	without := strings.ReplaceAll(strings.ReplaceAll(children, ", consolidate: ask", ""), "parallel: true", "parallel: false")
	flow, err = loadParallelFixture(t, without)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(flow)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"parallel"`, `"parts"`, `"in_order"`, `"closes_after"`, `"consolidator"`} {
		if strings.Contains(string(data), field) {
			t.Errorf("serial definition contains %s: %s", field, data)
		}
	}
}

func loadParallelFixture(t *testing.T, body string) (*Workflow, error) {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string]string{
		"main/workflow.yaml": "version: 1\nsteps:\n" + body,
		"writer/workflow.yaml": `version: 1
steps:
  - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
  - {id: test, type: command, depends_on: [write], run: 'true'}
`,
		"writer/write.md": "Write the change.\n",
	} {
		file := filepath.Join(root, ".haro", "workflows", name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Load(root, "main", func(name string) bool { return name == "claude" })
}
