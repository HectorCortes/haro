//go:build !windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One run of the fake: 1200 input, 800 cached and 200 output tokens.
const lunaRunCost = (1200*0.20 + 800*0.02 + 200*1.20) / 1_000_000

const lunaRunTokens = "map[cache_read:800 cache_write:0 input:1200 output:200]"

const codexFlow = `version: 1
description: Codex flow
steps:
  - {id: design, type: agent, agents: [{harness: codex, model: gpt-5.6-luna, effort: low}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: codex, model: gpt-5.6-luna}], instructions: steps/implement.md, requires: [design.md]}
  - {id: check, type: command, depends_on: [implement], run: "test -f feature.txt"}
  - {id: verify, type: agent, depends_on: [check], agents: [{harness: codex, model: gpt-5.6-luna}], instructions: steps/verify.md, requires: [design.md], produces: [verification.md]}
`

const codexSingle = `version: 1
steps:
  - {id: implement, type: agent, agents: [{harness: codex, model: gpt-5.6-luna}], instructions: steps/implement.md}
`

// does makes the fake agent try these actions.
func does(actions ...string) string {
	return "CODEX_DO='" + strings.ReplaceAll(strings.Join(actions, "\n"), "'", `'\''`) + "'"
}

func newCodex(t *testing.T, config string) *proj {
	t.Helper()
	p := newProject(t, codexSingle)
	if config != "" {
		p.write(".haro/config.yaml", config)
	}
	return p
}

// ran reports the commands that the fake ran, one per line.
func ran(p *proj) string {
	data, _ := os.ReadFile(p.fake + "/codex-ran")
	return string(data)
}

func TestFullFlowWithCodex(t *testing.T) {
	t.Parallel()
	p := newProject(t, codexFlow)
	p.agent("design", design)
	p.agent("implement", does("patch feature.txt"))
	p.agent("verify", `echo V > .haro/artifacts/verification.md`)
	id, wt, branch := p.start("--task", "Add the feature")
	p.step("awaiting_close", id, "design")
	args := "\n" + p.args("00-codex-design")
	contains(t, "arguments", args, "\nexec\n--json\n-m\ngpt-5.6-luna\n-c\nmodel_reasoning_effort=\"low\"\n",
		"sandbox_mode=\"workspace-write\"", "approval_policy=\"on-request\"", "writable_roots=[\""+p.scratch("design")+"\"]",
		"hooks.PreToolUse=", "hooks.PermissionRequest=", "hooks.state=", "onFailure=\"block\"")
	lacks(t, "arguments", args, "dangerously", "danger-full-access", "\nresume\n", "INSTRUCTIONS")
	if !strings.HasSuffix(args, "\n-\n") {
		t.Fatalf("the prompt is not read from standard input: %s", args)
	}
	contains(t, "prompt", p.prompt("design"), "INSTRUCTIONS-design", "Add the feature", wt, "apply_patch", "sed -n", "leave the sandbox")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	p.ok("step", "complete", id, "implement")
	p.step("completed", id, "check")
	p.step("awaiting_close", id, "verify")
	want(t, "status", get(p.ok("step", "complete", id, "verify"), "execution.status"), "completed")
	want(t, "git", p.git("diff", "--name-only", "main", branch), "feature.txt")
	r := p.ok("report", id)
	want(t, "model", get(r, "steps.1.history.0.models_used"), "[gpt-5.6-luna]")
	want(t, "session", get(r, "steps.0.history.0.session_id"), "th-1")
	want(t, "output", get(p.ok("step", "output", id, "design"), "attempts.0.output"), "done")
	wantCost(t, r, "estimated_cost_usd", 3*lunaRunCost)
	u := p.ok("usage", id)
	want(t, "tokens", get(u, "steps.0.tokens"), lunaRunTokens)
	want(t, "complete", get(u, "steps.0.incomplete"), "")
}

func TestCodexWithClaudeAndInit(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: codex, model: gpt-5.6-luna}], instructions: steps/design.md, produces: [design.md]}
  - {id: implement, type: agent, depends_on: [design], agents: [{harness: claude}], instructions: steps/implement.md, requires: [design.md]}
