//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// inScratch leaves in $S the scratch folder that the prompt names, as a real
// agent would find it.
const inScratch = `S=$(sed -n 's/.* sample projects in \(\/.*\) without asking.*/\1/p' "$FAKE/last-$HARO_STEP.prompt"); [ -d "$S" ] || exit 9; `

const design = `echo D > .haro/artifacts/design.md; `

var scratchLine = regexp.MustCompile(` sample projects in (/.*) without asking`)

// scratch returns the folder that the last prompt of a step names.
func (p *proj) scratch(step string) string {
	p.t.Helper()
	m := scratchLine.FindStringSubmatch(p.prompt(step))
	if m == nil {
		p.t.Fatalf("no scratch folder in the prompt of %s:\n%s", step, p.prompt(step))
	}
	return m[1]
}

// age changes the date of Haro's file for a scratch folder.
func (p *proj) age(folder string, days int) {
	p.t.Helper()
	at := time.Now().AddDate(0, 0, -days)
	if err := os.Chtimes(folder+".haro", at, at); err != nil {
		p.t.Fatal(err)
	}
}

func lacks(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Fatalf("%s: unexpected %q in:\n%s", what, part, text)
		}
	}
}

func TestScratchFolder(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, branch := p.start()
	all := filepath.Dir(p.dir) + "/data/haro/scratch/"
	p.agent("design", inScratch+`mkdir -p "$S/sample/src"; echo T > "$S/sample/a.txt"; `+design)
	p.step("awaiting_close", id, "design")
	s := p.scratch("design")
	if !strings.HasPrefix(s, all+"my-repo-") || !strings.HasSuffix(s, "/"+id+"/design") {
		t.Fatalf("scratch folder at %s", s)
	}
	want(t, "what the agent wrote", p.read(s+"/sample/a.txt"), "T\n")
	args := "\n" + p.args("00-claude-design")
	contains(t, "rules", args, "\nRead(/"+s+"/**)\n", "\nGlob(/"+s+"/**)\n", "\nGrep(/"+s+"/**)\n", "\nEdit(/"+s+"/**)\n")
	contains(t, "prompt", p.prompt("design"), "results do not go there", "Ending your turn ends the step", "Git is denied in your scratch folder", "mkdir in your scratch folder and your worktree")
	want(t, "ignored if a repository contains it", p.read(all+".gitignore"), "*\n")
	want(t, "nothing in the worktree", get(p.ok("status", id), "uncommitted_changes"), "")
	p.ok("step", "complete", id, "design")

	p.agent("implement", inScratch+`echo T > "$S/b.txt"; echo feature > feature.txt`)
	p.step("awaiting_close", id, "implement")
	other := p.scratch("implement")
	if other == s || isThere(s) || !isThere(other+"/b.txt") {
		t.Fatalf("each step needs its own: %s, %s", s, other)
	}
	config := p.read(p.fake + "/config-implement")
	contains(t, "configuration", config, `"`+other+`":"allow"`, `"`+other+`/**":"allow"`)
	lacks(t, "configuration", config, "edit", s)
	lacks(t, "OpenCode decides on git and commands itself", p.prompt("implement"), "Git is denied", "mkdir")

	second, _, _ := p.start()
	p.step("awaiting_close", second, "design")
	if p.scratch("design") == s {
		t.Fatal("two executions share a folder")
	}
	p.ok("step", "complete", second, "design")

	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	want(t, "warnings", get(p.ok("step", "complete", id, "verify"), "execution.warnings"), "")
	if isThere(wt) || isThere(filepath.Dir(filepath.Dir(s))) {
		t.Fatal("folders left behind")
	}
	want(t, "the branch", p.git("diff", "--name-only", "main", branch), "feature.txt")
	r := p.ok("report", id)
	want(t, "it is not an approval", get(r, "approved_access"), "")
	lacks(t, "report", dump(r), "scratch")
}

