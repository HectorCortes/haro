package policy

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// forbidden says why a command needs the user's approval, or "". It looks at the
// simple commands of a line and of the shells it starts, except the ones that the
// user approved, which can then be part of other lines. Another program can still
// run anything: this is a reminder for the agent, not a barrier. With changed,
// something before the line may alter what an approved command does.
func (p Policy) forbidden(cwd, command string, changed bool) (why string) {
	return p.forbiddenLine(cwd, command, changed, gitEnvironment{}, nil)
}

func (p Policy) forbiddenLine(cwd, command string, changed bool, environment gitEnvironment, copies []string) (why string) {
	shell.Each(cwd, command, changed, func(c shell.Simple) {
		if why != "" || p.approvedPart(c) {
			return
		}
		other := environment
		for len(c.Words) > 0 {
			word := c.Words[0]
			if slices.Contains(shell.ShellWords, word) {
				c.Words = c.Words[1:]
				if p.approvedPart(c) {
					return
				}
				continue
			}
			if !shell.Assignment.MatchString(word) {
				break
			}
			other.assign(word)
			c.Words, c.Plain = c.Words[1:], false
		}
		if len(c.Words) == 0 || shell.SetsVariables(c.Words) {
			if len(c.Words) > 0 {
				for _, word := range c.Words[1:] {
					if c.Words[0] == "unset" {
						other.assign(word + "=")
					} else if slices.Contains([]string{"export", "declare", "typeset"}, c.Words[0]) {
						other.assign(word)
					}
				}
			}
			environment = other
			return
		}
		wrapped := false
		for why = p.forbiddenCall(c, other, wrapped, copies); why == ""; why = p.forbiddenCall(c, other, wrapped, copies) {
			if p.Any && p.Scratch != "" {
				copies = p.trackCopiedGitFiles(c, copies)
			}
			rest, assignments, same := unwrap(c.Words)
			if len(rest) == 0 {
				return
			}
			wrapped = wrapped || filepath.Base(c.Words[0]) == "xargs"
			c.Words, c.Plain = rest, c.Plain && same
			for _, word := range assignments {
				other.assign(word)
			}
			if p.approvedPart(c) {
				return
			}
		}
	})
	return why
}

// part identifies a simple command that the user approved, and where.
func part(c shell.Simple) string { return digest(c.Cwd + "\x00" + strings.Join(c.Words, "\x00")) }

func (p Policy) approvedPart(c shell.Simple) bool {
	return p.Any && c.Plain && slices.Contains(p.ApprovedParts, part(c))
}

func (p Policy) forbiddenCall(c shell.Simple, environment gitEnvironment, wrapped bool, copies []string) string {
	words, name := c.Words, filepath.Base(c.Words[0])
	texts := []string{strings.Join(words, " "), strings.Join(append([]string{name}, words[1:]...), " ")}
	var gitCommand, dir string
	var gitArgs, globals []string
	var plain bool
	switch {
	case name == "eval":
		return p.forbiddenLine(c.Cwd, strings.Join(words[1:], " "), !c.Plain, environment, copies)
	case slices.Contains(shells, name):
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			if why := p.forbiddenLine(c.Cwd, words[i+1], !c.Plain, environment, copies); why != "" {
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
		gitCommand, gitArgs, dir, plain = gitCall(words[1:], c.Cwd)
		texts = append(texts, strings.Join(append([]string{"git", gitCommand}, gitArgs...), " "))
		globals = words[1 : len(words)-len(gitArgs)]
	}
	for _, pattern := range p.Forbid {
		if slices.ContainsFunc(texts, func(t string) bool { return matchCommand(pattern, t) }) {
			return "The project forbids " + pattern + " without the user's approval."
		}
	}
	if gitCommand == "" || slices.Equal(p.Git, []string{agent.GitAll}) {
		return ""
	}
	listed := slices.Contains(p.Git, gitCommand)
	if listed && !p.Consult {
		return ""
	}
	if p.Any && listed && p.Consult && !slices.Contains(agent.GitRead, gitCommand) {
		listed = plain && p.gitRead(gitCommand, gitArgs, dir)
	}
	if p.Any && p.Scratch != "" {
		r, known := scratchGitLocation(c.Cwd, globals[:len(globals)-1])
		if wrapped && (r.dir != c.Cwd || !known) {
			r.dir = "" // xargs can supply the location.
		}
		if p.scratchLocation(r) || r.dir == "" || p.initializesScratch(r.dir, gitCommand, gitArgs) {
			legacyRead := slices.Contains(agent.GitRead, gitCommand) && !slices.ContainsFunc(gitArgs, gitOutputOption)
			if key := p.externalGitVariable(r.dir, environment); key != "" && !legacyRead {
				return "Git " + gitCommand + " needs the user's approval because " + key + " points outside scratch. Use a path inside scratch or unset " + key + "."
			}
			return p.scratchGit(r, gitCommand, gitArgs, copies, known && !environment.changed && !wrapped)
		}
	}
	if !listed && (p.Any || len(p.Git) == 0) {
		reason := "The project does not allow git " + gitCommand + " without the user's approval."
		if p.Any && p.Scratch != "" {
			reason += " For sample repositories, use git -C with a path inside scratch."
		}
		return reason
	}
	return ""
}

var (
	// shells are the shells whose -c starts a command.
	shells       = []string{"sh", "bash", "dash", "zsh"}
	shellCommand = regexp.MustCompile(`^-[a-z]*c[a-z]*$`)
	// chooses matches the variables that make git use another repository.
	chooses = regexp.MustCompile(`^GIT_(DIR|WORK_TREE|COMMON_DIR|OBJECT_DIRECTORY|INDEX_FILE|REFERENCE_BACKEND|CONFIG\w*)=`)
)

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
		if shell.Assignment.MatchString(w) {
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