`)
	config := p.read(p.dir + "/.haro/config.yaml")
	contains(t, "config", config, "codex:", "allow: [apply_patch]", "cache_write")
	p.agent("design", design)
	p.agent("implement", `echo feature > feature.txt`)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement")
	want(t, "calls", p.calls(), "codex-design claude-implement")
	wantCost(t, p.ok("usage", id), "total.cost_usd", 0.5+lunaRunCost)

	q := newProject(t, "")
	workflow := q.read(q.dir + "/.haro/workflows/feature/workflow.yaml")
	contains(t, "commented alternative", workflow, "# - harness: codex")
	lacks(t, "not selected by default", dump(q.ok("workflows", "describe", "feature")), `"harness": "codex"`)
}

func TestCodexCommandApproval(t *testing.T) {
	t.Parallel()
	for name, sandbox := range map[string]string{"with a sandbox": "", "without a sandbox": "CODEX_SANDBOX=broken\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newCodex(t, "")
			id, wt, _ := p.start()
			p.agent("implement", sandbox+does("run touch pushed.txt")+needsAccess)
			v := p.step("awaiting_approval", id, "implement")
			want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:run command:touch pushed.txt]]")
			want(t, "denied", get(v, "attempts.0.denied_permissions"), "[Bash(touch pushed.txt)]")
			if isThere(wt+"/pushed.txt") || ran(p) != "" {
				t.Fatal("the command ran before the approval")
			}
			p.ok("step", "allow", id, "implement")
			p.agent("implement", sandbox+does("run touch pushed.txt"))
			p.step("awaiting_close", id, "implement")
			if !isThere(wt + "/pushed.txt") {
				t.Fatal("the approved command did not run")
			}
			contains(t, "continued", "\n"+p.args("01-codex-implement"), "\nexec\nresume\n--json\n", "\nth-1\n-\n")
			contains(t, "prompt", p.prompt("implement"), "```\ntouch pushed.txt\n```")
			u := p.ok("usage", id)
			// The second run reports the whole session: 4000 input tokens.
			want(t, "tokens", get(u, "steps.0.tokens"), "map[cache_read:1600 cache_write:0 input:2400 output:400]")
			wantCost(t, u, "steps.0.cost_usd", 2*lunaRunCost)
		})
	}
}

func TestCodexFolderApprovals(t *testing.T) {
	t.Parallel()
	p := newCodex(t, "")
	ext := p.folder("ext")
	p.write(ext+"/note.txt", "hello\n")
	id, _, _ := p.start()
	read := does("run cat " + ext + "/note.txt")
	p.agent("implement", read+needsAccess)
	v := p.step("awaiting_approval", id, "implement")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:read path:"+ext+"]]")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", read)
	p.step("awaiting_close", id, "implement")
	contains(t, "ran", ran(p), "cat "+ext+"/note.txt")
	// Reading is not writing.
	lacks(t, "roots", p.args("01-codex-implement"), `"`+ext+`"`)

	p2 := newCodex(t, "")
	ext2 := p2.folder("ext2")
	id2, _, _ := p2.start()
	write := does("patch " + ext2 + "/a.txt")
	// Although the agent finished, its work is outside.
	p2.agent("implement", write)
	v = p2.step("awaiting_approval", id2, "implement")
	want(t, "request write", get(v, "attempts.0.access_requested"), "[map[access:write path:"+ext2+"]]")
	// Without an approval the step goes on only as the user says.
	p2.agent("implement", `true`)
	p2.step("awaiting_close", id2, "implement", "--feedback", "do it without that file")
	if isThere(ext2 + "/a.txt") {
		t.Fatal("a refused patch wrote")
	}

	p3 := newCodex(t, "")
	ext3 := p3.folder("ext3")
	id3, _, _ := p3.start()
	p3.agent("implement", does("patch "+ext3+"/a.txt")+needsAccess)
	p3.step("awaiting_approval", id3, "implement")
	p3.ok("step", "allow", id3, "implement")
	p3.agent("implement", does("patch "+ext3+"/a.txt"))
	p3.step("awaiting_close", id3, "implement")
	if !isThere(ext3 + "/a.txt") {
		t.Fatal("the approved folder was not written")
	}
	contains(t, "roots", p3.args("01-codex-implement"), `"`+ext3+`"`)
}

func TestCodexScratchAndDeclaredFolder(t *testing.T) {
	t.Parallel()
	temp, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir())) // a link in macOS
	if err != nil {
		t.Fatal(err)
	}
	docs := filepath.Join(temp, "docs")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	p := newProject(t, strings.Replace(codexSingle, "implement.md}", "implement.md, folders: [{path: "+docs+", access: write}]}", 1))
	p.agent("implement", inScratch+`CODEX_DO="patch $S/a.txt
