package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/statefile"
)

const (
	accountReady   = "ready"
	accountWaiting = "waiting_for_sign_in"
	accountMissing = "missing"
	accountOut     = "signed_out"
)

type savedAccount struct {
	CLI    string `json:"cli"`
	Alias  string `json:"alias"`
	Folder string `json:"folder"`
	Use    string `json:"use"`
	Ready  bool   `json:"ready"`
}

type accountView struct {
	CLI     string `json:"cli"`
	Account string `json:"account"`
	Status  string `json:"status"`
	Use     string `json:"use,omitempty"`
	SignIn  string `json:"sign_in,omitempty"`
	Shell   string `json:"shell,omitempty"`
	Note    string `json:"note,omitempty"`
	Setup   string `json:"setup,omitempty"`
	Warning string `json:"warning,omitempty"`
	advice  string
}

func accountCommandShell() string {
	if runtime.GOOS == "windows" {
		return "PowerShell"
	}
	return ""
}

type Accounts struct {
	dir    string
	home   string
	agents map[string]agent.Adapter
	engine *Engine // steps use their configured binary and environment
}

// LocalAccounts locates the user's account registry without opening a project.
func LocalAccounts(agents map[string]agent.Adapter) (Accounts, error) {
	worktrees, err := worktreesHome()
	if err != nil {
		return Accounts{}, accountStoreError()
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return Accounts{}, accountStoreError()
	}
	return Accounts{dir: filepath.Join(filepath.Dir(worktrees), "accounts"), home: home, agents: agents}, nil
}

var accountAlias = regexp.MustCompile(`^[a-z0-9-]{1,30}$`)

func validAccountAlias(alias string) bool {
	return alias != "main" && accountAlias.MatchString(alias) && filepath.IsLocal(alias)
}

func validAccountUse(use string) bool { return use == "ask" || use == "automatic" }

func accountStoreError() *Error {
	return fail("account_store_unavailable", "Cannot read or update Haro's local account registry. Check the accounts folder and accounts.json.")
}

func (a Accounts) adapter(cli string) (agent.AccountCLI, error) {
	if adapter, ok := a.agents[cli].(agent.AccountCLI); ok {
		return adapter, nil
	}
	return nil, fail("account_not_supported", "Other accounts need Claude Code 2.1.317 or later.")
}

func (a Accounts) query(ctx context.Context, cli, folder string, adapter agent.AccountCLI) agent.CLIQuery {
	return agent.CLIQuery{Run: func(overrides map[string]string, args []string, talk func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
		env := a.environment(cli)
		binary := a.agents[cli].Binary()
		if a.engine != nil {
			binary = a.engine.cliBinary(cli)
		}
		for name, value := range overrides {
			env = append(env, name+"="+value)
		}
		if folder == "" {
			env = adapter.AccountMainEnv(env, a.home, a.dir)
		} else {
			env = adapter.AccountEnv(env, folder)
		}
		return runCLI(ctx, binary, a.home, env, args, talk)
	}}
}

func (a Accounts) environment(cli string) []string {
	env := gitrepo.CleanEnv()
	if a.engine != nil {
		for name, value := range a.engine.cfg.Harnesses[cli].Env {
			if !strings.HasPrefix(strings.ToUpper(name), "HARO_KEY_") {
				env = append(env, name+"="+value)
			}
		}
	}
	return env
}

func accountVersion(query agent.CLIQuery, adapter agent.AccountCLI) error {
	version, err := query.Version()
	if err != nil || !agent.VersionAtLeast(version.Version, adapter.AccountMinimum()) {
		return fail("account_not_supported", "Other accounts need Claude Code 2.1.317 or later.")
	}
	return nil
}

var errAccountDirectoryMode = errors.New("account folder must have mode 0700")

func privateDirectory(path string, create bool) error {
	if create {
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fs.ErrPermission
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		return errAccountDirectoryMode
	}
	return nil
}

