//go:build !windows

package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

type gatedOutput struct {
	ctx     context.Context
	release <-chan struct{}
}

func (w gatedOutput) Write(p []byte) (int, error) {
	select {
	case <-w.release:
	case <-w.ctx.Done():
	}
	return len(p), nil
}

func TestSilenceWatchPreservesNaturalExitWhileDraining(t *testing.T) {
	for _, script := range []string{"echo result; exit 0", "echo result; exit 23"} {
		for _, ask := range []bool{false, true} {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := Shell(script)
			release := make(chan struct{})
			cmd.Stdout = gatedOutput{ctx, release}
			attemptedStop := false
			err := RunWatched(ctx, cmd, "HARO_PROCESS_TEST=natural_exit", ask, func(_ time.Time, stop func()) {
				if attemptedStop || !errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
					return
				}
				// Wait has reaped the main process. Its result is still
				// being drained, so the watch can try to stop it now.
				attemptedStop = true
				stop()
				close(release)
			})
			cancel()
			if !attemptedStop {
				t.Fatal("watch did not run during output draining")
			}
			want := 0
			if script == "echo result; exit 23" {
				want = 23
			}
			var exit *exec.ExitError
			if want == 0 && err != nil || want != 0 && (!errors.As(err, &exit) || exit.ExitCode() != want) {
				t.Fatalf("ask=%t: wanted exit %d, got %v", ask, want, err)
			}
		}
	}
}
