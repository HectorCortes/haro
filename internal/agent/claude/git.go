package claude

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// Git commands are not controlled with rules: those compare text, so quotes or
// another way to write a path avoid them, and they stop ordinary commands that
// only mention something. Claude Code asks Haro before each command instead, and
// Haro also decides on mkdir then.

// Git lets agents consult the history unless the project says otherwise.
func (Adapter) Git(in agent.Invocation) []string {
	if in.Git == nil {
		return agent.GitRead
	}
	return in.Git
}

// gitRules returns the rules for git, and whether Haro decides on commands.
func gitRules(in agent.Invocation) (allow, deny []string, ask bool) {
	git := (Adapter{}).Git(in)
	if len(git) == 0 {
		if in.Haro != "" {
			return nil, nil, false // the hook denies it, so that the user can approve one
		}
		return nil, []string{"Bash(git *)"}, false
	}
	if slices.Equal(git, []string{agent.GitAll}) {
		return []string{"Bash(git *)"}, nil, false
	}
	for _, c := range git {
		if !slices.Contains(agent.GitRead, c) {
			allow = append(allow, "Bash(git "+c+" *)")
		}
	}
	return allow, nil, true
}

// policy is what the hook needs to know about the execution.
type policy struct {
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
	// ApprovedParts has the digests of the simple commands in them.
	ApprovedParts []string
	// Any and Forbid are Invocation.AnyCommand and Invocation.Forbid.
	Any    bool
	Forbid []string
}

func digest(command string) string {
	sum := sha256.Sum256([]byte(command))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func hookArg(in agent.Invocation) string {
	_, _, ask := gitRules(in)
	p := policy{in.Worktree, in.Checkout, in.Scratch, (Adapter{}).Git(in), in.Access, editsWorktree(in), ask, nil, nil, in.AnyCommand, in.Forbid}
	for _, c := range in.Commands {
		p.Approved = append(p.Approved, digest(c.Command))
		commands, _ := parse(c.Command, true)
		for _, words := range commands {
			p.ApprovedParts = append(p.ApprovedParts, digest(strings.Join(words, "\x00")))
		}
	}
	data, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(data)
}

// hookSettings makes Claude Code run Haro before each command.
func hookSettings(in agent.Invocation) string {
	run := "'" + strings.ReplaceAll(filepath.ToSlash(in.Haro), "'", `'\''`) + "' hook claude " + hookArg(in)
	type obj = map[string]any
	data, _ := json.Marshal(obj{"hooks": obj{"PreToolUse": []obj{{
		"matcher": "Bash",
		"hooks":   []obj{{"type": "command", "command": run, "timeout": 10}},
	}}}})
	return string(data)
}

// Hook decides on one command. It approves the ones that the user approved, with
// the same text and in the agent's folders, and what it understands in full,
// and denies reading the user's checkout. Otherwise it answers nothing, and the
// project's rules decide.
func (Adapter) Hook(arg string, input []byte) []byte {
	var p policy
	var call struct {
		Cwd   string `json:"cwd"`
		Tool  string `json:"tool_name"`
		Input struct {
			Command   string `json:"command"`
			NoSandbox bool   `json:"dangerouslyDisableSandbox"`
		} `json:"tool_input"`
	}
	data, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil || json.Unmarshal(data, &p) != nil || json.Unmarshal(input, &call) != nil {
		return nil
	}
	if call.Tool != "Bash" || p.Worktree == "" || call.Cwd == "" {
		return nil
	}
	var decision, reason string
	if cwd := agent.Real(call.Cwd); slices.Contains(p.Approved, digest(call.Input.Command)) && !call.Input.NoSandbox && (inside(cwd, p.Worktree) || p.scratch(cwd)) {
		decision, reason = "allow", "The user approved this command"
	} else if why := p.forbidden(call.Cwd, call.Input.Command); why != "" {
		decision, reason = "deny", why
	} else {
		if p.Ask {
			decision, reason = p.decide(call.Cwd, call.Input.Command)
		}
		if decision == "" && p.Any && !call.Input.NoSandbox {
			decision, reason = "allow", "The project allows any command"
		}
	}
	if decision == "" {
		return nil
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason,
	}})
	return out
}

var assignment = regexp.MustCompile(`^\w+=`)

