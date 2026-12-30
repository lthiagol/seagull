package app

import (
	"context"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/procgroup/procgrouptest"
)

// TestLsRemoteTimeoutKillsHelpers: a credential check's ls-remote that
// outlives its context returns at the deadline, and the helper it left holding
// the output dies with it. Without procgroup.Detach, Wait would block on the
// stand-in's 60 s sleep.
func TestLsRemoteTimeoutKillsHelpers(t *testing.T) {
	pidFile := procgrouptest.Hang(t, "git")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := runLsRemote(ctx, "https://git.example/web.git", nil, nil); err == nil {
		t.Fatal("an ls-remote that hangs returned no error")
	}
	if el := time.Since(start); el > 8*time.Second {
		t.Fatalf("returned after %v, want about the 1 s deadline (plus the wait delay at most)", el)
	}
	procgrouptest.WaitKilled(t, pidFile)
}
