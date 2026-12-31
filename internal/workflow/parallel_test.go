package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParallelConsolidate(t *testing.T) {
	known := func(harness string) bool { return harness == "claude" }
	for _, trial := range []struct{ fields, errorText string }{
		{"for_each: list.json\nparallel: true\nsteps: [{id: child}]\nconsolidate: ask", ""},
		{"for_each: list.json\nsteps: [{id: child}]\nconsolidate: ask", misplacedConsolidate},
		{"type: command\nrun: true\nconsolidate: ask", misplacedConsolidate},
		{"consolidate: author", misplacedConsolidate},
		{"for_each: list.json\nparallel: true\nsteps: [{id: child}]\nconsolidate: author", ""},
		{"for_each: list.json\nparallel: true\nsteps: [{id: child}]\nconsolidate: {author: true, agents: [{harness: claude}]}", invalidConsolidate},
		{"for_each: list.json\nparallel: true\nsteps: [{id: child}]\nconsolidate: {author: true, instructions: solve.md}", invalidConsolidate},
		{"consolidate: {agents: []}", "consolidate.agents: at least one is required"},
		{"consolidate: {agents: [{harness: x}]}", `consolidate.agents: unsupported harness "x"`},
		{"consolidate: {unexpected: ignored}", invalidConsolidate},
		{"consolidate: {}", invalidConsolidate},
		{"for_each: list.json\nparallel: true\nsteps: [{id: child}]\nconsolidate: {agents: [{harness: claude}]}", ""},
	} {
		var step Step
		err := yaml.Unmarshal([]byte(trial.fields), &step)
		if err == nil {
			err = step.validate(known)
		}
		if trial.errorText == "" && err != nil || trial.errorText != "" && (err == nil || err.Error() != trial.errorText) {
			t.Errorf("%q: got %v, want %q", trial.fields, err, trial.errorText)
		}
	}
}

func TestConsolidationRejectsUnknownCandidateField(t *testing.T) {
	var config Consolidation
	err := yaml.Unmarshal([]byte("agents: [{harness: claude, modle: x}]"), &config)
	if err == nil {
		err = config.validate(func(string) bool { return true })
	}
	if err == nil || !strings.Contains(err.Error(), "field modle not found") {
		t.Fatalf("unknown agent field: %v", err)
	}
}

func TestConsolidationReadsCandidateAlias(t *testing.T) {
	var settings struct {
		Consolidate Consolidation
	}
	err := yaml.Unmarshal([]byte("candidate: &agent {harness: claude, model: test-model}\nconsolidate: {agents: [*agent]}"), &settings)
	if err != nil {
		t.Fatal(err)
	}
	want := []Candidate{{Harness: "claude", Model: "test-model"}}
	if settings.Consolidate.problem != "" || !slices.Equal(settings.Consolidate.Agents, want) {
		t.Fatalf("alias did not load: %+v", settings.Consolidate)
	}
}

func TestGeneratedConsolidatorsAndStoredAsk(t *testing.T) {
	w := &Workflow{}
	if err := json.Unmarshal([]byte(`{"steps":[{"id":"first","type":"group","for_each":"list.json","parallel":true,"consolidate":"ask","steps":[{"id":"writer","type":"agent"}]},{"id":"second","type":"group","for_each":"list.json","parallel":true,"steps":[{"id":"other","type":"agent"},{"id":"later","type":"agent","depends_on":["other"]},{"id":"check","type":"command","depends_on":["later"]}]}]}`), w); err != nil {
		t.Fatal(err)
	}
	if !w.Steps[0].Consolidate.Ask || len(w.Steps[0].Steps) != 1 {
		t.Fatalf("stored workflow changed: %+v", w.Steps[0])
	}
	if err := w.addConsolidators(nil, ""); err != nil {
		t.Fatal(err)
	}
	first, second := w.Steps[0].Steps[1], w.Steps[1].Steps[2]
	if first.ID != "consolidate_first" || second.ID != "consolidate_second" || !second.Consolidator || !slices.Equal(second.DependsOn, []string{"other", "later"}) {
		t.Fatalf("generated steps: %+v, %+v", first, second)
	}
	if check := w.Steps[1].Steps[3]; !slices.Equal(check.DependsOn, []string{"later", second.ID}) {
		t.Fatalf("check must depend on consolidation: %+v", check)
	}
}

