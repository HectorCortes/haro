package shell

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// scratchScript follows straight-line setup in one shell. It records what
// ordinary setup commands will create without running them in the hook.
type scratchScript struct {
	root, cwd string
	vars      map[string]string
	temps     map[string]bool
	created   map[string]bool
	uncertain bool
	expected  bool // the preceding command was an unconditional setup command
	guard     bool // an && chain only reaches this point after cd succeeds
}

func (s *scratchScript) child() *scratchScript {
	if s == nil {
		return nil
	}
	child := *s
	child.vars, child.created = maps.Clone(s.vars), maps.Clone(s.created)
	child.temps = maps.Clone(s.temps)
	return &child
}

var pathVariable = regexp.MustCompile(`\$(?:\{([A-Za-z_][A-Za-z_0-9]*)\}|([A-Za-z_][A-Za-z_0-9]*))`)
var tempDirectory = regexp.MustCompile(`^\$\(mktemp[ \t]+-d[ \t]+(?:"([^"]+)"|([^"' \t]+))\)$`)

func (s *scratchScript) expand(word string) string {
	return pathVariable.ReplaceAllStringFunc(word, func(ref string) string {
		if val, ok := s.vars[strings.Trim(ref, "${}")]; ok {
			return val
		}
		return ref
	})
}

func (s *scratchScript) inside(path string) bool {
	rel, err := filepath.Rel(s.root, path)
	return err == nil && filepath.IsLocal(rel)
}

func (s *scratchScript) path(word string) string {
	if Unknown(s.cwd, word) || strings.ContainsAny(word, "*?[{") {
		return ""
	}
	return Resolve(s.cwd, word)
}

func (s *scratchScript) command(c Simple, literal []bool, before, after string) *Simple {
	if before != "&&" {
		for name := range s.temps {
			delete(s.vars, name)
		}
		clear(s.temps)
	}
	words := slices.Clone(c.Words)
	for i := range words {
		if !literal[i] {
			words[i] = s.expand(words[i])
		}
	}
	s.guard = s.guard && before == "&&"
	at := &Simple{Words: words, Cwd: s.cwd, MaybeCwd: s.uncertain && !s.guard, Plain: c.Plain}
	setup := after != "|" && after != "&" && (before == "" || before == "&&" && s.expected)
	s.expected = false
	if slices.Contains(ShellWords, words[0]) {
		setup = false
		clear(s.vars)
		s.cwd, s.uncertain, s.guard = "", true, false
	}
	switch words[0] {
	case "cd", "pushd", "popd":
		if after == "|" || after == "&" {
			return at
		}
		s.cwd, s.uncertain, s.guard = "", true, false
		if len(words) == 2 && words[1] != "" && !strings.HasPrefix(words[1], "-") {
			dir := at.Cwd
			if at.MaybeCwd {
				dir = ""
			}
			if !Unknown(dir, words[1]) && !strings.ContainsAny(words[1], "*?[{") {
				s.cwd = Resolve(dir, words[1])
				s.expected = setup && s.directory(s.cwd)
				s.uncertain, s.guard = !s.expected, before != "||" && before != "|" && before != "&"
			}
		}
	case "mkdir":
		if setup && !at.MaybeCwd {
			s.expected = true
			parents := slices.Contains(words, "-p") || slices.Contains(words, "--parents")
			for _, arg := range words[1:] {
				if arg != "-p" && arg != "--parents" && arg != "--" {
					path := s.path(arg)
					created := path != "" && (parents || s.directory(filepath.Dir(path))) && s.record(path)
					s.expected = s.expected && created
					if parents && created {
						for parent := filepath.Dir(path); parent != path && s.inside(parent); parent = filepath.Dir(parent) {
							s.record(parent)
							path = parent
						}
					}
				}
			}
		}
	case "git":
		if setup && !at.MaybeCwd {
			dir, args := at.Cwd, words[1:]
			for len(args) >= 2 && args[0] == "-C" {
				path := args[1]
				if Unknown(dir, path) || strings.ContainsAny(path, "*?[{") {
					return at
				}
				if path != "" {
					dir = Resolve(dir, path)
					if !s.directory(dir) {
						return at
					}
				}
				args = args[2:]
			}
			s.expected = s.record(GitDestination(dir, args))
		}
	default:
		s.assign(c.Words, literal, setup, after)
	}
	return at
}