patch `+docs+`/b.txt
run cat $S/a.txt
run ls `+docs+`"`)
	id, _, _ := p.start()
	v := p.step("awaiting_close", id, "implement")
	want(t, "nothing denied", get(v, "attempts.0.denied_permissions"), "")
	s := p.scratch("implement")
	if !isThere(s+"/a.txt") || !isThere(docs+"/b.txt") {
		t.Fatal("the files are missing")
	}
	contains(t, "roots", p.args("00-codex-implement"), "writable_roots=[\""+docs+"\",\""+s+"\"]")
}

func TestCodexCommandsAllowAndForbid(t *testing.T) {
	t.Parallel()
	p := newCodex(t, "version: 1\ncommands: {allow: all, forbid: ['touch forbidden*']}\n")
	id, wt, _ := p.start()
	p.agent("implement", does("run touch any.txt", "outside touch outside.txt", "run touch forbidden.txt")+needsAccess)
	v := p.step("awaiting_approval", id, "implement")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:run command:touch forbidden.txt]]")
	if !isThere(wt+"/any.txt") || !isThere(wt+"/outside.txt") || isThere(wt+"/forbidden.txt") {
		t.Fatalf("wrong commands ran: %s", ran(p))
	}
	p.ok("step", "allow", id, "implement")
	p.agent("implement", does("run touch forbidden.txt && touch more.txt"))
	p.step("awaiting_close", id, "implement")
	if !isThere(wt+"/forbidden.txt") || !isThere(wt+"/more.txt") {
		t.Fatal("the approved command did not run in a longer line")
	}

	// A project without a section for Codex: a command could write the same file.
	e := newCodex(t, "version: 1\ncommands: {allow: all}\n")
	id, wt, _ = e.start()
	e.agent("implement", does("patch a.txt"))
	want(t, "denied", get(e.step("awaiting_close", id, "implement"), "attempts.0.denied_permissions"), "")
	if !isThere(wt + "/a.txt") {
		t.Fatal("the patch did not apply")
	}

	// A shell alone runs no hook on what is typed in it.
	q := newCodex(t, "version: 1\ncommands: {allow: all}\n")
	id, _, _ = q.start()
	q.agent("implement", does("run bash")+needsAccess)
	q.step("awaiting_approval", id, "implement")
	want(t, "ran", ran(q), "")

	// A pattern covers each command of a line, not the line.
	r := newCodex(t, "version: 1\nharnesses:\n  codex:\n    allow: ['Bash(touch *)']\n")
	id, _, _ = r.start()
	r.agent("implement", does("run touch a && git push")+needsAccess)
	r.step("awaiting_approval", id, "implement")
	want(t, "ran", ran(r), "")
}

