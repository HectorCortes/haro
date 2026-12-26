package claude

import (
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
// only mention something. Claude Code asks Haro before each command instead.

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
	Worktree, Checkout string
	Git                []string
}

func hookArg(in agent.Invocation) string {
	data, _ := json.Marshal(policy{in.Worktree, in.Checkout, (Adapter{}).Git(in)})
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

// Hook decides on one command. It approves only what it understands in full,
// and denies reading the user's checkout. Otherwise it answers nothing, and the
// project's rules decide.
func (Adapter) Hook(arg string, input []byte) []byte {
	var p policy
	var call struct {
		Cwd   string `json:"cwd"`
		Tool  string `json:"tool_name"`
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	data, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil || json.Unmarshal(data, &p) != nil || json.Unmarshal(input, &call) != nil {
		return nil
	}
	if call.Tool != "Bash" || p.Worktree == "" || call.Cwd == "" {
		return nil
	}
	decision, reason := p.decide(call.Cwd, call.Input.Command)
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
	commands, sure := parse(command)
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
			if info, err := os.Stat(dir); i > 0 || len(words) != 2 || strings.HasPrefix(words[1], "-") || err != nil || !info.IsDir() || !inside(dir, p.Worktree) {
				sure = false
			}
			cwd = dir
		case "git":
			found = true
			name, args, dir, ok := gitCall(words[1:], cwd)
			if (name == "diff" || name == "blame") && p.Checkout != "" && slices.ContainsFunc(append(paths(args, dir), dir), p.offLimits) {
				return "deny", "The folder " + p.Checkout + " belongs to the user and is off limits. Use the same file in your worktree."
			}
			if !ok || !inside(dir, p.Worktree) || !p.allowed(name, args, dir) {
				sure = false
			}
		default:
			if !harmless(words) {
				sure = false
			}
		}
	}
	if found && sure {
		return "allow", "Haro allows consulting git"
	}
	return "", ""
}

func (p policy) offLimits(path string) bool {
	return inside(path, p.Checkout) && !inside(path, p.Worktree)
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
		return !inside(path, p.Worktree)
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
		if len(a) > 2 && a[1] != '-' {
			found = append(found, resolve(dir, a[2:]))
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
	if !filepath.IsAbs(path) {
		path = dir + string(filepath.Separator) + path
	}
	return real(filepath.Clean(path))
}

func real(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(real(parent), filepath.Base(path))
}

func inside(path, dir string) bool {
	rel, err := filepath.Rel(real(dir), path)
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
		case (c == '#' || c == '=') && !started, strings.IndexByte("$`*?[]!", c) >= 0, c < ' ', c == 0x7f,
			c == '~' && strings.HasSuffix(word.String(), "="), c == '~' && strings.HasSuffix(word.String(), ":"),
			c == '{' && braces(rest):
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

// braces reports whether a shell would expand what follows an open brace. Git
// uses them in revisions such as HEAD@{1}.
func braces(rest string) bool {
	body, _, closed := strings.Cut(rest, "}")
	return !closed || strings.ContainsAny(body, ",{ ") || strings.Contains(body, "..")
}
