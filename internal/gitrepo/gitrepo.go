// Package gitrepo wraps the git operations Haro needs, including fast-forward
// updates of the execution branch when a part is joined.
package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Repo runs git in one directory.
type Repo struct{ Dir string }

// Error is a failed git command.
type Error struct {
	Args   []string
	Output string
	cause  error
}

func (e *Error) Error() string {
	name := e.Args[0]
	if strings.HasPrefix(name, "-") && len(e.Args) > 1 {
		name = e.Args[1]
	}
	return fmt.Sprintf("git %s: %s", name, strings.TrimSpace(e.Output))
}

func (e *Error) Unwrap() error { return e.cause }

func exitedWith(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// CleanEnv leaves out Haro's private keys and variables that would point git
// at another repository, for example when Haro is called from a git hook.
func CleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY":
		default:
			if !strings.HasPrefix(strings.ToUpper(name), "HARO_KEY_") {
				env = append(env, kv)
			}
		}
	}
	return env
}

func (r Repo) git(ctx context.Context, args ...string) (string, error) {
	return r.gitInput(ctx, "", args...)
}

func (r Repo) gitInput(ctx context.Context, input string, args ...string) (string, error) {
	out, _, err := r.gitCommand(ctx, "", input, args...)
	return out, err
}

func (r Repo) gitCommand(ctx context.Context, index, input string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Dir
	// Without optional locks, reading never gets in the way of a git that writes
	// in the same folder.
	cmd.Env = append(CleanEnv(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String() + stdout.String()
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), stderr.String(), &Error{Args: args, Output: msg, cause: err}
	}
	return stdout.String(), stderr.String(), nil
}

// Root returns the top directory of the repository that contains dir.
func Root(ctx context.Context, dir string) (string, error) {
	out, err := Repo{dir}.git(ctx, "rev-parse", "--show-toplevel")
	return filepath.FromSlash(strings.TrimRight(out, "\r\n")), err
}

// Version reports the installed git version.
func (r Repo) Version(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "--version")
	return strings.TrimSpace(out), err
}

// HasIdentity checks that git can identify both sides of a commit.
func (r Repo) HasIdentity(ctx context.Context) bool {
	_, author := r.git(ctx, "var", "GIT_AUTHOR_IDENT")
	_, committer := r.git(ctx, "var", "GIT_COMMITTER_IDENT")
	return author == nil && committer == nil
}

// Commit resolves ref to a commit id.
func (r Repo) Commit(ctx context.Context, ref string) (string, error) {
	out, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(out), err
}

// ValidBranchName reports whether name can be a branch.
func (r Repo) ValidBranchName(ctx context.Context, name string) bool {
	if strings.HasPrefix(name, "-") || strings.HasPrefix(name, "@{") {
		return false
	}
	_, err := r.git(ctx, "check-ref-format", "refs/heads/"+name)
	return err == nil
}

// BranchCommit returns the commit of a local branch, or "" if it is missing.
func (r Repo) BranchCommit(ctx context.Context, name string) string {
	c, _ := r.BranchTip(ctx, name)
	return c
}

// BranchTip resolves a local branch, distinguishing an absent ref from a Git failure.
func (r Repo) BranchTip(ctx context.Context, name string) (string, error) {
	c, err := r.Commit(ctx, "refs/heads/"+name)
	if exitedWith(err, 1) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c, nil
}

// RemoteBranches returns the remote-tracking refs for a branch name.
func (r Repo) RemoteBranches(ctx context.Context, name string) ([]string, error) {
	remotes, err := r.git(ctx, "remote")
	if err != nil {
		return nil, err
	}
	var found []string
	for _, remote := range strings.Fields(remotes) {
		ref := "refs/remotes/" + remote + "/" + name
		if _, err := r.Commit(ctx, ref); err == nil {
			found = append(found, ref)
		}
	}
	return found, nil
}

// CheckedOutAt returns the folder where a branch is checked out, or "".
func (r Repo) CheckedOutAt(ctx context.Context, name string) (string, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	path := ""
	for _, line := range strings.Split(out, "\x00") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
		}
		if line == "branch refs/heads/"+name {
			return path, nil
		}
	}
	return "", nil
}

// AddWorktree checks out an existing branch at path. Git refuses when the
// branch is in use anywhere else, for example in a rebase.
func (r Repo) AddWorktree(ctx context.Context, path, branch string) error {
	r.forget(ctx, path)
	_, err := r.git(ctx, "worktree", "add", "--quiet", path, branch)
	if err != nil {
		r.forget(ctx, path)
	}
	return err
}

