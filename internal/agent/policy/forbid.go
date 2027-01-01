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
	return p.forbiddenLine(cwd, command, changed, nil, false)
}

func (p Policy) forbiddenLine(cwd, command string, changed bool, inherited []string, copied bool) (why string) {
	variables := slices.Clone(inherited)
	visit := func(c shell.Simple) {
		if why != "" || p.approvedPart(c) {
			return
		}
		script := c.Script
		env := slices.Clone(variables)
		for len(c.Words) > 0 {
			word := c.Words[0]
			if slices.Contains(shell.ShellWords, word) {
				c.Words = c.Words[1:]
				if script != nil {
					script.Words = script.Words[1:]
				}
				if p.approvedPart(c) {
					return
				}
				continue
			}
			if !shell.Assignment.MatchString(word) {
				break
			}
			env = append(env, word)
			c.Words, c.Plain = c.Words[1:], false
			if script != nil {
				script.Words = script.Words[1:]
			}
		}
		if len(c.Words) == 0 || shell.SetsVariables(c.Words) {
			variables = append(env, c.Words...)
			return
		}
		var changesGitCall bool
		for why = p.forbiddenCall(c, env, copied, changesGitCall); why == ""; why = p.forbiddenCall(c, env, copied, changesGitCall) {
			if script != nil {
				copied = copied || copiesGitFile(*script)
			}
			rest, assignments, same := unwrap(c.Words)
			if len(rest) == 0 {
				return
			}
			wrapper := filepath.Base(c.Words[0])
			changesGitCall = changesGitCall || wrapper == "xargs" || wrapper == "sudo"
			if script != nil {
				script.Words = script.Words[len(c.Words)-len(rest):]
			}
			c.Words, c.Plain = rest, c.Plain && same
			env = append(env, assignments...)
			if p.approvedPart(c) {
				return
			}
		}
	}
	if p.Any && p.Scratch != "" {
		shell.EachScratch(cwd, command, changed, p.Scratch, visit)
	} else {
		shell.Each(cwd, command, changed, visit)
	}
	return why
}

// part identifies a simple command that the user approved, and where.
func part(c shell.Simple) string { return digest(c.Cwd + "\x00" + strings.Join(c.Words, "\x00")) }

func (p Policy) approvedPart(c shell.Simple) bool {
	return p.Any && c.Plain && slices.Contains(p.ApprovedParts, part(c))
}

func (p Policy) forbiddenCall(c shell.Simple, env []string, copied, changesGitCall bool) string {
	words, name := c.Words, filepath.Base(c.Words[0])
	texts := []string{strings.Join(words, " "), strings.Join(append([]string{name}, words[1:]...), " ")}
	var gitCommand string
	var gitArgs []string
	cwd := c.Cwd
	if c.MaybeCwd {
		cwd = ""
	}
	if c.Script != nil {
		cwd = c.Script.Cwd
		if c.Script.MaybeCwd {
			cwd = ""
		}
	}
	switch {
	case name == "eval":
		return p.forbiddenLine(cwd, strings.Join(words[1:], " "), !c.Plain, env, copied)
	case slices.Contains(shells, name):
		if i := slices.IndexFunc(words, shellCommand.MatchString); i > 0 && i+1 < len(words) {
			if why := p.forbiddenLine(cwd, words[i+1], !c.Plain, env, copied); why != "" {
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
		sub, args, dir, plain := gitCall(words[1:], c.Cwd)
		texts = append(texts, strings.Join(append([]string{"git", sub}, args...), " "))
		limited := (p.Any || len(p.Git) == 0) && !slices.Equal(p.Git, []string{agent.GitAll})
		listed := slices.Contains(p.Git, sub)
		if p.Any && listed && p.Consult && !slices.Contains(agent.GitRead, sub) {
			listed = plain && !c.MaybeCwd && !changesGitCall && p.gitRead(sub, args, dir)
		}
		if (limited || p.Any) && sub != "" && !listed && !slices.Equal(p.Git, []string{agent.GitAll}) {
			gitCommand, gitArgs = sub, args
		}
	}
	for _, pattern := range p.Forbid {
		if slices.ContainsFunc(texts, func(t string) bool { return matchCommand(pattern, t) }) {
			return "The project forbids " + pattern + " without the user's approval."
		}
	}
	if gitCommand != "" {
		if p.Any && p.Scratch != "" {
			if changesGitCall {
				return "Git " + gitCommand + " needs the user's approval because the wrapper can change Git's arguments or environment. " + useScratchGit
			}
			if c.Script != nil {
				c = *c.Script
				gitArgs = c.Words[len(c.Words)-len(gitArgs):]
			}
			return p.scratchGit(c, gitCommand, gitArgs, env, copied)
		}
		return "The project does not allow git " + gitCommand + " without the user's approval."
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
