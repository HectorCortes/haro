//go:build !windows

// Package e2e tests the haro binary as an orchestrator uses it. Agent CLIs
// are replaced by scripts that speak the same output formats.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var haroBin, agySim, codexSim string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "haro-e2e")
	if err != nil {
		panic(err)
	}
	haroBin = filepath.Join(dir, "haro")
	if out, err := exec.Command("go", "build", "-o", haroBin, "..").CombinedOutput(); err != nil {
		panic(string(out))
	}
	agySim = filepath.Join(dir, "agysim")
	if out, err := exec.Command("go", "build", "-o", agySim, "./agysim").CombinedOutput(); err != nil {
		panic(string(out))
	}
	codexSim = filepath.Join(dir, "codexsim")
	if out, err := exec.Command("go", "build", "-o", codexSim, "./codexsim").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// The fake CLIs save what they receive and then run $FAKE/<step>.sh, which
// may set DENY, DENY_READ, DENY_WRITE, DENY_NOTEBOOK, DENY_FILE, DENY_FOLDERS (what opencode asks for with it), FAIL, TEXT or
// RESULT. USED is what claude says it used; TURN and LAST, the two turns of opencode.
// The Antigravity fake calls agysim, which decides tools with the rules of --settings;
// AGY_TEXT, AGY_FAIL, AGY_DENY, AGY_DENY_READ, AGY_DENY_WRITE, AGY_DENY_RULE, AGY_USAGE,
// AGY_TOOL, AGY_SLEEP and AGY_NO_MODEL come from the same step script. The Codex
// fake calls codexsim; see it for CODEX_DO and the other variables.
const fakePrelude = `#!/bin/sh
if [ "$1" = --version ]; then
  case NAME in
    claude)
      if [ "$DOCTOR_CLAUDE_VERSION" = hang ]; then
        echo "$$" > "$FAKE/version-pid"
        exec sleep 60
      fi
      echo "${DOCTOR_CLAUDE_VERSION:-2.1.358} (Claude Code)"; exit 0;;
    opencode) echo "${DOCTOR_OPENCODE_VERSION:-1.19.6}"; exit 0;;
  esac
fi
if [ NAME = claude ] && [ "$SIM_STEP_ACCOUNTS" = 1 ] && [ "$1" = auth ]; then
  folder=${CLAUDE_CONFIG_DIR:-"$HOME/.claude"}
  case "$2" in
    login) printf '%s\n' "${SIM_ACCOUNT_ID:-work}" > "$folder/sim-signed-in"; exit;;
    status)
      if [ "$folder" != "$HOME/.claude" ] && [ -f "$FAKE/slow-account-check" ]; then
        # The selection asks first; the attempt asks again.
        if [ -f "$FAKE/account-checked" ]; then exec sleep 3; fi
        touch "$FAKE/account-checked"
      fi
      case "$folder" in
        "$HOME/.claude") identity=main;;
        *) [ -f "$folder/sim-signed-in" ] || { echo '{"loggedIn":false}'; exit 1; }
           read -r identity < "$folder/sim-signed-in";;
      esac
      printf '{"loggedIn":true,"authMethod":"claude.ai","email":"%s@example.invalid","configDirectory":"%s"}\n' "$identity" "$folder"
      exit;;
  esac
fi
if [ NAME = claude ] && [ "$1" = auth ] && [ "$2" = status ]; then
  [ "$CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC" = 1 ] || exit 2
  touch "$FAKE/claude-auth-asked"
  echo '{"loggedIn":'${DOCTOR_CLAUDE_AUTH:-true}',"email":"private@example.invalid","accountId":"account-123"}'
  [ "$DOCTOR_CLAUDE_AUTH" != false ]; exit
fi
if [ "$1" = debug ]; then # what OpenCode prints about an agent
  [ -f "$FAKE/rules.json" ] || exit 1
  cat "$FAKE/rules.json"; exit 0
fi
n=$(ls "$FAKE/calls" | wc -l)
call="$FAKE/calls/$(printf %02d "$n")-NAME-$HARO_STEP"
printf '%s\n' "$@" > "$call.args.tmp"; cat > "$call.prompt.tmp"
mv "$call.args.tmp" "$call.args"; mv "$call.prompt.tmp" "$FAKE/last-$HARO_STEP.prompt"
[ -r /proc/$$/environ ] && tr '\0' '\n' < /proc/$$/environ | grep '^PWD=' > "$FAKE/pwd-$HARO_STEP"
printf '%s' "$OPENCODE_CONFIG_CONTENT" > "$FAKE/config-$HARO_STEP"
TEXT=done
USED=',"total_cost_usd":0.5,"usage":{"input_tokens":10},"modelUsage":{"claude-exact-1":{"inputTokens":10,"outputTokens":100,"cacheReadInputTokens":1000,"cacheCreationInputTokens":200,"costUSD":0.5}}'
TURN=',"cost":0.1,"tokens":{"total":557,"input":2,"output":50,"reasoning":5,"cache":{"read":500,"write":0}}'
LAST=',"cost":0.15,"tokens":{"total":643,"input":3,"output":30,"reasoning":10,"cache":{"read":600,"write":0}}'
RESULT='{"outcome":"pass","summary":"done","findings":[]}'
[ -f "$FAKE/$HARO_STEP.sh" ] && . "$FAKE/$HARO_STEP.sh"
[ "$RESULT" = none ] || { mkdir -p .haro/artifacts; printf '%s' "$RESULT" > .haro/artifacts/result.json; }
[ "$NAME_FAIL" = NAME ] && FAIL=boom
`

