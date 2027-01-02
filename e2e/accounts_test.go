//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const accountFlow = `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: claude}, {harness: codex}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: claude}, {harness: codex}], instructions: steps/implement.md}
  - {id: verify, type: agent, agents: [{harness: claude}], instructions: steps/verify.md, read_only: true}
`

func addStepAccount(t *testing.T, p *proj, use string) string {
	t.Helper()
	home := filepath.Dir(p.dir)
	folder := filepath.Join(home, "data", "haro", "accounts", "claude", "work")
	p.write(filepath.Join(home, ".claude", "settings.json"), `{"permissions":{"deny":["Bash(forbidden)"]}}`)
	p.env = append(p.env, "SIM_STEP_ACCOUNTS=1", "CLAUDE_CODE_USER_EMAIL=main@example.invalid", "DISTINCT_CLAUDE_SESSIONS=1",
		"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "CLAUDE_CODE_OAUTH_TOKEN=",
		"CLAUDE_CODE_USE_BEDROCK=", "CLAUDE_CODE_USE_VERTEX=", "CLAUDE_CODE_USE_FOUNDRY=")
	add := p.ok("account", "add", "claude", "work", "--use", use)
	signInStepAccount(t, p, get(add, "sign_in"), "work")
	want(t, "registered", get(p.ok("account", "add", "claude", "work"), "status"), "ready")
	return folder
}

func signInStepAccount(t *testing.T, p *proj, command, identity string) {
	t.Helper()
	login := exec.Command("/bin/sh", "-c", command)
	login.Dir, login.Env = p.dir, append(append([]string(nil), p.env...), "SIM_ACCOUNT_ID="+identity)
	if output, err := login.CombinedOutput(); err != nil {
		t.Fatalf("simulated sign-in: %s %v", output, err)
	}
}

func TestStepAccountsAutomatic(t *testing.T) {
	p := newProject(t, accountFlow)
	folder := addStepAccount(t, p, "automatic")
	p.showUsage()
	p.env = append(p.env, "CLAUDE_CONFIG_DIR="+folder)
	id, _, _ := p.start()
	reset := time.Now().Add(time.Hour).Unix()
	rate := func(percent string) string {
		return fmt.Sprintf(`echo '{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"resetsAt":%d,"utilization":%s}}}}'`, reset, percent)
	}
	p.agent("design", `case "$0" in
  */claude)
    if [ -z "$CLAUDE_CONFIG_DIR" ]; then
      `+rate("1")+`
      FAIL="You’ve hit your weekly limit"
    else
      `+rate("0.25")+`
      [ -z "$CLAUDE_CODE_USER_EMAIL" ] && grep -q 'Bash(forbidden)' "$CLAUDE_CONFIG_DIR/settings.json" || FAIL="account isolation failed"
    fi;;
