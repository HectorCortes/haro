package policy

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/HectorCortes/haro/internal/agent/shell"
)

type readOptions struct {
	flags, values, optional string
}

var gitReadOptions = map[string]readOptions{
	"rev-parse": {flags: "--verify -q --quiet --symbolic --symbolic-full-name --all --show-toplevel --show-prefix --show-cdup --git-dir --absolute-git-dir --git-common-dir --is-inside-work-tree --is-inside-git-dir --is-bare-repository --is-shallow-repository",
		values: "--git-path --path-format", optional: "--short --abbrev-ref --branches --tags --remotes"},
	"merge-base":   {flags: "-a --all --octopus --independent --is-ancestor --fork-point"},
	"ls-tree":      {flags: "-r -t -d -l -z --long --name-only --name-status --object-only --full-name --full-tree", optional: "--abbrev"},
	"show-ref":     {flags: "--head --heads --branches --tags -d --dereference -s --verify -q --quiet", optional: "--hash"},
	"rev-list":     {flags: "--count --all --branches --tags --remotes --no-merges --merges --first-parent --reverse --left-right --abbrev-commit --parents", values: "-n --max-count --since --until --author --grep", optional: "--branches --tags --remotes"},
	"cat-file":     {flags: "-p -t -s -e"},
	"describe":     {flags: "--tags --all --always --long --contains --exact-match --first-parent", values: "--match --exclude", optional: "--abbrev"},
	"for-each-ref": {values: "--format --sort --count --points-at", optional: "--merged --no-merged --contains --no-contains"},
	"branch":       {flags: "-l --list -a -r -v -vv --all --remotes --show-current", values: "--format --sort --points-at", optional: "--merged --no-merged --contains --no-contains"},
	"tag":          {flags: "-l --list", values: "--format --sort --points-at", optional: "--merged --no-merged --contains --no-contains -n"},
	"grep":         {flags: "-n -i -l -L -c -w -v -q -h -H -o -E -F -G -P --cached --heading --break --and --or --not", values: "-e -A -B -C"},
	"archive":      {values: "--prefix -o --output", optional: "--format"},
}

var numberedGitOption = regexp.MustCompile(`^(-[0-9]+|-n[0-9]+|-[ABC][0-9]+)$`)

func literalGitArg(word string) bool {
	return !strings.ContainsAny(word, "$`") && !strings.HasPrefix(word, "{")
}

// gitRead accepts only the documented forms of the additional read commands.
func (p Policy) gitRead(name string, args []string, dir string) bool {
	options, ok := gitReadOptions[name]
	if !ok {
		return false
	}
	flags, values, optional := strings.Fields(options.flags), strings.Fields(options.values), strings.Fields(options.optional)
	listing, operand, positional := false, false, false
	var readArgs []string
	for i := 0; i < len(args); i++ {
		start := i
		arg := args[i]
		if !literalGitArg(arg) {
			return false
		}
		if positional || !strings.HasPrefix(arg, "-") {
			operand = true
			readArgs = append(readArgs, arg)
			continue
		}
		if arg == "--" {
			positional = true
			continue
		}
		opt, value, attached := strings.Cut(arg, "=")
		if len(arg) > 2 && (name == "archive" && strings.HasPrefix(arg, "-o") || name == "grep" && strings.HasPrefix(arg, "-e")) {
			opt, value, attached = arg[:2], arg[2:], true
		}
		switch {
		case slices.Contains(flags, opt) && !attached:
		case slices.Contains(values, opt):
			if !attached {
				i++
				if i == len(args) || !literalGitArg(args[i]) || strings.HasPrefix(args[i], "-") {
					return false
				}
				value = args[i]
			}
		case slices.Contains(optional, opt):
		case numberedGitOption.MatchString(arg) && (name == "rev-list" && (arg[1] == 'n' || arg[1] >= '0' && arg[1] <= '9') ||
			name == "tag" && arg[1] == 'n' || name == "grep" && strings.ContainsRune("ABC", rune(arg[1]))):
		default:
			return false
		}
		switch opt {
		case "--format", "--sort":
			if strings.Contains(strings.ToLower(value), "signature") || name == "archive" && value != "tar" && value != "zip" {
				return false
			}
		case "-l", "--list", "--points-at", "--contains", "--no-contains", "--merged", "--no-merged":
			listing = true
		case "-o", "--output":
			if name == "archive" {
				if !p.archiveOutput(dir, value) {
					return false
				}
				continue // the write path has its own checks
			}
		}
		readArgs = append(readArgs, args[start:i+1]...)
	}
	if (name == "branch" || name == "tag") && operand && !listing {
		return false
	}
	if !p.Any && slices.ContainsFunc(paths(readArgs, dir), func(path string) bool {
		return !p.readable(path)
	}) {
		return false
	}
	if name == "archive" && !p.Any {
		out, err := (scratchRepo{dir: dir}).run("config", "--get-regexp", `^filter\..*\.(smudge|process)$`)
		return (err == nil || gitExit(err, 1)) && len(out) == 0
	}
	return true
}

func (p Policy) archiveOutput(dir, value string) bool {
	at := shell.Resolve(dir, value)
	ext := filepath.Ext(value)
	isGit := func(part string) bool { return strings.EqualFold(part, ".git") }
	return literalGitArg(value) && (ext == ".tar" || ext == ".zip") &&
		(p.scratch(at) || p.Edit && inside(at, p.Worktree)) &&
		!slices.ContainsFunc(shell.Parts(at), isGit) && !slices.ContainsFunc(shell.Parts(value), isGit)
}
