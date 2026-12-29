//go:build !unix

package procgroup

import "os/exec"

// Configure is a no-op on platforms without POSIX process groups.
func Configure(cmd *exec.Cmd) {}