const fakeClaude = `
session=c-1
if [ "$DISTINCT_CLAUDE_SESSIONS" = 1 ]; then
  session="$HARO_STEP-$$"
  previous=''
  if [ "$NEW_CLAUDE_SESSION" != 1 ]; then
    for arg; do
      if [ "$previous" = --resume ]; then session="$arg"; break; fi
      previous="$arg"
    done
  fi
fi
[ "$NO_CLAUDE_SESSION" = 1 ] && session=''
echo '{"type":"system","subtype":"init","session_id":"'"$session"'"}'
echo '{"type":"assistant","message":{"model":"claude-exact-1"},"parent_tool_use_id":null}'
if [ -n "$FAIL" ]; then echo '{"type":"result","subtype":"success","is_error":true,"result":"'"$FAIL"'"}'; exit 1; fi
: "${D:=[]}"; [ -n "$DENY" ] && D='[{"tool_name":"Bash","tool_input":{"command":"'"$DENY"'"}}]'
[ -n "$DENY_READ" ] && D='[{"tool_name":"Read","tool_input":{"file_path":"'"$DENY_READ"'"}}]'
[ -n "$DENY_READ" ] && [ -n "$DENY" ] && D='[{"tool_name":"Read","tool_input":{"file_path":"'"$DENY_READ"'"}},{"tool_name":"Bash","tool_input":{"command":"'"$DENY"'"}}]'
[ -n "$DENY_READ" ] && [ -n "$DENY_WRITE" ] && D='[{"tool_name":"Read","tool_input":{"file_path":"'"$DENY_READ"'"}},{"tool_name":"Write","tool_input":{"file_path":"'"$DENY_WRITE"'"}}]'
[ -n "$DENY_NOTEBOOK" ] && D='[{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"'"$DENY_NOTEBOOK"'"}}]'
echo '{"type":"result","subtype":"success","is_error":false,"result":"'"$TEXT"'","session_id":"'"$session"'"'"$USED"',"permission_denials":'"$D"'}'
echo '{"type":"system","subtype":"task_summary"}'
`

const fakeOpenCode = `
if [ -n "$FAIL" ]; then echo '{"type":"error","sessionID":"o-1","error":{"name":"UnknownError","data":{"message":"'"$FAIL"'"}}}'; exit 1; fi
[ -n "$DENY" ] && echo "! permission requested: bash ($DENY); auto-rejecting" >&2
[ -n "$DENY" ] && echo '{"type":"tool_use","sessionID":"o-1","part":{"tool":"bash","state":{"status":"error","input":{"command":"'"$DENY"'"},"error":"The user rejected permission to use this specific tool call."}}}'
if [ -n "$DENY_FILE" ]; then
  echo "! permission requested: external_directory (${DENY_FOLDERS:-${DENY_FILE%/*}/*}); auto-rejecting" >&2
  echo '{"type":"tool_use","sessionID":"o-1","part":{"tool":"read","state":{"status":"error","input":{"filePath":"'"$DENY_FILE"'"},"error":"The user rejected permission to use this specific tool call."}}}'
  echo '{"type":"step_finish","sessionID":"o-1","part":{"reason":"tool-calls"'"$TURN"'}}'; exit 0
fi
echo '{"type":"step_finish","sessionID":"o-1","part":{"reason":"tool-calls"'"$TURN"'}}'
echo '{"type":"text","sessionID":"o-1","part":{"text":"'"$TEXT"'"}}'
echo '{"type":"step_finish","sessionID":"o-1","part":{"reason":"stop"'"$LAST"'}}'
`

