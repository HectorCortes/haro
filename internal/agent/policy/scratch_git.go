package policy

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/shell"
)

type scratchRepo struct {
	dir     string
	options []string
}

var gitPathVariables = [...]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"}

// gitEnvironment tracks only assignments in the command being checked.
type gitEnvironment struct {
	paths   [len(gitPathVariables)]string
	changed bool
}

func (e *gitEnvironment) assign(word string) {
	e.changed = e.changed || chooses.MatchString(word)
	key, value, ok := strings.Cut(word, "=")
	if i := slices.Index(gitPathVariables[:], key); ok && i >= 0 {
		e.paths[i] = value
	}
}

func (p Policy) externalGitVariable(dir string, environment gitEnvironment) string {
	for i, path := range environment.paths {
		if literalGitPath(dir, path) && !p.scratch(shell.Resolve(dir, path)) {
			return gitPathVariables[i]
		}
	}
	return ""
}

func (r scratchRepo) run(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append(append([]string{"--no-pager"}, r.options...), args...)...)
	cmd.Dir = r.dir
	return cmd.Output()
}

func literalGitPath(dir, value string) bool {
	return value != "" && !shell.Unknown(dir, value) && !strings.ContainsAny(value, "*?[{")
}

// scratchGitLocation uses only Git's literal global options. Its result can
// locate a command even when there is too little information for a probe.
func scratchGitLocation(cwd string, options []string) (r scratchRepo, known bool) {
	r.dir, known = cwd, true
	for i := 0; i < len(options); i++ {
		opt, value, attached := strings.Cut(options[i], "=")
		switch opt {
		case "--no-pager", "--paginate":
			continue
		case "--bare":
			r.options = append(r.options, opt)
			continue
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env":
			if !attached {
				i++
				if i == len(options) {
					return r, false
				}
				value = options[i]
			}
		default:
			known = false
			continue
		}
		switch opt {
		case "-C":
			if literalGitPath(r.dir, value) {
				r.dir = shell.Resolve(r.dir, value)
				info, err := os.Stat(r.dir)
				known = known && err == nil && info.IsDir()
			} else if value != "" {
				r.dir, known = "", false
			}
		case "-c":
			known = known && literalGitArg(value)
			r.options = append(r.options, opt, value)
		case "--config-env":
			known = false
		default:
			known = known && literalGitArg(value)
			r.options = append(r.options, opt+"="+value)
		}
	}
	return r, known && r.dir != ""
}

// A destination in scratch can be initialized from the worktree.
func (p Policy) initializesScratch(dir, name string, args []string) bool {
	if len(args) == 0 || name != "init" && (name != "clone" || len(args) < 2) {
		return false
	}
	dest := args[len(args)-1]
	return literalGitPath(dir, dest) && p.scratch(shell.Resolve(dir, dest))
}

func (p Policy) scratchLocation(r scratchRepo) bool {
	return p.scratch(r.dir) || slices.ContainsFunc(r.options, func(option string) bool {
		key, path, _ := strings.Cut(option, "=")
		return (key == "--git-dir" || key == "--work-tree") && literalGitPath(r.dir, path) && p.scratch(shell.Resolve(r.dir, path))
	})
}

// scratchGit is a guide against accidents. Unresolved locations, arguments and
// repository probes do not require approval.
func (p Policy) scratchGit(r scratchRepo, name string, args, copies []string, probe bool) string {
	deny := func(check, alternative string) string {
		return "Git " + name + " needs the user's approval because " + check + ". " + alternative
	}
	if name == "config" && p.externalConfig(r.dir, args) {
		return deny("the selected configuration is outside scratch", "Use git config --local or --file with a path inside scratch.")
	}
	if name == "push" && p.externalPush(r, args, probe) {
		return deny("the push destination is a local repository outside scratch", "Push to a local repository inside scratch.")
	}
	if !p.changesRepository(name, args, r.dir) {
		return ""
	}
	if r.dir != "" && slices.ContainsFunc(copies, func(path string) bool { return inside(r.dir, path) }) {
		return deny("an earlier copy brings a .git file or link into this destination", "Clone the source into a fresh folder in scratch, then run Git there.")
	}
	if probe && p.externalRepository(r) {
		return deny("Git's directory, common directory or worktree is outside scratch", "Use git -C with a standalone repository cloned or initialized inside scratch.")
	}
	return ""
}

