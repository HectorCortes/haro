package claude

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
)

// forbidden says why a command needs the user's approval, or "". It looks at the
// simple commands of a line and of the shells it starts, except the ones that the
// user approved, which can then be part of any line. Another program can still
// run anything: this is a reminder for the agent, not a barrier.
func (p policy) forbidden(cwd, command string) (why string) {
	eachCommand(cwd, command, func(cwd string, words []string) {
		if why != "" || p.approvedPart(cwd, words) {
			return
		}
		repository := false // chosen in a way that does not depend on the folder
		for len(words) > 0 && (assignment.MatchString(words[0]) || slices.Contains(shellWords, words[0])) {
			repository = repository || strings.HasPrefix(words[0], "GIT_")
			words = words[1:]
		}
		if len(words) == 0 {
			return
		}
		why = p.forbiddenCall(cwd, words, repository)
		if !slices.Contains(wrappers, filepath.Base(words[0])) {
			return
		}
		for i := 1; i < len(words) && why == ""; i++ {
			if p.approvedPart(cwd, words[i:]) {
				return
			}
			repository = repository || strings.HasPrefix(words[i], "GIT_")
			why = p.forbiddenCall(cwd, words[i:], repository)
		}
	})
	return why
}

// approvedPart reports whether the user approved this simple command. Where it
// runs can change what it does.
func (p policy) approvedPart(cwd string, words []string) bool {
	return p.Any && slices.Contains(p.ApprovedParts, digest(strings.Join(words, "\x00"))) && (inside(cwd, p.Worktree) || p.scratch(cwd))
}

func (p policy) forbiddenCall(cwd string, words []string, repository bool) string {
	name := filepath.Base(words[0])
	texts := []string{strings.Join(words, " "), strings.Join(append([]string{name}, words[1:]...), " ")}
	switch name {
	case "eval":
		return p.forbidden(cwd, strings.Join(words[1:], " "))
	case "sh", "bash", "zsh":
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			if why := p.forbidden(cwd, words[i+1]); why != "" {
				return why
			}
		}
	case "git":
		sub, args, dir, _ := gitCall(words[1:], cwd)
		texts = append(texts, strings.Join(append([]string{"git", sub}, args...), " "))
		repository = repository || slices.ContainsFunc(words[1:len(words)-len(args)], func(w string) bool {
			return strings.HasPrefix(w, "--git-dir") || strings.HasPrefix(w, "--work-tree") || strings.ContainsAny(w, "$`")
		})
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
	shellWords = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{"}
	// wrappers run the command in their arguments.
	wrappers     = []string{"command", "env", "exec", "nice", "nohup", "setsid", "stdbuf", "sudo", "time", "timeout", "xargs"}
	shellCommand = regexp.MustCompile(`^-[a-z]*c$`)
)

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

// eachCommand calls visit with the words of each simple command in a line, and the
// folder where it runs, also for the ones in subshells and substitutions. It
// leaves out comments, redirections and the text given to other programs.
// Variables are not replaced. Unlike parse, it accepts any line and never says
// that it is safe.
func eachCommand(cwd, line string, visit func(cwd string, words []string)) {
	s := splitter{line: line, cwd: agent.Real(cwd), visit: visit}
	s.list(0)
}

type splitter struct {
	line  string
	i     int
	cwd   string
	visit func(string, []string)
}

// heredoc matches what follows "<" when the next lines are the input.
var heredoc = regexp.MustCompile(`^<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([\w.-]+))`)

var digits = regexp.MustCompile(`^[0-9]+$`)

// list reads commands until an end that is not quoted, or the end of the line.
func (s *splitter) list(end byte) {
	type input struct {
		end   string
		tabs  bool
		shell bool
	}
	var words []string
	var word strings.Builder
	var inputs []input
	started, file := false, false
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
		if file = false; len(words) == 0 {
			return
		}
		s.visit(s.cwd, words)
		if i := slices.Index(words, "cd"); i >= 0 && !slices.ContainsFunc(words[:i], func(w string) bool { return !slices.Contains(shellWords, w) }) {
			if len(words) != i+2 || strings.HasPrefix(words[i+1], "-") || strings.ContainsAny(words[i+1], "$`") {
				s.cwd = filepath.VolumeName(s.cwd) + string(filepath.Separator) // anywhere
			} else {
				s.cwd = resolve(s.cwd, words[i+1])
			}
		}
		words = nil
	}
	// inner reads the commands of another shell, whose folder is its own.
	inner := func(from int, end byte) {
		cwd := s.cwd
		s.list(end)
		s.cwd = cwd
		if from >= 0 {
			started = true
			word.WriteString(s.line[from:s.i])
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
			for s.i < len(s.line) && s.line[s.i] != '"' {
				c, rest := s.line[s.i], s.line[s.i+1:]
				s.i++
				switch {
				case c == '\\' && strings.HasPrefix(rest, "\n"):
					s.i++
				case c == '\\' && rest != "" && strings.IndexByte("\"\\$`", rest[0]) >= 0:
					word.WriteByte(rest[0])
					s.i++
				case c == '$' && strings.HasPrefix(rest, "("):
					s.i++
					inner(s.i-2, ')')
				case c == '`':
					inner(s.i-1, '`')
				default:
					word.WriteByte(c)
				}
			}
			s.i++
		case c == '\\':
			if rest != "" && rest[0] != '\n' {
				started = true
				word.WriteByte(rest[0])
			}
			s.i++
		case c == '$' && strings.HasPrefix(rest, "("):
			s.i++
			inner(s.i-2, ')')
		case c == '`':
			inner(s.i-1, '`')
		case c == '#' && !started:
			comment, _, _ := strings.Cut(rest, "\n")
			s.i += len(comment)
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
				if in.shell {
					eachCommand(s.cwd, strings.Join(body, "\n"), s.visit)
				}
			}
			inputs = nil
		case c == '<' || c == '>':
			if digits.MatchString(word.String()) {
				word.Reset() // the number of a file
				started = false
			}
			endWord()
			file = true
			if c == '<' && strings.HasPrefix(rest, "<<") {
				s.i += 2
			} else if m := heredoc.FindStringSubmatch(rest); c == '<' && m != nil {
				s.i += len(m[0])
				file = false
				shell := len(words) > 0 && slices.Contains([]string{"sh", "bash", "zsh"}, filepath.Base(words[0]))
				inputs = append(inputs, input{m[2] + m[3] + m[4], m[1] != "", shell})
			}
		case c == '&' && (file || strings.HasPrefix(rest, ">")): // >&1 and &>
		case c == '(':
			endCommand()
			inner(-1, ')')
		case c == ';' || c == '&' || c == '|' || c == ')':
			endCommand()
		default:
			started = true
			word.WriteByte(c)
		}
	}
	s.i = len(s.line)
	endCommand()
}
