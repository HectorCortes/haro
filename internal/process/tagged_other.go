//go:build !linux

package process

// KillTagged is only available on Linux. Elsewhere, descendants that leave
// the process group are not reached.
func KillTagged(string) {}
