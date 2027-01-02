package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/lock"
	"github.com/HectorCortes/haro/internal/statefile"
	"github.com/HectorCortes/haro/internal/store"
)

func (e *Engine) openState(ctx context.Context, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	var busy error
	for {
		// Serialize opening with versions that already use open.lock. Release
		// it before waiting so commands from those versions can still open state.
		lockCtx := ctx
		cancel := func() {}
		if busy != nil {
			lockCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		l, err := lock.Wait(lockCtx, e.state("open.lock"))
		cancel()
		if err != nil {
			if busy != nil && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return busy
			}
			return err
		}
		e.st, err = store.OpenGuarded(ctx, e.state("haro.db"), e.checkMigrationLocks)
		l.Release()
		if !isCode(err, "state_in_use") {
			return migrationError(err)
		}
		busy = err
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(remaining, 50*time.Millisecond)):
		}
	}
}

func (e *Engine) checkMigrationLocks(stepIn store.RunningStep) error {
	runs, err := os.ReadDir(e.state("runs"))
	if err != nil {
		return err
	}
	for _, run := range runs {
		if !run.IsDir() {
			continue
		}
		id := run.Name()
		// An independent step takes its own lock before releasing this one.
		held, err := lock.Held(e.runDir(id, "lock"))
		if err != nil {
			return err
		}
		if held {
			var step string
			if data, err := statefile.Read(e.runDir(id, "preparing")); err == nil {
				step = string(data)
			}
			if step == "" {
				step = stepIn(id)
			}
			return stateInUse(id, step)
		}
		stepDir := e.runDir(id, "steps")
		err = filepath.WalkDir(stepDir, func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".lock") {
				return err
			}
			held, err := lock.Held(path)
			if err != nil || !held {
				return err
			}
			relative, err := filepath.Rel(stepDir, path)
			if err != nil {
				return err
			}
			return stateInUse(id, strings.TrimSuffix(filepath.ToSlash(relative), ".lock"))
		})
		if err != nil {
			return err
		}
	}
	held, err := lock.Held(e.state("worktrees.lock"))
	if err != nil {
		return err
	}
	if held {
		return fail("state_in_use", "another Haro command is preparing a worktree in this project").
			with("next", []string{"Wait for that command to finish, then retry. This build cannot cancel it while the state is in use."})
	}
	return nil
}

func stateInUse(id, step string) *Error {
	if step == "" {
		return fail("state_in_use", "execution %s is using this project's older state", id).
			with("execution_id", id).
			with("next", []string{"Wait for the execution's running command to finish, then retry. This build cannot cancel it while the state is in use."})
	}
	return fail("state_in_use", "step %s of execution %s is using this project's older state", step, id).
		with("execution_id", id).with("step", step).
		with("next", []string{"haro step wait " + id + " " + step, "This build cannot cancel the step while the state is in use."})
}

func migrationError(err error) error {
	var copyErr *store.CopyError
	if errors.As(err, &copyErr) {
		return fail("state_copy_failed", "%v. The project was left in its original format.", copyErr).
			with("copy", copyErr.Path).
			with("next", []string{"Fix the problem saving the copy, then retry, or continue with the earlier Haro version."})
	}
	var newer *store.IncompatibleState
	if !errors.As(err, &newer) {
		return err
	}
	report := fail("state_too_new", "state format %d is newer than this Haro version can use (format %d); there is no usable copy", newer.Have, newer.Want).
		with("state", newer.Path).with("state_version", newer.Have).with("supported_version", newer.Want)
	if newer.Copy == "" {
		return report.with("next", []string{"Install a Haro version that can open this project's state."})
	}
	report.Message = fmt.Sprintf("state format %d is newer than this Haro version can use (format %d); a usable copy is available", newer.Have, newer.Want)
	shell := "POSIX shell"
	if runtime.GOOS == "windows" {
		shell = "PowerShell"
	}
	return report.with("copy", newer.Copy).with("copy_at", newer.CopyAt).
		with("next", []string{
			"Close all Haro commands for this project before restoring. Ask the user before restoring the copy.",
			"The restore command preserves the current database and any sidecars with a .newer suffix, then copies the saved database into place. If a .newer file exists, move it aside first.",
			"The restored copy omits executions and step activity after its date. Git branches stay in place.",
		}).with("restore_shell", shell).with("restore_command", restoreCommand(newer.Path, newer.Copy))
}

func restoreCommand(path, copyPath string) string {
	files := []string{path, path + "-wal", path + "-shm"}
	var checks, moves []string
	if runtime.GOOS == "windows" {
		quote := func(p string) string { return "'" + strings.ReplaceAll(p, "'", "''") + "'" }
		for _, file := range files {
			checks = append(checks, "if (Test-Path -LiteralPath "+quote(file+".newer")+") { throw 'Move the existing .newer file aside first' }")
			moves = append(moves, "if (Test-Path -LiteralPath "+quote(file)+") { Rename-Item -LiteralPath "+quote(file)+" -NewName "+quote(filepath.Base(file)+".newer")+" -ErrorAction Stop }")
		}
		return "& { " + strings.Join(checks, "; ") + "; " + strings.Join(moves, "; ") +
			"; Copy-Item -LiteralPath " + quote(copyPath) + " -Destination " + quote(path) + " -ErrorAction Stop }"
	}
	quote := func(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }
	for _, file := range files {
		dest := quote(file + ".newer")
		checks = append(checks, "if [ -e "+dest+" ] || [ -L "+dest+" ]; then echo 'Move the existing .newer file aside first' >&2; exit 1; fi")
		src := quote(file)
		moves = append(moves, "if [ -e "+src+" ] || [ -L "+src+" ]; then mv "+src+" "+dest+" || exit 1; fi")
	}
	return "( " + strings.Join(checks, "; ") + "; " + strings.Join(moves, "; ") + "; cp -p " + quote(copyPath) + " " + quote(path) + " )"
}
