//go:build !windows

package e2e

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

var hookLine = regexp.MustCompile(`hook claude ([\w-]+)`)

// decision asks the hook that the CLI received about a command.
func (p *proj) decision(call, dir, command string) string {
	p.t.Helper()
	m := hookLine.FindStringSubmatch(p.args(call))
	if m == nil {
		p.t.Fatal("no hook in " + call)
	}
	cmd := exec.Command(haroBin, "hook", "claude", m[1])
	cmd.Dir, cmd.Env = dir, p.env
	cmd.Stdin = strings.NewReader(dump(obj{"cwd": dir, "tool_name": "Bash", "tool_input": obj{"command": command}}))
	out, err := cmd.Output()
	if err != nil {
		p.t.Fatal(err)
	}
	return string(out)
}

func TestApprovalOfACommand(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", `DENY="npm test -- *"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	want(t, "request", get(v, "attempts.0.access_requested"), "[map[access:run command:npm test -- *]]")
	contains(t, "next", get(v, "execution.next"), "haro step allow "+id+" design")
	contains(t, "message", get(v, "attempts.0.message"), "run `npm test -- *`")
	want(t, "before", p.decision("00-claude-design", wt, "npm test -- *"), "")
	contains(t, "prompt", p.prompt("design"), "If a command is denied")

	p.fails("invalid_argument", "step", "allow", id, "design", "--command", "npm test")
	p.ok("step", "allow", id, "design")
	p.agent("design", design)
	p.step("awaiting_close", id, "design")
	contains(t, "continued", p.args("01-claude-design"), "--resume\nc-1\n")
	contains(t, "after", p.decision("01-claude-design", wt, "npm test -- *"), `"permissionDecision":"allow"`)
	want(t, "another command", p.decision("01-claude-design", wt, "npm test -- x"), "")
	contains(t, "prompt", p.prompt("design"), "```\nnpm test -- *\n```")
	p.ok("step", "complete", id, "design")

	// The rules of OpenCode can deny it, and the approval would prevail.
	p.agent("implement", `DENY="npm test -- *"`+needsAccess)
	p.step("awaiting_approval", id, "implement")
	lacks(t, "configuration", p.read(p.fake+"/config-implement"), "npm test")
	lacks(t, "prompt", p.prompt("implement"), "npm test")
	p.ok("step", "allow", id, "implement")
	p.agent("implement", "echo x > feature.txt")
	p.step("awaiting_close", id, "implement")
	contains(t, "configuration", p.read(p.fake+"/config-implement"), `"b?sh":{"npm test -- ?":"allow"}`)
	p.step("awaiting_close", id, "implement", "--harness", "claude") // it lasts for the execution
	contains(t, "prompt", p.prompt("implement"), "```\nnpm test -- *\n```")
	r := p.ok("report", id)
	want(t, "report", get(r, "approved_access"), "[map[access:run command:npm test -- * parts:[npm test -- *] step:implement]]")
	contains(t, "events", dump(r["events"]), "access_approved", "npm test")

	other, _, _ := p.start()
	p.step("awaiting_close", other, "design")
	lacks(t, "another execution", p.prompt("design"), "npm test")
}

func TestApprovalOfACommandWithOpenCode(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design")
	p.ok("step", "complete", id, "design")
	p.agent("implement", `DENY="npm ci"`+needsAccess)
	v := p.step("awaiting_approval", id, "implement")
	contains(t, "request", get(v, "attempts.0.access_requested"), "command:npm ci")
	p.ok("step", "allow", id, "implement", "--command", "npm ci")
	v = p.step("failed", id, "implement") // it is still refused
	want(t, "does not ask again", get(v, "reason"), "permission_denied")
	contains(t, "message", get(v, "attempts.0.message"), "already approved")
	contains(t, "continued", p.args("02-opencode-implement"), "--session\no-1")
}

func TestCommandThatIsNotApproved(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	ext := p.folder("ext")
	id, wt, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/a"; DENY="cat `+ext+`/a"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	contains(t, "both are shown", get(v, "attempts.0.access_requested"), "path:"+ext, "command:cat "+ext+"/a")
	p.ok("step", "allow", id, "design", "--path", ext) // only one of the two
	p.agent("design", design)
	p.step("awaiting_close", id, "design")
	want(t, "not approved", p.decision("01-claude-design", wt, "cat "+ext+"/a"), "")
	contains(t, "prompt", p.prompt("design"), "This was not approved: run `cat "+ext+"/a`", "you can read "+ext)
}

