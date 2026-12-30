//go:build !windows

package e2e

import (
	"path/filepath"
	"testing"
)

const inputNotGiven = "(not given: this workflow runs without this file. Do the step from the task and the rest of this text.)"

func TestWorkflowInputAndOutputValidation(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	for _, tc := range []struct{ contract, message string }{
		{"outputs: [nope.md]", `outputs: no step produces "nope.md"`},
		{"outputs: [note.md]", `outputs: "note.md" is produced once for each item of task, so it cannot be an output`},
		{"inputs: [risk.md]", `inputs: "risk.md" is also produced by risk`},
		{"inputs: [more.md]", `inputs: no step uses "more.md"`},
		{"inputs: [spec.md, spec.md]", `inputs: "spec.md" is repeated`},
		{"outputs: [risk.md, risk.md]", `outputs: "risk.md" is repeated`},
		{"inputs: [result.json]", `inputs: "result.json" is reserved for Haro`},
		{"outputs: [Changes.DIFF]", `outputs: "Changes.DIFF" is reserved for Haro`},
		{"inputs: [../x]", `inputs: "../x" must be a relative path without '..'`},
		{"inputs: [.]", `inputs: "." must be a relative path without '..'`},
		{"outputs: [/x]", `outputs: "/x" must be a relative path without '..'`},
		{"inputs: [task/x.md]", `inputs: "task/x.md" is in a folder reserved for the items of task`},
	} {
		t.Run(tc.contract, func(t *testing.T) {
			p.write(".haro/workflows/flow/workflow.yaml", "version: 1\n"+tc.contract+`
steps:
  - {id: risk, type: command, produces: [risk.md, tasks.json], run: 'true'}
  - id: task
    for_each: tasks.json
    depends_on: [risk]
    steps:
      - {id: note, type: command, produces: [note.md], run: 'true'}
`)
			v := p.fails("invalid_workflow", "workflows", "describe", "flow")
			want(t, "contract error", get(v, "error.message"), "workflow flow: "+tc.message)
		})
	}
}