func TestParallelWarnings(t *testing.T) {
	w := Workflow{Steps: []Step{{
		ID: "group", Type: Group, Parallel: true, Steps: []Step{
			{ID: "first", Type: Agent},
			{ID: "second", Type: Agent, DependsOn: []string{"first"}},
			{ID: "check", Type: Agent, ReadOnly: true, DependsOn: []string{"first"}},
		},
	}}}
	warnings := w.ParallelWarnings()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "after second:") {
		t.Fatalf("unchecked writers: %v", warnings)
	}
	w.Steps = append(w.Steps, Step{ID: "after", Type: Command, DependsOn: []string{"group"}})
	if warnings := w.ParallelWarnings(); len(warnings) > 0 {
		t.Fatalf("check after group: %v", warnings)
	}
}

func TestParallelItemOrdering(t *testing.T) {
	const body = `{"items":[{"id":"t1","title":"First","details":"Do it"},{"id":"t2","title":"Second","details":"Do more","after":["t1"]}]}`
	if _, _, err := ParseItems([]byte(body), nil, false); err == nil || err.Error() != `json: unknown field "after"` {
		t.Fatalf("serial list should reject after: %v", err)
	}
	if _, _, err := ParseItems([]byte(strings.Replace(body, `["t1"]`, `["t2"]`, 1)), nil, true); err == nil || err.Error() != `items[1].after: "t2" must be an earlier item of the list` {
		t.Fatalf("after should reject the current item: %v", err)
	}
	items, _, err := ParseItems([]byte(body), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	short, complete, err := ParseItems([]byte(`{"items":[{"id":"t1"},{"id":"t2"}]}`), items, true)
	if err != nil || !slices.Equal(short[1].After, []string{"t1"}) || !strings.Contains(string(complete), `"after"`) {
		t.Fatalf("id-only item lost its after: %s (%v)", complete, err)
	}
	updated := short[1]
	updated.After = nil
	if !updated.SameWork(items[1]) {
		t.Fatal("changing after repeated the work")
	}
}

func TestParallelGroupConcurrency(t *testing.T) {
	w := Workflow{Steps: []Step{
		{ID: "group", Type: Group, ForEach: "list.json", Parallel: true, Steps: []Step{
			{ID: "write", Type: Agent}, {ID: "review", Type: Agent, ReadOnly: true}, {ID: "check", Type: Command, DependsOn: []string{"write", "review"}},
		}},
		{ID: "exclusive", Type: Agent},
	}}
	together, alone, items := w.Concurrency()
	if len(together) != 2 || together[0].Step != "write" || !slices.Equal(together[0].With, []string{"review"}) {
		t.Fatalf("concurrent steps: %+v", together)
	}
	if !slices.Equal(alone, []string{"exclusive"}) {
		t.Fatalf("exclusive steps: %v", alone)
	}
	if len(items) != 1 || items[0].Group != "group" || !slices.Equal(items[0].Steps, []string{"write", "review"}) {
		t.Fatalf("concurrent items: %+v", items)
	}
}

func TestIndependentParallelGroupsDescribeOverlappingWriters(t *testing.T) {
	w := Workflow{Steps: []Step{
		{ID: "one", Type: Group, Parallel: true, Steps: []Step{
			{ID: "write_one", Type: Agent}, {ID: "check", Type: Command, DependsOn: []string{"write_one"}},
		}},
		{ID: "two", Type: Group, Parallel: true, Steps: []Step{
			{ID: "write_two", Type: Agent},
		}},
	}}
	together, alone, _ := w.Concurrency()
	if len(alone) != 0 || len(together) != 3 ||
		!slices.Equal(together[0].With, []string{"write_two"}) ||
		!slices.Equal(together[1].With, []string{"write_two"}) ||
		!slices.Equal(together[2].With, []string{"write_one", "check"}) {
		t.Fatalf("concurrent steps: %+v, exclusive steps: %v", together, alone)
	}
}