esac`)
	result := p.step("awaiting_close", id, "design")
	want(t, "first attempt uses main", get(result, "attempts.0.harness")+" "+get(result, "attempts.0.account"), "claude ")
	want(t, "work is the immediate fallback", get(result, "attempts.1.account"), "work")
	want(t, "notice names work", get(result, "quota_used_up.agents.0.took_over.account"), "work")
	want(t, "usage names work", get(result, "usage.step.models.1.account"), "work")
	quota := p.ok("quota")
	want(t, "main has its own quota", get(quota, "clis.1.windows.0.used_percent"), "100")
	want(t, "work has its own quota", get(quota, "clis.2.windows.0.used_percent"), "25")
	p.ok("step", "complete", id, "design")
	want(t, "next starts with an account that has quota", get(p.ok("status", id), "still_without_quota"), "")
	result = p.step("awaiting_close", id, "implement")
	want(t, "start with work while main is out", get(result, "attempts.0.account"), "work")
	p.ok("step", "complete", id, "implement")
	result = p.step("awaiting_close", id, "verify", "--account", "main")
	want(t, "explicit main", get(result, "attempts.0.account"), "")
	report := dump(p.ok("report", id))
	contains(t, "report records account", report, `"account": "work"`)
	lacks(t, "report omits identities", report, "main@example.invalid", "work@example.invalid")
	contains(t, "quota has an account row", dump(p.ok("quota")), `"account": "work"`)
}

func TestStepAccountsPersonalInstructions(t *testing.T) {
	p := newProject(t, accountFlow)
	folder := addStepAccount(t, p, "ask")
	p.write(".haro/config.yaml", "version: 1\nharnesses:\n  claude:\n    personal_setup: false\n")
	id, _, _ := p.start()
	p.step("awaiting_close", id, "design", "--account", "work")
	args := p.args("00-claude-design")
	contains(t, "work exclusions", args, folder+"/CLAUDE.md", folder+"/rules/**")
	p.env = append(p.env, "CLAUDE_CONFIG_DIR="+folder)
	p.step("awaiting_close", id, "design", "--account", "main")
	args = p.args("01-claude-design")
	main := filepath.Join(filepath.Dir(p.dir), ".claude")
	contains(t, "main exclusions", args, main+"/CLAUDE.md", main+"/rules/**")
	lacks(t, "main does not exclude work instructions", args, folder+"/CLAUDE.md", folder+"/rules/**")
}

func TestStepAccountsPausedWithExhaustedQuota(t *testing.T) {
	for _, tc := range []struct {
		name, use                    string
		explicit, signedOut, replace bool
	}{
		{name: "ask", use: "ask"},
		{name: "signed_out", use: "automatic", signedOut: true},
		{name: "explicit_main", use: "automatic", explicit: true},
		{name: "automatic", use: "automatic", replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := strings.Replace(accountFlow, "id: implement, type: agent", "id: implement, type: agent, read_only: true", 1)
			p := newProject(t, flow)
			folder := addStepAccount(t, p, tc.use)
			id, _, _ := p.start()
			p.closed(id, "design")
			p.agent("implement", `DENY_READ="`+p.folder("ext")+`/note.txt"`+needsAccess)
			paused := p.step("awaiting_approval", id, "implement")
			p.ok("step", "allow", id, "implement")
			if tc.signedOut {
				if err := os.Remove(filepath.Join(folder, "sim-signed-in")); err != nil {
					t.Fatal(err)
				}
			}
			// Only main runs out; an automatic account finishes the step.
			p.agent("verify", `[ -n "$CLAUDE_CONFIG_DIR" ] || FAIL="You’ve hit your weekly limit"`)
			p.ok("step", "run", id, "verify", "--account", "main")
			p.agent("implement", "")
			var flags []string
			if tc.explicit {
				flags = []string{"--account", "main"}
			}
			run := p.step("awaiting_close", id, "implement", flags...)
			if tc.replace {
				want(t, "permitted replacement takes over", get(run, "attempts.0.account"), "work")
				return
			}
			want(t, "resume main", get(run, "attempts.0.account"), "")
			want(t, "keep paused session", get(run, "attempts.0.session_id"), get(paused, "attempts.0.session_id"))
		})
	}
}

func TestStepAccountsAsk(t *testing.T) {
	p := newProject(t, accountFlow)
	folder := addStepAccount(t, p, "ask")
	id, _, _ := p.start()
	p.agent("design", `case "$0" in */claude) FAIL="You’ve hit your weekly limit";; esac`)
	result := p.step("awaiting_close", id, "design")
	want(t, "ask does not block fallback", get(result, "attempts.1.harness"), "codex")
	want(t, "offer names work", get(result, "quota_used_up.account_offer.account"), "work")
	p.ok("step", "complete", id, "design")
	p.ok("step", "run", id, "implement", "--account", "work", "--detach")
	wait := p.ok("step", "wait", id, "implement")
	want(t, "detached run uses the chosen account", get(wait, "last_attempt.account"), "work")
	p.ok("step", "complete", id, "implement")
	want(t, "choice applies to later steps", get(p.step("awaiting_close", id, "verify"), "attempts.0.account"), "work")
	if err := os.Remove(filepath.Join(folder, "sim-signed-in")); err != nil {
		t.Fatal(err)
	}
	p.fails("account_unusable", "step", "run", id, "verify", "--account", "work")
}

func TestStepAccountsQuotaKeepsDeclaredModels(t *testing.T) {
	flow := strings.Replace(accountFlow, "{harness: claude}, {harness: codex}", "{harness: claude, model: m1}, {harness: claude, model: m2}", 1)
	for _, tc := range []struct {
		name, use string
		fallback  string
	}{
		{name: "no_account", fallback: "m2 main"},
		{name: "ask", use: "ask", fallback: "m2 main"},
		{name: "automatic", use: "automatic", fallback: "m1 work, m2 main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProject(t, flow)
			if tc.use != "" {
				addStepAccount(t, p, tc.use)
			}
			id, _, _ := p.start()
			// Only m1 is out on main. The work account has no quota.
			p.agent("design", `
