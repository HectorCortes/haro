package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	scratchHome = "scratch"
	// scratchMark ends the name of the file that Haro writes beside each
	// scratch folder, to know that it created it. The date of the file says
	// until when an agent may be using the folder. Included step names can contain dots.
	scratchMark = ".haro"
	// scratchAge is how long a folder is kept when its step is never closed.
	scratchAge = 30 * 24 * time.Hour
)

// scratchDir returns where the scratch folders of the execution are, one per
// step. They are not next to the worktree: checkoutOf would take a project
// created there for the user's.
func (s *session) scratchDir() (string, error) {
	project := filepath.Dir(s.wt.Dir)
	if within(s.wt.Dir, s.state()) {
		var err error
		if project, err = s.projectHome(); err != nil {
			return "", err
		}
	}
	return filepath.Join(filepath.Dir(filepath.Dir(project)), scratchHome, filepath.Base(project), s.exec.ID), nil
}

// prepareScratch leaves a folder where the agents of a step can try things,
// with what earlier attempts left, and returns it. They use it for inUse at
// most.
func (s *session) prepareScratch(ctx context.Context, step string, inUse time.Duration) (string, error) {
	dir, err := s.scratchDir()
	if err != nil {
		return "", err
	}
	l, err := lock.Wait(ctx, s.state("scratch.lock"))
	if err != nil {
		return "", err
	}
	defer l.Release()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	project := filepath.Dir(dir)
	// The data folder may be inside a repository.
	if err := writeOnce(filepath.Join(filepath.Dir(project), ".gitignore"), "*\n"); err != nil {
		return "", err
	}
	root, err := openScratch(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	folder, statErr := root.Lstat(step)
	if _, err := root.Lstat(step + scratchMark); err != nil && statErr == nil {
		return "", fmt.Errorf("%s was not created by Haro: move it to another place", filepath.Join(dir, step))
	}
	until := time.Now().Add(inUse)
	if err := errors.Join(root.WriteFile(step+scratchMark, []byte("Haro created the folder beside this file and will delete it.\n"), 0o600),
		root.Chtimes(step+scratchMark, until, until)); err != nil {
		return "", err
	}
	if statErr == nil && !folder.IsDir() { // an agent replaced it
		if err := root.Remove(step); err != nil {
			return "", err
		}
	}
	if err := root.Mkdir(step, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	sweepScratch(project)
	return filepath.Join(dir, step), nil
}

// openScratch opens the folder with the scratch folders of an execution. It
// follows no link on the way: it could lead to folders that are not Haro's.
func openScratch(dir string) (*os.Root, error) {
	project := filepath.Dir(dir)
	at, err := os.OpenRoot(filepath.Dir(filepath.Dir(project)))
	for _, name := range []string{scratchHome, filepath.Base(project), filepath.Base(dir)} {
		if err != nil {
			return nil, err
		}
		next, openErr := at.OpenRoot(name)
		entry, entryErr := at.Lstat(name)
		_ = at.Close()
		if openErr != nil {
			return nil, openErr
		}
		at = next
		opened, openedErr := at.Stat(".")
		if err = errors.Join(entryErr, openedErr); err == nil && !os.SameFile(entry, opened) {
			err = fmt.Errorf("%s: %s is a link", dir, name)
		}
		if err != nil {
			_ = at.Close()
		}
	}
	return at, err
}

// removeScratch deletes the scratch folder of a step if Haro created it. The
// lock must be held.
func removeScratch(dir, step string) error {
	root, err := openScratch(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := root.Lstat(step + scratchMark); err == nil {
		if err := removeAll(root, step); err != nil {
			_ = root.Close()
			return err
		}
		_ = root.Remove(step + scratchMark)
	}
	_ = root.Close()
	if os.Remove(dir) == nil { // it was empty
		_ = os.Remove(filepath.Dir(dir))
	}
	return nil
}

// removeAll deletes a folder even if it has others that cannot be changed, as
// Go's module cache does. It does not follow links.
func removeAll(root *os.Root, name string) error {
	if root.RemoveAll(name) == nil {
		return nil
	}
	_ = fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = root.Chmod(p, 0o700)
		}
		return nil
	})
	return root.RemoveAll(name)
}

// sweepScratch deletes the folders of a project that nobody used for a long
// time: their execution was cancelled, or never continued.
func sweepScratch(project string) {
	executions, _ := os.ReadDir(project)
	for _, x := range executions {
		dir := filepath.Join(project, x.Name())
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			step, ok := strings.CutSuffix(f.Name(), scratchMark)
			if !ok || step == "" || !f.Type().IsRegular() {
				continue
			}
			if info, err := f.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > scratchAge {
				_ = removeScratch(dir, step)
			}
		}
	}
}

// cleanScratch deletes the folders of the steps that are done, and returns why
// any of them could not be.
func (s *session) cleanScratch(ctx context.Context) (warnings []string) {
	for _, st := range s.steps {
		if !done(st.Status) || s.flow.Step(st.ID).Type != workflow.Agent {
			continue
		}
		dir, err := s.scratchDir()
		if err == nil && !exists(filepath.Join(dir, st.ID+scratchMark)) {
			continue
		}
		if err == nil {
			var l *lock.Lock
			if l, err = lock.Wait(ctx, s.state("scratch.lock")); err == nil {
				err = removeScratch(dir, st.ID)
				l.Release()
			}
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("the scratch folder of %s could not be removed: %v", st.ID, err))
		}
	}
	return warnings
}

// ownPlace reports whether a path without links is where the agent works
// freely: its worktree or its scratch folder.
func (s *session) ownPlace(path, scratch string) bool {
	return within(path, agent.Real(s.active().Dir)) || scratch != "" && within(path, agent.Real(scratch))
}
