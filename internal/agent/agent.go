// Package agent defines what Haro needs from an agent CLI. Everything
// specific to one CLI lives in its own subpackage.
package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

// GitAll stands for every git command.
const GitAll = "all"

// GitReadMode selects the adapter's default read commands.
const GitReadMode = "read"

// GitRead are the git commands to consult the history and the changes.
var GitRead = []string{"log", "diff", "show", "status", "blame", "ls-files"}

// GitConsult adds commands whose options the hook checks individually.
var GitConsult = slices.Concat(GitRead, []string{
	"rev-parse", "merge-base", "ls-tree", "show-ref", "rev-list", "cat-file",
	"describe", "for-each-ref", "branch", "tag", "grep", "archive",
})

// DefaultGit reports whether the project selected the default read policy.
func DefaultGit(git []string) bool {
	return git == nil || slices.Equal(git, []string{GitReadMode})
}

// ScratchGitNote describes the exception applied by the Claude and Codex hooks.
const ScratchGitNote = " You can use Git in a repository inside scratch, including scripts that use variables or create and enter a repository. Haro asks when it can identify a change outside scratch, global or system Git configuration, or a copied .git file or link at the destination. The project's existing Git and forbidden command rules still apply."

// Ways to use a folder.
const (
	Read  = "read"
	Write = "write" // also allows reading
)

// Run is the mode of an Access that is a command.
const Run = "run"

// Access is a file or folder outside the worktree, and how it can be used, or a
// shell command.
type Access struct {
	Path string `yaml:"path" json:"path,omitempty"`
	Mode string `yaml:"access" json:"access"`
	// Command is the exact text of a command, or "" for a file or folder.
	Command string `yaml:"-" json:"command,omitempty"`
	// Parts are the simple commands in Command, for a CLI that decides on each.
	Parts []string `yaml:"-" json:"parts,omitempty"`
	// Link is another path to the same place, through a symbolic link, when
	// that is how it is used.
	Link string `yaml:"-" json:"link,omitempty"`
	// Also has the other paths of a denial that names several. The CLI may
	// already let the agent use some of them.
	Also []string `yaml:"-" json:"-"`
	// SearchPath is the explicit base of a search, which can also name a file.
	SearchPath string `yaml:"-" json:"-"`
	// MissingFolder is used to describe a new folder in the approval question.
	MissingFolder bool `yaml:"-" json:"-"`
}

// Paths returns every form of the path.
func (a Access) Paths() []string {
	if a.Link == "" {
		return []string{a.Path}
	}
	return []string{a.Path, a.Link}
}

// Invocation is what a CLI needs to run one prompt.
type Invocation struct {
	Model  string
	Effort string
	Agent  string
	Allow  []string
	// Git lists the git commands the agent may use, or only GitAll. It is nil
	// when the project does not say, and empty when it allows none.
	Git []string
	// AnyCommand lets the agent run any command except the ones in Forbid, the
	// git commands that Git leaves out and the ones that the rules of the CLI
	// name. It must ask the user about those.
	AnyCommand bool
	// Forbid has patterns of commands that need the user, where * is any text.
	Forbid []string
	// Rules is what the command of Inspector printed.
	Rules []byte
	// Haro is the path of this program, which a CLI can ask for permissions.
	Haro string
	// Worktree is the folder the agent works in.
	Worktree string
	// Checkout is the user's own folder, which the agent must not reach unless
	// Access includes it, or "" when it cannot be blocked.
	Checkout string
	// Access lists what the agent can use outside the worktree.
	Access []Access
	// Commands lists the commands that the user approved.
	Commands []Access
	// Scratch is a folder where the agent can always read and write, or "". It
	// is not part of Access because nobody approved it.
	Scratch string
	// Env is what the project adds to the environment.
	Env map[string]string
	// Environ is what the program of the attempt gets, once an account is
	// applied, or nil before that is known. Where an entry repeats, the last one
	// counts.
	Environ []string
	// NoPersonalSetup selects the adapter's reduced personal context.
	NoPersonalSetup bool
	// Session is the one to continue, or "" for a new one.
	Session string
	// Notes is the file where the hook of a CLI whose parser is a Noter writes
	// what it decides.
	Notes string
}

// Places returns everything the agent can use outside the worktree.
func (in Invocation) Places() []Access {
	if in.Scratch == "" {
		return in.Access
	}
	return append(slices.Clone(in.Access), Access{Path: in.Scratch, Mode: Write})
}

