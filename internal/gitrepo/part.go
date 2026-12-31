package gitrepo

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// PartMarks reads conflict markers by comparing each file with its index stages.
func (r Repo) PartMarks(ctx context.Context, files []string) (map[string][]string, []string, error) {
	stages, err := r.git(ctx, "ls-files", "--unmerged", "-z")
	if err != nil {
		return nil, nil, err
	}
	versions := make(map[string][]string)
	for _, entry := range splitPaths(stages) {
		meta, name, _ := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return nil, nil, fmt.Errorf("invalid unmerged index entry for %q", name)
		}
		if fields[0] != "160000" {
			versions[name] = append(versions[name], fields[1])
		}
	}
	root, err := os.OpenRoot(r.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	marks := make(map[string][]string)
	unmarked := []string{}
	for _, name := range files {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			unmarked = append(unmarked, name)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		body, err := root.ReadFile(name)
		if err != nil {
			return nil, nil, err
		}
		literal := make(map[string]bool)
		for _, oid := range versions[name] {
			blob, err := r.git(ctx, "cat-file", "blob", oid)
			if err != nil {
				return nil, nil, err
			}
			for line := range strings.SplitSeq(blob, "\n") {
				literal[strings.TrimSuffix(line, "\r")] = true
			}
		}
		if !strings.ContainsRune(string(body), 0) {
			for line := range strings.SplitSeq(string(body), "\n") {
				line = strings.TrimSuffix(line, "\r")
				if line != "" && strings.ContainsRune("<|=>", rune(line[0])) && !literal[line] {
					marks[name] = append(marks[name], line)
					literal[line] = true
				}
			}
		}
		if len(marks[name]) == 0 {
			unmarked = append(unmarked, name)
		}
	}
	return marks, unmarked, nil
}

func (r Repo) RestoreExcludedPartEdits(ctx context.Context, base, original, tip string, exclude []string) error {
	if len(exclude) == 0 {
		return nil
	}
	names, err := r.git(ctx, append([]string{"diff", "--name-only", "--no-renames", "-z", base, original}, excluded(exclude)...)...)
	if err != nil || names == "" {
		return err
	}
	// Git restore rejects a path missing from both the source and index.
	different, err := r.git(ctx, append([]string{"diff", "--name-only", "--no-renames", "-z", tip, original}, excluded(exclude)...)...)
	if err != nil {
		return err
	}
	tipChanges := splitPaths(different)
	paths := splitPaths(names)
	paths = slices.DeleteFunc(paths, func(name string) bool {
		return !slices.Contains(tipChanges, name)
	})
	if len(paths) == 0 {
		return nil
	}
	_, err = r.gitInput(ctx, strings.Join(paths, "\x00")+"\x00", "--literal-pathspecs", "restore", "--source="+original, "--staged", "--worktree", "--pathspec-from-file=-", "--pathspec-file-nul")
	return err
}

// SyncPartObjects pins the snapshots visible to GC from any checkout.
func (r Repo) SyncPartObjects(ctx context.Context, prefix string, objects map[string]string) error {
	refs, err := r.git(ctx, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return err
	}
	var updates strings.Builder
	for _, ref := range strings.Fields(refs) {
		if role, ok := strings.CutPrefix(ref, prefix); ok && objects[role] == "" {
			fmt.Fprintf(&updates, "delete %s\n", ref)
		}
	}
	for role, object := range objects {
		if object != "" {
			if _, err := hex.DecodeString(object); err != nil || len(object) != 40 && len(object) != 64 {
				return fmt.Errorf("invalid Git object for part snapshot %s", role)
			}
			fmt.Fprintf(&updates, "update %s%s %s\n", prefix, role, object)
		}
	}
	if updates.Len() == 0 {
		return nil
	}
	_, err = r.gitInput(ctx, updates.String(), "update-ref", "--stdin")
	return err
}

func (r Repo) PartRefPrefix(ctx context.Context, execution, step string) string {
	prefix := "refs/haro/" + execution + "/"
	if _, err := r.git(ctx, "check-ref-format", prefix+step+"/snapshot"); err != nil || strings.HasPrefix(step, "%") || strings.Contains(step, "/") {
		// '%'-prefixed names are reserved for the encoded form.
		return prefix + "%" + hex.EncodeToString([]byte(step)) + "/"
	}
	return prefix + step + "/"
}

func (r Repo) PartChangedPaths(ctx context.Context, before, after string) ([]string, error) {
	out, err := r.git(ctx, "diff", "--name-only", "--no-renames", "-z", before, after)
	return splitPaths(out), err
}

// PartPathVersion identifies a path by its Git mode and contents. A missing
// path has an empty version, including when one side deleted it.
func (r Repo) PartPathVersion(ctx context.Context, tree, name string) (string, error) {
	entry, err := r.git(ctx, "--literal-pathspecs", "ls-tree", "-z", tree, "--", name)
	version, _, _ := strings.Cut(entry, "\t")
	return version, err
}

// Gitlinks lists gitlinks in a tree, or in the index if tree is empty.
// Gitlinks need no .gitmodules entry.
func (r Repo) Gitlinks(ctx context.Context, tree string) ([]string, error) {
	args := []string{"ls-tree", "-r", "-z", tree}
	if tree == "" {
		args = []string{"ls-files", "--stage", "-z"}
	}
	out, err := r.git(ctx, args...)
	var paths []string
	for entry := range strings.SplitSeq(out, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			_, name, _ := strings.Cut(entry, "\t")
			if !slices.Contains(paths, name) {
				paths = append(paths, name)
			}
		}
	}
	return paths, err
}

func (r Repo) PartNestedRepositories(ctx context.Context, links, exclude []string) ([]string, error) {
	untracked, err := r.Untracked(ctx, exclude)
	if err != nil {
		return nil, err
	}
	var nested []string
	for _, name := range untracked {
		if strings.HasSuffix(name, "/") {
			nested = append(nested, strings.TrimSuffix(name, "/"))
		}
	}
	declared := r.submodulePaths(ctx)
	for _, name := range links {
		if !declared[name] {
			if _, err := os.Lstat(filepath.Join(r.Dir, name, ".git")); err == nil {
				nested = append(nested, name)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	slices.Sort(nested)
	return slices.Compact(nested), nil
}

// PartSnapshot reads the worktree through a temporary index. Exclusions
// apply to untracked files only. The rollback snapshot includes every tracked
// path, including staged additions and paths the workflow never commits.
func (r Repo) PartSnapshot(ctx context.Context, base string, exclude []string) (string, error) {
	return r.partIndex(ctx, base, func(index partIndexCommand) (string, error) {
		if _, err := index("", "add", "-u"); err != nil {
			return "", err
		}
		added, err := r.git(ctx, "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=AU", "-z", base)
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
	return r.partIndex(ctx, snapshot, func(index partIndexCommand) (string, error) {
		if len(exclude) > 0 {
			if _, err := index("", append([]string{"reset", "--quiet", base}, excluded(exclude)...)...); err != nil {
				return "", err
			}
		}
		return r.partCommit(ctx, base, index)
	})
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
