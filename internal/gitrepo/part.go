package gitrepo

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// HasGitlinks reports whether a tree contains submodules, or whether the
// index contains them if tree is empty. Gitlinks need no .gitmodules entry.
func (r Repo) HasGitlinks(ctx context.Context, tree string) (bool, error) {
	args := []string{"ls-tree", "-r", "-z", tree}
	if tree == "" {
		args = []string{"ls-files", "--stage", "-z"}
	}
	out, err := r.git(ctx, args...)
	for entry := range strings.SplitSeq(out, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			return true, err
		}
	}
	return false, err
}

// PartSnapshot reads the worktree through a temporary index. Exclusions
// apply to untracked files only. The rollback snapshot includes every tracked
// path, including staged additions and paths the workflow never commits.
func (r Repo) PartSnapshot(ctx context.Context, base string, exclude []string) (string, error) {
	return r.partIndex(ctx, base, func(index partIndexCommand) (string, error) {
		if _, err := index("", "add", "-u"); err != nil {
			return "", err
		}
		added, err := r.git(ctx, "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=A", "-z", base)
		if err != nil {
			return "", err
		}
		untracked, err := index("", append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, pathspec(exclude)...)...)
		if err != nil {
			return "", err
		}
		names := splitPaths(untracked)
		for _, name := range splitPaths(added) {
			if _, err := os.Lstat(filepath.Join(r.Dir, name)); err == nil {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			if _, err := index(strings.Join(names, "\x00")+"\x00", "--literal-pathspecs", "add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
				return "", err
			}
		}
		return r.partCommit(ctx, base, index)
	})
}

// PartForJoin removes excluded edits from the snapshot that will be joined.
func (r Repo) PartForJoin(ctx context.Context, base, snapshot string, exclude []string) (string, error) {
	saved, err := r.partIndex(ctx, snapshot, func(index partIndexCommand) (string, error) {
		if len(exclude) > 0 {
			if _, err := index("", append([]string{"reset", "--quiet", base}, excluded(exclude)...)...); err != nil {
				return "", err
			}
		}
		return r.partCommit(ctx, base, index)
	})
	if err != nil {
		return "", err
	}
	if nested, err := r.embeddedChanges(ctx, base, saved); err != nil {
		return "", err
	} else if len(nested) > 0 {
		return "", fmt.Errorf("%s: another git repository; its content cannot be committed", strings.Join(nested, ", "))
	}
	return saved, nil
}

type partIndexCommand func(string, ...string) (string, error)

func (r Repo) partIndex(ctx context.Context, base string, use func(partIndexCommand) (string, error)) (string, error) {
	// Keep the temporary index beside the worktree's real index.
	gitDir, err := r.git(ctx, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(strings.TrimSuffix(gitDir, "\n"), "haro-index-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	index := func(input string, args ...string) (string, error) {
		out, _, err := r.gitCommand(ctx, filepath.Join(dir, "index"), input, args...)
		return out, err
	}
	if _, err := index("", "read-tree", base); err != nil {
		return "", err
	}
	return use(index)
}

func (r Repo) partCommit(ctx context.Context, base string, index partIndexCommand) (string, error) {
	tree, err := index("", "write-tree")
	if err != nil {
		return "", err
	}
	tree = strings.TrimSpace(tree)
	original, err := r.git(ctx, "rev-parse", base+"^{tree}")
	if err != nil {
		return "", err
	}
	if tree == strings.TrimSpace(original) {
		return base, nil
	}
	out, err := r.git(ctx, "-c", "commit.gpgSign=false", "commit-tree", tree, "-p", base, "-m", "Haro part snapshot")
	return strings.TrimSpace(out), err
}

func splitPaths(out string) []string {
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 })
}

// PartObstructions lists untracked paths an incoming tree could replace.
func (r Repo) PartObstructions(ctx context.Context, snapshot, tip string) ([]string, error) {
	out, err := r.partIndex(ctx, snapshot, func(index partIndexCommand) (string, error) {
		return index("", "ls-files", "--others", "-z")
	})
	if err != nil || out == "" {
		return nil, err
	}
	incoming, err := r.git(ctx, "ls-tree", "-r", "--name-only", "-z", tip)
	if err != nil {
		return nil, err
	}
	paths := splitPaths(incoming)
	slices.Sort(paths)
	var blocked []string
	for _, name := range splitPaths(out) {
		name = strings.TrimSuffix(name, "/")
		i, _ := slices.BinarySearch(paths, name+"/")
		if i < len(paths) && strings.HasPrefix(paths[i], name+"/") {
			blocked = append(blocked, name)
			continue
		}
		for p := name; p != "."; p = path.Dir(p) {
			if _, found := slices.BinarySearch(paths, p); found {
				blocked = append(blocked, name)
				break
			}
		}
	}
	return blocked, nil
}

func (r Repo) ResetPart(ctx context.Context, mode, ref string) error {
	_, err := r.git(ctx, "reset", mode, ref)
	return err
}

func (r Repo) PartIndexTree(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "write-tree")
	return strings.TrimSpace(out), err
}

func (r Repo) PartPatch(ctx context.Context, from, to string, exclude []string) (string, error) {
	return r.git(ctx, append([]string{"diff", "--binary", "--src-prefix=a/", "--dst-prefix=b/", "--no-color",
		"--no-ext-diff", "--no-textconv", from, to}, pathspec(exclude)...)...)
}

// RestorePart forces the agent's saved tree back, then leaves its work
// uncommitted on the original base.
func (r Repo) RestorePart(ctx context.Context, base, snapshot string) error {
	if snapshot != "" {
		if err := r.ResetPart(ctx, "--hard", snapshot); err != nil {
			return err
		}
	}
	return r.ResetPart(ctx, "--mixed", base)
}
