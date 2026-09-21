package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Diagnostic is a bounded, structured discovery or validation diagnostic.
// It deliberately mirrors ValidationError so CLI consumers can preserve the
// stable code and field path without parsing an error string.
type Diagnostic struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Discovered is a workflow found on disk.
type Discovered struct {
	Name     string       `json:"name"`
	Path     string       `json:"path"`
	Valid    bool         `json:"valid"`
	Errors   []Diagnostic `json:"errors"`
	Steps    []Step       `json:"steps"`
	Workflow *Workflow    `json:"-"`
}

// Discover scans root/.haro/workflows/*/workflow.yaml deterministically.
// It returns discovered workflows sorted by directory name. Missing or empty
// workflows directory yields an empty slice without error. A malformed or
// invalid file becomes an invalid record so valid siblings remain visible.
func Discover(root string) ([]Discovered, error) {
	base := filepath.Join(root, ".haro", "workflows")
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return []Discovered{}, nil
		}
		return nil, fmt.Errorf("read workflows dir: %w", err)
	}
	out := make([]Discovered, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		wfPath := filepath.Join(base, name, "workflow.yaml")
		info, err := os.Stat(wfPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			out = append(out, invalidDiscovery(name, wfPath, fmt.Errorf("stat %s: %w", wfPath, err)))
			continue
		}
		if info.IsDir() {
			continue
		}
		f, err := os.Open(wfPath)
		if err != nil {
			out = append(out, invalidDiscovery(name, wfPath, fmt.Errorf("open %s: %w", wfPath, err)))
			continue
		}
		wf, err := Parse(f)
		_ = f.Close()
		if err != nil {
			out = append(out, invalidDiscovery(name, wfPath, err))
			continue
		}
		record := Discovered{
			Name:     name,
			Path:     wfPath,
			Valid:    true,
			Errors:   []Diagnostic{},
			Steps:    append([]Step(nil), wf.Steps...),
			Workflow: wf,
		}
		if validationErr := ValidateFile(wf, wfPath, true); validationErr != nil {
			record.Valid = false
			record.Errors = append(record.Errors, diagnosticFromError(validationErr))
		}
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	markDuplicateWorkflowNames(out)
	return out, nil
}

func invalidDiscovery(name, path string, err error) Discovered {
	return Discovered{
		Name:   name,
		Path:   path,
		Valid:  false,
		Errors: []Diagnostic{diagnosticFromError(err)},
		Steps:  []Step{},
	}
}

func diagnosticFromError(err error) Diagnostic {
	var validationErr *ValidationError
	if errors.As(err, &validationErr) {
		return Diagnostic{Code: validationErr.Code, Field: validationErr.Field, Message: validationErr.Message}
	}
	return Diagnostic{Code: "invalid_workflow", Message: err.Error()}
}

func markDuplicateWorkflowNames(records []Discovered) {
	byName := make(map[string][]int)
	for i := range records {
		if records[i].Workflow == nil || records[i].Workflow.Name == "" {
			continue
		}
		byName[records[i].Workflow.Name] = append(byName[records[i].Workflow.Name], i)
	}
	for workflowName, indexes := range byName {
		if len(indexes) < 2 {
			continue
		}
		for _, index := range indexes {
			records[index].Valid = false
			records[index].Errors = append(records[index].Errors, Diagnostic{
				Code:    "duplicate_workflow",
				Field:   "name",
				Message: fmt.Sprintf("duplicate workflow name %q", workflowName),
			})
		}
	}
}

// ValidationError converts the first discovery diagnostic back to the typed
// error used by execution callers. Discovery remains non-fatal while a
// selected invalid workflow still fails closed at execution time.
func (d Discovered) ValidationError() error {
	if len(d.Errors) == 0 {
		return newValidationError("invalid_workflow", "", "workflow is invalid")
	}
	first := d.Errors[0]
	return newValidationError(first.Code, first.Field, first.Message)
}
