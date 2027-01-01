package policy

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent/shell"
)

const useScratchGit = "Use git -C with the full path of a repository in your scratch folder."

type scratchRepo struct {
	dir          string
	options, env []string
}

func (r scratchRepo) run(args ...string) ([]byte, error) {
	return runGit(r.dir, r.env, append(slices.Clone(r.options), args...)...)
}

func runGit(dir string, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-pager"}, args...)...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), append([]string{"LC_ALL=C"}, env...)...)
	cmd.WaitDelay = 100 * time.Millisecond
	return cmd.Output()
}

func gitExit(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func safeGitEnv(word string) bool {
	name, value, _ := strings.Cut(word, "=")
	return name == "GIT_CONFIG_NOSYSTEM" ||
		(name == "GIT_CONFIG_GLOBAL" || name == "GIT_CONFIG_SYSTEM") && value == "/dev/null"
}

// scratchGit checks the repository Git would use and the few commands that
// commonly change a second repository or global settings.
func (p Policy) scratchGit(c shell.Simple, name string, args, env []string, copied bool) string {
	deny := func(check, alternative string) string {
		return "Git " + name + " needs the user's approval because " + check + ". " + alternative
	}
	r := scratchRepo{dir: c.Cwd}
	if c.MaybeCwd {
		r.dir = ""
	}
	for _, setting := range env {
		if !chooses.MatchString(setting) {
			continue
		}
		if !safeGitEnv(setting) {
			key, _, _ := strings.Cut(setting, "=")
			return deny(key+" selects Git's repository or configuration", "Remove "+key+" and use literal -C, --git-dir or --work-tree paths inside scratch.")
		}
		r.env = append(r.env, setting)
	}

	globals := c.Words[1 : len(c.Words)-len(args)-1]
	for i := 0; i < len(globals); i++ {
		word := globals[i]
		opt, value, attached := strings.Cut(word, "=")
		switch opt {
		case "--no-pager", "--paginate":
			continue
		case "--bare":
			r.options = append(r.options, opt)
			continue
		case "--config-env":
			return deny("--config-env selects Git's configuration from a variable", useScratchGit)
		case "-C", "--git-dir", "--work-tree", "-c":
			if !attached {
				i++
				if i == len(globals) {
					return deny("Git's location options are incomplete", useScratchGit)
				}
				value = globals[i]
			}
		default:
			return deny("Git's location options could not be checked", useScratchGit)
		}
		switch opt {
		case "-C":
			if !literalGitPath(r.dir, value) {
				return deny("the -C folder is not literal", useScratchGit)
			}
			if value != "" {
				r.dir = shell.Resolve(r.dir, value)
			}
		case "-c":
			// A dynamic author or alias does not select the repository.
			key, _, _ := strings.Cut(strings.ToLower(value), "=")
			if literalGitArg(value) {
				r.options = append(r.options, opt, value)
			} else if !literalGitArg(key) || strings.HasPrefix(key, "core.") || strings.HasPrefix(key, "include") {
				return deny("a variable selects Git's configuration", useScratchGit)
			}
		default:
			if !literalGitPath(r.dir, value) {
				return deny("the Git location or configuration is not literal", useScratchGit)
			}
			r.options = append(r.options, opt+"="+value)
		}
	}
	dest := shell.GitDestination(r.dir, append([]string{name}, args...))
	explicitDestination := dest != "" && len(args) != 0 && len(r.options) == 0 && p.scratch(dest)
	if c.MaybeCwd && r.dir == "" && !explicitDestination {
		return deny("the preceding cd could fail or resolve to another folder", "Join a literal cd in scratch to git with &&, or use git -C with the full scratch path.")
	}
	if !p.scratch(r.dir) && !explicitDestination {
		return deny("its working directory is outside scratch or unknown", useScratchGit)
	}
	for i, option := range r.options {
		key, path, _ := strings.Cut(option, "=")
		if key == "--git-dir" || key == "--work-tree" {
			path = shell.Resolve(r.dir, path)
			if !p.scratch(path) {
				return deny(key+" points outside scratch", useScratchGit)
			}
			r.options[i] = key + "=" + path
		}
	}
	repository := r
	if explicitDestination {
		repository.dir = dest
	}
	hasRepo, why := p.scratchRepository(repository)
	if why != "" {
		return deny(why, useScratchGit)
	}
	if !hasRepo && copied {
		return deny("an earlier copy or move can bring in a .git file or link", "Create a fresh repository with git init or git clone in scratch.")
	}
	if check := scratchGitChecks[name]; check != nil {
		if why, alternative := check(p, r, args); why != "" {
			return deny(why, alternative)
		}
	}
	return ""
}

func (p Policy) scratchRepository(r scratchRepo) (bool, string) {
	dir := r.dir
	for {
		_, err := os.Stat(r.dir)
		if !os.IsNotExist(err) {
			break
		}
		// A line may create its own working directory before Git runs. An
		// existing parent can still supply the repository for that command.
		parent := filepath.Dir(r.dir)
		if parent == r.dir {
			return false, "the Git working directory could not be checked"
		}
		r.dir = parent
	}
	out, err := r.run("rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir", "--is-bare-repository", "--show-toplevel")
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	var exit *exec.ExitError
	if len(out) == 0 && errors.As(err, &exit) {
		message := string(exit.Stderr)
		if strings.HasPrefix(message, "fatal: not a git repository (or any of the parent directories)") ||
			strings.HasPrefix(message, "fatal: not a git repository (or any parent up to mount point ") {
			return false, ""
		}
	}
	var paths []string
	switch {
	case err == nil && len(lines) == 4:
		paths = []string{lines[0], lines[1], lines[3]}
	case gitExit(err, 128) && len(lines) == 3 && lines[2] == "true":
		paths = lines[:2] // A bare repository has no worktree.
	default:
		return false, "Git did not identify its repository within the check"
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || !p.scratch(shell.Resolve(r.dir, path)) {
			return false, "Git's directory, common directory or worktree is outside scratch"
		}
	}
	return r.dir == dir, ""
}

var scratchGitChecks = map[string]func(Policy, scratchRepo, []string) (string, string){
	"config": scratchConfig,
	"init":   scratchInit,
	"maintenance": func(Policy, scratchRepo, []string) (string, string) {
		return "maintenance can change shared configuration", "For local housekeeping, use git gc in the scratch repository."
	},
	"push":         scratchSend,
	"send-pack":    scratchSend,
	"receive-pack": scratchSend,
}

// optionPrefix also recognizes the unambiguous abbreviations Git accepts.
func optionPrefix(given, full string) bool {
	return len(given) > 2 && strings.HasPrefix(full, given)
}

func literalGitPath(dir, value string) bool {
	return !shell.Unknown(dir, value) && !strings.ContainsAny(value, "*?[{")
}

func scratchConfig(p Policy, r scratchRepo, args []string) (string, string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		opt, value, attached := strings.Cut(arg, "=")
		switch {
		case !literalGitArg(arg), optionPrefix(opt, "--global"), optionPrefix(opt, "--system"), strings.EqualFold(arg, "core.worktree"):
			return "config can change the worktree location or settings outside scratch", "Use git config --local with a literal key other than core.worktree."
		case optionPrefix(opt, "--file"), strings.HasPrefix(opt, "-f"):
			if strings.HasPrefix(arg, "-f") && len(arg) > 2 {
				value, attached = arg[2:], true
			}
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if value == "" || !literalGitPath(r.dir, value) || !p.scratch(shell.Resolve(r.dir, value)) {
				return "the config file is outside scratch or unknown", "Use git config --local or --file with the full path to a file inside scratch."
			}
		}
	}
	return "", ""
}

