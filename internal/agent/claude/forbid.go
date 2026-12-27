package claude

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// forbidden says why a command needs the user's approval, or "". It looks at the
// simple commands of a line and of the shells it starts, except the ones that the
// user approved, which can then be part of other lines. Another program can still
// run anything: this is a reminder for the agent, not a barrier. With changed,
// something before the line may alter what an approved command does.
func (p policy) forbidden(cwd, command string, changed bool) (why string) {
	repository := false // set for the rest of the line, wherever git runs
	eachCommand(cwd, command, changed, func(c simple) {
		if why != "" || p.approvedPart(c) {
			return
		}
		other := repository
		for len(c.words) > 0 {
			word := c.words[0]
			if slices.Contains(shellWords, word) {
				c.words = c.words[1:]
				if p.approvedPart(c) {
					return
				}
				continue
			}
			if !assignment.MatchString(word) {
				break
			}
			other = other || chooses.MatchString(word)
			c.words, c.plain = c.words[1:], false
		}
		if len(c.words) == 0 || setsVariables(c.words) {
			repository = repository || other || slices.ContainsFunc(c.words, chooses.MatchString)
			return
		}
		for why = p.forbiddenCall(c, other); why == ""; why = p.forbiddenCall(c, other) {
			rest, variables, same := unwrap(c.words)
			if len(rest) == 0 {
				return
			}
			c.words, c.plain = rest, c.plain && same
			other = other || slices.ContainsFunc(variables, chooses.MatchString)
			if p.approvedPart(c) {
				return
			}
		}
	})
	return why
}

// part identifies a simple command that the user approved, and where.
func part(c simple) string { return digest(c.cwd + "\x00" + strings.Join(c.words, "\x00")) }

func (p policy) approvedPart(c simple) bool {
	return p.Any && c.plain && slices.Contains(p.ApprovedParts, part(c))
}

func (p policy) forbiddenCall(c simple, repository bool) string {
	words, name := c.words, filepath.Base(c.words[0])
	texts := []string{strings.Join(words, " "), strings.Join(append([]string{name}, words[1:]...), " ")}
	switch {
	case name == "eval":
		return p.forbidden(c.cwd, strings.Join(words[1:], " "), !c.plain)
	case slices.Contains(shells, name):
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			if why := p.forbidden(c.cwd, words[i+1], !c.plain); why != "" {
				return why
			}
		}
	case name == "gh":
		var rest []string // without the repository, which can go anywhere
		for i := 1; i < len(words); i++ {
			if words[i] == "-R" || words[i] == "--repo" {
				i++
			} else if !strings.HasPrefix(words[i], "--repo=") {
				rest = append(rest, words[i])
			}
		}
		texts = append(texts, "gh "+strings.Join(rest, " "))
	case name == "git":
		sub, args, dir, _ := gitCall(words[1:], c.cwd)
		texts = append(texts, strings.Join(append([]string{"git", sub}, args...), " "))
		options := words[1 : len(words)-len(args)]
		for i, w := range options {
			repository = repository || strings.HasPrefix(w, "--git-dir") || strings.HasPrefix(w, "--work-tree") ||
				i > 0 && options[i-1] == "-C" && unknown(c.cwd, w)
		}
		repository = repository || c.cwd == "" && !slices.Contains(options, "-C")
		limited := (p.Any || len(p.Git) == 0) && !slices.Equal(p.Git, []string{agent.GitAll})
		if limited && sub != "" && !slices.Contains(p.Git, sub) && (!p.Any || repository || !p.scratch(dir)) {
			return "The project does not allow git " + sub + " without the user's approval."
		}
	}
	for _, pattern := range p.Forbid {
		if slices.ContainsFunc(texts, func(t string) bool { return matchCommand(pattern, t) }) {
			return "The project forbids " + pattern + " without the user's approval."
		}
	}
	return ""
}

