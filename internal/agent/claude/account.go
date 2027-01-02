package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

func (Adapter) AccountMinimum() string { return authMinimum }

func accountConfigPath(home, config string) string {
	if !filepath.IsAbs(config) {
		return filepath.Join(home, config)
	}
	return config
}

func haroAccountConfig(home, accounts, config string) bool {
	if config == "" {
		return false
	}
	rel, err := filepath.Rel(agent.Real(accounts), agent.Real(filepath.Clean(accountConfigPath(home, config))))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (Adapter) AccountSettings(home, accounts string) string {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" || haroAccountConfig(home, accounts, config) {
		config = ".claude"
	}
	config = accountConfigPath(home, config)
	return filepath.Join(config, "settings.json")
}

func (Adapter) AccountMainEnv(env []string, home, accounts string) []string {
	var config string
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, "CLAUDE_CONFIG_DIR") {
			config = value
		}
	}
	if !haroAccountConfig(home, accounts, config) {
		return env
	}
	var out []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(name, "CLAUDE_CONFIG_DIR") {
			out = append(out, entry)
		}
	}
	return out
}

func (Adapter) AccountCommand(folder string, signIn bool) string {
	action := "logout"
	if signIn {
		action = "login"
	}
	if runtime.GOOS == "windows" {
		return "& { $previous = $env:CLAUDE_CONFIG_DIR; try { $env:CLAUDE_CONFIG_DIR='" +
			strings.ReplaceAll(folder, "'", "''") + "'; claude auth " + action +
			" } finally { $env:CLAUDE_CONFIG_DIR = $previous } }"
	}
	return "CLAUDE_CONFIG_DIR='" + strings.ReplaceAll(folder, "'", "'\"'\"'") + "' claude auth " + action
}

func (Adapter) AccountEnv(env []string, folder string) []string {
	if folder == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		identity := (strings.HasPrefix(name, "CLAUDE_") || strings.HasPrefix(name, "ANTHROPIC_")) && strings.Contains(name, "EMAIL")
		if name != "CLAUDE_CONFIG_DIR" && !identity {
			out = append(out, entry)
		}
	}
	return append(out, "CLAUDE_CONFIG_DIR="+folder)
}

type authStatus struct {
	LoggedIn  *bool  `json:"loggedIn"`
	Method    string `json:"authMethod"`
	Email     string `json:"email"`
	Org       string `json:"orgId"`
	Directory string `json:"configDirectory"`
}

func readAuthStatus(q agent.CLIQuery, status any) error {
	out, err := q.Run(map[string]string{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}, []string{"auth", "status", "--json"}, nil)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return agent.ErrAccountStatus
	}
	// A failed CLI can append diagnostics after the JSON. Never return them.
	if json.NewDecoder(bytes.NewReader(out)).Decode(status) != nil {
		return agent.ErrAccountStatus
	}
	return nil
}

func (Adapter) CheckAccountEnv(env []string) error {
	active := make(map[string]bool)
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
		}
		switch name {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN":
			active[name] = value != ""
		case "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY":
			active[name] = value != "" && value != "0" && !strings.EqualFold(value, "false")
		}
	}
	if active["ANTHROPIC_API_KEY"] {
		return agent.ErrAccountFixed
	}
	if active["ANTHROPIC_AUTH_TOKEN"] || active["CLAUDE_CODE_OAUTH_TOKEN"] ||
		active["CLAUDE_CODE_USE_BEDROCK"] || active["CLAUDE_CODE_USE_VERTEX"] || active["CLAUDE_CODE_USE_FOUNDRY"] {
		return agent.ErrAccountAuthMethod
	}
	return nil
}

func (Adapter) CheckAccount(q agent.CLIQuery, folder string, main agent.CLIQuery) (agent.AccountStatus, error) {
	var status authStatus
	if err := readAuthStatus(q, &status); err != nil || status.LoggedIn == nil {
		return agent.AccountStatus{}, agent.ErrAccountStatus
	}
	if !*status.LoggedIn {
		return agent.AccountStatus{}, nil
	}
	info := agent.AccountStatus{SignedIn: true}
	if folder == "" {
		return info, nil
	}
	if status.Method != "claude.ai" {
		return agent.AccountStatus{}, agent.ErrAccountAuthMethod
	}
	if status.Directory != "" && filepath.Clean(status.Directory) != folder {
		return agent.AccountStatus{}, agent.ErrAccountStatus
	}
	var primary authStatus
	if main.Run != nil && readAuthStatus(main, &primary) == nil && primary.LoggedIn != nil && *primary.LoggedIn {
		switch {
		case status.Email != "" && strings.EqualFold(status.Email, primary.Email):
			info.Warning = "This is the same account as main and shares its quota. Sign in again with the other one."
		case status.Org != "" && status.Org == primary.Org:
			info.Warning = "This account is in the same organization as main and may share its quota."
		}
	}
	return info, nil
}
