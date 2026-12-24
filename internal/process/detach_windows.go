//go:build windows

package process

import (
	"os/exec"
	"syscall"
)

const detachedProcess = 0x00000008

// Detach makes cmd survive the exit of the current process.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess}
}

// Shell returns the command that runs a project-authored command line.
func Shell(line string) *exec.Cmd { return exec.Command("cmd", "/C", line) }