const fakeAgy = `
AGY_TEXT="$TEXT" AGY_FAIL="$FAIL" AGY_DENY="$DENY" AGY_DENY_READ="$DENY_READ" AGY_DENY_WRITE="$DENY_WRITE" AGY_DENY_RULE="$DENY_RULE" AGY_USAGE="${AGY_USAGE:-$USED}" AGY_TOOL="$AGY_TOOL" AGY_SLEEP="$AGY_SLEEP" AGY_NO_MODEL="$AGY_NO_MODEL" exec "$AGYSIM" "$@"
`

const fakeCodex = `
CODEX_DO="$CODEX_DO" CODEX_SANDBOX="$CODEX_SANDBOX" CODEX_HOOK="$CODEX_HOOK" CODEX_USAGE="$CODEX_USAGE" CODEX_NO_USAGE="$CODEX_NO_USAGE" CODEX_FAIL="$FAIL" CODEX_TEXT="$TEXT" CODEX_SLEEP="$CODEX_SLEEP" CODEX_LINGER="$CODEX_LINGER" exec "$CODEXSIM" "$@"
`

// codex app-server is not a run of an agent: it is not recorded.
const codexServer = `#!/bin/sh
case "$1" in --version|login) exec "$CODEXSIM" "$@";; esac
for a; do [ "$a" = app-server ] && exec "$CODEXSIM" "$@"; done
`

const agyQuota = `#!/bin/sh
case "$1" in
  --version)
    if [ -f "$FAKE/agy-version" ]; then cat "$FAKE/agy-version"; else echo 1.6.5; fi
    exit 0;;
  usage)
    touch "$FAKE/agy-quota-asked"
    if [ -f "$FAKE/agy-usage.sh" ]; then . "$FAKE/agy-usage.sh"; exit; fi
    echo '{"command":{"data":{"accountId":"account-123","groups":[{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.55,"reset_time":"2099-01-04T02:33:40Z"}]},{"name":"Other Models","buckets":[{"window":"weekly","remaining_fraction":1,"reset_time":"2099-01-04T02:33:40Z"}]}]}}}'
    exit 0;;
esac
`

type obj = map[string]any

type proj struct {
	t               *testing.T
	dir, fake, bins string
	env             []string
}

func newProject(t *testing.T, workflow string) *proj {
	return newProjectWith(t, workflow, haroBin)
}

func newProjectWith(t *testing.T, workflow, initBin string) *proj {
	t.Helper()
	return newProjectConfigured(t, workflow, initBin, nil)
}

func newProjectConfigured(t *testing.T, workflow, initBin string, prepare func(*proj)) *proj {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := &proj{t: t, dir: filepath.Join(base, "my repo"), fake: filepath.Join(base, "fake"), bins: filepath.Join(base, "bin")}
	for _, d := range []string{p.dir, p.fake + "/calls", p.bins} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"agy": fakeAgy, "claude": fakeClaude, "codex": fakeCodex, "opencode": fakeOpenCode} {
		script := strings.ReplaceAll(fakePrelude, "= NAME ]", "= "+name+" ]")
		script = strings.NewReplacer("-NAME-", "-"+name+"-", "case NAME in", "case "+name+" in", "[ NAME = claude ]", "[ "+name+" = claude ]").Replace(script) + body
		if name == "codex" {
			script = codexServer + strings.TrimPrefix(script, "#!/bin/sh\n")
		}
		if name == "agy" {
			script = agyQuota + strings.TrimPrefix(script, "#!/bin/sh\n")
		}
		if err := os.WriteFile(filepath.Join(p.bins, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HARO_") && !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "OPENCODE_") && !strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") && !strings.HasPrefix(kv, "XDG_CONFIG_HOME=") {
			p.env = append(p.env, kv)
		}
	}
	p.env = append(p.env, "PATH="+p.bins+":"+os.Getenv("PATH"), "FAKE="+p.fake, "AGYSIM="+agySim, "CODEXSIM="+codexSim, "HOME="+base, "XDG_STATE_HOME="+base+"/data",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.invalid")
	p.git("init", "-q", "-b", "main")
	// Git would change files of the project at any time, while a test reads them.
	p.git("config", "maintenance.auto", "false")
	p.write("app.txt", "base\n")
	p.initWith(initBin)
	if workflow != "" {
		if err := os.RemoveAll(filepath.Join(p.dir, ".haro/workflows")); err != nil {
			t.Fatal(err)
		}
		p.write(".haro/workflows/flow/workflow.yaml", workflow)
		for _, s := range []string{"design", "implement", "verify"} {
			p.write(".haro/workflows/flow/steps/"+s+".md", "INSTRUCTIONS-"+s)
		}
	}
	if prepare != nil {
		prepare(p)
	}
	p.commit("base")
	return p
}

func (p *proj) write(name, body string) {
	p.t.Helper()
	path := name
	if !filepath.IsAbs(name) {
		path = filepath.Join(p.dir, name)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// run returns the folder where Haro keeps the records of an execution.
func (p *proj) run(id string) string { return filepath.Join(p.dir, ".haro/state/runs", id) }

// agent sets what the fake CLIs do on a step.
func (p *proj) agent(step, script string) { p.t.Helper(); p.write(p.fake+"/"+step+".sh", script) }

func (p *proj) read(path string) string {
	p.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		p.t.Fatal(err)
	}
	return string(data)
}

func (p *proj) prompt(step string) string {
	p.t.Helper()
	return p.read(p.fake + "/last-" + step + ".prompt")
}

func (p *proj) calls() string {
	entries, _ := os.ReadDir(p.fake + "/calls")
	var names []string
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".args")[3:])
	}
	return strings.Join(names, " ")
}

