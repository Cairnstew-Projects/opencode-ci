//go:build unix

package smartci

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup starts a probe command in its own process group and
// kills the whole group on cancellation, so a timed-out probe cannot leave
// grandchildren running.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
