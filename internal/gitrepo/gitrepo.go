// Package gitrepo wraps the git operations Haro needs. It never merges,
// pushes, rewrites history or deletes branches.
package gitrepo

import (
	"bytes"
	"context"
	"fmt"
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
}

func (e *Error) Error() string {
	name := e.Args[0]
	if strings.HasPrefix(name, "-") && len(e.Args) > 1 {
		name = e.Args[1]
	}
	return fmt.Sprintf("git %s: %s", name, strings.TrimSpace(e.Output))
}

// CleanEnv returns the environment without the variables that would point git
// at another repository, for example when Haro is called from a git hook.
func CleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		switch name, _, _ := strings.Cut(kv, "="); name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_OBJECT_DIRECTORY":
		default:
			env = append(env, kv)
		}
	}
	return env
}

func (r Repo) git(ctx context.Context, args ...string) (string, error) {
	return r.gitInput(ctx, "", args...)
}

func (r Repo) gitInput(ctx context.Context, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Dir
	cmd.Env = append(CleanEnv(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String() + stdout.String()
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), &Error{Args: args, Output: msg}
	}
	return stdout.String(), nil
}

// Root returns the top directory of the repository that contains dir.
func Root(ctx context.Context, dir string) (string, error) {
	out, err := Repo{dir}.git(ctx, "rev-parse", "--show-toplevel")
	return filepath.FromSlash(strings.TrimRight(out, "\r\n")), err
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
	c, err := r.Commit(ctx, "refs/heads/"+name)
	if err != nil {
		return ""
	}
	return c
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

// AddWorktree checks out an existing branch at path.
func (r Repo) AddWorktree(ctx context.Context, path, branch string) error {
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		return err
	}
	_, err := r.git(ctx, "worktree", "add", "--quiet", path, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	// A full ref name checks out a detached HEAD; attach it to the branch.
	_, err = Repo{path}.git(ctx, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	return err
}

// AddWorktreeNewBranch creates branch from commit and checks it out at path.
func (r Repo) AddWorktreeNewBranch(ctx context.Context, path, branch, commit string) error {
	if _, err := r.git(ctx, "worktree", "prune"); err != nil {
		return err
	}
	_, err := r.git(ctx, "worktree", "add", "--quiet", "--no-track", "-b", branch, path, commit)
	return err
}

// RemoveWorktree deletes the worktree folder. Callers must check first that
// nothing unsaved is lost.
func (r Repo) RemoveWorktree(ctx context.Context, path string) error {
	_, err := r.git(ctx, "worktree", "remove", "--force", path)
	return err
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
	_, err := r.git(ctx, "merge-base", "--is-ancestor", old, commit)
	return err == nil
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

// Ignored lists files present in the worktree that git ignores.
func (r Repo) Ignored(ctx context.Context, exclude []string) ([]string, error) {
	return r.status(ctx, true, false, exclude)
}

func (r Repo) status(ctx context.Context, ignored, unstagedOnly bool, exclude []string) ([]string, error) {
	args := []string{"status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all"}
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
// and identity apply. It does nothing when there is nothing to commit.
func (r Repo) CommitAll(ctx context.Context, message string, exclude []string) error {
	changes, err := r.Changes(ctx, exclude)
	if err != nil || len(changes) == 0 {
		return err
	}
	for _, p := range changes {
		if strings.HasSuffix(p, "/") {
			return fmt.Errorf("%s is another git repository; its content cannot be committed", p)
		}
	}
	// The agent may have staged excluded paths itself.
	if len(exclude) > 0 {
		if _, err := r.git(ctx, append([]string{"reset", "--quiet"}, excluded(exclude)...)...); err != nil {
			return err
		}
	}
	// Exact paths, because git add rejects exclusions that are also ignored,
	// and only unstaged ones, because it rejects deletions already staged.
	unstaged, err := r.status(ctx, false, true, exclude)
	if err != nil {
		return err
	}
	if len(unstaged) > 0 {
		if _, err := r.gitInput(ctx, strings.Join(unstaged, "\x00"), "--literal-pathspecs", "add", "--all",
			"--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
	}
	_, err = r.git(ctx, "commit", "--quiet", "--message", message)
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
