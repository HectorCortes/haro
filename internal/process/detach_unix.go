//go:build !windows

package process

import (
	"os/exec"
	"syscall"
)

// Detach makes cmd survive the exit of the current process.
func Detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// Shell returns the command that runs a project-authored command line.
func Shell(line string) *exec.Cmd { return exec.Command("sh", "-c", line) }