func TestCodexGitModes(t *testing.T) {
	t.Parallel()
	p := newCodex(t, "")
	for name, c := range map[string]struct{ config, command, status string }{
		"read log":    {"read", "git log", "awaiting_close"},
		"read rev":    {"read", "git rev-parse --show-toplevel", "awaiting_close"},
		"read branch": {"read", "git branch --show-current", "awaiting_close"},
		"read status": {"read", "git status --short", "awaiting_close"},
		"read push":   {"read", "git push origin main", "awaiting_approval"},
		"read C":      {"read", "git -C . log", "awaiting_close"},
		"read output": {"read", "git log --output=x", "awaiting_approval"},
		"list show":   {"[show]", "git show HEAD", "awaiting_close"},
		"list log":    {"[show]", "git log", "awaiting_approval"},
		"list commit": {"[commit]", "git commit --allow-empty -m x", "awaiting_close"},
		"none":        {"none", "git log", "awaiting_approval"},
		"all push":    {"all", "git push origin main", "awaiting_close"},
	} {
		p.write(".haro/config.yaml", "version: 1\nharnesses:\n  codex:\n    git: "+c.config+"\n")
		script := does("run " + c.command)
		if c.status == "awaiting_approval" {
			script += needsAccess
		}
		p.agent("implement", script)
		id, _, _ := p.start()
		v := p.ok("step", "run", id, "implement")
		if get(v, "status") != c.status {
			t.Errorf("%s: want %s, got %s", name, c.status, dump(v))
		}
		p.ok("cancel", id)
	}
}

func TestCodexScratchGitAndMissingDirectory(t *testing.T) {
	t.Parallel()
	p := newCodex(t, "version: 1\ncommands: {allow: all}\n")
	id, _, branch := p.start()
	head := p.git("rev-parse", branch)
	p.step("awaiting_close", id, "implement")
	scratch := p.scratch("implement")
	repo := scratch + "/repo"
	p.agent("implement", does(
		"run mkdir -p "+repo+"; cd "+repo+"; git init; git -c user.name=Test -c user.email=test@example.org commit --allow-empty -m scratch",
		"patch "+scratch+"/new/sample",
	))
	p.step("awaiting_close", id, "implement")
	contains(t, "Git ran inside scratch", p.git("-C", repo, "log", "-1", "--format=%s"), "scratch")
	want(t, "the execution branch stayed put", p.git("rev-parse", branch), head)
	want(t, "a new scratch folder needs no approval", p.read(scratch+"/new/sample"), "x\n")
	contains(t, "prompt", p.prompt("implement"), "repository inside scratch")

	p = newCodex(t, "")
	id, _, _ = p.start()
	dir := p.folder("ext") + "/missing"
	p.agent("implement", does("run cd "+dir+" && ls")+needsAccess)
	v := p.step("failed", id, "implement")
	want(t, "reason", get(v, "reason"), "folder_missing")
	p.agent("implement", does("patch "+dir+"/file")+needsAccess)
	v = p.step("awaiting_approval", id, "implement")
	want(t, "write request", get(v, "attempts.0.access_requested.0.path"), dir)
	contains(t, "write message", get(v, "attempts.0.message"), "would be created")
	contains(t, "resumed prompt", p.prompt("implement"), "You asked to read", dir)
}

// Without the hooks trusted nothing runs, and the next agent is tried.
func TestCodexNotTrusted(t *testing.T) {
	t.Parallel()
	for mode, message := range map[string]string{
		"old": "0.180.0 or later", "fail": "app-server cannot start", "missing": "1 of the 2 hooks",
		"disabled": "as they were given", "gone": "did not answer",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, strings.Replace(codexSingle, "}]", "}, {harness: claude}]", 1))
			script := filepath.Join(p.bins, "codex")
			if mode == "gone" {
				p.write(script, "#!/bin/sh\nfor a; do [ \"$a\" = app-server ] && exit 0; done\nexit 3\n")
			}
			p.write(p.fake+"/codex-app-server", mode)
			if mode == "old" {
				p.env = append(p.env, "DOCTOR_CODEX_VERSION=0.173.0")
			}
			p.agent("implement", does("run touch ran.txt"))
			id, _, _ := p.start()
			v := p.step("awaiting_close", id, "implement")
			want(t, "reason", get(v, "attempts.0.reason"), "agent_failed")
			contains(t, "message", get(v, "attempts.0.message"), "codex was not started", message)
			want(t, "next agent", get(v, "attempts.1.harness"), "claude")
			if mode == "old" {
				h := getStepHistory(p.ok("report", id), "implement")
				want(t, "old Codex version", get(h[0], "cli_version"), "0.173.0")
				want(t, "fallback version", get(h[1], "cli_version"), "2.1.358")
			}
			want(t, "calls", p.calls(), "claude-implement")
			want(t, "ran", ran(p), "")
		})
	}
	t.Run("silent until the time limit", func(t *testing.T) {
		t.Parallel()
		p := newProject(t, strings.Replace(codexSingle, "implement.md}", "implement.md, timeout_seconds: 2}", 1))
		p.write(p.fake+"/codex-app-server", "silent")
		id, _, _ := p.start()
		v := p.step("failed", id, "implement")
		want(t, "reason", get(v, "reason"), "timeout")
		want(t, "calls", p.calls(), "")
	})
}

