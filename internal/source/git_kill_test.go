package source

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// hangingGit puts a git on PATH that starts a child holding its output open,
// writes the child's pid to a file, and then sleeps itself. Any git call made
// while it is first on PATH hangs until killed. The returned path holds the
// child's pid once the call has started.
func hangingGit(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc to see the child's state")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 60 &\necho $! > \"$GIT_CHILD_PID\"\nsleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "child")
	t.Setenv("GIT_CHILD_PID", pidFile)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return pidFile
}

// childPid reads the pid the hanging git wrote.
func childPid(t *testing.T, pidFile string) int {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the hanging git wrote no child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("child pid %q: %v", b, err)
	}
	return pid
}

// pidGone reports whether a process has exited (a zombie counts: it is dead,
// waiting for its parent to reap it).
func pidGone(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	s := string(b)
	fields := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	return len(fields) > 0 && fields[0] == "Z"
}

// waitDead waits up to 5 s for the pid to exit: the kill is sent before the
// call returns, but the process may take a moment to die.
func waitDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !pidGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d is still alive after git timed out", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestGitTimeoutKillsHelpers: a git call that outlives its context returns at
// the deadline, and a helper it left holding the output is killed with it.
// Without the process-group kill, Wait would wait for the helper's 60 s sleep.
func TestGitTimeoutKillsHelpers(t *testing.T) {
	pidFile := hangingGit(t)
	dir := t.TempDir()
	calls := map[string]func(ctx context.Context) error{
		"gitOutput": func(ctx context.Context) error {
			_, err := gitOutput(ctx, dir, "rev-parse", "HEAD")
			return err
		},
		"run": func(ctx context.Context) error {
			_, err := run(ctx, nil, dir, "git", "fetch", "origin")
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(pidFile)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			start := time.Now()
			if err := call(ctx); err == nil {
				t.Fatal("a call that hangs returned no error")
			}
			if el := time.Since(start); el > 8*time.Second {
				t.Fatalf("returned after %v, want about the 1 s deadline (plus the wait delay at most)", el)
			}
			pid := childPid(t, pidFile)
			waitDead(t, pid)
		})
	}
}

// TestCloneTimeoutKillsHelpers: the same for the clone a first load runs.
func TestCloneTimeoutKillsHelpers(t *testing.T) {
	repo := pollTestRepo(t, "kill") // before the fake git: its setup runs git too
	pidFile := hangingGit(t)
	g := NewGit(t.TempDir())
	g.Timeout = time.Second
	app := model.App{Name: "kill", Repo: repo, Ref: "main", Path: "compose.yaml"}
	start := time.Now()
	if _, _, err := g.Load(context.Background(), app); err == nil {
		t.Fatal("a clone that hangs loaded without error")
	}
	if el := time.Since(start); el > 8*time.Second {
		t.Fatalf("clone returned after %v, want about the 1 s timeout", el)
	}
	pid := childPid(t, pidFile)
	waitDead(t, pid)
}
