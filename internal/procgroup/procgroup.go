// Package procgroup starts external commands so that a timeout ends the whole
// process tree, not only the direct child.
package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// waitDelay bounds the wait for a killed command's output pipes to close.
const waitDelay = 5 * time.Second

// Detach prepares cmd, before Start, to run in its own session and process
// group, with no controlling tty: a command that needs a prompt (a host key,
// a passphrase) fails at once with its real error instead of prompting on the
// TUI's terminal or stopping on it. A new session is used rather than a new
// group in the same session: a background group that reads the tty is
// stopped by SIGTTIN, so the call would hang instead of failing.
//
// When ctx ends the kill reaches the helpers too (git-remote-https, ssh, a
// compose plugin). A helper that outlived its parent would keep the output
// pipe open, and Wait would block on it past the timeout.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.WaitDelay = waitDelay
}

// killGroup kills the process group led by pid. A group already gone (the
// command exited just as the ctx ended) is os.ErrProcessDone, so Wait keeps
// the command's own result instead of reporting the failed kill.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