// A hook that Codex skips or ignores is found when something runs without it.
func TestCodexHooksThatDoNotWork(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ script, mode, action string }{
		"skipped command": {"", "wronghash", "run touch ran.txt"},
		"skipped patch":   {"", "wronghash", "patch a.txt"},
		// Codex's own reviewer would approve it.
		"skipped request": {"", "wronghash", "outside touch ran.txt"},
		"ignored failure": {"CODEX_HOOK=ignored\n", "", "run touch ran.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newCodex(t, "")
			p.write(p.fake+"/codex-app-server", c.mode)
			p.agent("implement", c.script+"CODEX_SLEEP=30\n"+does(c.action))
			id, wt, _ := p.start()
			began := time.Now()
			v := p.step("failed", id, "implement")
			want(t, "reason", get(v, "reason"), "agent_failed")
			contains(t, "message", get(v, "attempts.0.message"), "did not let pass")
			if time.Since(began) > 20*time.Second {
				t.Fatal("codex was not stopped")
			}
			if strings.HasPrefix(c.action, "outside") && isThere(wt+"/ran.txt") {
				t.Fatal("a command left the sandbox without an answer from Haro")
			}
		})
	}
	t.Run("a failure blocks", func(t *testing.T) {
		t.Parallel()
		p := newCodex(t, "")
		p.agent("implement", "CODEX_HOOK=broken\n"+does("run touch ran.txt", "patch a.txt"))
		id, wt, _ := p.start()
		v := p.step("awaiting_close", id, "implement")
		contains(t, "recorded", get(v, "attempts.0.denied_permissions"), "hook(PreToolUse hook failed")
		if isThere(wt+"/ran.txt") || isThere(wt+"/a.txt") {
			t.Fatal("a tool ran although its hook failed")
		}
	})
	t.Run("a request without an answer", func(t *testing.T) {
		t.Parallel()
		p := newCodex(t, "version: 1\ncommands: {allow: all}\n")
		p.write(p.fake+"/codex-app-server", "wrongrequest")
		p.agent("implement", does("outside touch ran.txt"))
		id, wt, _ := p.start()
		v := p.step("awaiting_close", id, "implement")
		want(t, "recorded", get(v, "attempts.0.denied_permissions"), "[hook(approval request failed)]")
		if isThere(wt + "/ran.txt") {
			t.Fatal("a command left the sandbox without an answer from Haro")
		}
	})
	t.Run("a shell patch is one edit", func(t *testing.T) {
		t.Parallel()
		p := newCodex(t, "version: 1\ncommands: {allow: all}\nharnesses:\n  codex:\n    allow: [apply_patch]\n")
		p.agent("implement", does("shellpatch a.txt", "userhook not today", "mcp memory save"))
		id, wt, _ := p.start()
		v := p.step("awaiting_close", id, "implement")
		want(t, "denied", get(v, "attempts.0.denied_permissions"), "[hook(not today) mcp__memory__save]")
		if !isThere(wt + "/a.txt") {
			t.Fatal("the patch did not apply")
		}
	})
}