func (p Policy) changesRepository(name string, args []string, dir string) bool {
	switch name {
	case "branch", "tag":
		return !p.gitRead(name, args, dir)
	case "config":
		return len(args) > 0 && !configRead(args, false)
	case "remote":
		return len(args) > 0 && slices.Contains([]string{"add", "rename", "remove", "rm", "set-head", "set-branches", "set-url", "prune", "update"}, args[0])
	case "worktree":
		return len(args) > 0 && slices.Contains([]string{"add", "lock", "move", "prune", "remove", "repair", "unlock"}, args[0])
	case "stash":
		return len(args) == 0 || !slices.Contains([]string{"list", "show"}, args[0])
	case "reflog":
		return len(args) > 0 && slices.Contains([]string{"delete", "drop", "expire", "write"}, args[0])
	case "symbolic-ref":
		operands := 0
		for _, arg := range args {
			if arg == "-d" || arg == "--delete" {
				return true
			}
			if !strings.HasPrefix(arg, "-") {
				operands++
			}
		}
		return operands > 1
	default:
		return slices.Contains([]string{
			"add", "am", "apply", "bisect", "checkout", "cherry-pick", "clean", "commit",
			"fetch", "gc", "maintenance", "merge", "mv", "notes", "prune", "pull", "push",
			"rebase", "receive-pack", "repack", "replace", "reset", "restore",
			"revert", "rm", "send-pack", "sparse-checkout", "submodule", "switch",
			"update-index", "update-ref", "write-tree",
		}, name)
	}
}

func (p Policy) externalRepository(r scratchRepo) bool {
	if info, err := os.Stat(r.dir); err != nil || !info.IsDir() {
		return false
	}
	// Git prints the first three answers even in a bare repository, where
	// --show-toplevel fails.
	out, err := r.run("rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir", "--is-bare-repository", "--show-toplevel")
	paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	switch {
	case err == nil && len(paths) == 4:
		paths = []string{paths[0], paths[1], paths[3]}
	case len(paths) == 3 && paths[2] == "true":
		paths = paths[:2]
	default:
		return false
	}
	return slices.ContainsFunc(paths, func(path string) bool {
		return filepath.IsAbs(path) && !p.scratch(agent.Real(path))
	})
}

func (p Policy) externalConfig(dir string, args []string) bool {
	for i, arg := range args {
		opt, value, attached := strings.Cut(arg, "=")
		switch {
		case opt == "--":
			return false
		case opt == "--global" || opt == "--system":
			return !configRead(args, true)
		case opt == "--file" || opt == "-f":
			if !attached && i+1 < len(args) {
				value = args[i+1]
			}
		case strings.HasPrefix(opt, "-f") && len(opt) > 2:
			value = arg[2:]
		default:
			continue
		}
		return value != "-" && literalGitPath(dir, value) && !p.scratch(shell.Resolve(dir, value))
	}
	return false
}

func configRead(args []string, global bool) bool {
	implicitRead := global
	for i := 0; i < len(args); i++ {
		opt, _, attached := strings.Cut(args[i], "=")
		switch opt {
		case "--get", "--get-all", "--get-regexp", "--list", "-l", "get", "list":
			return !attached
		case "--get-urlmatch":
			return !global && !attached
		case "--global", "--system":
		case "--type", "--default":
			if !attached {
				i++
			}
		case "--", "--add", "--replace-all", "--unset", "--unset-all", "--rename-section", "--remove-section", "-e", "--edit":
			return false
		default:
			if !strings.HasPrefix(opt, "-") {
				return implicitRead && i == len(args)-1 && strings.Contains(opt, ".") &&
					literalGitArg(args[i]) && !strings.ContainsAny(args[i], "*?[{")
			}
			implicitRead = false
		}
	}
	return false
}

func pushDestination(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		opt, value, attached := strings.Cut(arg, "=")
		switch opt {
		case "--", "--repo":
			if !attached && i+1 < len(args) {
				return args[i+1]
			}
			return value
		case "-o", "--push-option", "--receive-pack", "--exec", "--recurse-submodules":
			if !attached {
				i++
			}
		default:
			if !strings.HasPrefix(arg, "-") {
				return arg
			}
		}
	}
	return ""
}

func (p Policy) externalPush(r scratchRepo, args []string, probe bool) bool {
	remote := pushDestination(args)
	if strings.HasPrefix(remote, "file://") || filepath.IsAbs(remote) || strings.HasPrefix(remote, "./") || strings.HasPrefix(remote, "../") {
		return p.externalLocalAddress(r.dir, remote)
	}
	if probe && (remote == "" || literalGitPath(r.dir, remote)) {
		if remote == "" {
			remote = r.defaultPushRemote()
		}
		if out, err := r.run("remote", "-v"); err == nil {
			found := false
			for line := range strings.SplitSeq(string(out), "\n") {
				name, address, _ := strings.Cut(line, "\t")
				if address, push := strings.CutSuffix(address, " (push)"); push && name == remote {
					found = true
					if p.externalLocalAddress(r.dir, address) {
						return true
					}
				}
			}
			if found {
				return false
			}
		}
	}
	if !p.externalLocalAddress(r.dir, remote) {
		return false
	}
	_, err := os.Stat(shell.Resolve(r.dir, remote))
	return err == nil || strings.ContainsAny(remote, "/\\")
}