var (
	// shellWords can go before a command.
	shellWords   = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{"}
	shells       = []string{"sh", "bash", "dash", "zsh"}
	shellCommand = regexp.MustCompile(`^-[a-z]*c[a-z]*$`)
	// chooses matches the variables that make git use another repository.
	chooses = regexp.MustCompile(`^GIT_(DIR|WORK_TREE|COMMON_DIR|OBJECT_DIRECTORY|INDEX_FILE|CONFIG\w*)=`)
)

// setsVariables reports whether a command can change the ones after it.
func setsVariables(words []string) bool {
	return slices.Contains([]string{"export", "declare", "typeset", "unset", "source", ".", "alias"}, words[0])
}

// wrappers run the command in their arguments. The letters are the options that
// have a value.
var wrappers = map[string]string{
	"command": "", "env": "uCS", "exec": "a", "nice": "n", "nohup": "", "setsid": "", "stdbuf": "ioe",
	"sudo": "ughpCTrtUDR", "time": "fo", "timeout": "sk", "xargs": "InPLdasE",
}

// unwrap returns the command that a wrapper runs, if it is one, and the
// variables that it sets. It is the same command if only the way to wait for it
// or to show what it prints changes.
func unwrap(words []string) (rest, variables []string, same bool) {
	name := filepath.Base(words[0])
	valued, ok := wrappers[name]
	if !ok {
		return nil, nil, false
	}
	i := 1
	for ; i < len(words); i++ {
		w := words[i]
		if assignment.MatchString(w) {
			variables = append(variables, w)
			continue
		}
		if len(w) < 2 || w[0] != '-' {
			break
		}
		if name == "command" && strings.ContainsAny(w, "vV") {
			return nil, nil, false // it only looks for the command
		}
		if len(w) == 2 && strings.IndexByte(valued, w[1]) >= 0 {
			i++
		}
	}
	if name == "timeout" {
		i++ // how long
	}
	if i >= len(words) {
		return nil, nil, false
	}
	return words[i:], variables, name != "env" && name != "sudo" && name != "xargs" && len(variables) == 0
}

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

// simple is a command without what joins it to others.
type simple struct {
	words []string
	// cwd is the folder where it runs, or "" if it is not known.
	cwd string
	// plain is true if its words and folder say all that it does: it has no
	// variables, no input and nothing before it in the line changes it.
	plain bool
}

// eachCommand calls visit with each simple command in a line, also the ones in
// subshells and substitutions. It leaves out comments, redirections and the text
// given to other programs. Variables are not replaced. Unlike parse, it accepts
// any line and never says that it is safe.
func eachCommand(cwd, line string, changed bool, visit func(simple)) {
	if cwd != "" {
		cwd = agent.Real(cwd)
	}
	s := splitter{line: line, cwd: cwd, changed: changed, visit: visit}
	s.list(0)
}

type splitter struct {
	line    string
	i       int
	cwd     string
	changed bool // by an earlier command
	visit   func(simple)
}

var (
	// heredoc matches what follows "<" when the next lines are the input.
	heredoc = regexp.MustCompile(`^<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|(\\?)([\w.-]+))`)
	// toShell matches a line that gives its input to a shell.
	toShell    = regexp.MustCompile(`^[^\n]*\|\s*(?:sudo\s+)?(?:\S*/)?(?:ba|da|z)?sh\b`)
	arithmetic = regexp.MustCompile(`^\(\(([^\n]*?)\)\)`)
	digits     = regexp.MustCompile(`^[0-9]+$`)
)

// unknown reports whether a folder cannot be known from the text.
func unknown(cwd, dir string) bool {
	return strings.ContainsAny(dir, "$`") || strings.HasPrefix(dir, "~") || cwd == "" && !filepath.IsAbs(dir)
}

// enter follows the commands that change the folder.
func (s *splitter) enter(words []string) (moved bool) {
	for len(words) > 0 && slices.Contains(shellWords, words[0]) {
		words = words[1:]
	}
	if len(words) == 0 || !slices.Contains([]string{"cd", "pushd", "popd"}, words[0]) {
		return false
	}
	if len(words) != 2 || strings.HasPrefix(words[1], "-") || unknown(s.cwd, words[1]) {
		s.cwd = ""
	} else {
		s.cwd = resolve(s.cwd, words[1])
	}
	return true
}

// text reads what is inside double quotes, where only substitutions are
// commands, until the end.
func (s *splitter) text(end byte, word *strings.Builder) {
	for s.i < len(s.line) {
		c, rest := s.line[s.i], s.line[s.i+1:]
		switch {
		case c == end && end != 0:
			s.i++
			return
		case c == '\\' && strings.HasPrefix(rest, "\n"):
			s.i++
		case c == '\\' && rest != "" && strings.IndexByte("\"\\$`", rest[0]) >= 0:
			word.WriteByte(rest[0])
			s.i++
		case c == '$' && strings.HasPrefix(rest, "("), c == '`':
			s.substitution(word)
			continue
		default:
			word.WriteByte(c)
		}
		s.i++
	}
}

// substitution reads the commands in $(...) or between backquotes, and writes
// them in the word as they are.
func (s *splitter) substitution(word *strings.Builder) {
	from, cwd := s.i, s.cwd
	if s.line[s.i] == '`' {
		s.i++
		s.list('`')
	} else if m := arithmetic.FindStringSubmatch(s.line[s.i+1:]); m != nil {
		s.arithmetic(m[1])
		s.i += 1 + len(m[0])
	} else {
		s.i += 2
		s.list(')')
	}
	s.cwd = cwd
	word.WriteString(s.line[from:s.i])
}

// arithmetic reads an expression, where << is not an input.
func (s *splitter) arithmetic(expression string) {
	inside := splitter{line: expression, cwd: s.cwd, changed: true, visit: s.visit}
	inside.text(0, &strings.Builder{})
}

// list reads commands until an end that is not quoted, or the end of the line.
func (s *splitter) list(end byte) {
	type input struct {
		end                  string
		tabs, literal, shell bool
	}
	var words []string
	var word strings.Builder
	var inputs []input
	started, file := false, false
	fed, piped := false, false // the command has an input
	moved := false             // the last command changed the folder
	target := ""               // the folder after a command that runs if that fails
	endWord := func() {
		if started && !file {
			words = append(words, word.String())
		}
		file = file && !started
		word.Reset()
		started = false
	}
	endCommand := func() {
		endWord()
		file = false
		if len(words) > 0 {
			c := simple{words: words, cwd: s.cwd}
			c.plain = !s.changed && !fed && !piped && s.cwd != "" && !slices.ContainsFunc(words, func(w string) bool { return strings.ContainsAny(w, "$`") })
			s.visit(c)
			s.changed = s.changed || setsVariables(words) || !slices.ContainsFunc(words, func(w string) bool { return !assignment.MatchString(w) })
			moved = s.enter(words)
			if target != "" && !moved {
				s.cwd = target
			}
			target = ""
			words, fed, piped = nil, false, false
		}
	}
	for s.i < len(s.line) {
		c, rest := s.line[s.i], s.line[s.i+1:]
		s.i++
		switch {
		case c == end && end != 0:
			endCommand()
			return
		case c == '\'':
			started = true
			text, _, _ := strings.Cut(rest, "'")
			word.WriteString(text)
			s.i += len(text) + 1
		case c == '$' && strings.HasPrefix(rest, "'"):
			started = true
			for s.i++; s.i < len(s.line) && s.line[s.i] != '\''; s.i++ {
				if s.line[s.i] == '\\' && s.i+1 < len(s.line) {
					s.i++
				}
				word.WriteByte(s.line[s.i])
			}
			s.i++
		case c == '"':
			started = true
			s.text('"', &word)
		case c == '\\':
			if rest != "" && rest[0] != '\n' {
				started = true
				word.WriteByte(rest[0])
			}
			s.i++
		case c == '$' && strings.HasPrefix(rest, "("), c == '`':
			started = true
			s.i--
			s.substitution(&word)
		case c == '#' && !started:
			comment, _, _ := strings.Cut(rest, "\n")
			s.i += len(comment)
		case c == '~' && !started && (rest == "" || strings.IndexByte("/ \t\n;&|)", rest[0]) >= 0):
			started = true
			home, err := os.UserHomeDir()
			if err != nil {
				home = "~"
			}
			word.WriteString(home)
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '\n':
			endCommand()
			for _, in := range inputs {
				var body []string
				for s.i < len(s.line) {
					text, _, _ := strings.Cut(s.line[s.i:], "\n")
					s.i = min(s.i+len(text)+1, len(s.line))
					if in.tabs {
						text = strings.TrimLeft(text, "\t")
					}
					if strings.TrimSuffix(text, "\r") == in.end {
						break
					}
					body = append(body, text)
				}
				inside := splitter{line: strings.Join(body, "\n"), cwd: s.cwd, changed: true, visit: s.visit}
				if in.shell {
					inside.list(0)
				} else if !in.literal {
					inside.text(0, &strings.Builder{})
				}
			}
			inputs = nil
		case c == '<' || c == '>':
			if digits.MatchString(word.String()) {
				word.Reset() // the number of a file
				started = false
			}
			endWord()
			file, fed = true, fed || c == '<'
			if c == '<' && strings.HasPrefix(rest, "<<") {
				s.i += 2
			} else if m := heredoc.FindStringSubmatch(rest); c == '<' && m != nil {
				s.i += len(m[0])
				file = false
				shell := toShell.MatchString(s.line[s.i:]) || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(shells, filepath.Base(w)) })
				inputs = append(inputs, input{m[2] + m[3] + m[5], m[1] != "", m[2]+m[3]+m[4] != "", shell})
			}
		case c == '&' && (file && !started || strings.HasPrefix(rest, ">")): // >&1 and &>
		case c == '(':
			if m := arithmetic.FindStringSubmatch(s.line[s.i-1:]); m != nil {
				s.arithmetic(m[1])
				s.i += len(m[0]) - 1
				continue
			}
			endCommand()
			cwd := s.cwd // a subshell has its own
			s.list(')')
			s.cwd = cwd
		case c == ';' || c == '&' || c == '|' || c == ')':
			endCommand()
			switch {
			case c == '|' && strings.HasPrefix(rest, "|"):
				s.i++
				if moved {
					target, s.cwd = s.cwd, ""
				}
			case c == '|':
				piped = true
				if strings.HasPrefix(rest, "&") {
					s.i++
				}
			}
		default:
			started = true
			word.WriteByte(c)
		}
	}
	s.i = len(s.line)
	endCommand()
}