if [ -n "$CLAUDE_CONFIG_DIR" ]; then FAIL="You’ve hit your weekly limit"; fi
previous=''
for arg; do
  if [ "$previous" = --model ] && [ "$arg" = m1 ]; then FAIL="You’ve hit your weekly limit"; fi
  previous="$arg"
done`)
			run := p.step("awaiting_close", id, "design")
			var order []string
			for i := 0; ; i++ {
				attempt := fmt.Sprintf("attempts.%d.", i)
				model := get(run, attempt+"model")
				if model == "" {
					break
				}
				account := get(run, attempt+"account")
				if account == "" {
					account = "main"
				}
				order = append(order, model+" "+account)
			}
			want(t, "attempt order", strings.Join(order, ", "), "m1 main, "+tc.fallback)
		})
	}
}

func TestStepAccountsExplicitMainResumesClaude(t *testing.T) {
	flow := strings.Replace(accountFlow, "{harness: claude}, {harness: codex}", "{harness: codex}, {harness: claude}", 1)
	p := newProject(t, flow)
	addStepAccount(t, p, "automatic")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+p.folder("ext")+`/note.txt"`+needsAccess)
	paused := p.step("awaiting_approval", id, "design", "--harness", "claude")
	p.ok("step", "allow", id, "design")
	p.agent("design", "")
	run := p.step("awaiting_close", id, "design", "--account", "main")
	want(t, "resume main Claude Code", get(run, "attempts.0.harness")+" "+get(run, "attempts.0.account"), "claude ")
	want(t, "keep the paused session", get(run, "attempts.0.session_id"), get(paused, "attempts.0.session_id"))
}