func TestCodexUsage(t *testing.T) {
	t.Parallel()
	// Three attempts of one session, each reporting the whole of it.
	p := newCodex(t, "")
	id, _, _ := p.start()
	p.agent("implement", does("run touch one")+needsAccess)
	p.step("awaiting_approval", id, "implement")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", does("run touch one", "run touch two")+needsAccess)
	p.step("awaiting_approval", id, "implement")
	p.ok("step", "allow", id, "implement")
	// Haro is killed after Codex said what it used.
	p.agent("implement", "CODEX_LINGER=30\n"+does("run touch two"))
	cmd := p.cmd("step", "run", id, "implement")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	log := p.run(id) + "/attempts/implement/3/stdout.log"
	waitFor(t, "the end of the turn", func() bool {
		data, _ := os.ReadFile(log)
		return strings.Contains(string(data), "turn.completed")
	})
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	u := p.ok("usage", id)
	want(t, "tokens", get(u, "steps.0.tokens"), "map[cache_read:2400 cache_write:0 input:3600 output:600]")
	wantCost(t, u, "steps.0.cost_usd", 3*lunaRunCost)

	// A cancelled attempt is unknown, never 0.
	q := newCodex(t, "")
	q.agent("implement", "CODEX_SLEEP=30")
	id, _, _ = q.start()
	q.ok("step", "run", id, "implement", "--detach")
	waitFor(t, "agent start", func() bool {
		data, _ := os.ReadFile(q.run(id) + "/attempts/implement/1/stdout.log")
		return strings.Contains(string(data), "turn.started")
	})
	q.ok("step", "cancel", id, "implement")
	want(t, "reason", get(q.ok("step", "output", id, "implement"), "attempts.0.reason"), "cancelled")
	u = q.ok("usage", id)
	want(t, "unknown", get(u, "steps.0.tokens")+get(u, "steps.0.cost_usd"), "")
	contains(t, "incomplete", get(u, "steps.0.incomplete"), "cost:1", "tokens:1")

	// So is one that reaches its time limit, and a subagent makes it a minimum.
	r := newProject(t, strings.Replace(codexSingle, "implement.md}", "implement.md, timeout_seconds: 1}", 1))
	r.agent("implement", "CODEX_SLEEP=30")
	id, _, _ = r.start()
	want(t, "reason", get(r.step("failed", id, "implement"), "reason"), "timeout")
	want(t, "unknown", get(r.ok("usage", id), "steps.0.tokens"), "")
	s := newCodex(t, "")
	s.agent("implement", does("spawn"))
	id, _, _ = s.start()
	s.step("awaiting_close", id, "implement")
	contains(t, "subagent", get(s.ok("usage", id), "steps.0.incomplete"), "cost:1", "tokens:1")
}

func TestCodexFailures(t *testing.T) {
	t.Parallel()
	const quota = "You’ve hit your usage limit. Try again later."
	p := newProject(t, strings.Replace(codexSingle, "}]", "}, {harness: claude}]", 1))
	p.agent("implement", `[ "$0" != "${0%codex}" ] && FAIL="`+quota+`"`)
	id, _, _ := p.start()
	v := p.step("awaiting_close", id, "implement")
	want(t, "reason", get(v, "attempts.0.reason")+": "+get(v, "attempts.0.message"), "agent_failed: "+quota)
	want(t, "next", get(v, "attempts.1.harness"), "claude")
}