func (a Accounts) registry(ctx context.Context, create bool) ([]savedAccount, *lock.Lock, error) {
	if create {
		if err := os.MkdirAll(filepath.Dir(a.dir), 0o700); err != nil {
			return nil, nil, accountStoreError()
		}
	}
	err := privateDirectory(a.dir, create)
	if !create && errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, accountStoreError()
	}
	held, err := lock.Wait(ctx, filepath.Join(a.dir, "accounts.lock"))
	if err != nil {
		return nil, nil, accountStoreError()
	}
	rows, err := a.readRegistry()
	if err != nil {
		held.Release()
		return nil, nil, accountStoreError()
	}
	if create {
		// XDG_STATE_HOME may itself be in a Git checkout.
		if err := writeOnce(filepath.Join(a.dir, ".gitignore"), "*\n"); err != nil {
			held.Release()
			return nil, nil, accountStoreError()
		}
	}
	return rows, held, nil
}

func (a Accounts) readRegistry() ([]savedAccount, error) {
	name := filepath.Join(a.dir, "accounts.json")
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		return nil, accountStoreError()
	}
	data, err := statefile.Read(name)
	if err != nil {
		return nil, err
	}
	var rows []savedAccount
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if _, err := a.adapter(row.CLI); err != nil || !validAccountAlias(row.Alias) || !validAccountUse(row.Use) {
			return nil, accountStoreError()
		}
		folder := filepath.Join(a.dir, row.CLI, row.Alias)
		if row.Folder != folder || seen[folder] {
			return nil, accountStoreError()
		}
		seen[folder] = true
	}
	return rows, nil
}

func (a Accounts) save(rows []savedAccount) error {
	data, err := json.MarshalIndent(rows, "", "  ")
	if err == nil {
		err = writeAtomic(filepath.Join(a.dir, "accounts.json"), string(data)+"\n", statefile.Rename)
	}
	if err != nil {
		return accountStoreError()
	}
	return nil
}

// A local settings file is allowed when there are no main settings to link.
func accountSettings(source, folder string, create bool) error {
	if filepath.Dir(source) == folder {
		return fs.ErrInvalid
	}
	dest := filepath.Join(folder, "settings.json")
	target, err := os.Readlink(dest)
	if err == nil && target == source {
		return nil
	}
	_, sourceErr := os.Stat(source)
	if errors.Is(sourceErr, fs.ErrNotExist) {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if info, err := os.Lstat(dest); err == nil && info.Mode().IsRegular() {
			return nil
		}
		return fs.ErrInvalid
	}
	if sourceErr != nil {
		return sourceErr
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fs.ErrExist
	}
	if !create {
		return fs.ErrNotExist
	}
	return os.Symlink(source, dest)
}

func settingsConflict(row savedAccount) *Error {
	return fail("account_unusable", "Cannot link the main settings.json for %q. Move %s away, then run haro account add again.", row.Alias, filepath.Join(row.Folder, "settings.json"))
}

func (a Accounts) settings(row savedAccount, adapter agent.AccountCLI, create bool) error {
	source := adapter.AccountSettings(a.home, a.dir)
	env := os.Environ()
	if len(adapter.AccountMainEnv(env, a.home, a.dir)) < len(env) {
		target, err := os.Readlink(filepath.Join(row.Folder, "settings.json"))
		if err == nil && filepath.IsAbs(target) && filepath.Base(target) == "settings.json" {
			rel, err := filepath.Rel(agent.Real(a.dir), agent.Real(filepath.Dir(target)))
			if err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
				source = target
			}
		}
	}
	return accountSettings(source, row.Folder, create)
}

