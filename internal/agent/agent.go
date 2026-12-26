// Package agent defines what Haro needs from an agent CLI. Everything
// specific to one CLI lives in its own subpackage.
package agent

// Invocation is what a CLI needs to run one prompt.
type Invocation struct {
	Model  string
	Effort string
	Agent  string
	Allow  []string
	// Worktree is the folder the agent works in.
	Worktree string
	// Checkout is the user's own folder, which the agent must not reach, or
	// "" when it cannot be blocked.
	Checkout string
}

// Result is what a CLI reported.
type Result struct {
	// Finished is true only when the CLI said it reached the end of its work.
	Finished  bool
	Text      string
	SessionID string
	Failure   string
	// Denials lists the actions the CLI refused for lack of permission.
	Denials []string
	// DeniedFiles has the path of the denials that were about one file or
	// folder and not, for example, a command.
	DeniedFiles map[string]string
	CostUSD     float64
	// Models lists the models that answered, in order of appearance. It is
	// empty when the CLI does not say.
	Models []string
}

// Parser reads the CLI's output line by line.
type Parser interface {
	Line(line []byte)
	// Diagnostic receives each line of standard error.
	Diagnostic(line []byte)
	// Blocked returns why the CLI cannot continue although it is still
	// running, or "". It is called after each Diagnostic.
	Blocked() string
	Result() Result
}

// Adapter translates between Haro and one agent CLI. The prompt is always
// passed on standard input.
type Adapter interface {
	Binary() string
	// Check rejects settings the CLI cannot honor.
	Check(Invocation) error
	Args(Invocation) []string
	NewParser() Parser
}