func scratchInit(p Policy, r scratchRepo, args []string) (string, string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		opt, value, attached := strings.Cut(arg, "=")
		switch {
		case optionPrefix(opt, "--separate-git-dir"), optionPrefix(opt, "--template"),
			optionPrefix(opt, "--initial-branch"), optionPrefix(opt, "--object-format"), optionPrefix(opt, "--ref-format"), opt == "-b":
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if !optionPrefix(opt, "--separate-git-dir") {
				continue
			}
			arg = value
		case strings.HasPrefix(arg, "-"):
			continue
		}
		if !literalGitPath(r.dir, arg) || !p.scratch(shell.Resolve(r.dir, arg)) {
			return "the init destination is outside scratch or unknown", "Give git init a full destination and --separate-git-dir inside scratch."
		}
	}
	return "", ""
}

func scratchSend(p Policy, r scratchRepo, args []string) (string, string) {
	alternative := "Use a literal local destination inside scratch and keep local remotes inside scratch."
	checkAddress := func(address string) (local, inside bool) {
		if strings.HasPrefix(address, "file://") {
			u, err := url.Parse(address)
			if err != nil || u.Host != "" && u.Host != "localhost" {
				return true, false
			}
			address = u.Path
		} else if strings.Contains(address, ":") && filepath.VolumeName(address) == "" {
			return false, false
		}
		return true, literalGitPath(r.dir, address) && p.scratch(shell.Resolve(r.dir, address))
	}
	out, err := r.run("remote", "-v")
	if err != nil && !gitExit(err, 128) {
		return "Git could not list its remotes", alternative
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		_, address, ok := strings.Cut(line, "\t")
		if ok {
			address = strings.TrimSuffix(strings.TrimSuffix(address, " (fetch)"), " (push)")
			if local, inside := checkAddress(address); local && !inside {
				return "a Git remote points outside scratch", alternative
			}
		}
	}
	destination := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		opt, value, attached := strings.Cut(arg, "=")
		if !literalGitArg(arg) {
			return "the Git destination is not literal", alternative
		}
		switch {
		case optionPrefix(opt, "--repo"):
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if _, inside := checkAddress(value); !inside {
				return "the Git destination is outside scratch or unknown", alternative
			}
			continue
		case optionPrefix(opt, "--receive-pack"), optionPrefix(opt, "--exec"):
			return "a Git option selects another receive program", alternative
		case optionPrefix(opt, "--recurse-submodules"):
			if !attached && i+1 < len(args) {
				i++
				value = args[i]
			}
			if value != "no" && value != "check" {
				return "the push can send changes from submodule repositories", "Use --recurse-submodules=no and a local destination inside scratch."
			}
			continue
		case opt == "-o", optionPrefix(opt, "--push-option"):
			if !attached {
				i++
			}
			continue
		case strings.HasPrefix(arg, "-"):
			continue
		}
		if !destination {
			if _, inside := checkAddress(arg); !inside {
				return "the Git destination is outside scratch or unknown", alternative
			}
			destination = true
		}
	}
	return "", ""
}

func copiesGitFile(c shell.Simple) bool {
	command := filepath.Base(c.Words[0])
	if !slices.Contains([]string{"cp", "rsync", "mv", "ln"}, command) {
		return false
	}
	args := c.Words[1:]
	hasTargetOption := slices.ContainsFunc(args, func(arg string) bool {
		return arg == "-t" || strings.HasPrefix(arg, "--target-directory")
	})
	for i, arg := range args {
		if i == len(args)-1 && !hasTargetOption || strings.HasPrefix(arg, "-") {
			continue
		}
		if shell.Unknown(c.Cwd, arg) || c.MaybeCwd && !filepath.IsAbs(arg) {
			continue
		}
		paths := []string{filepath.Join(shell.Resolve(c.Cwd, filepath.Dir(arg)), filepath.Base(arg))}
		if strings.ContainsAny(arg, "*?[") {
			paths, _ = filepath.Glob(paths[0])
		}
		for _, path := range paths {
			if filepath.Base(path) == ".git" {
				return true
			}
			if info, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
				source, _ := os.Lstat(path)
				if !info.IsDir() || command == "mv" || command == "ln" || source != nil && source.Mode()&os.ModeSymlink != 0 {
					return true
				}
			}
		}
	}
	return false
}
