//go:build !unix

package remote

import "os/exec"

// setProcGroup is a no-op where process groups are not available.
func setProcGroup(cmd *exec.Cmd) {}

// killTree kills ssh only; its children may outlive it.
func killTree(cmd *exec.Cmd) {
	cmd.Process.Kill()
}
