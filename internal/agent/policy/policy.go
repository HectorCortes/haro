// Package policy decides on the shell commands of an agent whose CLI asks Haro
// before running them.
//
// Git commands are not controlled with rules: those compare text, so quotes or
// another way to write a path avoid them, and they stop ordinary commands that
// only mention something. Haro decides on each command instead, and also on
// mkdir then.
package policy

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// Policy is what the hook needs to know about the execution. It travels in the
// command of the hook, so what is added is left out when it is not used.
type Policy struct {
	Worktree, Checkout, Scratch string
	Git                         []string
	Access                      []agent.Access
	// Edit is true when the agent can change any file of the worktree.
	Edit bool
	// Ask is true when Haro decides on git and mkdir.
	Ask bool
	// Approved has the digest of each command that the user approved. They are
	// not written as rules, where some characters would allow other commands.
	Approved []string
	// ApprovedParts identifies the simple commands in them that say all they do.
	ApprovedParts []string
	// Any and Forbid are Invocation.AnyCommand and Invocation.Forbid.
	Any    bool
	Forbid []string
	// Allow has the patterns of commands that can run, where * is any text. It is
	// for a CLI without rules of its own.
	Allow []string `json:",omitempty"`
	// Reads lets commands that only read run inside the folders of the step, for a
	// CLI without tools to read files.
	Reads bool `json:",omitempty"`
	// Consult checks the options of the additional default git read commands.
	Consult bool `json:",omitempty"`
}

// New returns the policy of an invocation, with the git commands it allows.
func New(in agent.Invocation, git []string, edit, ask bool) Policy {
	p := Policy{Worktree: in.Worktree, Checkout: in.Checkout, Scratch: in.Scratch, Git: git, Access: in.Access, Edit: edit, Ask: ask, Any: in.AnyCommand, Forbid: in.Forbid, Consult: agent.DefaultGit(in.Git)}
	for _, c := range in.Commands {
		p.Approved = append(p.Approved, digest(c.Command))
		shell.Each(in.Worktree, c.Command, false, func(c shell.Simple) {
			if c.Plain {
				p.ApprovedParts = append(p.ApprovedParts, part(c))
			}
		})
	}
	return p
}

// Encode writes the policy as one argument.
func (p Policy) Encode() string {
	data, _ := json.Marshal(p)
	return Encode(data)
}