// AddWorktreeNewBranch creates branch from commit and checks it out at path.
func (r Repo) AddWorktreeNewBranch(ctx context.Context, path, branch, commit string) error {
	_, err := r.git(ctx, "worktree", "add", "--quiet", "--no-track", "-b", branch, path, commit)
	if err != nil {
		r.forget(ctx, path)
	}
	return err
}

// InitFromCommit creates an independent repository at r.Dir with no remote and
// only commit in its history, fetched from the local repository at source.
func (r Repo) InitFromCommit(ctx context.Context, source, commit string) error {
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return err
	}
	if _, err := r.git(ctx, "init", "--quiet"); err != nil {
		return err
	}
	if _, err := r.git(ctx, "fetch", "--quiet", "--depth", "1", localURL(source), commit); err != nil {
		return err
	}
	_, err := r.git(ctx, "checkout", "--quiet", "--detach", "FETCH_HEAD")
	return err
}

func localURL(dir string) string {
	p := filepath.ToSlash(filepath.Clean(dir))
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// ApplyPatchFile applies a patch to the working tree, including binary files.
func (r Repo) ApplyPatchFile(ctx context.Context, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	_, err = r.gitInput(ctx, string(data), "apply", "--binary", "--whitespace=nowarn")
	return err
}

// AddDetachedWorktree checks out commit at path, on no branch.
func (r Repo) AddDetachedWorktree(ctx context.Context, path, commit string) error {
	r.forget(ctx, path)
	_, err := r.git(ctx, "worktree", "add", "--quiet", "--detach", path, commit)
	if err != nil {
		r.forget(ctx, path)
	}
	return err
}

// forget drops git's record of a worktree of ours that is gone or was never
// usable. Only that path: the user's own worktrees may be missing for a while.
func (r Repo) forget(ctx context.Context, path string) { _ = r.RemoveWorktree(ctx, path) }

// InUse reports whether err is git refusing a branch that is used elsewhere.
func InUse(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "already used by worktree") || strings.Contains(err.Error(), "already checked out"))
}

// RemoveWorktree deletes the worktree folder. Callers must check first that
// nothing unsaved is lost.
func (r Repo) RemoveWorktree(ctx context.Context, path string) error {
	_, err := r.git(ctx, "worktree", "remove", "--force", path)
	return err
}

// MoveWorktree preserves a worktree and its Git registration at a new path.
func (r Repo) MoveWorktree(ctx context.Context, from, to string) error {
	_, err := r.git(ctx, "worktree", "move", "--", from, to)
	return err
}

// Reveal clears the index flags that hide changes from git status, for files
// that exist. Flags of files left out by a sparse checkout are kept.
func (r Repo) Reveal(ctx context.Context) error {
	out, err := r.git(ctx, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	var hidden []string
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) < 3 || (entry[0] != 'S' && (entry[0] < 'a' || entry[0] > 'z')) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(r.Dir, filepath.FromSlash(entry[2:]))); err == nil {
			hidden = append(hidden, entry[2:])
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	for _, flag := range []string{"--no-skip-worktree", "--no-assume-unchanged"} {
		if _, err := r.gitInput(ctx, strings.Join(hidden, "\x00"), "update-index", flag, "-z", "--stdin"); err != nil {
			return err
		}
	}
	return nil
}