func (p policy) decide(cwd, command string) (decision, reason string) {
	commands, sure := parse(command, false)
	cwd = agent.Real(cwd)
	found := false
	for i, words := range commands {
		for len(words) > 0 && assignment.MatchString(words[0]) {
			words, sure = words[1:], false
		}
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd":
			dir := cwd
			if len(words) == 2 {
				dir = resolve(cwd, words[1])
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

// forbidden says why a command needs the user's approval, or "". It looks at the
// simple commands of a line and of the shells it starts, except the ones that the
// user approved, which can then be part of any line. Another program can still run anything: this is a reminder for the agent, not a barrier.
func (p policy) forbidden(cwd, command string) string {
	gitLimited := (p.Any || len(p.Git) == 0) && !slices.Equal(p.Git, []string{agent.GitAll})
	commands, _ := parse(command, true)
	for _, words := range commands {
		if p.Any && slices.Contains(p.ApprovedParts, digest(strings.Join(words, "\x00"))) {
			continue
		}
		for len(words) > 0 && (assignment.MatchString(words[0]) || slices.Contains(shellWords, words[0])) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		texts := []string{strings.Join(words, " ")}
		switch name := filepath.Base(words[0]); name {
		case "cd":
			if len(words) == 2 {
				cwd = resolve(cwd, words[1])
			}
		case "sh", "bash", "zsh":
			if i := slices.IndexFunc(words, func(w string) bool { return shellCommand.MatchString(w) }); i > 0 && i+1 < len(words) {
				if why := p.forbidden(cwd, words[i+1]); why != "" {
					return why
				}
			}
		case "git":
			sub, args, dir, _ := gitCall(words[1:], cwd)
			texts = append(texts, strings.Join(append([]string{"git", sub}, args...), " "))
			if gitLimited && sub != "" && !slices.Contains(p.Git, sub) && (!p.Any || !p.scratch(dir)) {
				return "The project does not allow git " + sub + " without the user's approval."
			}
		}
		for _, pattern := range p.Forbid {
			if slices.ContainsFunc(texts, func(t string) bool { return matchCommand(pattern, t) }) {
				return "The project forbids " + pattern + " without the user's approval."
			}
		}
	}
	return ""
}

// shellWords can go before a command.
var shellWords = []string{"if", "then", "elif", "else", "while", "until", "do", "time", "!", "{"}

var shellCommand = regexp.MustCompile(`^-[a-z]*c$`)

// matchCommand compares a command with a pattern as both CLIs do: * is any
// text, and at the end, after a space, it can also be nothing.
func matchCommand(pattern, command string) bool {
	end := ""
	if rest, ok := strings.CutSuffix(pattern, " *"); ok {
		pattern, end = rest, "( .*)?"
	}
	ok, _ := regexp.MatchString("(?s)^"+strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")+end+"$", command)
	return ok
}

func (p policy) scratch(path string) bool { return p.Scratch != "" && inside(path, p.Scratch) }

// creates reports whether mkdir, with these arguments, only creates folders
// where the agent can already create files.
func (p policy) creates(args []string, cwd string) bool {
	folders, options := 0, true
	for _, a := range args {
		if options && strings.HasPrefix(a, "-") {
			if options = a != "--"; options && !slices.Contains([]string{"-p", "-v", "--parents", "--verbose"}, a) {
				return false
			}
			continue
		}
		folders++
		dir, base := resolve(cwd, a), p.Worktree
		if p.scratch(dir) {
			base = p.Scratch
		} else if !p.Edit || !inside(dir, p.Worktree) {
			return false
		}
		// With -p, the folders before ".." are created too, wherever they are.
		if slices.Contains(parts(a), "..") {
			return false
		}
		rel, _ := filepath.Rel(agent.Real(base), dir)
		if slices.ContainsFunc(parts(rel), func(name string) bool { return strings.EqualFold(name, ".git") }) {
			return false
		}
	}
	return folders > 0
}

// parts splits a path into names.
func parts(path string) []string {
	return strings.FieldsFunc(filepath.ToSlash(path), func(c rune) bool { return c == '/' })
}

func (p policy) offLimits(path string) bool {
	return inside(path, p.Checkout) && !p.readable(path)
}

func (p policy) readable(path string) bool {
	return inside(path, p.Worktree) || slices.ContainsFunc(p.Access, func(a agent.Access) bool { return inside(path, resolve(a.Path, ".")) })
}

// gitCall separates a git command from the options before it.
func gitCall(words []string, cwd string) (name string, args []string, dir string, ok bool) {
	dir, ok = cwd, true
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case w == "--no-pager":
		case w == "-C" && i+1 < len(words):
			i++
			dir = resolve(dir, words[i])
		case strings.HasPrefix(w, "-"):
			ok = false
		default:
			return w, words[i+1:], dir, ok
		}
	}
	return "", nil, dir, false
}

func (p policy) allowed(name string, args []string, dir string) bool {
	if !slices.Contains(p.Git, name) {
		return false
	}
	if !slices.Contains(agent.GitRead, name) {
		return true
	}
	for _, a := range args {
		// Git accepts any abbreviation of --output, which writes to a file.
		option, _, _ := strings.Cut(a, "=")
		if len(option) > 2 && strings.HasPrefix("--output", option) {
			return false
		}
	}
	return !slices.ContainsFunc(paths(args, dir), func(path string) bool {
		return !p.readable(path)
	})
}

// paths returns every path the arguments could name.
func paths(args []string, dir string) []string {
	var found []string
	for _, a := range args {
		if a == "/dev/null" {
			continue
		}
		found = append(found, resolve(dir, a))
		if !strings.HasPrefix(a, "-") {
			continue
		}
		if _, value, ok := strings.Cut(a, "="); ok {
			found = append(found, resolve(dir, value))
		}
		// Short options can be together, and the last one have a value.
		for i := 2; i < len(a) && a[1] != '-'; i++ {
			found = append(found, resolve(dir, a[i:]))
		}
	}
	return found
}

var unixDrive = regexp.MustCompile(`^/([A-Za-z])(?:/(.*))?$`)

// resolve returns the real location of a path, which may not exist.
func resolve(dir, path string) string {
	if runtime.GOOS == "windows" {
		// Claude Code uses a Unix shell there: /c/folder is C:\folder.
		if drive := unixDrive.FindStringSubmatch(path); drive != nil {
			path = drive[1] + ":/" + drive[2]
		}
		if filepath.VolumeName(path) == "" && strings.HasPrefix(path, "/") {
			path = "//unknown/unknown" + path
		} else if filepath.VolumeName(path) != "" && !filepath.IsAbs(path) {
			return path
		}
	}
	// Links are followed before "..", as the system does.
	at := agent.Real(dir)
	if filepath.IsAbs(path) {
		at = filepath.VolumeName(path) + string(filepath.Separator)
		path = path[len(filepath.VolumeName(path)):]
	}
	for _, part := range parts(path) {
		at = agent.Real(filepath.Join(at, part))
	}
	return at
}

// readCheckout reports whether git, run in dir, uses the user's checkout, and
// the agent can read all of it but not change it nor its configuration.
func (p policy) readCheckout(dir string) bool {
	if p.Checkout == "" || agent.Real(p.Checkout) != dir || !p.readable(dir) {
		return false
	}
	return !slices.ContainsFunc(p.Access, func(a agent.Access) bool {
		return a.Mode == agent.Write && (inside(resolve(a.Path, "."), p.Checkout) || inside(dir, a.Path))
	})
}

// ownRepository reports whether git, run in dir, uses the repository of the
// worktree. Any other could have a configuration that makes git run programs,
// and the agent can write one.
func (p policy) ownRepository(dir string) bool {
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
	return err == nil && ok && !inside(resolve(root, at), root)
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
// that this function does not know; the words are then an approximation. With
// loose, it leaves out redirections and also separates what runs in the
// background, in a subshell or after ||.
func parse(line string, loose bool) (commands [][]string, sure bool) {
	sure = true
	var words []string
	var word strings.Builder
	started, quoted, file := false, false, false
	endWord := func() {
		if started && !file {
			words = append(words, word.String())
		}
		file = file && !started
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
			switch {
			case !loose:
				endWord()
			case c == '<' || c == '>':
				if number.MatchString(word.String()) && !quoted {
					word.Reset() // the number of a file
					started = false
				}
				endWord()
				file = true
			case c == '&' && (file || strings.HasPrefix(rest, ">")): // >&1 and &>
			default:
				endCommand()
				file = false
			}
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