func TestCommandsThatCannotBeApproved(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	for name, c := range map[string][2]string{
		"credential": {`curl -H 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345'`, "credential"},
		"invisible":  {`ls \\u202e x`, "invisible"},
	} {
		p.agent("design", `DENY="`+c[0]+`"`+needsAccess)
		v := p.step("failed", id, "design")
		want(t, name, get(v, "reason"), "permission_denied")
		contains(t, name, get(v, "attempts.0.message"), c[1])
		p.fails("invalid_state", "step", "allow", id, "design")
		p.agent("design", `DENY="`+c[0]+`"; `+design)
		p.step("awaiting_close", id, "design")
	}
}

func TestAnyCommandExceptTheForbiddenOnes(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	p.write(".haro/config.yaml", "version: 1\ncommands: {allow: all}\nharnesses:\n  claude: {allow: [Read, Edit]}\n")
	id, wt, _ := p.start()
	p.agent("design", `DENY="git push origin x"`+needsAccess)
	v := p.step("awaiting_approval", id, "design")
	contains(t, "request", get(v, "attempts.0.access_requested"), "command:git push origin x")
	contains(t, "prompt", p.prompt("design"), "any command in a shell", "`git push *`, `gh pr merge *`", "log, diff, show")
	for command, want := range map[string]string{"npm test > a": "allow", "gh pr view 1": "allow", "gh pr merge 1": "deny", "git push origin x": "deny", "git commit": "deny"} {
		contains(t, command, p.decision("00-claude-design", wt, command), `"permissionDecision":"`+want+`"`)
	}
	p.ok("step", "allow", id, "design")
	p.agent("design", design)
	p.step("awaiting_close", id, "design")
	contains(t, "approved", p.decision("01-claude-design", wt, "git push origin x"), `"permissionDecision":"allow"`)
	p.ok("step", "complete", id, "design")

	v = p.step("awaiting_close", id, "implement") // OpenCode does not say its rules, so the next agent works
	contains(t, "message", dump(v), "commands.allow needs the rules of opencode")
	p.write(p.fake+"/rules.json", `{"permission":[{"permission":"bash","pattern":"*","action":"ask"},{"permission":"bash","pattern":"ssh *","action":"deny"}]}`)
	p.step("awaiting_close", id, "implement", "--harness", "opencode")
	contains(t, "rules", p.read(p.fake+"/config-implement"), `"b?sh":{"*":"allow","ssh *":"ask","git push *":"ask"`)

	for _, bad := range []string{"{allow: some}", "{forbid: ['']}", "{deny: [x]}"} {
		p.write(".haro/config.yaml", "version: 1\ncommands: "+bad+"\n")
		p.fails("invalid_config", "status")
	}
}

// The scratch folder of a step is deleted when it is closed, so a command that
// uses it means nothing to another step.
func TestACommandOfAScratchFolderIsOnlyForItsStep(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, wt, _ := p.start()
	p.agent("design", inScratch+`DENY="sh $S/probe.sh"`+needsAccess)
	p.step("awaiting_approval", id, "design")
	command := "sh " + p.scratch("design") + "/probe.sh"
	p.ok("step", "allow", id, "design")
	p.agent("design", inScratch+design)
	p.step("awaiting_close", id, "design")
	contains(t, "its own step", p.decision("01-claude-design", wt, command), `"permissionDecision":"allow"`)
	p.ok("step", "complete", id, "design")
	p.step("awaiting_close", id, "implement", "--harness", "claude")
	lacks(t, "another step", p.prompt("implement"), "probe.sh")
}

func TestTheAgentsReasonIsNotHiddenByAnotherDenial(t *testing.T) {
	t.Parallel()
	p := newFlow(t)
	id, _, _ := p.start()
	p.agent("design", `D='[{"tool_name":"mcp__memory__save","tool_input":{}}]'; RESULT='{"outcome":"needs_access","summary":"I need to run make","findings":[]}'`)
	v := p.step("failed", id, "design")
	want(t, "reason", get(v, "reason"), "permission_denied")
	contains(t, "message", get(v, "attempts.0.message"), "could not go on: I need to run make\n", "denied: mcp__memory__save")
}
