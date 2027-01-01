//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const needsAccess = `; RESULT='{"outcome":"needs_access","summary":"stopped","findings":[]}'`

// folder creates a folder outside the project.
func (p *proj) folder(name string) string {
	p.t.Helper()
	dir := filepath.Join(filepath.Dir(p.dir), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		p.t.Fatal(err)
	}
	return dir
}

func TestApprovalOfAFolder(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, wt, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/note.txt"; mkdir -p .haro/artifacts; echo FIRST > .haro/artifacts/design.md`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "execution", get(v, "execution.status"), "awaiting_approval")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:read path:"+ext+"]]")
	contains(t, "next", get(v, "execution.next"), "haro step allow "+id+" design")
	contains(t, "message", get(v, "attempts.0.message"), "read "+ext)
	args := "\n" + p.args("00-claude-design")
	contains(t, "limits", args, "\nRead(/"+wt+"/**)\nGlob(/"+wt+"/**)\nGrep(/"+wt+"/**)\nEdit(/"+wt+"/**)\n")
	contains(t, "prompt", p.prompt("design"), "needs_access", "user's approval")

	p.fails("invalid_argument", "step", "allow", id, "design", "--path", wt)
	p.fails("invalid_argument", "step", "allow", id, "design", "--path", "/")
	p.fails("invalid_argument", "step", "allow", id, "design", "--access", "all")
	p.fails("invalid_state", "step", "allow", id, "implement")
	v = p.ok("step", "allow", id, "design")
	want(t, "ready", get(v, "steps.0.status"), "pending")
	want(t, "execution", get(v, "status"), "running")
	contains(t, "next", get(v, "next"), "haro step run "+id+" design")

	p.agent("design", `true`)
	p.step("awaiting_close", id, "design")
	args = "\n" + p.args("01-claude-design")
	contains(t, "continued", args, "\n--resume\nc-1\n", "\nRead(/"+ext+")\nRead(/"+ext+"/**)\n")
	if strings.Contains(args, "Edit(/"+ext) {
		t.Fatal("reading was approved, not writing")
	}
	contains(t, "prompt", p.prompt("design"), "approved", ext, "result.json")
	if strings.Contains(p.prompt("design"), "INSTRUCTIONS-design") {
		t.Fatal("the session already has the instructions")
	}
	p.ok("step", "complete", id, "design")
	want(t, "work kept", strings.TrimSpace(p.read(p.run(id)+"/artifacts/design/2/design.md")), "FIRST")

	p.step("awaiting_close", id, "implement") // OpenCode cannot limit a folder to reading
	if strings.Contains(p.prompt("implement"), ext) {
		t.Fatal("the prompt must not offer what this agent cannot use")
	}
	p.step("awaiting_close", id, "implement", "--harness", "claude") // the approval lasts for the execution
	contains(t, "later prompt", p.prompt("implement"), ext)
	r := p.ok("report", id)
	want(t, "report", get(r, "approved_access"), "[map[access:read path:"+ext+" step:design]]")
	contains(t, "events", dump(r["events"]), "access_approved")
}