// NestedWithLocalWork lists the repositories inside the worktree, submodules
// included, holding changes or commits that exist nowhere else.
func (r Repo) NestedWithLocalWork(ctx context.Context) ([]string, error) {
	var found []string
	err := filepath.WalkDir(r.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if d.Name() != ".git" || dir == r.Dir {
			return nil
		}
		nested := Repo{dir}
		// Without this, a broken .git would make git answer for the parent.
		top, topErr := Root(ctx, dir)
		status, statusErr := nested.git(ctx, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
		commits, commitsErr := nested.git(ctx, "log", "-1", "--format=%H", "HEAD", "--branches", "--tags", "--not", "--remotes")
		stash, _ := nested.git(ctx, "stash", "list")
		if topErr != nil || top != dir || statusErr != nil || commitsErr != nil || status+commits+stash != "" {
			name, _ := filepath.Rel(r.Dir, dir)
			found = append(found, filepath.ToSlash(name))
		}
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	return found, err
}

// embedded lists repositories staged since a commit that are not submodules:
// the branch would only keep a reference to them.
func (r Repo) embedded(ctx context.Context, since string) ([]string, error) {
	return r.embeddedChanges(ctx, "--cached", since)
}

func (r Repo) embeddedChanges(ctx context.Context, revs ...string) ([]string, error) {
	args := append([]string{"diff", "--raw", "-z", "--no-renames", "--ignore-submodules=none"}, revs...)
	out, err := r.git(ctx, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	known := r.submodulePaths(ctx)
	var found []string
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if modes := strings.Fields(fields[i]); len(modes) > 1 && modes[1] == "160000" && !known[fields[i+1]] {
			found = append(found, fields[i+1])
		}
	}
	return found, nil
}

func (r Repo) submodulePaths(ctx context.Context) map[string]bool {
	modules, _ := r.git(ctx, "config", "--file", ".gitmodules", "-z", "--get-regexp", `^submodule\..*\.path$`)
	known := map[string]bool{}
	for _, m := range strings.Split(modules, "\x00") {
		if _, path, ok := strings.Cut(m, "\n"); ok {
			known[path] = true
		}
	}
	return known
}

// CurrentBranch returns the checked-out branch, or "" on a detached HEAD.
func (r Repo) CurrentBranch(ctx context.Context) string {
	out, err := r.git(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(out), "refs/heads/")
}

// IsAncestor reports whether old is contained in the history of commit.
func (r Repo) IsAncestor(ctx context.Context, old, commit string) bool {
	ok, _ := r.Ancestor(ctx, old, commit)
	return ok
}

// Ancestor checks ancestry, distinguishing unrelated commits from a Git failure.
func (r Repo) Ancestor(ctx context.Context, old, commit string) (bool, error) {
	_, err := r.git(ctx, "merge-base", "--is-ancestor", old, commit)
	if exitedWith(err, 1) {
		return false, nil
	}
	return err == nil, err
}

// MergeBase returns a best common ancestor of two resolved commits.
func (r Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	out, err := r.git(ctx, "merge-base", a, b)
	return strings.TrimSpace(out), err
}

// IsIgnored reports whether git ignores path.
func (r Repo) IsIgnored(ctx context.Context, path string) bool {
	_, err := r.git(ctx, "check-ignore", "--quiet", "--", path)
	return err == nil
}

func pathspec(exclude []string) []string {
	spec := []string{"--", "."}
	for _, p := range exclude {
		spec = append(spec, ":(exclude,literal)"+strings.TrimSuffix(filepath.ToSlash(p), "/"))
	}
	return spec
}

func excluded(paths []string) []string {
	spec := []string{"--"}
	for _, p := range paths {
		spec = append(spec, ":(literal)"+strings.TrimSuffix(filepath.ToSlash(p), "/"))
	}
	return spec
}

// Changes lists uncommitted paths, leaving out the excluded ones.
func (r Repo) Changes(ctx context.Context, exclude []string) ([]string, error) {
	return r.status(ctx, false, false, exclude)
}

// TrackedChanges lists uncommitted changes to files git tracks.
func (r Repo) TrackedChanges(ctx context.Context, exclude []string) ([]string, error) {
	out, err := r.git(ctx, append([]string{"diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=untracked", "HEAD"}, pathspec(exclude)...)...)
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), err
}

// Untracked lists new files that git neither tracks nor ignores.
func (r Repo) Untracked(ctx context.Context, exclude []string) ([]string, error) {
	out, err := r.git(ctx, append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, pathspec(exclude)...)...)
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), err
}

// Ignored lists files present in the worktree that git ignores.
func (r Repo) Ignored(ctx context.Context, exclude []string) ([]string, error) {
	return r.status(ctx, true, false, exclude)
}

func (r Repo) status(ctx context.Context, ignored, unstagedOnly bool, exclude []string) ([]string, error) {
	args := []string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=untracked"}
	if ignored {
		args = []string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=normal", "--ignored"}
	}
	out, err := r.git(ctx, append(args, pathspec(exclude)...)...)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) > 3 && ignored == strings.HasPrefix(entry, "!!") && (!unstagedOnly || entry[1] != ' ') {
			paths = append(paths, entry[3:])
		}
	}
	return paths, nil
}

// HasConflicts reports whether the worktree has unresolved merge conflicts.
func (r Repo) HasConflicts(ctx context.Context) (bool, error) {
	out, err := r.git(ctx, "diff", "--name-only", "--diff-filter=U")
	return strings.TrimSpace(out) != "", err
}