func TestWorkflowOptionalInput(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
inputs: [spec.md]
outputs: [tasks.json]
steps:
  - id: seed
    type: command
    produces: [tasks.json]
    run: |
      echo STALE > .haro/artifacts/spec.md
      echo '`+items("t1")+`' > .haro/artifacts/tasks.json
  - {id: review, type: agent, depends_on: [seed], agents: [{harness: claude}], instructions: steps/review.md, uses: [spec.md]}
  - {id: check, type: command, depends_on: [review], uses: [spec.md], run: 'test ! -e .haro/artifacts/spec.md'}
  - id: task
    for_each: tasks.json
    depends_on: [seed, check]
    steps:
      - {id: verify, type: command, uses: [spec.md], run: 'test ! -e .haro/artifacts/spec.md'}
`)
	p.write(".haro/workflows/flow/steps/review.md", "Review the change.")
	v := p.ok("workflows", "describe", "flow")
	want(t, "described inputs", get(v, "inputs.0"), "spec.md")
	want(t, "described outputs", get(v, "outputs.0"), "tasks.json")
	entry := p.ok("workflows", "list")["workflows"].([]any)[0].(map[string]any)
	if _, exists := entry["needs"]; exists {
		t.Fatalf("optional input listed in needs: %v", entry)
	}
	id, wt, _ := p.start()
	file := filepath.Join(wt, ".haro/artifacts/spec.md")
	contains(t, "undeclared artifact", get(p.step("completed", id, "seed"), "not_in_branch"), "spec.md")
	want(t, "left by the previous step", p.read(file), "STALE\n")
	p.agent("review", "test ! -e .haro/artifacts/spec.md || exit 1")
	for range 2 {
		p.step("awaiting_close", id, "review")
		prompt := p.prompt("review")
		contains(t, "prompt", prompt, "# Artifact: spec.md\n\n"+inputNotGiven)
		lacks(t, "prompt", prompt, "STALE")
		p.write(file, "STALE\n")
	}
	p.ok("step", "complete", id, "review")
	p.step("completed", id, "check")
	p.write(file, "STALE\n")
	p.step("completed", id, "verify@t1")
}

func TestWorkflowMandatoryInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, flow, need, step, field string }{
		{"requires", `inputs: [spec.md, other.md]
steps:
  - {id: first, type: command, requires: [other.md], uses: [spec.md], run: 'true'}
  - {id: risk, type: command, requires: [spec.md], run: 'true'}
`, "spec.md", "risk", "requires"},
		{"group requires", `inputs: [spec.md]
steps:
  - {id: seed, type: command, produces: [tasks.json], run: 'true'}
  - id: task
    for_each: tasks.json
    depends_on: [seed]
    steps:
      - {id: risk, type: command, requires: [spec.md], run: 'true'}
`, "spec.md", "risk", "requires"},
		{"for_each", `inputs: [tasks.json]
steps:
  - id: task
    for_each: tasks.json
    steps:
      - {id: risk, type: command, run: 'true'}
`, "tasks.json", "task", "for_each"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t, "version: 1\ndescription: Review a change.\n"+tc.flow)
			p.write(".haro/workflows/reviews/workflow.yaml", "version: 1\ndescription: Review a change.\n"+tc.flow)
			entry := p.ok("workflows", "list")["workflows"]
			want(t, "listed mandatory input", get(entry, "1.needs"), tc.need)
			want(t, "still valid", get(entry, "1.valid"), "true")
			before := p.git("worktree", "list", "--porcelain")
			v := p.fails("workflow_needs_inputs", "run", "reviews", "--branch", "unused")
			msg := `workflow reviews cannot run on its own: reviews needs "` + tc.need + `", because its step ` + tc.step + ` has it in ` + tc.field + `. Run a workflow that includes it`
			if tc.field == "requires" {
				msg += ", or move the file to uses there so that it is optional"
			}
			want(t, "mandatory input error", get(v, "error.message"), msg)
			want(t, "no execution", get(p.ok("status"), "executions"), "[]")
			want(t, "no branch", p.git("branch", "--list", "unused"), "")
			want(t, "no worktree", p.git("worktree", "list", "--porcelain"), before)
		})
	}
}

func TestCompareWorkflowOptionalInput(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
inputs: [spec.md]
steps:
  - {id: review, type: agent, agents: [{harness: claude}], instructions: steps/review.md, uses: [spec.md]}
  - {id: check, type: command, depends_on: [review], uses: [spec.md], run: 'true'}
`)
	p.write(".haro/workflows/flow/steps/review.md", "Review the change.")
	// The file is in the start commit, so it will be present in every fresh copy.
	p.write(".haro/artifacts/spec.md", "STALE\n")
	p.git("add", "-f", ".haro/artifacts/spec.md")
	p.commit("stale input")
	id, wt, _ := p.start()
	check := "test ! -e .haro/artifacts/spec.md || exit 1\n"
	p.agent("review", check+"echo original > change.txt")
	p.closed(id, "review")
	original := normalizedPrompt(t, p.prompt("review"), wt)
	contains(t, "original prompt", original, "# Artifact: spec.md\n\n"+inputNotGiven)
	v := p.ok("compare", id, "review", "--agent", "claude m1", "--agent", "opencode p/m2", "--judge", "antigravity gemini-helium-low")
	want(t, "command with uses is not checked", get(v, "comparison.not_checked.0"), "check")
	cmp := get(v, "execution_id")
	for _, step := range []string{"review@a", "review@b"} {
		p.agent(step, check+"echo "+step+" > change.txt")
		p.closed(cmp, step)
		prompt := normalizedPrompt(t, p.prompt(step), wt, compareCopy(wt, cmp, step))
		want(t, "candidate prompt after How to work", prompt, original)
	}
	for _, step := range []string{"judge@1", "judge@2"} {
		p.agent(step, verdictTwoScript(check, `["a"]`, `["a"]`))
		p.closed(cmp, step)
		contains(t, "judge prompt", p.prompt(step), "# What was asked: Artifact: spec.md\n\n"+inputNotGiven)
	}
}
