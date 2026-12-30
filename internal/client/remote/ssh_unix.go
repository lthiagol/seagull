//go:build unix

package remote

import (
	"os/exec"
	"syscall"
)

// setProcGroup starts cmd in its own process group.
func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killTree kills cmd's process group, which holds ssh and its children. The
// group id is ssh's pid, and the kernel does not reuse that pid while the
// group has members. Process.Kill is the fallback, and it is a no-op once
// Wait has reaped ssh.
func killTree(cmd *exec.Cmd) {
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		cmd.Process.Kill()
	}
}