func (s *scratchScript) record(path string) bool {
	if path == "" || !s.inside(path) {
		return false
	}
	if info, err := os.Stat(path); !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
		return false
	}
	if s.created == nil {
		s.created = make(map[string]bool)
	}
	s.created[path] = true
	return true
}

func (s *scratchScript) directory(path string) bool {
	info, err := os.Stat(path)
	return s.created[path] || err == nil && info.IsDir()
}

func (s *scratchScript) assign(words []string, literal []bool, setup bool, after string) {
	export := words[0] == "export"
	if export {
		words = words[1:]
		literal = literal[1:]
	} else if SetsVariables(words) || slices.Contains([]string{"read", "mapfile", "readarray", "getopts", "let", "for", "select"}, words[0]) ||
		words[0] == "printf" && slices.Contains(words, "-v") {
		clear(s.vars)
		return
	}
	if !export && slices.ContainsFunc(words, func(w string) bool { return !Assignment.MatchString(w) }) {
		return
	}
	s.expected = setup && len(words) > 0
	for i, word := range words {
		name, value, assigned := strings.Cut(word, "=")
		if !assigned {
			continue
		}
		if !literal[i] {
			value = s.expand(value)
		}
		delete(s.vars, name)
		delete(s.temps, name)
		if !setup {
			continue
		}
		// Only expand simple paths. A mktemp result has a known parent;
		// use its template to check that parent before the command runs.
		if match := tempDirectory.FindStringSubmatch(value); !literal[i] && match != nil {
			s.expected = false
			template := match[1] + match[2]
			path := s.path(template)
			if after == "&&" && strings.HasSuffix(template, "XXXXXX") && s.inside(path) {
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					value = path
					if s.temps == nil {
						s.temps = make(map[string]bool)
					}
					s.temps[name] = true
				}
			}
		}
		if filepath.IsAbs(value) && s.path(value) != "" && !strings.ContainsAny(value, " \t\n") {
			if s.vars == nil {
				s.vars = make(map[string]string)
			}
			s.vars[name] = value
		}
	}
}

// GitDestination recognizes the usual init and clone forms that create a
// directory. It leaves options that can change Git's location to the policy.
func GitDestination(cwd string, words []string) string {
	if len(words) == 0 || words[0] != "init" && words[0] != "clone" {
		return ""
	}
	name, words := words[0], words[1:]
	var args []string
	for i := 0; i < len(words); i++ {
		opt, _, attached := strings.Cut(words[i], "=")
		switch opt {
		case "-q", "--quiet", "-v", "--verbose", "--bare", "--no-local", "--local", "--shared", "--no-checkout", "--single-branch":
		case "-b", "--initial-branch", "--branch", "--depth", "--template", "--object-format", "--ref-format", "--reference", "--reference-if-able":
			if !attached {
				i++
			}
		case "--":
			args = append(args, words[i+1:]...)
			i = len(words)
		default:
			if strings.HasPrefix(opt, "-") {
				return ""
			}
			args = append(args, words[i])
		}
	}
	if name == "init" && len(args) == 0 {
		return cwd
	}
	if name == "clone" && len(args) == 1 && !Unknown(cwd, args[0]) {
		source := filepath.Base(strings.TrimRight(args[0], "/"))
		if _, tail, ok := strings.Cut(source, ":"); ok {
			source = tail
		}
		args = append(args, strings.TrimSuffix(source, ".git"))
	}
	if name == "init" && len(args) != 1 || name == "clone" && len(args) != 2 {
		return ""
	}
	path := args[len(args)-1]
	if path == "" || Unknown(cwd, path) || strings.ContainsAny(path, "*?[{") {
		return ""
	}
	return Resolve(cwd, path)
}