func (a Accounts) check(ctx context.Context, row savedAccount, adapter agent.AccountCLI) (accountView, error) {
	view := accountView{CLI: row.CLI, Account: row.Alias, Use: row.Use, Status: "unavailable"}
	for _, dir := range []string{filepath.Dir(row.Folder), row.Folder} {
		if err := privateDirectory(dir, false); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				view.Status = accountMissing
				return view, nil
			}
			if errors.Is(err, errAccountDirectoryMode) {
				view.advice = fmt.Sprintf("Make this folder private with `chmod 700 '%s'`.", strings.ReplaceAll(dir, "'", "'\"'\"'"))
			}
			return view, fail("account_unusable", "Cannot use %q. Check that its account folder is private.", row.Alias)
		}
	}
	if err := a.settings(row, adapter, false); errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrInvalid) {
		view.advice = fmt.Sprintf("Move %s away before adding the account again.", filepath.Join(row.Folder, "settings.json"))
		return view, settingsConflict(row)
	} else if err != nil {
		return view, fail("account_unusable", "Cannot use %q. Restore the link to the main settings.json with haro account add.", row.Alias)
	}
	main := a.query(ctx, row.CLI, "", adapter)
	if err := accountVersion(main, adapter); err != nil {
		return view, err
	}
	var info agent.AccountStatus
	err := adapter.CheckAccountEnv(a.environment(row.CLI))
	if err == nil {
		if a.engine != nil {
			main = agent.CLIQuery{} // execution needs sign-in status only
		}
		info, err = adapter.CheckAccount(a.query(ctx, row.CLI, row.Folder, adapter), row.Folder, main)
	}
	switch {
	case errors.Is(err, agent.ErrAccountFixed):
		view.advice = "Unset ANTHROPIC_API_KEY before using an additional account."
		return view, fail("account_fixed", "ANTHROPIC_API_KEY already signs in Claude Code, so every folder would use that account.")
	case errors.Is(err, agent.ErrAccountAuthMethod):
		view.advice = "Disable the shared sign-in method in the environment or Claude Code settings."
		return view, fail("account_fixed", "Claude Code is already using a shared sign-in method, so every folder would use that account.")
	case err != nil:
		return view, fail("account_unusable", "Cannot check whether %q is signed in. Run haro account add again.", row.Alias)
	}
	if !info.SignedIn {
		view.Status, view.SignIn = accountOut, adapter.AccountCommand(row.Folder, true)
		view.Shell = accountCommandShell()
		return view, nil
	}
	view.Status, view.Warning = accountReady, info.Warning
	return view, nil
}

func checkAccountAlias(alias string) error {
	if !validAccountAlias(alias) {
		return fail("invalid_argument", "An alias has 1 to 30 lowercase letters, digits or hyphens, and is not \"main\".")
	}
	return nil
}

func (a Accounts) Add(parent context.Context, cli, alias string, use *string) (any, error) {
	if err := checkAccountAlias(alias); err != nil {
		return nil, err
	}
	if use != nil && !validAccountUse(*use) {
		return nil, fail("invalid_argument", "--use must be automatic or ask.")
	}
	adapter, err := a.adapter(cli)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	rows, held, err := a.registry(ctx, true)
	if err != nil {
		return nil, err
	}
	defer held.Release()

	row := savedAccount{CLI: cli, Alias: alias, Folder: filepath.Join(a.dir, cli, alias), Use: "ask"}
	index := slices.IndexFunc(rows, func(row savedAccount) bool { return row.CLI == cli && row.Alias == alias })
	if index >= 0 {
		row = rows[index]
	}
	if use != nil {
		row.Use = *use
	}
	for _, dir := range []string{filepath.Dir(row.Folder), row.Folder} {
		if err := privateDirectory(dir, true); err != nil {
			return nil, fail("account_unusable", "Cannot use %q. Check that its account folder is private.", row.Alias)
		}
	}
	if err := a.settings(row, adapter, true); errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrInvalid) {
		return nil, settingsConflict(row)
	} else if err != nil {
		return nil, fail("account_unusable", "Cannot link the main settings.json for %q. Check the account folder and try again.", row.Alias)
	}
	view, err := a.check(ctx, row, adapter)
	if err != nil {
		return nil, err
	}
	if view.Status == accountMissing {
		return nil, fail("account_unusable", "The folder for %q is missing. Run haro account add again.", row.Alias)
	}
	row.Ready = view.Status == accountReady
	if index < 0 {
		rows = append(rows, row)
	} else {
		rows[index] = row
	}
	if err := a.save(rows); err != nil {
		return nil, err
	}
	if !row.Ready {
		view.Status = accountWaiting
		view.Note = "Check that the terms of your accounts allow this use: you are responsible for them."
		view.Setup = "Only settings.json is shared. Set up personal instructions, skills, plugins, MCP servers and memory separately if you need them."
	}
	return view, nil
}

