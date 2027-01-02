package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/HectorCortes/haro/internal/statefile"
)

// ownerFile says, next to the worktrees of a project, which checkout they
// belong to.
const ownerFile = ".haro-checkout"

var unusual = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// worktreesHome is where worktrees live. They are outside the checkout so that
// agents do not mistake its files for theirs, and in a data folder rather than
// a cache because they can hold work that is not committed yet.
func worktreesHome() (string, error) {
	home := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(home) {
		var err error
		if runtime.GOOS == "windows" {
			home, err = os.UserCacheDir() // LocalAppData
		} else if home, err = os.UserHomeDir(); err == nil {
			home = filepath.Join(home, ".local", "state")
		}
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(home, "haro", "worktrees"), nil
}

func (e *Engine) projectHomePath() (string, error) {
	home, err := worktreesHome()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(e.root))
	name := strings.Trim(unusual.ReplaceAllString(filepath.Base(e.root), "-"), "-.")
	return filepath.Join(home, strings.TrimPrefix(name+"-"+hex.EncodeToString(sum[:4]), "-")), nil
}

// projectHome prepares the folder for the worktrees of this project.
func (e *Engine) projectHome() (string, error) {
	dir, err := e.projectHomePath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// Git and the agents report real paths, without links.
	return filepath.EvalSymlinks(dir)
}

// placeWorktree chooses and records where the worktree of a new execution goes.
func (e *Engine) placeWorktree(id string) error {
	dir, err := e.projectHome()
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, id)
	if err := e.claim(dir); err != nil {
		return err
	}
	return os.WriteFile(e.runDir(id, "worktree.path"), []byte(dir), 0o600)
}

// claim prepares the folder that holds a worktree of this project. Worktrees
// kept in the checkout by an earlier version need nothing.
func (e *Engine) claim(worktree string) error {
	if within(worktree, e.state()) {
		return nil
	}
	project := filepath.Dir(worktree)
	if err := os.MkdirAll(project, 0o700); err != nil {
		return err
	}
	// The data folder may be inside a repository, even this one.
	if err := writeOnce(filepath.Join(filepath.Dir(project), ".gitignore"), "*\n"); err != nil {
		return err
	}
	return writeOnce(filepath.Join(project, ownerFile), e.root)
}

// writeOnce leaves a file with this content, never a partial one that another
// process could read.
func writeOnce(path, content string) error {
	if data, err := statefile.Read(path); err == nil && string(data) == content {
		return nil
	}
	return writeAtomic(path, content, statefile.Rename)
}

func writeAtomic(path, content string, publish func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".haro-tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.WriteString(content)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return publish(f.Name(), path)
}

// worktree returns where the worktree of an execution is. Executions without a
// recorded place come from a version that kept it in the checkout.
func (e *Engine) worktree(id string) (string, error) {
	data, err := statefile.Read(e.runDir(id, "worktree.path"))
	if errors.Is(err, fs.ErrNotExist) {
		return e.runDir(id, "worktree"), nil
	}
	if err == nil && !filepath.IsAbs(string(data)) {
		err = fail("worktree_failed", "the recorded place of the worktree of %s is damaged: %q", id, data)
	}
	return string(data), err
}

// checkoutOf returns the checkout that owns the worktree that contains root, or
// root itself when there is none.
func checkoutOf(root string) (string, error) {
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		file := filepath.Join(dir, ownerFile)
		owner, err := statefile.Read(file)
		if err == nil && filepath.IsAbs(string(owner)) {
			return string(owner), nil
		}
		if err == nil {
			return "", fail("worktree_failed", "%s is damaged; run haro from your checkout: 'haro resume <execution>' repairs it", file)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	owned := filepath.Join(string(filepath.Separator)+".haro", "state", "runs") + string(filepath.Separator)
	if i := strings.LastIndex(root, owned); i > 0 {
		return root[:i], nil
	}
	return root, nil
}

// offLimits returns the user's checkout, which agents must not touch, or "" if
// the worktree is inside it and blocking one would block the other.
func (s *session) offLimits() string {
	if within(s.active().Dir, s.root) {
		return ""
	}
	return s.root
}

// move renames a file or folder, or copies it when the destination is on
// another file system. A copy that is cut short leaves the original in place
// and can be repeated.
func move(from, to string) error {
	err := os.Rename(from, to)
	if err == nil {
		return nil
	}
	info, statErr := os.Lstat(from)
	if statErr != nil {
		return err
	}
	partial := to + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	switch {
	case info.IsDir():
		err = os.CopyFS(partial, os.DirFS(from))
	case info.Mode()&fs.ModeSymlink != 0:
		var target string
		if target, err = os.Readlink(from); err == nil {
			err = os.Symlink(target, partial)
		}
	case info.Mode().IsRegular():
		var data []byte
		if data, err = statefile.Read(from); err == nil {
			err = os.WriteFile(partial, data, info.Mode().Perm())
		}
	}
	if err == nil {
		err = os.Rename(partial, to)
	}
	if err != nil {
		_ = os.RemoveAll(partial)
		return fmt.Errorf("moving %s: %w", from, err)
	}
	return os.RemoveAll(from)
}