func TestScratchFolderWithAnyPermissions(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	for name, c := range map[string]struct {
		claude    string
		note, not []string
	}{
		"nothing allowed": {"{git: read}", []string{"mkdir in your scratch folder:"}, []string{"even if they are not in that list"}},
		"only reading":    {"{allow: [Read]}", []string{"even if they are not in that list", "mkdir in your scratch folder:"}, nil},
		"part of it":      {"{allow: [Read, 'Edit(docs/**)']}", []string{"mkdir in your scratch folder:"}, nil},
		"any git":         {"{allow: [Edit], git: all}", nil, []string{"mkdir", "Git is denied"}},
		"no git":          {"{allow: [Edit], git: none}", nil, []string{"mkdir", "Git is denied"}},
	} {
		p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude: "+c.claude+"\n")
		if err := os.RemoveAll(p.fake + "/calls"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p.fake+"/calls", 0o755); err != nil {
			t.Fatal(err)
		}
		id, wt, _ := p.start()
		p.step("awaiting_close", id, "design")
		args, s := "\n"+p.args("00-claude-design"), p.scratch("design")
		contains(t, name, args, "\nRead(/"+s+"/**)\n", "\nEdit(/"+s+"/**)\n")
		if !strings.Contains(c.claude, "[Edit]") {
			lacks(t, name, args, "Edit(/"+wt)
		}
		contains(t, name, p.prompt("design"), c.note...)
		lacks(t, name, p.prompt("design"), append(c.not, "mkdir in your scratch folder and")...)
	}
}

