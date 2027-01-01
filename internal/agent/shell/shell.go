// Package shell reads command lines as a shell does, and separates the simple
// commands that compose them.
package shell

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// Assignment matches a variable assignment before a command.
var Assignment = regexp.MustCompile(`^\w+=`)

// ShellWords can go before a command.
var ShellWords = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{"}

// SetsVariables reports whether a command can change the ones after it.
func SetsVariables(words []string) bool {
	return slices.Contains([]string{"export", "declare", "typeset", "unset", "source", ".", "alias"}, words[0])
}

// Simple is a command without what joins it to others.
type Simple struct {
	Words []string
	// Cwd is the folder where it runs, or "" if it is not known.
	Cwd string
	// Plain is true if its words and folder say all that it does: it has no
	// variables, no input and nothing before it in the line changes it.
	Plain bool
	// MaybeCwd marks a cd whose target or success is uncertain.
	// Cwd retains its original meaning for stored approvals.
	MaybeCwd bool
	// Script is the command with known scratch paths resolved. Stored approvals
	// continue to use the original words and Cwd above.
	Script *Simple
}

// Unknown reports whether a folder cannot be known from the text.
func Unknown(cwd, dir string) bool {
	return strings.ContainsAny(dir, "$`") || strings.HasPrefix(dir, "~") || cwd == "" && !filepath.IsAbs(dir)
}

// Each calls visit with each simple command in a line, also the ones in
// subshells and substitutions. It leaves out comments, redirections and the text
// given to other programs. Variables are not replaced. Unlike Parse, it accepts
// any line and never says that it is safe.
func Each(cwd, line string, changed bool, visit func(Simple)) {
	each(cwd, line, changed, nil, visit)
}

// EachScratch also follows ordinary directory creation and path assignments.
func EachScratch(cwd, line string, changed bool, scratch string, visit func(Simple)) {
	each(cwd, line, changed, &scratchScript{root: scratch, cwd: agent.Real(cwd)}, visit)
}

func each(cwd, line string, changed bool, script *scratchScript, visit func(Simple)) {
	if cwd != "" {
		cwd = agent.Real(cwd)
	}
	s := splitter{line: line, cwd: cwd, changed: changed, script: script, visit: visit}
	s.list(0)
}

type splitter struct {
	line     string
	i        int
	cwd      string
	changed  bool // by an earlier command
	missing  bool // a cd target that does not exist yet
	guarded  bool // reached only if that cd succeeded
	expanded bool
	script   *scratchScript
	visit    func(Simple)
}

// Segments splits a line into the text of its top-level simple commands. It
// keeps what is inside quotes, substitutions, subshells and here documents in
// the command that contains it.
func Segments(line string) []string {
	type heredoc struct {
		end  string
		tabs bool
	}
	var parts []string
	var pending []heredoc
	start, depth := 0, 0
	cut := func(from, to int) {
		if text := strings.TrimSpace(line[start:from]); text != "" {
			parts = append(parts, text)
		}
		start = to
	}
	var quote byte
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if quote != '\'' && c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '\\':
			escaped = true
		case '<':
			if i+1 < len(line) && line[i+1] == '<' && (i+2 >= len(line) || line[i+2] != '<') {
				j := i + 2
				tabs := false
				if j < len(line) && line[j] == '-' {
					tabs, j = true, j+1
				}
				for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
					j++
				}
				var d strings.Builder
				if j < len(line) && (line[j] == '\'' || line[j] == '"') {
					q := line[j]
					for j++; j < len(line) && line[j] != q; j++ {
						d.WriteByte(line[j])
					}
				} else {
					for j < len(line) && line[j] != ' ' && line[j] != '\t' && line[j] != '\n' && line[j] != ';' && line[j] != '&' && line[j] != '|' {
						d.WriteByte(line[j])
					}
				}
				if d.Len() > 0 {
					pending = append(pending, heredoc{d.String(), tabs})
				}
			}
		case '(', '{':
			depth++
		case ')', '}':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				cut(i, i+1)
			}
		case '\n':
			if len(pending) > 0 {
				for _, h := range pending {
					for i+1 < len(line) {
						next := strings.IndexByte(line[i+1:], '\n')
						end := len(line)
						if next >= 0 {
							end = i + 1 + next
						}
						text := line[i+1 : end]
						i = end
						if h.tabs {
							text = strings.TrimLeft(text, "\t")
						}
						if strings.TrimSuffix(text, "\r") == h.end {
							break
						}
					}
				}
				pending = nil
				cut(i+1, i+1)
			} else if depth == 0 {
				cut(i, i+1)
			}
		case '&':
			if depth > 0 {
				continue
			}
			switch {
			case i+1 < len(line) && line[i+1] == '&':
				cut(i, i+2)
				i++
			case i > 0 && line[i-1] == '>': // 2>&1 keeps its text together
			case i+1 < len(line) && line[i+1] == '>': // &>
			default:
				cut(i, i+1)
			}
		case '|':
			if depth > 0 {
				continue
			}
			if i+1 < len(line) && (line[i+1] == '|' || line[i+1] == '&') {
				cut(i, i+2)
				i++
			} else {
				cut(i, i+1)
			}
		}
	}
	cut(len(line), len(line))
	return parts
}