// CommitAll commits every change except the excluded paths. The user's hooks
// and identity apply. It refuses repositories embedded since a commit, and
// does nothing when there is nothing to commit.
func (r Repo) CommitAll(ctx context.Context, message, since string, exclude []string) error {
	_, err := r.CommitJoined(ctx, message, since, exclude, false)
	return err
}

// CommitJoined also returns successful hook output for a join that needs retrying.
func (r Repo) CommitJoined(ctx context.Context, message, since string, exclude []string, allowEmpty bool) (string, error) {
	changes, err := r.Changes(ctx, exclude)
	if err != nil {
		return "", err
	}
	if embedded, err := r.embedded(ctx, since); err != nil {
		return "", err
	} else if len(embedded) > 0 {
		return "", fmt.Errorf("%s: another git repository; its content cannot be committed", strings.Join(embedded, ", "))
	}
	_, notMerging := r.git(ctx, "rev-parse", "--verify", "--quiet", "MERGE_HEAD")
	if len(changes) == 0 && notMerging != nil && !allowEmpty {
		return "", nil
	}
	for _, p := range changes {
		if strings.HasSuffix(p, "/") {
			return "", fmt.Errorf("%s is another git repository; its content cannot be committed", p)
		}
	}
	// The agent may have staged excluded paths itself.
	if len(exclude) > 0 {
		if _, err := r.git(ctx, append([]string{"reset", "--quiet"}, excluded(exclude)...)...); err != nil {
			return "", err
		}
	}
	// Exact paths, because git add rejects exclusions that are also ignored,
	// and only unstaged ones, because it rejects deletions already staged.
	unstaged, err := r.status(ctx, false, true, exclude)
	if err != nil {
		return "", err
	}
	if len(unstaged) > 0 {
		if _, err := r.gitInput(ctx, strings.Join(unstaged, "\x00"), "--literal-pathspecs", "add", "--all",
			"--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return "", err
		}
	}
	args := []string{"commit", "--quiet", "--message", message}
	if allowEmpty {
		args = append(args, "--allow-empty")
	}
	out, diagnostics, err := r.gitCommand(ctx, "", "", args...)
	return strings.TrimSpace(diagnostics + out), err
}

// ApplyPart stages the saved change on the current branch tip in a detached worktree.
func (r Repo) ApplyPart(ctx context.Context, tip, saved string, diff3 bool) ([]string, error) {
	if err := r.CheckoutPartTip(ctx, tip); err != nil {
		return nil, err
	}
	args := []string{"-c", "rerere.enabled=false"}
	if diff3 {
		args = append(args, "-c", "merge.conflictStyle=diff3")
	}
	_, err := r.git(ctx, append(args, "cherry-pick", "--no-commit", saved)...)
	if err == nil {
		return nil, nil
	}
	out, listErr := r.git(ctx, "diff", "--name-only", "--diff-filter=U", "-z")
	if out == "" {
		return nil, errors.Join(err, listErr)
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), errors.Join(err, listErr)
}

// CheckoutPartTip puts a detached part at the current tip before a join.
func (r Repo) CheckoutPartTip(ctx context.Context, tip string) error {
	_, err := r.git(ctx, "-c", "core.hooksPath="+os.DevNull, "checkout", "--detach", "--no-overwrite-ignore", tip)
	return err
}

// AdvancePart fast-forwards a checked-out execution branch or advances its ref
// if its worktree no longer exists.
func (r Repo) AdvancePart(ctx context.Context, main Repo, branch, tip, joined string) error {
	if joined == tip {
		return nil
	}
	if _, err := os.Stat(main.Dir); errors.Is(err, fs.ErrNotExist) {
		where, err := r.CheckedOutAt(ctx, branch)
		if err != nil {
			return err
		}
		if where != "" && where != main.Dir {
			return fmt.Errorf("%s is checked out at %s", branch, where)
		}
		_, err = r.git(ctx, "update-ref", "refs/heads/"+branch, joined, tip)
		return err
	} else if err != nil {
		return err
	}
	if main.CurrentBranch(ctx) != branch || r.BranchCommit(ctx, branch) != tip {
		return fmt.Errorf("%s moved while joining the part", branch)
	}
	_, err := main.git(ctx, "-c", "core.hooksPath="+os.DevNull, "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", joined)
	return err
}