func TestStepAccountsAttemptOrder(t *testing.T) {
	for _, tc := range []struct {
		name, use, flag, agents string
		mainOut, paused, fails  bool
		mainM1, workM1, order   string
	}{
		{name: "no_account", agents: "two", mainM1: "quota", order: "m1/main m2/main"},
		{name: "ask", use: "ask", agents: "two", mainM1: "quota", order: "m1/main m2/main"},
		{name: "automatic_work_error", use: "automatic", agents: "two", mainM1: "quota", workM1: "ordinary", order: "m1/main m1/work m2/main"},
		{name: "automatic_both_out", use: "automatic", agents: "two", mainM1: "quota", workM1: "quota", order: "m1/main m1/work m2/main"},
		{name: "ordinary_main_error", use: "automatic", agents: "two", mainM1: "ordinary", order: "m1/main m2/main"},
		{name: "known_out", use: "automatic", agents: "two", mainOut: true, workM1: "ordinary", order: "m1/work m2/work"},
		{name: "known_out_ask", use: "ask", agents: "codex_first", mainOut: true, fails: true, mainM1: "quota", order: "codex m1/main"},
		{name: "known_out_codex_first", use: "automatic", agents: "codex_first", mainOut: true, order: "codex m1/work"},
		{name: "main_codex_first", use: "automatic", flag: "main", agents: "codex_first", mainOut: true, mainM1: "quota", order: "codex m1/main m1/work"},
		{name: "main_codex_first_two_models", use: "automatic", flag: "main", agents: "codex_then_two", mainOut: true, mainM1: "quota", workM1: "ordinary", order: "codex m1/main m1/work m2/main"},
		{name: "main_claude_first", use: "automatic", flag: "main", mainOut: true, mainM1: "quota", order: "m1/main m1/work"},
		{name: "both_out_no_more_agents", use: "automatic", fails: true, mainM1: "quota", workM1: "quota", order: "m1/main m1/work"},
		{name: "explicit_work", use: "ask", flag: "work", agents: "two", workM1: "ordinary", order: "m1/work m2/work"},
		{name: "resume_work", use: "ask", agents: "two", paused: true, order: "m2/work"},
		{name: "explicit_resume_work", use: "ask", flag: "work", agents: "two", paused: true, order: "m2/work"},
		{name: "explicit_switch_from_pause", use: "ask", flag: "main", agents: "two", paused: true, order: "m1/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agents := "{harness: claude, model: m1}"
			if tc.agents == "two" || tc.agents == "codex_then_two" {
				agents += ", {harness: claude, model: m2}"
			}
			if tc.agents == "codex_first" || tc.agents == "codex_then_two" {
				agents = "{harness: codex}, " + agents
			}
			flow := strings.Replace(accountFlow, "agents: [{harness: claude}, {harness: codex}], instructions: steps/implement.md",
				"agents: ["+agents+"], instructions: steps/implement.md", 1)
			p := newProject(t, flow)
			if tc.use != "" {
				addStepAccount(t, p, tc.use)
			}
			id, _, _ := p.start()
			if tc.mainOut {
				p.agent("design", `case "$0" in */claude) [ -n "$CLAUDE_CONFIG_DIR" ] || FAIL="You’ve hit your weekly limit";; esac`)
			}
			p.closed(id, "design")
			var session string
			if tc.paused {
				p.agent("implement", `DENY_READ="`+p.folder("ext")+`/note.txt"`+needsAccess)
				pause := p.step("awaiting_approval", id, "implement", "--harness", "claude", "--model", "m2", "--account", "work")
				session = get(pause, "attempts.0.session_id")
				p.ok("step", "allow", id, "implement")
			}
			p.agent("implement", fmt.Sprintf(`
case "$0" in
  */codex) FAIL="Try the next agent";;
  */claude)
    previous=''
    model=''
    for arg; do
      if [ "$previous" = --model ]; then model="$arg"; break; fi
      previous="$arg"
    done
    if [ "$model" = m1 ]; then
      if [ -z "$CLAUDE_CONFIG_DIR" ]; then reason=%q; else reason=%q; fi
      case "$reason" in
        quota) FAIL="You’ve hit your weekly limit";;
        ordinary) FAIL="Try the next agent";;
      esac
    fi;;
esac`, tc.mainM1, tc.workM1))
			var flags []string
			if tc.flag != "" {
				flags = []string{"--account", tc.flag}
			}
			status := "awaiting_close"
			if tc.fails {
				status = "failed"
			}
			run := p.step(status, id, "implement", flags...)
			var order []string
			for i := 0; ; i++ {
				attempt := fmt.Sprintf("attempts.%d.", i)
				harness := get(run, attempt+"harness")
				if harness == "" {
					break
				}
				if harness == "claude" {
					account := get(run, attempt+"account")
					if account == "" {
						account = "main"
					}
					order = append(order, get(run, attempt+"model")+"/"+account)
				} else {
					order = append(order, harness)
				}
			}
			want(t, "attempt order", strings.Join(order, " "), tc.order)
			if tc.paused && tc.flag != "main" {
				want(t, "keep the paused session", get(run, "attempts.0.session_id"), session)
			}
		})
	}
}

func TestStepAccountsApprovalKeepsAlias(t *testing.T) {
	p := newProject(t, accountFlow)
	addStepAccount(t, p, "ask")
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/note.txt"; echo kept > working.txt`+needsAccess)
	run := p.step("awaiting_approval", id, "design", "--account", "work")
	session := get(run, "attempts.0.session_id")
	p.ok("step", "allow", id, "design")
	p.agent("design", `test -f working.txt || FAIL="work went missing"`)
	run = p.step("awaiting_close", id, "design")
	want(t, "continued on work", get(run, "attempts.0.account"), "work")
	want(t, "continued session", get(run, "attempts.0.session_id"), session)

	p.agent("design", `DENY_READ="`+p.folder("other")+`/note.txt"`+needsAccess)
	run = p.step("awaiting_approval", id, "design", "--account", "work")
	p.agent("design", `test -f working.txt || FAIL="work went missing"`)
	next := p.step("awaiting_close", id, "design", "--account", "main")
	want(t, "switched to main", get(next, "attempts.0.account"), "")
	if get(next, "attempts.0.session_id") == get(run, "attempts.0.session_id") {
		t.Fatal("main continued the session from work")
	}
	lacks(t, "fresh invocation", p.args("03-claude-design"), "--resume")
}