func (r scratchRepo) defaultPushRemote() string {
	branch, _ := r.run("symbolic-ref", "--short", "HEAD")
	config := []string{"remote.pushDefault"}
	if name := strings.TrimSpace(string(branch)); name != "" {
		config = []string{"branch." + name + ".pushRemote", "remote.pushDefault", "branch." + name + ".remote"}
	}
	for _, key := range config {
		if value, err := r.run("config", "--get", key); err == nil {
			return strings.TrimSuffix(string(value), "\n")
		}
	}
	if remotes, err := r.run("remote"); err == nil {
		if name := strings.TrimSpace(string(remotes)); name != "" && !strings.Contains(name, "\n") {
			return name
		}
	}
	return "origin"
}

func (p Policy) externalLocalAddress(dir, address string) bool {
	if strings.HasPrefix(address, "file://") {
		u, err := url.Parse(address)
		if err != nil || u.Host != "" && u.Host != "localhost" {
			return false
		}
		address = u.Path
	} else if strings.Contains(address, ":") && filepath.VolumeName(address) == "" {
		return false // a network address
	}
	return literalGitPath(dir, address) && !p.scratch(shell.Resolve(dir, address))
}

// trackCopiedGitFiles remembers destinations that receive linked Git metadata
// and drops them when a later command explicitly removes the copied .git.
func (p Policy) trackCopiedGitFiles(c shell.Simple, copies []string) []string {
	switch filepath.Base(c.Words[0]) {
	case "cp", "rsync", "mv":
		return append(copies, p.copiedGitFiles(c)...)
	case "rm":
		if len(copies) > 0 {
			return slices.DeleteFunc(slices.Clone(copies), func(dir string) bool {
				return slices.ContainsFunc(c.Words[1:], func(word string) bool {
					return !strings.HasPrefix(word, "-") && filepath.Base(word) == ".git" &&
						literalGitPath(c.Cwd, word) && shell.Resolve(c.Cwd, filepath.Dir(word)) == dir
				})
			})
		}
	}
	return copies
}

// copiedGitFiles recognizes a plain transfer with a source and destination.
// Only dot-prefixed glob components can match hidden entries.
func (p Policy) copiedGitFiles(c shell.Simple) []string {
	name := filepath.Base(c.Words[0])
	var operands []string
	recursive, options, noTargetDir := name == "mv", true, false
	for _, word := range c.Words[1:] {
		switch {
		case options && word == "--":
			options = false
		case options && strings.HasPrefix(word, "-"):
			if strings.HasPrefix(word, "--") {
				recursive = recursive || word == "--recursive" || word == "--archive"
				noTargetDir = noTargetDir || word == "--no-target-directory"
			} else {
				recursive = recursive || strings.ContainsAny(word, "ar") || name == "cp" && strings.Contains(word, "R")
				noTargetDir = noTargetDir || name != "rsync" && strings.Contains(word, "T")
			}
		default:
			operands = append(operands, word)
		}
	}
	if len(operands) != 2 || !literalGitPath(c.Cwd, operands[1]) {
		return nil
	}
	dest := shell.Resolve(c.Cwd, operands[1])
	if !p.scratch(dest) {
		return nil
	}
	source := strings.TrimRight(operands[0], "/")
	contents := filepath.Base(source) == "." || name == "rsync" && strings.HasSuffix(operands[0], "/")
	switch source {
	case "$PWD", "$(pwd)", "$PWD/.":
		source = c.Cwd
	}
	if source == "" || shell.Unknown(c.Cwd, source) {
		return nil
	}
	sources := []string{filepath.Join(shell.Resolve(c.Cwd, filepath.Dir(source)), filepath.Base(source))}
	if strings.ContainsAny(source, "*?[") {
		if !strings.HasPrefix(filepath.Base(source), ".") {
			return nil
		}
		sources, _ = filepath.Glob(sources[0])
	}
	info, err := os.Stat(dest)
	var copies []string
	for _, src := range sources {
		target := dest
		if err == nil && info.IsDir() && !contents && !noTargetDir {
			target = filepath.Join(dest, filepath.Base(src))
		}
		if filepath.Base(src) == ".git" && filepath.Base(target) == ".git" {
			if git, err := os.Lstat(src); err == nil && !git.IsDir() {
				copies = append(copies, filepath.Dir(target))
			}
		} else if info, err := os.Lstat(filepath.Join(src, ".git")); recursive && err == nil && !info.IsDir() {
			copies = append(copies, target)
		}
	}
	return copies
}

func gitExit(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}
