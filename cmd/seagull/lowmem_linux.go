//go:build linux

package main

import (
	"os"
	"strings"
	"syscall"
)

// prctl options from linux/prctl.h (not in package syscall).
const (
	prSetTHPDisable = 41
	prGetTHPDisable = 42
)

// thpGet is PR_GET_THP_DISABLE: 0 or 1, or -1 when the call fails.
func thpGet() int {
	r, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prGetTHPDisable, 0, 0, 0, 0, 0)
	if errno != 0 {
		return -1
	}
	return int(r)
}

// thpSet turns THP off for this process; children and the exec'd image keep it.
func thpSet() error {
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetTHPDisable, 1, 0, 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

// reexec runs this binary again with the same args and env, from the path
// /proc/self/exe links to: exec'ing /proc/self/exe itself would rename the
// process "exe" in ps, top and systemd. After an in-place upgrade the link
// reads "PATH (deleted)" and the path holds another file: no re-exec then.
// It returns only when it does not exec.
func reexec() {
	link, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return
	}
	if exe, ok := reexecPath(link); ok {
		_ = syscall.Exec(exe, os.Args, os.Environ())
	}
}

// reexecPath is the binary to re-exec for the /proc/self/exe link target, and
// false when the running binary is gone from its path.
func reexecPath(link string) (string, bool) {
	if link == "" || strings.HasSuffix(link, " (deleted)") {
		return "", false
	}
	return link, true
}
