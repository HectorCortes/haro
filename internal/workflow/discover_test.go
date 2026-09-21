package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscover(t *testing.T) {
	root := t.TempDir()
	// create .haro/workflows/{alpha,beta,gamma}/workflow.yaml
	names := []string{"gamma", "alpha", "beta"}
	for _, n := range names {
		dir := filepath.Join(root, ".haro", "workflows", n)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", n, err)
		}
		yaml := "version: 2\nname: " + n + "\nsteps:\n  - id: s1\n    type: command\n    run: echo hi\n"
		if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(yaml), 0o600); err != nil {
			t.Fatalf("write %s: %v", n, err)
		}
	}
	// add a directory without workflow.yaml — should be ignored
	if err := os.MkdirAll(filepath.Join(root, ".haro", "workflows", "empty"), 0o755); err != nil {
		t.Fatalf("mkdir empty: %v", err)
	}
	// add file at root's .haro/workflows should be ignored
	if err := os.WriteFile(filepath.Join(root, ".haro", "workflows", "not-a-dir.yaml"), []byte("version: 2\nname: x\nsteps: []\n"), 0o600); err != nil {
		t.Fatalf("write stray file: %v", err)
	}

	results, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("Discover len = %d, want 3", len(results))
	}
	// must be sorted deterministically by directory name
	wantOrder := []string{"alpha", "beta", "gamma"}
	for i, want := range wantOrder {
		if results[i].Name != want {
			t.Fatalf("results[%d].Name = %q, want %q", i, results[i].Name, want)
		}
		if results[i].Workflow == nil || results[i].Workflow.Name != want {
			t.Fatalf("results[%d] workflow name = %v, want %q", i, results[i].Workflow, want)
		}
		if filepath.Base(filepath.Dir(results[i].Path)) != want {
			t.Fatalf("results[%d].Path = %q, want dir %q", i, results[i].Path, want)
		}
	}

	// triangulation: empty workflows directory → empty slice, no error
	root2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root2, ".haro", "workflows"), 0o755); err != nil {
		t.Fatalf("mkdir workflows: %v", err)
	}
	results2, err := Discover(root2)
	if err != nil {
		t.Fatalf("Discover empty: %v", err)
	}
	if len(results2) != 0 {
		t.Fatalf("Discover empty len = %d, want 0", len(results2))
	}

	// missing .haro/workflows → empty slice, no error (init may not have run)
	root3 := t.TempDir()
	results3, err := Discover(root3)
	if err != nil {
		t.Fatalf("Discover missing: %v", err)
	}
	if len(results3) != 0 {
		t.Fatalf("Discover missing len = %d, want 0", len(results3))
	}
}

func TestDiscover_InvalidYAML(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".haro", "workflows", "bad")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("::: not yaml :::\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover should return a diagnostic record, got %v", err)
	}
	if len(got) != 1 || got[0].Valid || len(got[0].Errors) == 0 {
		t.Fatalf("invalid record = %+v, want one invalid diagnostic", got)
	}
}

func TestDiscover_ReturnsDiagnosticsWithoutHidingValidSiblings(t *testing.T) {
	root := t.TempDir()
	writeWorkflow := func(t *testing.T, name, content string) {
		t.Helper()
		dir := filepath.Join(root, ".haro", "workflows", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeWorkflow(t, "good", "version: 2\nname: good\nsteps:\n  - id: start\n    type: agent\n    harness: [acp-generic]\n    instructions: do work\n    mode: supervised\n")
	writeWorkflow(t, "bad-yaml", "version: [not valid\n")
	writeWorkflow(t, "bad-graph", "version: 2\nname: bad-graph\nsteps:\n  - id: only\n    type: command\n    run: true\n    depends_on: [missing]\n")

	got, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover should retain per-file diagnostics, got: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("Discover returned %d records, want 3", len(got))
	}
	byName := make(map[string]Discovered, len(got))
	for _, record := range got {
		byName[record.Name] = record
	}
	good := byName["good"]
	if !good.Valid || len(good.Errors) != 0 {
		t.Fatalf("valid supervised workflow = %+v, want valid with no errors", good)
	}
	if len(good.Steps) != 1 || good.Steps[0].Mode != "supervised" {
		t.Fatalf("supervised step was not preserved in discovery record: %+v", good.Steps)
	}
	for _, name := range []string{"bad-yaml", "bad-graph"} {
		record := byName[name]
		if record.Valid {
			t.Fatalf("%s unexpectedly valid: %+v", name, record)
		}
		if len(record.Errors) == 0 {
			t.Fatalf("%s has no diagnostics", name)
		}
	}
	if got := byName["bad-graph"].Errors[0].Code; got != "contract_violation" {
		t.Fatalf("bad graph code = %q, want contract_violation", got)
	}
	if !strings.Contains(byName["bad-graph"].Errors[0].Message, "missing") {
		t.Fatalf("bad graph diagnostic = %+v, want missing dependency detail", byName["bad-graph"].Errors[0])
	}
}

func TestDiscover_DuplicateWorkflowNamesAreDiagnosed(t *testing.T) {
	root := t.TempDir()
	for _, directory := range []string{"first", "second"} {
		dir := filepath.Join(root, ".haro", "workflows", directory)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "version: 2\nname: duplicate\nsteps:\n  - id: start\n    type: command\n    run: true\n"
		if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	for _, record := range got {
		if record.Valid {
			t.Fatalf("duplicate workflow %q unexpectedly valid: %+v", record.Name, record)
		}
		found := false
		for _, diagnostic := range record.Errors {
			if diagnostic.Code == "duplicate_workflow" {
				found = true
			}
		}
		if !found {
			t.Fatalf("duplicate diagnostic missing for %q: %+v", record.Name, record.Errors)
		}
	}
}