func TestApprovalOfTheCheckout(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.agent("design", `DENY_NOTEBOOK="`+p.dir+`/src/n.ipynb"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:write path:"+p.dir+"/src]]")
	p.ok("step", "allow", id, "design", "--path", p.dir, "--access", "read")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("01-claude-design")
	contains(t, "arguments", args, "\nRead(/"+p.dir+"/**)\n", "\n--disallowedTools\nEdit(/"+p.dir+"/**)\n")
	contains(t, "prompt", p.prompt("design"), "read "+p.dir)
}

func TestWhatNeedsApproval(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, wt, _ := p.start()
	relative, err := filepath.Rel(wt, filepath.Join(ext, "a"))
	if err != nil {
		t.Fatal(err)
	}
	const work = `; mkdir -p .haro/artifacts; echo D > .haro/artifacts/design.md`
	for _, c := range []struct{ name, script, status, reason string }{
		{"it finished without reading", `DENY_READ="` + ext + `/a"` + work, "awaiting_close", ""},
		{"it says it wrote", `DENY_NOTEBOOK="` + ext + `/a"` + work, "awaiting_approval", "access_needed"},
		{"it finished without the temporary folder", `DENY_NOTEBOOK=/tmp/haro.txt` + work, "awaiting_close", ""},
		{"it needs the temporary folder", `DENY_NOTEBOOK=/tmp/haro.txt` + needsAccess, "awaiting_approval", "access_needed"},
		{"it stopped without a result", `DENY_READ="` + ext + `/a"; RESULT=none`, "awaiting_approval", "access_needed"},
		{"a real failure", `DENY_READ="` + ext + `/a"; RESULT='{"outcome":"fail","summary":"bug","findings":[]}'`, "failed", "reported_failure"},
		{"a command", `DENY="cat ` + ext + `/a"` + needsAccess, "awaiting_approval", "access_needed"},
		{"a command it did without", `DENY=x` + work, "awaiting_close", ""},
		{"a command and a real failure", `DENY=x; RESULT='{"outcome":"fail","summary":"bug","findings":[]}'`, "failed", "reported_failure"},
		{"a file and then a command", `DENY_READ="` + ext + `/a"; DENY="cat ` + ext + `/a"` + needsAccess, "awaiting_approval", "access_needed"},
		{"a command without a result", `DENY_READ="` + ext + `/a"; DENY=x; RESULT=none`, "awaiting_approval", "access_needed"},
		{"a command and an edit, without a result", `D='[{"tool_name":"Bash","tool_input":{"command":"x"}},{"tool_name":"X"}]'; RESULT=none`, "failed", "permission_denied"},
		{"the agent broke", `DENY_READ="` + ext + `/a"; FAIL=overloaded`, "failed", "agent_failed"},
		{"a relative path", `DENY_READ="` + filepath.ToSlash(relative) + `"` + needsAccess, "awaiting_approval", "access_needed"},
		{"nothing was denied", `true` + needsAccess, "failed", "reported_failure"},
		{"inside the worktree", `DENY_NOTEBOOK="$PWD/a.ipynb"` + work, "awaiting_close", ""},
		{"inside the worktree, and it needs it", `DENY_NOTEBOOK="$PWD/a.ipynb"` + needsAccess, "failed", "permission_denied"},
	} {
		p.agent("design", c.script)
		v := p.ok("step", "run", id, "design")
		if get(v, "status") != c.status || get(v, "reason") != c.reason {
			t.Errorf("%s: got %v %v", c.name, get(v, "status"), get(v, "reason"))
		}
		if got := get(v, "attempts.0.access_requested"); (got != "") != (c.status == "awaiting_approval") {
			t.Errorf("%s: requested %s", c.name, got)
		}
	}
}

func TestAccessThatIsNotApproved(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design", "--feedback", "use the README")
	contains(t, "arguments", p.args("01-claude-design"), "--resume\nc-1")
	contains(t, "prompt", p.prompt("design"), "not approved", ext, "use the README")

	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	p.agent("design", `case "$*" in *--resume*) FAIL="no session";; *) echo D > .haro/artifacts/design.md;; esac`)
	v := p.step("awaiting_close", id, "design")
	want(t, "starts again if the session is lost", get(v, "attempts.0.reason"), "agent_failed")
	contains(t, "whole prompt", p.prompt("design"), "INSTRUCTIONS-design")

	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	if err := os.RemoveAll(filepath.Join(p.dir, "none")); err != nil {
		t.Fatal(err)
	}
	want(t, "skipped", get(p.ok("step", "skip", id, "design", "--reason", "not needed"), "steps.0.status"), "skipped")
}

func TestMissingReadFolder(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	missing := p.folder("ext") + "/missing"
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+missing+`/a"`+needsAccess)
	v := p.step("failed", id, "design")
	want(t, "reason", get(v, "reason"), "folder_missing")
	contains(t, "message", dump(v), missing, "the user was not asked")
	p.step("failed", id, "design")
	contains(t, "continuation", p.prompt("design"), "You asked to read", missing, "the user was not asked")
	contains(t, "session", p.args("01-claude-design"), "--resume\nc-1")
	want(t, "skipped", get(p.ok("step", "skip", id, "design", "--reason", "unneeded"), "steps.0.status"), "skipped")
}

func TestMissingClaudeSearchFolder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, pattern, subdir, status, reason string }{
		{"Glob", "note.txt", "/missing", "failed", "folder_missing"},
		{"Glob", "*.txt", "/missing", "failed", "folder_missing"},
		{"Grep", "note", "/missing", "failed", "folder_missing"},
		{"Glob", "note.txt", "", "awaiting_approval", "access_needed"},
		{"Grep", "note", "", "awaiting_approval", "access_needed"},
	} {
		p := newFlow(t)
		path := p.folder("ext") + tc.subdir
		id, _, _ := p.start()
		p.agent("design", `D='[{"tool_name":"`+tc.tool+`","tool_input":{"path":"`+path+`","pattern":"`+tc.pattern+`"}}]'`+needsAccess)
		v := p.step(tc.status, id, "design")
		want(t, tc.tool+" reason", get(v, "reason"), tc.reason)
	}
}