// Change is one file changed between two commits.
type Change struct {
	Status string `json:"status"`
	Path   string `json:"path"`
	From   string `json:"from,omitempty"`
}

// Diff lists the files that differ between two commits.
func (r Repo) Diff(ctx context.Context, from, to string) ([]Change, error) {
	out, err := r.git(ctx, "diff", "--name-status", "-z", "--find-renames", "--no-ext-diff", from, to, "--")
	if err != nil {
		return nil, err
	}
	names := map[byte]string{'A': "added", 'M': "modified", 'D': "deleted", 'R': "renamed", 'T': "type_changed", 'C': "copied"}
	changes := []Change{}
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); {
		code := fields[i]
		if code == "" {
			break
		}
		name := names[code[0]]
		if name == "" {
			name = code
		}
		if (code[0] == 'R' || code[0] == 'C') && i+2 < len(fields) {
			changes = append(changes, Change{Status: name, From: fields[i+1], Path: fields[i+2]})
			i += 3
			continue
		}
		changes = append(changes, Change{Status: name, Path: fields[i+1]})
		i += 2
	}
	return changes, nil
}

// Patch returns the full diff between two commits, whatever the user's diff
// settings are.
func (r Repo) Patch(ctx context.Context, from, to string) (string, error) {
	return r.git(ctx, "-c", "core.quotePath=false", "diff", "--src-prefix=a/", "--dst-prefix=b/", "--no-color",
		"--no-ext-diff", "--no-textconv", "--find-renames", from, to, "--")
}

// PatchToFile writes the changes since base, including untracked files, to
// file, leaving out exclude, and returns the changed paths. The index entries
// it adds are only intent-to-add, so no content is staged.
func (r Repo) PatchToFile(ctx context.Context, base string, exclude []string, file string) ([]string, error) {
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	untracked, err := r.Untracked(ctx, exclude)
	if err != nil {
		return nil, err
	}
	if len(untracked) > 0 {
		input := strings.Join(untracked, "\x00") + "\x00"
		if _, err := r.gitInput(ctx, input, "--literal-pathspecs", "add", "--intent-to-add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return nil, err
		}
	}
	args := append([]string{"-c", "core.quotePath=false", "diff", "--binary", "--src-prefix=a/", "--dst-prefix=b/",
		"--no-color", "--no-ext-diff", "--no-textconv", "--find-renames", "--output=" + file, base}, pathspec(exclude)...)
	if _, err := r.git(ctx, args...); err != nil {
		return nil, err
	}
	out, err := r.git(ctx, append([]string{"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", base}, pathspec(exclude)...)...)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(c rune) bool { return c == 0 }), nil
}

// LogEntry is one commit.
type LogEntry struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
}

// Log lists the commits after from up to to, oldest first.
func (r Repo) Log(ctx context.Context, from, to string) ([]LogEntry, error) {
	out, err := r.git(ctx, "log", "--reverse", "-z", "--format=%H%x09%s", from+".."+to, "--")
	if err != nil {
		return nil, err
	}
	entries := []LogEntry{}
	for _, line := range strings.Split(out, "\x00") {
		if commit, subject, ok := strings.Cut(line, "\t"); ok {
			entries = append(entries, LogEntry{commit, subject})
		}
	}
	return entries, nil
}

// CommitEntry describes a commit in the first-parent history of a branch.
type CommitEntry struct {
	Short, Hash      string
	Parents          []string
	Subject, Message string
}

// Commits walks the first-parent history after from up to to, oldest first.
func (r Repo) Commits(ctx context.Context, from, to string) ([]CommitEntry, error) {
	if from == to {
		return nil, nil
	}
	out, err := r.git(ctx, "log", "--first-parent", "--reverse", "-z", "--no-show-signature", "--no-notes", "--encoding=UTF-8",
		"--format=%h%x00%H%x00%P%x00%s%x00%B", from+".."+to, "--")
	if err != nil || out == "" {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	const width = 5
	if len(fields)%width != 0 {
		return nil, fmt.Errorf("git log returned incomplete commit records")
	}
	entries := make([]CommitEntry, 0, len(fields)/width)
	for i := 0; i < len(fields); i += width {
		entries = append(entries, CommitEntry{
			Short: fields[i], Hash: fields[i+1], Parents: strings.Fields(fields[i+2]), Subject: fields[i+3], Message: fields[i+4],
		})
	}
	return entries, nil
}
