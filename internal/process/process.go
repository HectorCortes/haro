// Package process runs external programs and guarantees that the whole process
// tree ends with them.
package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// waitDelay bounds how long Run waits for output pipes held open by
// descendants after the main process has exited.
const waitDelay = 3 * time.Second

// askTime is how long a program that was asked to stop has to do it.
const askTime = 3 * time.Second

// ErrStopped is returned when a watch stopped the command.
var ErrStopped = errors.New("stopped by watch")

// Run starts cmd, waits for it and kills its process tree when ctx ends or
// when the main process exits leaving descendants behind.
//
// If ask is true, when ctx ends the main process is first asked to stop, and has
// a moment to say what it has to. Windows cannot ask, so it is killed at once.
//
// tag is a NAME=value entry of cmd's environment. When ctx ends, it is used to
// reach the descendants that left the process group.
//
// The process is started from a locked OS thread that lives until it exits:
// on Linux the parent-death signal is tied to the starting thread.
func Run(ctx context.Context, cmd *exec.Cmd, tag string, ask bool) error {
	return RunWatched(ctx, cmd, tag, ask, nil)
}

// RunWatched also lets check request a stop of a running process. The callback
// can synchronize its decision and its call to stop with output readers.
func RunWatched(ctx context.Context, cmd *exec.Cmd, tag string, ask bool, check func(started time.Time, stop func())) error {
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		result <- run(ctx, cmd, tag, ask, check)
	}()
	return <-result
}

func run(ctx context.Context, cmd *exec.Cmd, tag string, ask bool, check func(time.Time, func())) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	configure(cmd)
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return err
	}
	started := time.Now()
	exited := make(chan struct{})
	watcher := make(chan struct{})
	var watchedStop, asked bool
	go func() {
		defer close(watcher)
		var tick <-chan time.Time
		if check != nil {
			timer := time.NewTicker(200 * time.Millisecond)
			defer timer.Stop()
			tick = timer.C
		}
		stop := func(graceful bool) {
			if graceful {
				select {
				case <-exited:
				case <-time.After(askTime):
				}
			}
			_ = kill(cmd)
			KillTagged(tag)
		}
		for {
			select {
			case <-ctx.Done():
				stop(ask && cmd.Process.Signal(os.Interrupt) == nil)
				return
			case <-exited:
				return
			case <-tick:
				check(started, func() {
					// The main process may have exited while its output
					// pipes are still being drained. Signal it directly
					// before attributing its exit to this watch.
					select {
					case <-exited:
						return
					case <-ctx.Done():
						return
					default:
					}
					if ask && cmd.Process.Signal(os.Interrupt) == nil {
						watchedStop, asked = true, true
					} else {
						watchedStop = cmd.Process.Kill() == nil
					}
				})
				if watchedStop {
					stop(asked)
					return
				}
			}
		}
	}()
	err := cmd.Wait()
	close(exited)
	<-watcher
	_ = kill(cmd) // descendants that outlived the main process
	// On POSIX a direct kill cannot have caused a normal exit. In a race
	// with an exit already underway, preserve its result.
	if watchedStop && (asked || runtime.GOOS == "windows" || cmd.ProcessState == nil || !cmd.ProcessState.Exited()) {
		return ErrStopped
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}