func TestStepAccountsWaitingAndQuestion(t *testing.T) {
	p := newProject(t, strings.Replace(accountFlow, ", {harness: codex}", "", 1))
	id, _, _ := p.start()
	p.agent("design", `FAIL="You’ve hit your weekly limit"`)
	run := p.step("failed", id, "design")
	contains(t, "offer to register", get(run, "quota_used_up.account_offer.message"), "Do you have another")
	run = p.step("failed", id, "design")
	want(t, "offer only once", get(run, "quota_used_up.account_offer.message"), "")

	addStepAccount(t, p, "automatic")
	p.agent("design", `[ -n "$CLAUDE_CONFIG_DIR" ] || FAIL="You’ve hit your weekly limit"`)
	run = p.step("awaiting_close", id, "design")
	want(t, "repeat uses the new account first", get(run, "attempts.0.account"), "work")
}

func TestStepAccountsAuthor(t *testing.T) {
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
	p := newProject(t, flow)
	addStepAccount(t, p, "automatic")
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, _, _ := p.startParts()
	writer := p.step("awaiting_close", id, "implement@t2", "--harness", "claude", "--account", "work")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `
if [ -n "$CLAUDE_CONFIG_DIR" ]; then FAIL="You’ve hit your weekly limit"
else echo solution > app.txt
fi`)
	run := p.step("awaiting_close", id, "consolidate@t2")
	want(t, "keep the writer's account", get(run, "attempts.0.account"), "work")
	want(t, "resume as the writer", get(run, "attempts.0.session_id"), get(writer, "attempts.0.session_id"))
	want(t, "main takes over", get(run, "attempts.1.harness")+" "+get(run, "attempts.1.account"), "claude ")
	contains(t, "new session warning", get(run, "attempts.1.warning"), "A new session was started.")
	want(t, "one consolidation attempt charged", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.attempts_used"), "1")
}

func TestStepAccountsAuthorQuotaWarning(t *testing.T) {
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true"+authorPolicy, 1)
	p := newProject(t, flow)
	addStepAccount(t, p, "automatic")
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, _, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2", "--harness", "claude", "--account", "main")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `
if [ -z "$CLAUDE_CONFIG_DIR" ]; then FAIL="You’ve hit your weekly limit"
else echo solution > app.txt
fi`)
	run := p.step("awaiting_close", id, "consolidate@t2")
	want(t, "work takes over", get(run, "attempts.1.account"), "work")
	contains(t, "warning explains the switch", get(run, "attempts.1.warning"), "the writer's account ran out of quota", "A new session was started.")
}

func TestStepAccountsComparison(t *testing.T) {
	p := newCompareProject(t, accountFlow)
	addStepAccount(t, p, "automatic")
	id, _ := runOriginal(t, p, "design")
	cmp := p.ok("compare", id, "design", "--agent", "claude m1", "--agent", "codex")["execution_id"].(string)
	p.agent("design@a", `[ -n "$CLAUDE_CONFIG_DIR" ] || FAIL="You’ve hit your weekly limit"`)
	run := p.step("failed", cmp, "design@a")
	want(t, "candidate still fails", get(run, "attempts.1.harness"), "")
	run = p.step("awaiting_close", cmp, "design@a")
	want(t, "repeated candidate uses the other account", get(run, "attempts.0.account"), "work")
	want(t, "candidate keeps its model", get(run, "attempts.0.model"), "m1")
}

func TestStepAccountsParallel(t *testing.T) {
	flow := strings.ReplaceAll(accountFlow, "type: agent, agents:", "type: agent, read_only: true, agents:")
	flow = strings.Replace(flow, ", read_only: true}", "}", 1)
	p := newProject(t, flow)
	addStepAccount(t, p, "automatic")
	id, _, _ := p.start()
	p.agent("design", `[ -n "$CLAUDE_CONFIG_DIR" ] || FAIL="You’ve hit your weekly limit"`)
	want(t, "main quota is recorded", get(p.step("awaiting_close", id, "design"), "attempts.1.account"), "work")
	p.ok("step", "complete", id, "design")
	defer p.write(filepath.Join(p.fake, "release"), "")
	for _, step := range []string{"implement", "verify"} {
		p.agent(step, `
test -n "$CLAUDE_CONFIG_DIR" || FAIL="missing account"
touch "$FAKE/ready-$HARO_STEP"
while [ ! -f "$FAKE/release" ]; do sleep 0.1; done`)
		p.ok("step", "run", id, step, "--detach")
	}
	waitFor(t, "both account attempts to start", func() bool {
		return isThere(filepath.Join(p.fake, "ready-implement")) && isThere(filepath.Join(p.fake, "ready-verify"))
	})
	p.write(filepath.Join(p.fake, "release"), "")
	for _, step := range []string{"implement", "verify"} {
		run := p.ok("step", "wait", id, step)
		want(t, step+" used work", get(run, "last_attempt.account"), "work")
		want(t, step+" ran once", get(run, "last_attempt.number"), "1")
	}
}

func TestStepAccountsSilenceAfterApproval(t *testing.T) {
	p := newProject(t, accountFlow)
	addStepAccount(t, p, "ask")
	p.write(".haro/config.yaml", "version: 1\nstop_silent_after_seconds: 1\n")
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.agent("design", `DENY_READ="`+ext+`/note.txt"`+needsAccess)
	p.step("awaiting_approval", id, "design", "--account", "work")
	p.ok("step", "allow", id, "design")
	p.agent("design", `case "$0" in */claude) exec sleep 30;; esac`)
	run := p.step("awaiting_close", id, "design")
	want(t, "the resumed account stopped", get(run, "no_activity.0.account"), "work")
	want(t, "the next CLI took over", get(run, "attempts.1.harness"), "codex")
	want(t, "no quota switch", get(run, "quota_used_up"), "")
}

func TestStepAccountsSignedOutFallback(t *testing.T) {
	p := newProject(t, accountFlow)
	folder := addStepAccount(t, p, "automatic")
	if err := os.Remove(filepath.Join(folder, "sim-signed-in")); err != nil {
		t.Fatal(err)
	}
	id, _, _ := p.start()
	p.agent("design", `case "$0" in */claude) FAIL="You’ve hit your weekly limit";; esac`)
	p.ok("step", "run", id, "design", "--detach")
	run := p.ok("step", "wait", id, "design")
	want(t, "Codex takes over", get(run, "last_attempt.harness"), "codex")
	signIn := get(p.ok("account"), "accounts.1.sign_in")
	contains(t, "wait prints the command", get(run, "unavailable.0"), signIn)
	lacks(t, "report stores no sign-in folder or command", dump(p.ok("report", id)), folder, "claude auth login")
}

func TestStepAccountsExplicitAliasPicksClaude(t *testing.T) {
	flow := `version: 1
