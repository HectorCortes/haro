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

// placeWorktree chooses and records where the worktree of a new execution goes.
func (e *Engine) placeWorktree(id string) error {
	home, err := worktreesHome()
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(e.root))
	name := strings.Trim(unusual.ReplaceAllString(filepath.Base(e.root), "-"), "-.")
	dir := filepath.Join(home, strings.TrimPrefix(name+"-"+hex.EncodeToString(sum[:4]), "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Git and the agents report real paths, without links.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ownerFile), []byte(e.root), 0o600); err != nil {
		return err
	}
	return os.WriteFile(e.runDir(id, "worktree.path"), []byte(filepath.Join(dir, id)), 0o600)
}

// worktree returns where the worktree of an execution is. Executions without a
// recorded place come from a version that kept it in the checkout.
func (e *Engine) worktree(id string) (string, error) {
	data, err := os.ReadFile(e.runDir(id, "worktree.path"))
	if errors.Is(err, fs.ErrNotExist) {
		return e.runDir(id, "worktree"), nil
	}
	if err == nil && !filepath.IsAbs(string(data)) {
		err = fail("worktree_failed", "the recorded place of the worktree of %s is damaged: %q", id, data)
	}
	return string(data), err
}

// checkoutOf returns the checkout that owns the worktree at root, or root.
func checkoutOf(root string) string {
	if owner, err := os.ReadFile(filepath.Join(filepath.Dir(root), ownerFile)); err == nil {
		return string(owner)
	}
	owned := filepath.Join(string(filepath.Separator)+".haro", "state", "runs") + string(filepath.Separator)
	if i := strings.LastIndex(root, owned); i > 0 {
		return root[:i]
	}
	return root
}

// offLimits returns the user's checkout, which agents must not touch, or "" if
// the worktree is inside it and blocking one would block the other.
func (s *session) offLimits() string {
	if within(s.wt.Dir, s.root) {
		return ""
	}
	return s.root
}

// move renames a file or folder, or copies it when the destination is on
// another file system.
func move(from, to string) error {
	err := os.Rename(from, to)
	if err == nil {
		return nil
	}
	info, statErr := os.Lstat(from)
	if statErr != nil || exists(to) {
		return err
	}
	switch {
	case info.IsDir():
		err = os.CopyFS(to, os.DirFS(from))
	case info.Mode()&fs.ModeSymlink != 0:
		var target string
		if target, err = os.Readlink(from); err == nil {
			err = os.Symlink(target, to)
		}
	case info.Mode().IsRegular():
		var data []byte
		if data, err = os.ReadFile(from); err == nil {
			err = os.WriteFile(to, data, info.Mode().Perm())
		}
	}
	if err != nil {
		return fmt.Errorf("moving %s: %w", from, err)
	}
	return os.RemoveAll(from)
}
