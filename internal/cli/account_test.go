//go:build !windows

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/HectorCortes/haro/internal/engine"
)

func accountCLI(t *testing.T) (string, func(...string) (int, []byte)) {
	t.Helper()
	home := t.TempDir()
	bin := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state owner's"))
	t.Setenv("PATH", bin)
	t.Setenv("HARO_STEP", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	t.Setenv("CLAUDE_CODE_USE_FOUNDRY", "")
	t.Setenv("CLAUDE_CODE_USER_EMAIL", "main@example.invalid")
	t.Setenv("SIM_CLAUDE_VERSION", "")
	t.Setenv("SIM_CLAUDE_HELPER", "")
	t.Setenv("SIM_CLAUDE_STATUS_ERROR", "")
	t.Setenv("SIM_CLAUDE_MAIN_SIGNED_OUT", "")
	script := `#!/bin/sh
case "$*" in
  --version) printf '%s (Claude Code)\n' "${SIM_CLAUDE_VERSION:-2.1.358}"; exit;;
esac
folder=${CLAUDE_CONFIG_DIR:-"$HOME/.claude"}
case "$*" in
  "auth login") : > "$folder/${SIM_CLAUDE_ID:-work}";;
  "auth status --json")
    case "$folder" in
      */haro/accounts/*) if [ -n "$CLAUDE_CODE_USER_EMAIL" ]; then
        printf 'unexpected main@example.invalid\n' >&2
        exit 2
      fi;;
    esac
    if [ -n "$CLAUDE_CONFIG_DIR" ] && [ -n "$SIM_CLAUDE_STATUS_ERROR" ]; then
      printf 'unexpected private@example.invalid\n' >&2
      exit 2
    fi
    if [ -n "$SIM_CLAUDE_HELPER" ] && [ -L "$folder/settings.json" ]; then
      printf '{"loggedIn":true,"authMethod":"apiKeyHelper","email":"private@example.invalid"}\n'
      exit
    fi
    case "$folder" in
      "$HOME/.claude")
        if [ -n "$SIM_CLAUDE_MAIN_SIGNED_OUT" ]; then
          printf '{"loggedIn":false}\n'; exit 1
        fi
        identity=main; org=primary;;
      *) for identity in main colleague work; do [ -f "$folder/$identity" ] && break; done
         if [ ! -f "$folder/$identity" ]; then
           printf '{"loggedIn":false}\n'; exit 1
         fi
         case "$identity" in work) org=secondary;; *) org=primary;; esac;;
    esac
    printf '{"loggedIn":true,"authMethod":"claude.ai","email":"%s@example.invalid","orgId":"%s","configDirectory":"%s"}\n' "$identity" "$org" "$folder";;
  *) exit 3;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.Mkdir(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(os.Getenv("XDG_STATE_HOME"), "haro", "accounts"), func(args ...string) (int, []byte) {
		var out bytes.Buffer
		app := App{Dir: home, Stdout: &out, Stderr: &out}
		code := app.Run(context.Background(), args)
		return code, out.Bytes()
	}
}

func accountResponse(t *testing.T, run func(...string) (int, []byte), wantCode int, args ...string) map[string]any {
	t.Helper()
	code, raw := run(args...)
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil || code != wantCode || bytes.Contains(raw, []byte("@example.invalid")) {
		t.Fatalf("%v returned %d: %s", args, code, raw)
	}
	return result
}

func simulateAccountSignIn(t *testing.T, response map[string]any, identity string) {
	t.Helper()
	line, ok := response["sign_in"].(string)
	if !ok || !strings.HasSuffix(line, " claude auth login") {
		t.Fatalf("missing sign-in command: %v", response)
	}
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Env = append(os.Environ(), "SIM_CLAUDE_ID="+identity)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("simulated login: %s %v", output, err)
	}
}

func TestAccountLifecycle(t *testing.T) {
	dir, run := accountCLI(t)
	list := accountResponse(t, run, 0, "account")["accounts"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["status"] != "ready" {
		t.Fatalf("initial list: %v", list)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("listing created the account store: %v", err)
	}
	add := accountResponse(t, run, 0, "account", "add", "claude", "work", "--use", "automatic")
	if add["status"] != "waiting_for_sign_in" || add["use"] != "automatic" || add["note"] == nil || add["shell"] != nil {
		t.Fatalf("add: %v", add)
	}
	folder := filepath.Join(dir, "claude", "work")
	registry := filepath.Join(dir, "accounts.json")
	for name, mode := range map[string]os.FileMode{folder: 0o700, registry: 0o600} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	if target, err := os.Readlink(filepath.Join(folder, "settings.json")); err != nil || target != filepath.Join(os.Getenv("HOME"), ".claude", "settings.json") {
		t.Fatalf("settings link: %q %v", target, err)
	}
	simulateAccountSignIn(t, add, "work")
	ready := accountResponse(t, run, 0, "account", "add", "claude", "work")
	if ready["status"] != "ready" || ready["use"] != "automatic" || ready["warning"] != nil {
		t.Fatalf("ready: %v", ready)
	}
	changed := accountResponse(t, run, 0, "account", "add", "claude", "work", "--use", "ask")
	if changed["use"] != "ask" {
		t.Fatalf("changed use: %v", changed)
	}
	data, err := os.ReadFile(registry)
	if err != nil || bytes.Contains(data, []byte("@example.invalid")) || bytes.Contains(data, []byte("secondary")) {
		t.Fatalf("registry contains private data or is unreadable: %v", err)
	}
	if err := os.Remove(filepath.Join(folder, "work")); err != nil {
		t.Fatal(err)
	}
	list = accountResponse(t, run, 0, "account")["accounts"].([]any)
	if len(list) != 2 || list[1].(map[string]any)["status"] != "signed_out" || list[1].(map[string]any)["sign_in"] != add["sign_in"] {
		t.Fatalf("signed out list: %v", list)
	}
	_, report := run("doctor")
	var checks engine.DoctorReport
	if err := json.Unmarshal(report, &checks); err != nil || bytes.Contains(report, []byte("@example.invalid")) {
		t.Fatalf("doctor: %s", report)
	}
	accountChecks := 0
	for _, check := range checks.Checks {
		if check.Check == "account" {
			accountChecks++
			if check.Name != "claude (work)" || check.Status != "warning" || check.Found != "signed out" {
				t.Fatalf("doctor account check: %+v", check)
			}
		}
	}
	if accountChecks != 1 {
		t.Fatalf("doctor returned %d account checks", accountChecks)
	}
	if err := os.Rename(folder, folder+"-missing"); err != nil {
		t.Fatal(err)
	}
	list = accountResponse(t, run, 0, "account")["accounts"].([]any)
	if list[1].(map[string]any)["status"] != "missing" {
		t.Fatalf("missing account: %v", list)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("listing recreated the folder: %v", err)
	}
	simulateAccountSignIn(t, accountResponse(t, run, 0, "account", "add", "claude", "work"), "work")
	removed := accountResponse(t, run, 0, "account", "remove", "claude", "work")
	if removed["folder"] != folder || removed["removed"] != "work" || removed["sign_out"] != strings.Replace(add["sign_in"].(string), " auth login", " auth logout", 1) {
		t.Fatalf("remove: %v", removed)
	}
	if _, err := os.Stat(filepath.Join(folder, "work")); err != nil {
		t.Fatal(err)
	}
}

func TestAccountWarningsAndErrors(t *testing.T) {
	dir, run := accountCLI(t)
	wantError := func(code string, args ...string) {
		t.Helper()
		answer := accountResponse(t, run, 1, args...)["error"].(map[string]any)
		if answer["code"] != code {
			t.Fatalf("error: %v", answer)
		}
	}
	wantError("account_not_supported", "account", "add", "codex", "work")
	wantError("invalid_argument", "account", "add", "claude", "../work")
	wantError("invalid_argument", "account", "add", "claude", "main")
	wantError("invalid_argument", "account", "add", "claude", "work", "--use", "sometimes")
	wantError("invalid_argument", "account", "add", "claude", "work", "--use", "")
	wantError("account_not_found", "account", "remove", "claude", "work")
	t.Setenv("SIM_CLAUDE_VERSION", "2.1.316")
	wantError("account_not_supported", "account", "add", "claude", "work")
	t.Setenv("SIM_CLAUDE_VERSION", "")
	t.Setenv("ANTHROPIC_API_KEY", "fake-secret")
	wantError("account_fixed", "account", "add", "claude", "work")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("SIM_CLAUDE_HELPER", "1")
	wantError("account_fixed", "account", "add", "claude", "work")
	t.Setenv("SIM_CLAUDE_HELPER", "")
	t.Setenv("SIM_CLAUDE_STATUS_ERROR", "1")
	wantError("account_unusable", "account", "add", "claude", "work")
	t.Setenv("SIM_CLAUDE_STATUS_ERROR", "")
	settings := filepath.Join(dir, "claude", "work", "settings.json")
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("local settings"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantError("account_unusable", "account", "add", "claude", "work")
	if data, err := os.ReadFile(settings); err != nil || string(data) != "local settings" {
		t.Fatalf("account add changed existing settings: %v", err)
	}
	for identity, warning := range map[string]string{
		"main":      "This is the same account as main and shares its quota. Sign in again with the other one.",
		"colleague": "This account is in the same organization as main and may share its quota.",
	} {
		add := accountResponse(t, run, 0, "account", "add", "claude", identity+"-other")
		simulateAccountSignIn(t, add, identity)
		ready := accountResponse(t, run, 0, "account", "add", "claude", identity+"-other")
		if ready["warning"] != warning || ready["use"] != "ask" {
			t.Fatalf("ready: %v", ready)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "accounts.json"), []byte("private@example.invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantError("account_store_unavailable", "account")
	_, report := run("doctor")
	if !bytes.Contains(report, []byte(`"check": "accounts"`)) || bytes.Contains(report, []byte("@example.invalid")) {
		t.Fatalf("doctor: %s", report)
	}
}

func TestAccountMainFromAdditionalConfig(t *testing.T) {
	dir, run := accountCLI(t)
	add := accountResponse(t, run, 0, "account", "add", "claude", "work")
	simulateAccountSignIn(t, add, "work")
	accountResponse(t, run, 0, "account", "add", "claude", "work")
	folder := filepath.Join(dir, "claude", "work")
	home := os.Getenv("HOME")
	link := filepath.Join(home, "config-link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	// Both the literal path and a symlink to it are ignored for main.
	for _, config := range []string{folder, link} {
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		t.Setenv("SIM_CLAUDE_MAIN_SIGNED_OUT", "1")
		list := accountResponse(t, run, 0, "account")["accounts"].([]any)
		main, work := list[0].(map[string]any), list[1].(map[string]any)
		if main["status"] != "signed_out" || work["status"] != "ready" || work["warning"] != nil {
			t.Fatalf("list with %q: %v", config, list)
		}
	}
	t.Setenv("SIM_CLAUDE_MAIN_SIGNED_OUT", "")
	add = accountResponse(t, run, 0, "account", "add", "claude", "other")
	settings := filepath.Join(dir, "claude", "other", "settings.json")
	if target, err := os.Readlink(settings); err != nil || target != filepath.Join(home, ".claude", "settings.json") {
		t.Fatalf("settings link: %q %v", target, err)
	}
	simulateAccountSignIn(t, add, "colleague")
	ready := accountResponse(t, run, 0, "account", "add", "claude", "other")
	if ready["warning"] != "This account is in the same organization as main and may share its quota." {
		t.Fatalf("warning against main: %v", ready)
	}

	custom := filepath.Join(home, "custom-config")
	if err := os.Mkdir(custom, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"work": "", "settings.json": "{}"} {
		if err := os.WriteFile(filepath.Join(custom, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", custom)
	t.Setenv("SIM_CLAUDE_MAIN_SIGNED_OUT", "1")
	list := accountResponse(t, run, 0, "account")["accounts"].([]any)
	if list[0].(map[string]any)["status"] != "ready" {
		t.Fatalf("external main config: %v", list)
	}
	add = accountResponse(t, run, 0, "account", "add", "claude", "external")
	settings = filepath.Join(dir, "claude", "external", "settings.json")
	if target, err := os.Readlink(settings); err != nil || target != filepath.Join(custom, "settings.json") {
		t.Fatalf("external settings link: %q %v", target, err)
	}
	simulateAccountSignIn(t, add, "work")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(settings))
	if ready := accountResponse(t, run, 0, "account", "add", "claude", "external"); ready["status"] != "ready" {
		t.Fatalf("keep custom settings while inside the account: %v", ready)
	}
}

func TestAccountOwnSettingsWithoutMainFile(t *testing.T) {
	dir, run := accountCLI(t)
	main := filepath.Join(os.Getenv("HOME"), ".claude", "settings.json")
	if err := os.Remove(main); err != nil {
		t.Fatal(err)
	}
	add := accountResponse(t, run, 0, "account", "add", "claude", "work")
	settings := filepath.Join(dir, "claude", "work", "settings.json")
	if err := os.WriteFile(settings, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	simulateAccountSignIn(t, add, "work")
	list := accountResponse(t, run, 0, "account")["accounts"].([]any)
	if list[1].(map[string]any)["status"] != "waiting_for_sign_in" || list[1].(map[string]any)["sign_in"] != nil {
		t.Fatalf("signed-in account with its own settings: %v", list)
	}
	ready := accountResponse(t, run, 0, "account", "add", "claude", "work")
	if ready["status"] != "ready" {
		t.Fatalf("add: %v", ready)
	}
	if err := os.WriteFile(main, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	conflict := accountResponse(t, run, 1, "account", "add", "claude", "work")["error"].(map[string]any)
	if conflict["code"] != "account_unusable" || !strings.Contains(conflict["message"].(string), settings) {
		t.Fatalf("settings conflict: %v", conflict)
	}
	list = accountResponse(t, run, 0, "account")["accounts"].([]any)
	work := list[1].(map[string]any)
	if work["status"] != "unavailable" || !strings.Contains(work["warning"].(string), settings) {
		t.Fatalf("settings conflict in list: %v", work)
	}
}

func TestAccountDoctorAdvice(t *testing.T) {
	dir, run := accountCLI(t)
	doctor := func() engine.DoctorCheck {
		t.Helper()
		_, raw := run("doctor")
		var report engine.DoctorReport
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatalf("doctor: %s", raw)
		}
		for _, check := range report.Checks {
			if check.Check == "account" && check.Name == "claude (work)" {
				return check
			}
		}
		t.Fatalf("missing doctor account check: %s", raw)
		return engine.DoctorCheck{}
	}
	add := accountResponse(t, run, 0, "account", "add", "claude", "work")
	command := add["sign_in"].(string)
	if check := doctor(); !strings.Contains(check.Do, "haro account add") || !strings.HasSuffix(check.Do, command) {
		t.Errorf("finish-registration advice: %+v", check)
	}
	simulateAccountSignIn(t, add, "work")
	accountResponse(t, run, 0, "account", "add", "claude", "work")
	folder := filepath.Join(dir, "claude", "work")
	if err := os.Remove(filepath.Join(folder, "work")); err != nil {
		t.Fatal(err)
	}
	if check := doctor(); !strings.HasSuffix(check.Do, command) && !strings.Contains(check.Do, "`"+command+"`") {
		t.Errorf("signed-out advice: %+v", check)
	}
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	private := "chmod 700 '" + strings.ReplaceAll(folder, "'", "'\"'\"'") + "'"
	if check := doctor(); check.Status != "warning" || !strings.Contains(check.Do, private) {
		t.Errorf("private-folder advice: %+v", check)
	}
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "simulated")
	if check := doctor(); check.Status != "warning" || !strings.Contains(check.Do, "Unset ANTHROPIC_API_KEY") {
		t.Errorf("shared sign-in advice: %+v", check)
	}
	settings := filepath.Join(folder, "settings.json")
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if check := doctor(); check.Status != "warning" || !strings.Contains(check.Do, "Move "+settings) {
		t.Errorf("settings conflict advice: %+v", check)
	}
}

func TestAccountConcurrentAdd(t *testing.T) {
	_, run := accountCLI(t)
	var pending sync.WaitGroup
	for _, alias := range []string{"one", "two", "three", "four"} {
		pending.Go(func() {
			if code, out := run("account", "add", "claude", alias); code != 0 {
				t.Errorf("add %s: %s", alias, out)
			}
		})
	}
	pending.Wait()
	list := accountResponse(t, run, 0, "account")["accounts"].([]any)
	if len(list) != 5 {
		t.Fatalf("lost an account: %v", list)
	}
}