var (
	// heredoc matches what follows "<" when the next lines are the input.
	heredoc = regexp.MustCompile(`^<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|(\\?)([\w.-]+))`)
	// toShell matches a line that gives its input to a shell.
	toShell    = regexp.MustCompile(`^[^\n]*\|\s*(?:sudo\s+)?(?:\S*/)?(?:ba|da|z)?sh\b`)
	arithmetic = regexp.MustCompile(`^\(\(([^\n]*?)\)\)`)
	digits     = regexp.MustCompile(`^[0-9]+$`)
)

// enter follows the commands that change the folder.
func (s *splitter) enter(words []string) (moved bool) {
	for len(words) > 0 && slices.Contains(ShellWords, words[0]) {
		words = words[1:]
	}
	if len(words) == 0 || !slices.Contains([]string{"cd", "pushd", "popd"}, words[0]) {
		return false
	}
	if len(words) != 2 || strings.HasPrefix(words[1], "-") || Unknown(s.cwd, words[1]) {
		s.cwd = ""
	} else {
		s.expanded = s.expanded || strings.ContainsAny(words[1], "*?[{")
		s.cwd = Resolve(s.cwd, words[1])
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
	missing, guarded, expanded := s.missing, s.guarded, s.expanded
	script := s.script
	s.script = script.child()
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
	s.missing, s.guarded, s.expanded = missing, guarded, expanded
	s.script = script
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
	var quoted []bool
	var word strings.Builder
	literal := false
	var inputs []input
	started, file := false, false
	fed, piped := false, false // the command has an input
	moved := false             // the last command changed the folder
	target := ""               // the folder after a command that runs if that fails
	var connector string
	cdAfterOr := false
	endWord := func() {
		if started && !file {
			words = append(words, word.String())
			quoted = append(quoted, literal)
		}
		file = file && !started
		word.Reset()
		started = false
		literal = false
	}
	endCommand := func(after string) bool {
		endWord()
		file = false
		if len(words) > 0 {
			c := Simple{Words: words, Cwd: s.cwd, MaybeCwd: s.expanded || s.missing && !s.guarded}
			c.Plain = !s.changed && !fed && !piped && s.cwd != "" && !slices.ContainsFunc(words, func(w string) bool { return strings.ContainsAny(w, "$`") })
			if s.script != nil {
				c.Script = s.script.command(c, quoted, connector, after)
			}
			s.visit(c)
			s.changed = s.changed || SetsVariables(words) || !slices.ContainsFunc(words, func(w string) bool { return !Assignment.MatchString(w) })
			moved = s.enter(words)
			if moved {
				info, err := os.Stat(s.cwd)
				cdAfterOr = connector == "||"
				s.missing = s.missing || err != nil || !info.IsDir() || connector == "&&" || cdAfterOr ||
					slices.Contains(ShellWords, words[0])
			}
			if target != "" && !moved {
				s.cwd = target
			}
			target = ""
			words, quoted, fed, piped = nil, nil, false, false
			return true
		}
		return false
	}
	for s.i < len(s.line) {
		c, rest := s.line[s.i], s.line[s.i+1:]
		s.i++
		switch {
		case c == end && end != 0:
			endCommand("")
			return
		case c == '\'':
			started = true
			text, _, _ := strings.Cut(rest, "'")
			literal = literal || strings.Contains(text, "$")
			word.WriteString(text)
			s.i += len(text) + 1
		case c == '$' && strings.HasPrefix(rest, "'"):
			started = true
			literal = true
			for s.i++; s.i < len(s.line) && s.line[s.i] != '\''; s.i++ {
				if s.line[s.i] == '\\' && s.i+1 < len(s.line) {
					s.i++
				}
				word.WriteByte(s.line[s.i])
			}
			s.i++
		case c == '"':
			started = true
			from := s.i
			s.text('"', &word)
			literal = literal || strings.Contains(s.line[from:s.i], "\\$")
		case c == '\\':
			if rest != "" && rest[0] != '\n' {
				started = true
				word.WriteByte(rest[0])
				literal = literal || rest[0] == '$'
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
			if endCommand("") || connector != "&&" && connector != "||" && connector != "|" {
				s.guarded = false
				connector = ""
			}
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
				inside := splitter{line: strings.Join(body, "\n"), cwd: s.cwd, changed: true, script: s.script.child(), visit: s.visit}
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
				shell := toShell.MatchString(s.line[s.i:]) || slices.ContainsFunc(words, func(w string) bool { return slices.Contains([]string{"sh", "bash", "dash", "zsh"}, filepath.Base(w)) })
				inputs = append(inputs, input{m[2] + m[3] + m[5], m[1] != "", m[2]+m[3]+m[4] != "", shell})
			}
		case c == '&' && (file && !started || strings.HasPrefix(rest, ">")): // >&1 and &>
		case c == '(':
			if m := arithmetic.FindStringSubmatch(s.line[s.i-1:]); m != nil {
				s.arithmetic(m[1])
				s.i += len(m[0]) - 1
				continue
			}
			endCommand("")
			cwd := s.cwd // a subshell has its own
			missing, guarded, expanded := s.missing, s.guarded, s.expanded
			script := s.script
			s.script = script.child()
			s.list(')')
			s.cwd = cwd
			s.missing, s.guarded, s.expanded = missing, guarded, expanded
			s.script = script
		case c == ';' || c == '&' || c == '|' || c == ')':
			after := string(c)
			if (c == '&' || c == '|') && strings.HasPrefix(rest, after) {
				after += after
			}
			endCommand(after)
			switch {
			case c == '&' && strings.HasPrefix(rest, "&"):
				s.i++
				s.guarded = !cdAfterOr && (moved || s.guarded)
				connector = "&&"
			case c == '|' && strings.HasPrefix(rest, "|"):
				s.i++
				s.guarded = false
				connector = "||"
				if moved {
					target, s.cwd = s.cwd, ""
				}
			case c == '|':
				piped = true
				s.missing, s.guarded = s.missing || moved, false
				connector = "|"
				if strings.HasPrefix(rest, "&") {
					s.i++
				}
			default:
				s.guarded = false
				s.missing = s.missing || c == '&' && moved
				connector = ""
				if c == '&' {
					connector = "&"
				}
			}
		default:
			started = true
			word.WriteByte(c)
		}
	}
	s.i = len(s.line)
	endCommand("")
}

// Parts splits a path into names.
func Parts(path string) []string {
	return strings.FieldsFunc(filepath.ToSlash(path), func(c rune) bool { return c == '/' })
}

var unixDrive = regexp.MustCompile(`^/([A-Za-z])(?:/(.*))?$`)

// Resolve returns the real location of a path, which may not exist.
func Resolve(dir, path string) string {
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
	for _, part := range Parts(path) {
		at = agent.Real(filepath.Join(at, part))
	}
	return at
}
