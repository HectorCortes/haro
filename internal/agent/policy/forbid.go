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
	repository := false // set for the rest of the line, wherever git runs
	shell.Each(cwd, command, changed, func(c shell.Simple) {
		if why != "" || p.approvedPart(c) {
			return
		}
		other := repository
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
			other = other || chooses.MatchString(word)
			c.Words, c.Plain = c.Words[1:], false
		}
		if len(c.Words) == 0 || shell.SetsVariables(c.Words) {
			repository = repository || other || slices.ContainsFunc(c.Words, chooses.MatchString)
			return
		}
		for why = p.forbiddenCall(c, other); why == ""; why = p.forbiddenCall(c, other) {
			rest, variables, same := unwrap(c.Words)
			if len(rest) == 0 {
				return
			}
			c.Words, c.Plain = rest, c.Plain && same
			other = other || slices.ContainsFunc(variables, chooses.MatchString)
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

func (p Policy) forbiddenCall(c shell.Simple, repository bool) string {
	words, name := c.Words, filepath.Base(c.Words[0])
	texts := []string{strings.Join(words, " "), strings.Join(append([]string{name}, words[1:]...), " ")}
	switch {
	case name == "eval":
		return p.forbidden(c.Cwd, strings.Join(words[1:], " "), !c.Plain)
	case slices.Contains(shells, name):
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			if why := p.forbidden(c.Cwd, words[i+1], !c.Plain); why != "" {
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
		sub, args, dir, _ := gitCall(words[1:], c.Cwd)
		texts = append(texts, strings.Join(append([]string{"git", sub}, args...), " "))
		options := words[1 : len(words)-len(args)]
		for i, w := range options {
			repository = repository || strings.HasPrefix(w, "--git-dir") || strings.HasPrefix(w, "--work-tree") ||
				i > 0 && options[i-1] == "-C" && shell.Unknown(c.Cwd, w)
		}
		repository = repository || c.Cwd == "" && !slices.Contains(options, "-C")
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
	// shells are the shells whose -c starts a command.
	shells       = []string{"sh", "bash", "dash", "zsh"}
	shellCommand = regexp.MustCompile(`^-[a-z]*c[a-z]*$`)
	// chooses matches the variables that make git use another repository.
	chooses = regexp.MustCompile(`^GIT_(DIR|WORK_TREE|COMMON_DIR|OBJECT_DIRECTORY|INDEX_FILE|CONFIG\w*)=`)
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
