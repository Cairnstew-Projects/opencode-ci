//go:build unix

// Package procgroup configures child commands to run in their own process
// group so cancellation kills the whole tree, including grandchildren.
package procgroup

import (
	"os/exec"
	"syscall"
)

// Configure starts cmd in its own process group and kills the whole group on
// cancellation.
func Configure(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
