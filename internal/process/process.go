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
	result := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		result <- run(ctx, cmd, tag, ask)
	}()
	return <-result
}

func run(ctx context.Context, cmd *exec.Cmd, tag string, ask bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	configure(cmd)
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	watcher := make(chan struct{})
	go func() {
		defer close(watcher)
		select {
		case <-ctx.Done():
			if ask && cmd.Process.Signal(os.Interrupt) == nil {
				select {
				case <-exited:
				case <-time.After(askTime):
				}
			}
			_ = kill(cmd)
			KillTagged(tag)
		case <-exited:
		}
	}()
	err := cmd.Wait()
	close(exited)
	<-watcher
	_ = kill(cmd) // descendants that outlived the main process
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}