func TestCodexLongRequestsAndPrices(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		model, usage, config string
		cost                 float64
		partial              bool
	}{
		"at the limit":     {"gpt-5.6-luna", "272000 0 0 10", "", (272000*0.20 + 10*1.20) / 1e6, false},
		"over it":          {"gpt-5.6-luna", "272001 0 0 10", "", (272001*0.20 + 10*1.20) / 1e6, true},
		"no long price":    {"gpt-5.4-mini", "300000 0 0 10", "", (300000*0.75 + 10*4.50) / 1e6, false},
		"cache write":      {"gpt-5.6-luna", "100 10 40 10", "", (50*0.20 + 10*0.02 + 40*0.25 + 10*1.20) / 1e6, false},
		"write as input":   {"gpt-5.5", "100 10 40 10", "", (50*5.0 + 10*0.50 + 40*5.0 + 10*30.0) / 1e6, false},
		"override":         {"gpt-5.6-luna", "272001 0 0 0", "prices:\n  gpt-5.6-luna: {input: 1, output: 1, cache_read: 1, cache_write: 2}\n", 272001 / 1e6, true},
		"an unknown model": {"gpt-9", "100 0 0 10", "", 0, false},
		"an added model":   {"gpt-9", "100 0 40 10", "prices:\n  gpt-9: {input: 1, output: 1, cache_read: 1, cache_write: 2}\n", (60 + 40*2 + 10) / 1e6, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newProject(t, strings.Replace(codexSingle, "gpt-5.6-luna", c.model, 1))
			if c.config != "" {
				p.write(".haro/config.yaml", "version: 1\n"+c.config)
			}
			p.agent("implement", `CODEX_USAGE="`+c.usage+`"`)
			id, _, _ := p.start()
			p.step("awaiting_close", id, "implement")
			u := p.ok("usage", id)
			if c.cost == 0 {
				want(t, "unknown cost", get(u, "steps.0.cost_usd"), "")
				contains(t, "incomplete", get(u, "steps.0.incomplete"), "cost:1")
				return
			}
			wantCost(t, u, "steps.0.cost_usd", c.cost)
			incomplete := ""
			if c.partial {
				incomplete = "map[cost:1]"
			}
			want(t, "incomplete", get(u, "steps.0.incomplete"), incomplete)
		})
	}
}

func TestCodexReviewsAtTheSameTime(t *testing.T) {
	t.Parallel()
	p, _ := newParallel(t, `version: 1
steps:
  - {id: a, type: agent, read_only: true, agents: [{harness: codex}], instructions: steps/review.md, produces: [a.md]}
  - {id: b, type: agent, read_only: true, agents: [{harness: codex}], instructions: steps/review.md, produces: [b.md]}
`, "")
	for s, other := range map[string]string{"a": "b", "b": "a"} {
		p.agent(s, `touch "$SYNC/`+s+`"
i=0; while [ ! -f "$SYNC/`+other+`" ] && [ $i -lt 200 ]; do i=$((i+1)); sleep 0.05; done
test -f "$SYNC/`+other+`" || exit 3
echo `+s+` > .haro/artifacts/`+s+`.md
`+does("patch only-in-the-copy.txt"))
	}
	id, wt, _ := p.start()
	p.begin(id, "a")
	p.begin(id, "b")
	for _, s := range []string{"a", "b"} {
		p.ok("step", "wait", id, s, "--timeout", "30")
		want(t, s, p.status(id, s), "awaiting_close")
		p.ok("step", "complete", id, s)
	}
	if isThere(wt + "/only-in-the-copy.txt") {
		t.Fatal("a read-only step changed the execution's worktree")
	}
}

func TestCodexInComparisons(t *testing.T) {
	t.Parallel()
	p := newCompareProject(t, implementOnlyFlow)
	id, _ := runOriginal(t, p, "implement")
	cmp := compareWithJudge(t, p, id, "implement", "codex gpt-5.6-luna", "codex gpt-5.5 low", "claude m1")
	p.agent("implement@a", does("patch feature.txt")+`
[ "$0" = "${0%codex}" ] && echo feature > feature.txt`)
	p.agent("implement@b", does("patch feature.txt")+`
[ "$0" = "${0%codex}" ] && echo feature > feature.txt`)
	completeTwoCandidates(t, p, cmp, "implement")
	for _, judge := range []string{"judge@1", "judge@2"} {
		p.agent(judge, verdictTwoScript("", `["a"]`, `["a"]`))
		p.step("awaiting_close", cmp, judge)
		p.ok("step", "complete", cmp, judge)
	}
	r := p.ok("report", cmp)
	want(t, "outcome", get(r, "comparison.opinion.outcome"), "agreement")
	contains(t, "tools", dump(r["comparison"]), `"harness": "codex"`, `"status": "none"`)
}