func (p *proj) git(args ...string) string {
	p.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = p.dir, p.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (p *proj) commit(msg string) { p.t.Helper(); p.git("add", "-A"); p.git("commit", "-qm", msg) }

func (p *proj) initWith(bin string) {
	p.t.Helper()
	cmd := exec.Command(bin, "init")
	cmd.Dir, cmd.Env = p.dir, p.env
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("%s init: %v\n%s", bin, err, out)
	}
}

func (p *proj) cmd(args ...string) *exec.Cmd {
	cmd := exec.Command(haroBin, args...)
	cmd.Dir, cmd.Env = p.dir, p.env
	return cmd
}

func (p *proj) haro(args ...string) (obj, int) {
	p.t.Helper()
	cmd := p.cmd(args...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	_ = cmd.Run()
	var v obj
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		p.t.Fatalf("haro %v: not JSON: %v\n%s\n%s", args, err, out.String(), stderr.String())
	}
	return v, cmd.ProcessState.ExitCode()
}

func (p *proj) ok(args ...string) obj {
	p.t.Helper()
	v, code := p.haro(args...)
	if code != 0 {
		p.t.Fatalf("haro %v failed: %v", args, v)
	}
	return v
}

func (p *proj) fails(code string, args ...string) obj {
	p.t.Helper()
	v, exit := p.haro(args...)
	if exit != 1 || get(v, "error.code") != code {
		p.t.Fatalf("haro %v: want error %s, got exit %d: %v", args, code, exit, v)
	}
	return v
}

func (p *proj) start(args ...string) (id, worktree, branch string) {
	p.t.Helper()
	v := p.ok(append([]string{"run", "flow"}, args...)...)
	return v["execution_id"].(string), v["worktree"].(string), v["branch"].(string)
}

// step runs a step and checks the status it reaches.
func (p *proj) step(want, id, step string, args ...string) obj {
	p.t.Helper()
	v := p.ok(append([]string{"step", "run", id, step}, args...)...)
	if v["status"] != want {
		p.t.Fatalf("step %s: want %s, got %v", step, want, dump(v))
	}
	return v
}

func (p *proj) status(id, step string) string {
	p.t.Helper()
	for _, s := range p.ok("status", id)["steps"].([]any) {
		if s.(obj)["id"] == step {
			return s.(obj)["status"].(string)
		}
	}
	return "missing"
}

// get reads a dotted path; numbers index lists.
func get(v any, path string) string {
	for _, key := range strings.Split(path, ".") {
		switch x := v.(type) {
		case obj:
			v = x[key]
		case []any:
			var i int
			_, _ = fmt.Sscan(key, &i)
			if i >= len(x) {
				return ""
			}
			v = x[i]
		default:
			return ""
		}
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func dump(v any) string { b, _ := json.MarshalIndent(v, "", " "); return string(b) }

func want(t *testing.T, what, got, expected string) {
	t.Helper()
	if got != expected {
		t.Fatalf("%s: want %q, got %q", what, expected, got)
	}
}

func contains(t *testing.T, what, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("%s: missing %q in:\n%s", what, part, text)
		}
	}
}

func isThere(path string) bool { _, err := os.Lstat(path); return err == nil }
