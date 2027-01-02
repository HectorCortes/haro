package agent

import "errors"

// AccountCLI is an optional capability for CLIs that support separate sign-ins.
// Account checks return only a status and a warning safe to show to the caller.
type AccountCLI interface {
	AccountMinimum() string
	AccountSettings(home, accounts string) string
	AccountMainEnv(env []string, home, accounts string) []string
	AccountCommand(folder string, signIn bool) string
	AccountEnv(env []string, folder string) []string
	CheckAccountEnv(env []string) error
	CheckAccount(query CLIQuery, folder string, main CLIQuery) (AccountStatus, error)
}

type AccountStatus struct {
	SignedIn bool
	Warning  string
}

var (
	ErrAccountFixed      = errors.New("the environment already selects an account")
	ErrAccountAuthMethod = errors.New("the CLI is using a shared sign-in method")
	ErrAccountStatus     = errors.New("the CLI did not report the account's sign-in status")
)
