// Package procgrouptest gives tests a stand-in command that hangs with a child
// holding its output, the case procgroup.Detach exists for.
package procgrouptest

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Hang puts an executable named name first on PATH. Each call to it starts a
// child that holds its stdout open, writes the child's pid to the returned
// file, and sleeps itself, so the call hangs until it is killed.
func Hang(t *testing.T, name string) string {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc to see the child's state")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 60 &\necho $! > \"$PROCGROUP_CHILD_PID\"\nsleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "child")
	t.Setenv("PROCGROUP_CHILD_PID", pidFile)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return pidFile
}

// WaitKilled reads the child pid that Hang's stand-in wrote and waits up to
// 5 s for it to exit. A zombie counts as exited: it is dead, not yet reaped.
func WaitKilled(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the hanging command wrote no child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("child pid %q: %v", b, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !gone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d is still alive after its command timed out", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func gone(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	s := string(b)
	fields := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	return len(fields) > 0 && fields[0] == "Z"
}