steps:
  - {id: design, type: agent, agents: [{harness: codex}, {harness: claude}], instructions: steps/design.md}
  - {id: implement, type: agent, agents: [{harness: codex}], instructions: steps/implement.md}
`
	p := newProject(t, flow)
	addStepAccount(t, p, "ask")
	id, _, _ := p.start()
	run := p.step("awaiting_close", id, "design", "--account", "work")
	want(t, "first Claude Code agent", get(run, "attempts.0.harness")+" "+get(run, "attempts.0.account"), "claude work")
	p.ok("step", "complete", id, "design")
	failure := p.fails("invalid_argument", "step", "run", id, "implement", "--account", "work")
	contains(t, "says how to use it", dump(failure), "--harness claude")
}

func TestStepAccountsNoQuestionWhenRegistered(t *testing.T) {
	p := newProject(t, accountFlow)
	addStepAccount(t, p, "automatic")
	id, _, _ := p.start()
	p.agent("design", `case "$0" in */claude) FAIL="You’ve hit your weekly limit";; esac`)
	run := p.step("awaiting_close", id, "design")
	want(t, "both accounts ran out", get(run, "quota_used_up.agents.1.account"), "work")
	want(t, "no question about another account", get(run, "quota_used_up.account_offer"), "")
}

func TestStepAccountsTimeLimitDuringCheck(t *testing.T) {
	flow := strings.Replace(accountFlow, "instructions: steps/design.md}", "instructions: steps/design.md, timeout_seconds: 1}", 1)
	p := newProject(t, flow)
	addStepAccount(t, p, "ask")
	id, _, _ := p.start()
	p.write(filepath.Join(p.fake, "slow-account-check"), "")
	run := p.step("awaiting_close", id, "design", "--account", "work")
	want(t, "the time limit is the reason", get(run, "attempts.0.reason"), "timeout")
}