func TestMissingFolderAccessDecisions(t *testing.T) {
	t.Parallel()
	p := newAgy(t)
	ext := p.folder("ext")
	missing := filepath.Join(ext, "missing")
	read := `DENY_READ="` + missing + `/a"`
	id, _, _ := p.start()
	p.agent("design", read+needsAccess)
	want(t, "missing read", get(p.step("failed", id, "design"), "reason"), "folder_missing")
	p.agent("design", read+"; "+design)
	v := p.step("awaiting_close", id, "design")
	contains(t, "recorded denial", get(v, "attempts.0.denied_permissions"), missing)
	contains(t, "continued", p.args("01-agy-design"), "--conversation\nag-1")

	id, _, _ = p.start()
	p.agent("design", read+needsAccess)
	p.step("failed", id, "design")
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	v = p.step("awaiting_approval", id, "design")
	want(t, "created meanwhile", get(v, "attempts.0.access_requested.0.path"), missing)

	p = newFlow(t)
	id, _, _ = p.start()
	ext = p.folder("ext")
	toCreate := filepath.Join(ext, "to-create")
	p.agent("design", `DENY_READ="`+toCreate+`/a"; DENY_WRITE="`+filepath.Join(ext, "note")+`"`+needsAccess)
	v = p.step("awaiting_approval", id, "design")
	want(t, "mixed requests", get(v, "attempts.0.access_requested"), "[map[access:write path:"+ext+"]]")
	p.ok("cancel", id)
	p = newAgy(t)
	id, _, _ = p.start()
	toCreate = filepath.Join(p.folder("ext"), "to-create")
	p.agent("design", `DENY_WRITE="`+toCreate+`/a"`+needsAccess)
	v = p.step("awaiting_approval", id, "design")
	want(t, "new folder requested for writing", get(v, "attempts.0.access_requested.0.path"), toCreate)
	contains(t, "write approval explains creation", get(v, "attempts.0.message"), "the folder does not exist yet and would be created")

	open := newFlow(t)
	id, _, _ = open.start()
	open.step("awaiting_close", id, "design")
	open.ok("step", "complete", id, "design")
	missing = filepath.Join(open.folder("ext"), "missing")
	open.agent("implement", `DENY_FILE="`+missing+`/a"`+needsAccess)
	v = open.step("awaiting_approval", id, "implement")
	want(t, "OpenCode requests read and write", get(v, "attempts.0.access_requested"), "[map[access:write path:"+missing+"]]")
}

func TestDeclaredFolders(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	docs := p.folder("docs")
	declare := func(folders string) {
		p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(flow, "produces: [design.md]", "produces: [design.md], folders: "+folders, 1))
	}
	declare(`[{path: ., access: read}, {path: ../docs, access: write}, {path: ~/home-docs, access: read}]`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("00-claude-design")
	contains(t, "arguments", args, "\nRead(/"+p.dir+"/**)\n", "\nEdit(/"+docs+"/**)\n", "\nRead(/"+docs+"/**)\n", "\nRead(/"+filepath.Dir(p.dir)+"/home-docs/**)\n",
		"\n--disallowedTools\nEdit(/"+p.dir+"/**)\n")
	contains(t, "prompt", p.prompt("design"), "read "+p.dir, "read and write "+docs)
	p.ok("step", "complete", id, "design")
	p.agent("implement", `FAIL=x`)
	p.ok("step", "run", id, "implement") // ends with Claude Code
	last := "\n" + p.args("02-claude-implement")
	if strings.Contains(last, docs) || !strings.Contains(last, "\nRead(/"+p.dir+"/**)\nEdit(/"+p.dir+"/**)\n") {
		t.Fatalf("a declared folder is only for its step: %s", last)
	}
	declare(`[{path: ../../../../../../../../../.., access: read}]`)
	all, _, _ := p.start()
	p.fails("invalid_workflow", "step", "run", all, "design")
	for _, bad := range []string{`[{path: ., access: all}]`, `[{path: "", access: read}]`, `[{path: /, access: read}]`, `[.]`} {
		declare(bad)
		p.fails("invalid_workflow", "run", "flow")
	}
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(flow, "{id: check,", "{id: check, folders: [{path: ., access: read}],", 1))
	p.fails("invalid_workflow", "run", "flow")
}

func TestApprovalWithOpenCode(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `DENY_FILE="`+ext+`/a.txt"; RESULT=none`)
	v := p.step("awaiting_approval", id, "implement")
	// OpenCode cannot limit a folder to reading.
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:write path:"+ext+"]]")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", `echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
	contains(t, "continued", p.args("02-opencode-implement"), "--session\no-1")
	contains(t, "configuration", p.read(p.fake+"/config-implement"), `"external_directory":{`, `"`+ext+`/**":"allow"`)
	if strings.Contains(p.read(p.fake+"/config-implement"), "edit") {
		t.Fatal("an edit rule would replace the ones of the project")
	}
}

func TestSeveralFoldersInOneRequestOfOpenCode(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	one, two := p.folder("one"), p.folder("two, b")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	asks := func(folders string) string {
		return inScratch + `DENY_FILE="` + one + `/a.txt"; DENY_FOLDERS="` + folders + `"; RESULT=none`
	}
	p.agent("implement", asks(one+"/*, "+two+"/*, "+one+"/inner/*"))
	v := p.step("awaiting_approval", id, "implement")
	want(t, "each folder", get(v, "attempts.0.access_requested"), "[map[access:write path:"+one+"] map[access:write path:"+two+"]]")
	p.ok("step", "allow", id, "implement", "--path", one)
	// OpenCode names every folder of the call, also the ones it can use.
	p.agent("implement", asks("$S/*, "+one+"/*, "+two+"/*"))
	v = p.step("awaiting_approval", id, "implement")
	want(t, "only what is missing", get(v, "attempts.0.access_requested"), "[map[access:write path:"+two+"]]")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", `echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
}