// Encode writes data as one argument.
func Encode(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

// Decode reads an argument written by Encode into v.
func Decode(arg string, v any) error {
	data, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil {
		return errors.New("the policy of the hook cannot be read")
	}
	return json.Unmarshal(data, v)
}

func digest(command string) string {
	sum := sha256.Sum256([]byte(command))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ApprovedLine reports whether the user approved this exact text, and it runs in
// a folder of the agent.
func (p Policy) ApprovedLine(cwd, command string) bool {
	real := agent.Real(cwd)
	return slices.Contains(p.Approved, digest(command)) && (inside(real, p.Worktree) || p.scratch(real))
}

// Command decides on a line run in cwd. It allows what the user approved, with
// the same text and in the agent's folders, and what it understands in full, and
// denies what the project forbids and reading the user's checkout. Otherwise the
// decision is "": the rules of the CLI decide, or the command does not run. In
// that case outside has the folders without which it would be allowed. With
// noSandbox, the command leaves the sandbox of a CLI that has one.
func (p Policy) Command(cwd, command string, noSandbox bool) (decision, reason string, outside []string) {
	if !noSandbox && p.ApprovedLine(cwd, command) {
		return "allow", "The user approved this command", nil
	}
	if why := p.forbidden(cwd, command, false); why != "" {
		return "deny", why, nil
	}
	if p.Ask {
		decision, reason = p.decide(cwd, command)
	}
	if decision == "" && p.Any && !noSandbox {
		decision, reason = "allow", "The project allows any command"
	}
	if decision == "" && (len(p.Allow) > 0 || p.Reads) {
		return p.listed(cwd, command)
	}
	return decision, reason, nil
}

func (p Policy) decide(cwd, command string) (decision, reason string) {
	commands, sure := parse(command)
	cwd = agent.Real(cwd)
	found := false
	for i, words := range commands {
		for len(words) > 0 && shell.Assignment.MatchString(words[0]) {
			words, sure = words[1:], false
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd":
			dir := cwd
			if len(words) == 2 {
				dir = shell.Resolve(cwd, words[1])
			}
			// Only as the first command is it certain to run.
			if info, err := os.Stat(dir); i > 0 || len(words) != 2 || strings.HasPrefix(words[1], "-") || err != nil || !info.IsDir() || !inside(dir, p.Worktree) && !p.scratch(dir) ||
				strings.Contains(words[1], "..") { // shells follow links after them
				sure = false
			}
			cwd = dir
		case "git":
			found = true
			name, args, dir, ok := gitCall(words[1:], cwd)
			if (name == "diff" || name == "blame") && p.Checkout != "" && slices.ContainsFunc(append(paths(args, dir), dir), p.offLimits) {
				return "deny", "The folder " + p.Checkout + " belongs to the user and is off limits. Use the same file in your worktree."
			}
			if !ok || !p.ownRepository(dir) && !p.readCheckout(dir) || !p.allowed(name, args, dir) {
				sure = false
			}
		case "mkdir":
			found = true
			if !p.creates(words[1:], cwd) {
				sure = false
			}
		default:
			if !harmless(words) {
				sure = false
			}
		}
	}
	if found && sure {
		return "allow", "Haro allows consulting git and creating folders"
	}
	return "", ""
}

func (p Policy) scratch(path string) bool { return p.Scratch != "" && inside(path, p.Scratch) }

// creates reports whether mkdir, with these arguments, only creates folders
// where the agent can already create files.
func (p Policy) creates(args []string, cwd string) bool {
	folders, options := 0, true
	for _, a := range args {
		if options && strings.HasPrefix(a, "-") {
			if options = a != "--"; options && !slices.Contains([]string{"-p", "-v", "--parents", "--verbose"}, a) {
				return false
			}
			continue
		}
		folders++
		dir, base := shell.Resolve(cwd, a), p.Worktree
		if p.scratch(dir) {
			base = p.Scratch
		} else if !p.Edit || !inside(dir, p.Worktree) {
			return false
		}
		// With -p, the folders before ".." are created too, wherever they are.
		if slices.Contains(shell.Parts(a), "..") {
			return false
		}
		rel, _ := filepath.Rel(agent.Real(base), dir)
		if slices.ContainsFunc(shell.Parts(rel), func(name string) bool { return strings.EqualFold(name, ".git") }) {
			return false
		}
	}
	return folders > 0
}

func (p Policy) offLimits(path string) bool {
	return inside(path, p.Checkout) && !p.readable(path)
}

func (p Policy) readable(path string) bool {
	return inside(path, p.Worktree) || slices.ContainsFunc(p.Access, func(a agent.Access) bool { return inside(path, shell.Resolve(a.Path, ".")) })
}

// gitCall separates a git command from the options before it.
func gitCall(words []string, cwd string) (name string, args []string, dir string, ok bool) {
	dir, ok = cwd, true
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case w == "--no-pager":
		case w == "-C" && i+1 < len(words):
			i++
			ok = ok && !shell.Unknown(dir, words[i]) && literalGitArg(words[i])
			dir = shell.Resolve(dir, words[i])
		case slices.Contains([]string{"-c", "--git-dir", "--work-tree", "--namespace", "--config-env"}, w):
			i++ // its value
			ok = false
		case strings.HasPrefix(w, "-"):
			ok = false
		default:
			return w, words[i+1:], dir, ok
		}
	}
	return "", nil, dir, false
}

func (p Policy) allowed(name string, args []string, dir string) bool {
	if !slices.Contains(p.Git, name) {
		return false
	}
	if p.Consult && !slices.Contains(agent.GitRead, name) {
		return p.gitRead(name, args, dir)
	}
	if !slices.Contains(agent.GitRead, name) {
		return true
	}
	if slices.ContainsFunc(args, gitOutputOption) {
		return false
	}
	return !slices.ContainsFunc(paths(args, dir), func(path string) bool {
		return !p.readable(path)
	})
}

// Git accepts any abbreviation of --output, which writes to a file.
func gitOutputOption(arg string) bool {
	option, _, _ := strings.Cut(arg, "=")
	return len(option) > 2 && strings.HasPrefix("--output", option)
}

// paths returns every path the arguments could name.
func paths(args []string, dir string) []string {
	var found []string
	for _, a := range args {
		if a == "/dev/null" {
			continue
		}
		found = append(found, shell.Resolve(dir, a))
		if !strings.HasPrefix(a, "-") {
			continue
		}
		if _, value, ok := strings.Cut(a, "="); ok {
			found = append(found, shell.Resolve(dir, value))
		}
		// Short options can be together, and the last one have a value.
		for i := 2; i < len(a) && a[1] != '-'; i++ {
			found = append(found, shell.Resolve(dir, a[i:]))
		}
	}
	return found
}

// readCheckout reports whether git, run in dir, uses the user's checkout, and
// the agent can read all of it but not change it nor its configuration.
func (p Policy) readCheckout(dir string) bool {
	if p.Checkout == "" || agent.Real(p.Checkout) != dir || !p.readable(dir) {
		return false
	}
	return !slices.ContainsFunc(p.Access, func(a agent.Access) bool {
		return a.Mode == agent.Write && (inside(shell.Resolve(a.Path, "."), p.Checkout) || inside(dir, a.Path))
	})
}