func (a Accounts) Remove(parent context.Context, cli, alias string) (any, error) {
	if err := checkAccountAlias(alias); err != nil {
		return nil, err
	}
	adapter, err := a.adapter(cli)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	rows, held, err := a.registry(ctx, false)
	if err != nil {
		return nil, err
	}
	if held != nil {
		defer held.Release()
	}
	index := slices.IndexFunc(rows, func(row savedAccount) bool { return row.CLI == cli && row.Alias == alias })
	if index < 0 {
		return nil, fail("account_not_found", "There is no account %q of %s. See haro account.", alias, cli)
	}
	folder := rows[index].Folder
	if err := a.save(slices.Delete(rows, index, index+1)); err != nil {
		return nil, err
	}
	answer := map[string]string{"cli": cli, "removed": alias, "folder": folder, "sign_out": adapter.AccountCommand(folder, false)}
	if shell := accountCommandShell(); shell != "" {
		answer["shell"] = shell
	}
	return answer, nil
}

func (a Accounts) snapshot(ctx context.Context) ([]savedAccount, error) {
	if _, err := os.Lstat(filepath.Join(a.dir, "accounts.lock")); errors.Is(err, fs.ErrNotExist) {
		// A read-only command never creates a lock in an unused store.
		if err := privateDirectory(a.dir, false); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, nil
			}
			return nil, accountStoreError()
		}
		rows, err := a.readRegistry()
		if err != nil {
			return nil, accountStoreError()
		}
		return rows, nil
	}
	rows, held, err := a.registry(ctx, false)
	if held != nil {
		held.Release()
	}
	return rows, err
}

func (a Accounts) registeredView(ctx context.Context, row savedAccount) accountView {
	adapter, _ := a.adapter(row.CLI) // validated when reading the registry
	view, err := a.check(ctx, row, adapter)
	if err != nil {
		view.Warning = err.Error()
	}
	if !row.Ready && (view.Status == accountReady || view.Status == accountOut) {
		view.Status = accountWaiting
		if view.SignIn == "" {
			view.Warning = "Sign-in found. Run haro account add again to finish adding this account."
		}
	}
	return view
}

func (a Accounts) List(parent context.Context) (any, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	rows, err := a.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	views := []accountView{}
	for cli, harness := range a.agents {
		if adapter, ok := harness.(agent.AccountCLI); ok {
			view := accountView{CLI: cli, Account: "main", Status: "unavailable"}
			main := a.query(ctx, cli, "", adapter)
			if err := accountVersion(main, adapter); err == nil {
				if info, err := adapter.CheckAccount(main, "", agent.CLIQuery{}); err == nil {
					view.Status = accountOut
					if info.SignedIn {
						view.Status = accountReady
					}
				}
			}
			views = append(views, view)
		}
	}
	for _, row := range rows {
		views = append(views, a.registeredView(ctx, row))
	}
	return map[string]any{"accounts": views}, nil
}

func doctorAccounts(parent context.Context, agents map[string]agent.Adapter) []DoctorCheck {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	accounts, err := LocalAccounts(agents)
	var rows []savedAccount
	if err == nil {
		rows, err = accounts.snapshot(ctx)
	}
	if err != nil {
		return []DoctorCheck{{Check: "accounts", Status: doctorWarning, Found: err.Error(), Do: "Check haro account."}}
	}
	var checks []DoctorCheck
	for _, row := range rows {
		view := accounts.registeredView(ctx, row)
		status := doctorWarning
		var advice string
		run := "Run"
		if view.Shell != "" {
			run += " in " + view.Shell
		}
		if view.advice != "" {
			advice = view.advice
		} else if view.SignIn != "" && view.Status == accountWaiting {
			advice = "After signing in, finish adding the account with haro account add. " + run + " " + view.SignIn
		} else if view.SignIn != "" {
			advice = run + " " + view.SignIn
		} else {
			advice = fmt.Sprintf("Run haro account add %s %s.", row.CLI, row.Alias)
		}
		found := view.Status
		if view.Status == accountOut {
			found = "signed out"
		}
		if view.Warning != "" {
			found = view.Warning
		} else if view.Status == accountReady {
			status, advice = doctorOK, ""
		}
		checks = append(checks, DoctorCheck{Check: "account", Name: row.CLI + " (" + row.Alias + ")", Status: status, Found: found, Do: advice})
	}
	return checks
}