func TestAccessThroughLinks(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	real, base := p.folder("real"), filepath.Dir(p.dir)
	other := p.folder("other")
	for from, to := range map[string]string{base + "/link": real, other + "/file": real + "/n.txt"} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(real+"/n.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+base+`/link/n.txt"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "the real folder is shown", get(v, "attempts.0.access_requested"), "[map[access:read link:"+base+"/link path:"+real+"]]")
	p.ok("step", "allow", id, "design", "--path", real)
	p.agent("design", `DENY_READ="`+other+`/file"`+needsAccess)
	v = p.step("awaiting_approval", id, "design")
	contains(t, "both names", "\n"+p.args("01-claude-design"), "\nRead(/"+real+"/**)\n", "\nRead(/"+base+"/link/**)\n")
	want(t, "only the file", get(v, "attempts.0.access_requested"), "[map[access:read link:"+other+"/file path:"+real+"/n.txt]]")
	p.ok("step", "allow", id, "design")
	p.agent("design", `ln -sfn "`+real+`" out; DENY_READ="$PWD/out/n.txt"`+needsAccess)
	v = p.step("awaiting_approval", id, "design")
	if args := "\n" + p.args("02-claude-design"); strings.Contains(args, "Read(/"+other+"/**)") || !strings.Contains(args, "\nRead(/"+other+"/file)\n") {
		t.Fatal(args)
	}
	contains(t, "a link in the worktree", get(v, "attempts.0.message"), "which is "+real)
	p.agent("design", `DENY_READ="/"`+needsAccess)
	want(t, "everything", get(p.step("failed", id, "design"), "reason"), "permission_denied")
}

func TestAccessAlreadyApproved(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	p.ok("step", "allow", id, "design", "--access", "write")
	v := p.step("failed", id, "design") // the CLI still refuses it
	want(t, "does not ask again", get(v, "reason"), "reported_failure")
	p.agent("design", `DENY_NOTEBOOK="`+ext+`/a"`+needsAccess)
	v = p.step("failed", id, "design")
	want(t, "reason", get(v, "reason"), "permission_denied")
	contains(t, "message", get(v, "attempts.0.message"), "already approved")
}

func TestApprovedStepWhenPlansChange(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	ask := func() {
		p.agent("implement", `DENY_READ="`+ext+`/a"`+needsAccess)
		p.step("awaiting_approval", id, "implement", "--harness", "claude")
		p.ok("step", "allow", id, "implement")
	}
	ask()
	p.ok("step", "reopen", id, "design", "--feedback", "NEW-DESIGN")
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `echo x > feature.txt`)
	p.step("awaiting_close", id, "implement") // its session knows the old design
	contains(t, "starts again", p.prompt("implement"), "INSTRUCTIONS-implement")
	contains(t, "with the first agent", p.args("03-opencode-implement"), "--agent")

	id, _, _ = p.start()
	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	p.ok("step", "allow", id, "design")
	want(t, "skipped", get(p.ok("step", "skip", id, "design", "--reason", "no"), "steps.0.status"), "skipped")
}

func TestApprovalWithSeveralNames(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext, link := p.folder("ext"), filepath.Join(filepath.Dir(p.dir), "link")
	if err := os.Symlink(ext, link); err != nil {
		t.Fatal(err)
	}
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+link+`/b"; DENY_WRITE="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	want(t, "approved", get(p.ok("step", "allow", id, "design"), "status"), "running")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design")
	contains(t, "both to write", p.args("01-claude-design"), "Edit(/"+ext+"/**)", "Edit(/"+link+"/**)")
}

func TestChoosingAnotherAgentAfterApproval(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	p.ok("step", "allow", id, "design")
	p.agent("design", `echo D > .haro/artifacts/design.md`)
	p.step("awaiting_close", id, "design", "--model", "other")
	args := p.args("01-claude-design")
	contains(t, "the chosen model", args, "--model\nother")
	if strings.Contains(args, "--resume") {
		t.Fatal("another model starts again")
	}
}