func TestScratchFolderIsKeptWhileTheStepMayGoOn(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	const note = inScratch + `echo x >> "$S/notes"; `
	runs := 0
	kept := func(what string) {
		t.Helper()
		runs++
		want(t, what, p.read(p.scratch("design")+"/notes"), strings.Repeat("x\n", runs))
	}
	p.agent("design", note+`RESULT='`+reported+`'`)
	p.step("failed", id, "design")
	kept("after a failure")
	p.agent("design", note+`DENY_READ="`+p.folder("ext")+`/a"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	kept("while the user decides")
	p.step("awaiting_approval", id, "design", "--feedback", "go on without it")
	contains(t, "continued", p.args("02-claude-design"), "--resume")
	contains(t, "continued", p.prompt("design"), "Ending your turn ends the step")
	kept("after a refusal")

	run := func(stop func()) {
		t.Helper()
		p.agent("design", note+`touch "$FAKE/started"; sleep 60`)
		cmd := p.cmd("step", "run", id, "design", "--model", "other")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the agent", func() bool { return isThere(p.fake + "/started") })
		if stop == nil {
			_ = cmd.Process.Kill()
		} else {
			stop()
		}
		_ = cmd.Wait()
		if err := os.Remove(p.fake + "/started"); err != nil {
			t.Fatal(err)
		}
	}
	run(func() { p.ok("step", "cancel", id, "design") })
	kept("after cancelling the step")
	run(func() { p.ok("cancel", id) })
	p.ok("resume", id)
	kept("after cancelling the execution")
	run(nil)
	p.ok("resume", id)
	kept("after Haro was killed")

	p.agent("design", note+design)
	p.step("awaiting_close", id, "design")
	kept("before closing")
	p.ok("step", "reopen", id, "design", "--feedback", "more")
	p.step("awaiting_close", id, "design")
	kept("reopened without closing")
	p.ok("step", "complete", id, "design")
	if isThere(p.scratch("design")) || isThere(p.scratch("design")+".haro") {
		t.Fatal("kept after closing")
	}
	p.ok("step", "reopen", id, "design", "--feedback", "again")
	p.step("awaiting_close", id, "design")
	runs = 0
	kept("a closed step starts with an empty one")

	p.agent("design", note+`RESULT='`+reported+`'`)
	p.step("failed", id, "design")
	p.ok("step", "skip", id, "design", "--reason", "not needed")
	if isThere(p.scratch("design")) {
		t.Fatal("kept after skipping")
	}
}

func TestOldScratchFoldersAreDeleted(t *testing.T) {
	t.Parallel()
	p, q := newFlow(t), newFlow(t)
	q.env = append(q.env, "XDG_STATE_HOME="+filepath.Dir(p.dir)+"/data")
	folder := func(p *proj, days int) string {
		t.Helper()
		p.agent("design", inScratch+`echo x > "$S/x"; `+design)
		id, _, _ := p.start()
		p.step("awaiting_close", id, "design")
		s := p.scratch("design")
		p.age(s, days)
		return s
	}
	another := folder(q, 40)
	old, recent, foreign := folder(p, 31), folder(p, 29), folder(p, 0)
	foreign = filepath.Dir(foreign) + "/mine"
	p.write(foreign+"/x", "x")
	past := time.Now().AddDate(-1, 0, 0)
	if err := os.Chtimes(foreign, past, past); err != nil {
		t.Fatal(err)
	}

	id, _, _ := p.start()
	began := time.Now()
	p.step("awaiting_close", id, "design")
	if isThere(old) || isThere(filepath.Dir(old)) {
		t.Fatal("an old folder was kept")
	}
	for what, s := range map[string]string{"recent": recent, "of another project": another, "that Haro did not create": foreign} {
		if !isThere(s + "/x") {
			t.Fatalf("a folder %s was deleted", what)
		}
	}
	// Nothing sweeps a folder that an agent may be using.
	s := p.scratch("design")
	if info, err := os.Stat(s + ".haro"); err != nil || info.ModTime().Before(began.Add(time.Hour)) {
		t.Fatalf("its date must include the time limit of the step: %v, %v", info, err)
	}
	p.age(s, 31)
	p.step("awaiting_close", id, "design")
	if !isThere(s + "/x") {
		t.Fatal("the folder of the step that continues was deleted")
	}
}

func TestOnlyScratchFoldersAreDeleted(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	mine := p.folder("mine")
	p.write(mine+"/precious", "x")
	id, wt, _ := p.start()
	p.agent("design", inScratch+`ln -s "`+mine+`" "$S/link"; rmdir "$S/none" 2>/dev/null; `+design)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	want(t, "through a link inside", p.read(mine+"/precious"), "x")

	replace := inScratch + `rm -rf "$S"; ln -s "` + mine + `" "$S"; echo feature > feature.txt`
	p.agent("implement", replace)
	p.step("awaiting_close", id, "implement")
	s := p.scratch("implement")
	p.agent("implement", inScratch+`[ ! -L "$S" ] || exit 9; `+replace)
	p.step("awaiting_close", id, "implement") // the next attempt has a folder again
	want(t, "warnings", get(p.ok("step", "complete", id, "implement"), "execution.warnings"), "")
	want(t, "through a link in its place", p.read(mine+"/precious"), "x")
	if isThere(s) {
		t.Fatal("the link was kept")
	}

	// A link that leads to other folders of Haro.
	p.step("completed", id, "check")
	p.agent("verify", `mkdir verify; echo x > verify/work; echo x > verify.haro; echo V > .haro/artifacts/verification.md`)
	p.step("awaiting_close", id, "verify")
	project := filepath.Dir(filepath.Dir(p.scratch("verify")))
	if err := os.Rename(project, project+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(wt), project); err != nil {
		t.Fatal(err)
	}
	second, wt2, _ := p.start()
	p.fails("scratch_failed", "step", "run", second, "design")
	want(t, "no attempt was recorded", p.status(second, "design"), "pending")
	p.write(wt2+"/design/work", "x")
	p.write(wt2+"/design.haro", "")
	p.age(wt2+"/design", 40)
	contains(t, "warning", get(p.ok("step", "skip", second, "design", "--reason", "x"), "warnings"), "scratch folder of design")
	if !isThere(wt2 + "/design/work") {
		t.Fatal("work of an execution was deleted")
	}
	p.git("worktree", "lock", wt) // keeps it, to look at it
	contains(t, "warning", get(p.ok("step", "complete", id, "verify"), "execution.warnings"), "scratch folder of verify")
	want(t, "closed", p.status(id, "verify"), "completed")
	want(t, "work", p.read(wt+"/verify/work"), "x\n")

	// The next command retries it.
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(project+"-moved", project); err != nil {
		t.Fatal(err)
	}
	p.git("worktree", "unlock", wt)
	want(t, "warnings", get(p.ok("resume", id), "warnings"), "")
	if isThere(p.scratch("verify")) {
		t.Fatal("the cleanup was not retried")
	}
}

func TestAFolderInTheWayIsNotUsed(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	s := p.scratch("design")
	p.ok("step", "complete", id, "design")
	p.write(s+"/precious", "x")
	p.ok("step", "reopen", id, "design", "--feedback", "again")
	contains(t, "message", get(p.fails("scratch_failed", "step", "run", id, "design"), "error.message"), s)
	p.ok("status", id)
	want(t, "kept", p.read(s+"/precious"), "x")
}

func TestReadOnlyScratchFoldersAreDeleted(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.agent("design", inScratch+`mkdir -p "$S/mod/a" "$S/closed/b"; echo x > "$S/mod/a/f"; chmod -R a-w "$S/mod"; chmod 0 "$S/closed"; `+design)
	p.step("awaiting_close", id, "design")
	want(t, "warnings", get(p.ok("step", "complete", id, "design"), "execution.warnings"), "")
	if isThere(p.scratch("design")) {
		t.Fatal("a read-only folder was kept")
	}
}

func TestDenialInTheScratchFolder(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	for _, script := range []string{`DENY_NOTEBOOK="$S/.git/config"` + needsAccess, `DENY_READ="$S/a"; RESULT=none`} {
		p.agent("design", inScratch+script)
		v := p.step("failed", id, "design")
		want(t, "reason", get(v, "reason"), "permission_denied")
		contains(t, "message", get(v, "attempts.0.message"), "in its scratch folder, but claude")
		want(t, "nothing to approve", get(v, "attempts.0.access_requested"), "")
	}
	p.agent("design", design)
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", inScratch+`DENY_FILE="$S/a.txt"; RESULT=none`)
	want(t, "opencode", get(p.step("failed", id, "implement"), "reason"), "permission_denied")
}

// The data folder is usually inside the user's home, which can be a repository.
func TestSampleProjectsInTheScratchFolder(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.git("init", "-q", filepath.Dir(p.dir))
	p.env = append(p.env, "HARO="+haroBin, "GIT_CEILING_DIRECTORIES=/nowhere")
	p.agent("design", inScratch+`(
cd "$S"; echo "$GIT_CEILING_DIRECTORIES" > "$FAKE/ceiling"; git rev-parse --show-toplevel > "$FAKE/above"
git init -q sample; cd sample; "$HARO" init > /dev/null; "$HARO" status > "$FAKE/inner"
[ -d .haro/state ] && git rev-parse --show-toplevel > "$FAKE/sample"
) 2>/dev/null; git rev-parse --show-toplevel > "$FAKE/worktree"; `+design)
	id, wt, _ := p.start()
	p.step("awaiting_close", id, "design")
	s := p.scratch("design")
	want(t, "existing value", p.read(p.fake+"/ceiling"), "/nowhere:"+filepath.Dir(s)+"\n")
	want(t, "git finds no repository above", p.read(p.fake+"/above"), "")
	want(t, "sample", p.read(p.fake+"/sample"), s+"/sample\n")
	lacks(t, "haro uses the sample project", p.read(p.fake+"/inner"), id)
	want(t, "the worktree is not affected", p.read(p.fake+"/worktree"), wt+"\n")
}

// OpenCode settings that Haro cannot read stay as they are.
func TestNoScratchFolderWhenItCannotBeAllowed(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	const config = `{"share":"disabled"} // comment`
	p.env = append(p.env, "OPENCODE_CONFIG_CONTENT="+config)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design", "--harness", "opencode")
	want(t, "configuration", p.read(p.fake+"/config-design"), config)
	lacks(t, "prompt", p.prompt("design"), "sample projects", "scratch/")
	p.ok("step", "complete", id, "design")
}

// Executions of an earlier version have their worktree in the checkout.
func TestScratchFolderOfAnEarlierExecution(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.git("worktree", "move", wt, p.run(id)+"/worktree")
	if err := os.Remove(p.run(id) + "/worktree.path"); err != nil {
		t.Fatal(err)
	}
	p.step("awaiting_close", id, "design")
	s := p.scratch("design")
	want(t, "place", s, filepath.Dir(p.dir)+"/data/haro/scratch/"+filepath.Base(filepath.Dir(wt))+"/"+id+"/design")
	p.ok("step", "complete", id, "design")
	if isThere(s) {
		t.Fatal("kept after closing")
	}
}