// Granted returns everything that was approved or declared.
func (in Invocation) Granted() []Access { return slices.Concat(in.Access, in.Commands) }

// Result is what a CLI reported.
type Result struct {
	// Finished is true only when the CLI said it reached the end of its work.
	Finished    bool
	Text        string
	SessionID   string
	Failure     string
	QuotaUsedUp *QuotaUsedUp
	// Denials lists the actions the CLI refused for lack of permission.
	Denials []string
	// Denied has the command, file or folder of the denials that name one. Its
	// mode is "" when the tool is not one that Access can allow.
	Denied map[string]Access
	// OnlyRead has the denials of tools that change nothing, although the CLI
	// can only be given access to write.
	OnlyRead map[string]bool
	// ByRule has the denials caused by a rule of the user or the project.
	ByRule map[string]bool
	// CostUSD is nil when the CLI does not report it.
	CostUSD *float64
	// Models lists the models that answered, in order of appearance. It is
	// empty when the CLI does not say.
	Models []string
	// Usage has what each model used. It is nil when the CLI does not say, and
	// empty when it says that nothing was used.
	Usage []Usage
	// UsagePartial is true when the CLI may have used more than it reported.
	UsagePartial bool
	// SessionUsage is true when Usage is what the whole session used, also in the
	// earlier attempts that it continues.
	SessionUsage bool
	// OtherTools lists the tools the CLI used that are not its own built-in ones.
	OtherTools []string
	// ToolsKnown is true when the CLI output makes OtherTools complete.
	ToolsKnown bool
}

// Usage is what one model used.
type Usage struct {
	// Model is "" when the CLI does not say which one answered.
	Model   string   `json:"model,omitempty"`
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// EstimatedCostUSD is what Haro calculates at list price when the CLI
	// reports no cost. It is not in CostUSD.
	EstimatedCostUSD *float64 `json:"estimated_cost_usd,omitempty"`
	Tokens           Tokens   `json:"tokens,omitempty"`
}

// Price is the official list price of a model, in USD per million tokens.
type Price struct {
	Input     float64 `yaml:"input"`
	Output    float64 `yaml:"output"`
	CacheRead float64 `yaml:"cache_read"`
	// CacheWrite is nil when writing to the cache costs as the input.
	CacheWrite *float64 `yaml:"cache_write"`
	// LongRequest is the input tokens over which one request costs more, or 0.
	LongRequest int64 `yaml:"-"`
}

// UnmarshalYAML requires the three rates, takes cache_write too and rejects
// other fields.
func (p *Price) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return errors.New("price must have input, output and cache_read")
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch n.Content[i].Value {
		case "input", "output", "cache_read", "cache_write":
		default:
			return fmt.Errorf("price has an unknown field %q", n.Content[i].Value)
		}
	}
	var rates struct {
		Input      *float64 `yaml:"input"`
		Output     *float64 `yaml:"output"`
		CacheRead  *float64 `yaml:"cache_read"`
		CacheWrite *float64 `yaml:"cache_write"`
	}
	if err := n.Decode(&rates); err != nil {
		return err
	}
	if rates.Input == nil || rates.Output == nil || rates.CacheRead == nil {
		return errors.New("price needs input, output and cache_read")
	}
	p.Input, p.Output, p.CacheRead, p.CacheWrite = *rates.Input, *rates.Output, *rates.CacheRead, rates.CacheWrite
	return nil
}

// Cost computes the list price of the tokens. It is false when one of the
// three required kinds is absent, because zero is not the same as missing.
// Tokens written to the cache count only if they were reported.
func (p Price) Cost(t Tokens) (float64, bool) {
	input, okInput := t[InputTokens]
	output, okOutput := t[OutputTokens]
	read, okRead := t[CacheReadTokens]
	if !okInput || !okOutput || !okRead {
		return 0, false
	}
	write := p.Input
	if p.CacheWrite != nil {
		write = *p.CacheWrite
	}
	return (float64(input)*p.Input + float64(output)*p.Output + float64(read)*p.CacheRead + float64(t[CacheWriteTokens])*write) / 1_000_000, true
}

// Pricer is an adapter whose CLI reports no cost, so Haro estimates it from
// the list price of its model. Overrides are the project's prices.
type Pricer interface {
	Price(model string, overrides map[string]Price) (Price, bool)
}