// ownRepository reports whether git, run in dir, uses the repository of the
// worktree. Any other could have a configuration that makes git run programs,
// and the agent can write one.
func (p Policy) ownRepository(dir string) bool {
	root := agent.Real(p.Worktree)
	if !inside(dir, root) {
		return false
	}
	for ; dir != root; dir = filepath.Dir(dir) {
		for _, name := range []string{".git", "HEAD"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return false
			}
		}
	}
	link, err := os.ReadFile(filepath.Join(root, ".git"))
	at, ok := strings.CutPrefix(strings.TrimSpace(string(link)), "gitdir: ")
	return err == nil && ok && !inside(shell.Resolve(root, at), root)
}

func inside(path, dir string) bool {
	rel, err := filepath.Rel(agent.Real(dir), path)
	return err == nil && filepath.IsLocal(rel)
}

var (
	number  = regexp.MustCompile(`^([-+][a-z]*[0-9]*|[0-9]+)$`)
	letters = regexp.MustCompile(`^-[cnru]+$`)
	search  = regexp.MustCompile(`^-([EFcinovwx]+|[ABCm][0-9]+)$`)
)

// harmless accepts commands that can only print, or filter what they receive.
func harmless(words []string) bool {
	args := words[1:]
	other := func(ok *regexp.Regexp) int {
		n := 0
		for _, a := range args {
			if !ok.MatchString(a) {
				n++
			}
		}
		return n
	}
	switch words[0] {
	case "echo":
		return true
	case "cat":
		return len(args) == 0
	case "head", "tail", "wc":
		return other(number) == 0
	case "sort", "uniq":
		return other(letters) == 0
	case "grep":
		return other(search) == 1 && !strings.HasPrefix(args[len(args)-1], "-")
	}
	return false
}

// parse splits a line into simple commands and these into words, as a shell
// does. It is not sure when the line has anything a shell would transform or
// that this function does not know; the words are then an approximation.
func parse(line string) (commands [][]string, sure bool) {
	sure = true
	var words []string
	var word strings.Builder
	started, quoted := false, false
	endWord := func() {
		if started {
			words = append(words, word.String())
		}
		word.Reset()
		started, quoted = false, false
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
		}
		words = nil
	}
	for i := 0; i < len(line); i++ {
		c, rest := line[i], line[i+1:]
		switch {
		case c == '\'':
			started, quoted = true, true
			end := strings.IndexByte(rest, '\'')
			if end < 0 {
				return commands, false
			}
			word.WriteString(rest[:end])
			i += end + 1
		case c == '"':
			started, quoted = true, true
			for i++; i < len(line) && line[i] != '"'; i++ {
				switch {
				case line[i] == '\\' && i+1 < len(line) && strings.IndexByte("\"\\$`", line[i+1]) >= 0:
					i++
				case line[i] == '\\' && i+1 < len(line) && line[i+1] == '\n', line[i] == '`', line[i] == '!',
					line[i] == '$' && i+1 < len(line) && line[i+1] != '"' && line[i+1] != ' ':
					sure = false
				}
				word.WriteByte(line[i])
			}
			if i >= len(line) {
				return commands, false
			}
		case c == '\\':
			if rest == "" || rest[0] == '\n' {
				sure = false
				continue
			}
			started, quoted = true, true
			word.WriteByte(rest[0])
			i++
		case c == ' ' || c == '\t':
			endWord()
		case c == '\n' || c == ';':
			endCommand()
		case c == '&' && strings.HasPrefix(rest, "&"):
			endCommand()
			i++
		case c == '|' && !strings.HasPrefix(rest, "|") && !strings.HasPrefix(rest, "&"):
			endCommand()
			if last := len(commands) - 1; last >= 0 && commands[last][0] == "cd" {
				sure = false // it runs in a shell of its own
			}
		case c == '>' && word.String() == "2" && !quoted && discard.MatchString(rest):
			word.Reset()
			started = false
			i += len(discard.FindStringSubmatch(rest)[1])
		case strings.IndexByte("&|<>()", c) >= 0:
			sure = false
			endWord()
		case c == '~' && !started:
			home, err := os.UserHomeDir()
			if err != nil || (rest != "" && strings.IndexByte("/ \t\n;", rest[0]) < 0) {
				sure = false
				home = "~"
			}
			started = true
			word.WriteString(home)
		case c == '@' && revision.MatchString(rest):
			started = true
			n := len(revision.FindString(rest))
			word.WriteString(line[i : i+1+n])
			i += n
		case c == '~' && word.Len() == 0, (c == '#' || c == '=') && !started, strings.IndexByte("$`*?[]!", c) >= 0, c < ' ', c == 0x7f,
			c == '~' && strings.HasSuffix(word.String(), "="), c == '~' && strings.HasSuffix(word.String(), ":"),
			c == '{', c == '}':
			sure = false
			fallthrough
		default:
			started = true
			word.WriteByte(c)
		}
	}
	endCommand()
	return commands, sure
}

// discard matches what follows "2>" when errors are merged or thrown away.
var discard = regexp.MustCompile(`^(&1|\s*/dev/null)(?:[\s;|]|$)`)

// revision matches what follows "@" in revisions such as HEAD@{1}. Shells
// transform other braces.
var revision = regexp.MustCompile(`^\{[A-Za-z0-9-]+\}`)
