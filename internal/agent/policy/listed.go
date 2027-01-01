package policy

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

// listed allows a line in which every simple command is covered by a pattern of
// Allow, by the git mode, or only reads inside the folders of the step. It is
// only for lines that parse is sure about. When the only problem is a path
// outside those folders, it returns the paths in outside.
func (p Policy) listed(cwd, command string) (decision, reason string, outside []string) {
	commands, sure := parse(command)
	if !sure || len(commands) == 0 {
		return "", "", nil
	}
	cwd = agent.Real(cwd)
	need := func(path string) {
		if !slices.ContainsFunc(outside, func(seen string) bool { return filepath.Clean(seen) == filepath.Clean(path) }) {
			outside = append(outside, path)
		}
	}
	for i, words := range commands {
		if words[0] == "cd" {
			// Only as the first command is it certain to run.
			if i > 0 || len(words) != 2 || strings.HasPrefix(words[1], "-") || slices.Contains(shell.Parts(words[1]), "..") {
				return "", "", nil
			}
			dir := shell.Resolve(cwd, words[1])
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				if p.Reads && os.IsNotExist(err) && !p.visible(dir) {
					need(dir + string(filepath.Separator))
				} else {
					return "", "", nil
				}
			}
			if !p.visible(dir) {
				need(dir)
			}
			cwd = dir
			continue
		}
		covered := p.pattern(words)
		if !covered && p.Ask {
			switch words[0] {
			case "git":
				name, args, dir, ok := gitCall(words[1:], cwd)
				covered = ok && (p.ownRepository(dir) || p.readCheckout(dir)) && p.allowed(name, args, dir)
			case "mkdir":
				covered = p.creates(words[1:], cwd)
			}
		}
		if covered {
			if !p.visible(cwd) {
				need(cwd)
			}
			continue
		}
		if p.Reads {
			if found, ok := p.reads(words, cwd); ok {
				for _, path := range found {
					need(path)
				}
				continue
			}
		}
		if !harmless(words) {
			return "", "", nil
		}
	}
	if len(outside) > 0 {
		return "", "", outside
	}
	return "allow", "The project allows these commands", nil
}

// visible reports whether the step can read a path without links.
func (p Policy) visible(path string) bool { return p.readable(path) || p.scratch(path) }

func (p Policy) pattern(words []string) bool {
	text := strings.Join(words, " ")
	return slices.ContainsFunc(p.Allow, func(pattern string) bool { return matchCommand(pattern, text) })
}

var lineRange = regexp.MustCompile(`^([0-9]+|\$)(,([0-9]+|\$))?p(;([0-9]+|\$)(,([0-9]+|\$))?p)*$`)

// reads reports whether a command only reads files, and returns the ones it
// would read that are outside the folders of the step, with its folder. Only
// what exists is returned: nothing else can be read, and so a searched text
// that looks like a path does not count.
func (p Policy) reads(words []string, cwd string) (outside []string, ok bool) {
	name, args := words[0], words[1:]
	// option reports whether an argument is one of the long options, also
	// shortened, or a group of short ones with one of the letters.
	option := func(a, letters string, long ...string) bool {
		if strings.HasPrefix(a, "--") {
			given, _, _ := strings.Cut(a, "=")
			return len(given) > 2 && slices.ContainsFunc(long, func(l string) bool { return strings.HasPrefix(l, given) || strings.HasPrefix(given, l) })
		}
		return len(a) > 1 && a[0] == '-' && strings.ContainsAny(a[1:], letters)
	}
	var refused func(a string) bool
	switch name {
	case "cat", "head", "tail", "nl", "pwd":
		refused = func(string) bool { return false }
	case "wc":
		refused = func(a string) bool { return option(a, "", "--files0-from") }
	case "ls":
		// -L follows the links found, which can lead anywhere.
		refused = func(a string) bool { return option(a, "L", "--dereference") }
	case "grep":
		refused = func(a string) bool { return option(a, "R", "--dereference-recursive") }
	case "rg":
		// --pre, --hostname-bin and -z run programs.
		refused = func(a string) bool { return option(a, "Lz", "--follow", "--pre", "--hostname-bin", "--search-zip") }
	case "find":
		refused = func(a string) bool {
			return slices.Contains([]string{"-delete", "-fls", "-follow", "-L", "-files0-from"}, a) ||
				strings.HasPrefix(a, "-exec") || strings.HasPrefix(a, "-ok") || strings.HasPrefix(a, "-fprint")
		}
	case "sed":
		if len(args) < 2 || args[0] != "-n" || !lineRange.MatchString(args[1]) {
			return nil, false
		}
		args = args[2:]
		refused = func(a string) bool { return strings.HasPrefix(a, "-") }
	default:
		return nil, false
	}
	if slices.ContainsFunc(args, refused) {
		return nil, false
	}
	if !p.visible(cwd) {
		outside = append(outside, cwd)
	}
	for _, path := range paths(args, cwd) {
		if _, err := os.Stat(path); err == nil && !p.visible(path) && filepath.IsAbs(path) && !slices.Contains(outside, path) {
			outside = append(outside, path)
		}
	}
	return outside, true
}

// shellValue matches the options of a shell that take the next word.
var shellValue = regexp.MustCompile(`^([-+][A-Za-z]*[oO]|--rcfile|--init-file)$`)

// BareShell reports whether a line starts a shell that reads what to run later,
// which no hook would see.
func BareShell(cwd, command string) (bare bool) {
	shell.Each(cwd, command, false, func(c shell.Simple) {
		words := c.Words
		for len(words) > 0 && (shell.Assignment.MatchString(words[0]) || slices.Contains(shell.ShellWords, words[0])) {
			words = words[1:]
		}
		for len(words) > 0 {
			rest, _, _ := unwrap(words)
			if len(rest) == 0 {
				break
			}
			words = rest
		}
		if len(words) == 0 || !slices.Contains(shells, filepath.Base(words[0])) {
			// sudo -s and su start a shell too.
			if len(words) > 0 && (words[0] == "su" || words[0] == "sudo" && slices.ContainsFunc(words[1:], func(w string) bool { return w == "-s" || w == "-i" })) {
				bare = true
			}
			return
		}
		args := words[1:]
		if i := slices.IndexFunc(args, shellCommand.MatchString); i >= 0 && i+1 < len(args) {
			bare = bare || BareShell(c.Cwd, args[i+1])
			return
		}
		script := false
		for i := 0; i < len(args); i++ {
			a := args[i]
			if shellValue.MatchString(a) {
				i++ // its value is not a script
			}
			if a == "-" || strings.HasPrefix(a, "+") {
				continue
			}
			if strings.HasPrefix(a, "-") {
				if !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "si") {
					bare = true
				}
				if a == "--version" || a == "--help" {
					script = true
				}
				continue
			}
			script = true
		}
		bare = bare || !script
	})
	return bare
}