// Kinds of tokens. The input does not include the cached ones.
const (
	InputTokens      = "input"
	OutputTokens     = "output"
	CacheReadTokens  = "cache_read"
	CacheWriteTokens = "cache_write"
	// ReasoningTokens are the ones reported apart from the output.
	ReasoningTokens = "reasoning"
)

// Tokens counts tokens by kind. A kind that was not reported has no entry.
type Tokens map[string]int64

// Reported returns the counts that are not nil.
func Reported(counts map[string]*int64) Tokens {
	var t Tokens
	for kind, n := range counts {
		if n != nil {
			t = t.Plus(Tokens{kind: *n})
		}
	}
	return t
}

// Plus returns the sum of both, kind by kind.
func (t Tokens) Plus(other Tokens) Tokens {
	if len(t)+len(other) == 0 {
		return nil
	}
	sum := Tokens{}
	for _, counts := range []Tokens{t, other} {
		for kind, n := range counts {
			sum[kind] += n
		}
	}
	return sum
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

// ActivityParser reports whether the last output line was a sign of life and
// the name of a tool still running, if any.
type ActivityParser interface {
	Activity() (alive bool, tool string)
}

// ActivityTracker is updated as the parser reads each line.
type ActivityTracker struct {
	Alive bool
	tools map[string]string
}

func (a *ActivityTracker) Activity() (bool, string) {
	var tool string
	for _, name := range a.tools {
		if tool == "" || name < tool {
			tool = name
		}
	}
	return a.Alive, tool
}

func (a *ActivityTracker) StartTool(id, name string) {
	if id == "" {
		return
	}
	if a.tools == nil {
		a.tools = make(map[string]string)
	}
	if name == "" {
		name = "tool"
	}
	a.tools[id] = name
}

func (a *ActivityTracker) EndTool(id string) { delete(a.tools, id) }

// Noter is a parser that also receives the lines written to Invocation.Notes,
// each before the output that the CLI printed after it.
type Noter interface{ Note(line []byte) }

// Conversation is an Inspector whose CLI is asked through its standard input.
// Talk sends the requests to w and reads the answers from r, and returns what
// becomes Invocation.Rules.
type Conversation interface {
	Inspector
	Talk(in Invocation, r io.Reader, w io.Writer) ([]byte, error)
}

// Inspector is an adapter that needs to know the rules of its CLI.
type Inspector interface {
	// Inspect returns the arguments that print them, or nil if it does not need
	// them.
	Inspect(Invocation) []string
	// CheckRules reports whether Invocation.Rules can be used.
	CheckRules(Invocation) error
}

// Stopper is an adapter whose CLI has to be asked to stop, because only then
// it says what it used.
type Stopper interface{ AskToStop() }

// PersonalSetup is implemented by adapters that can reduce personal context
// while keeping the user's permissions and hooks.
type PersonalSetup interface{ SupportsNoPersonalSetup() }

// Hooker is an adapter whose CLI asks Haro for permissions, with
// "haro hook <harness> <arg>" and the request on standard input.
type Hooker interface {
	Hook(arg string, input []byte) []byte
}

// Adapter translates between Haro and one agent CLI. The prompt is always
// passed on standard input.
type Adapter interface {
	Binary() string
	Versions() Versions
	// Check rejects settings the CLI cannot honor.
	Check(Invocation) error
	Args(Invocation) []string
	// Git returns what Invocation.Git means for this CLI: nil if its own
	// configuration decides.
	Git(Invocation) []string
	// Env returns the variables to add to the environment.
	Env(Invocation) []string
	// Usable leaves out the access this CLI cannot limit as asked.
	Usable([]Access) []Access
	// Scratch reports whether this CLI can use Invocation.Scratch, and what the
	// agent must know about it, or "".
	Scratch(Invocation) (usable bool, note string)
	NewParser() Parser
}

// Real follows links in a path without "..", and keeps what does not exist.
func Real(path string) string {
	for range 40 { // links to nothing, that can form a loop
		if r, err := filepath.EvalSymlinks(path); err == nil {
			return r
		}
		to, err := os.Readlink(path)
		if err != nil {
			break
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(Real(filepath.Dir(path)), to)
		}
		path = to
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(Real(parent), filepath.Base(path))
}
