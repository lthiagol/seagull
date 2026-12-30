package procgroup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
)

// TestKillGroupGoneIsDone: killing a group that already exited reports
// os.ErrProcessDone, which exec.Cmd treats as "the command finished".
func TestKillGroupGoneIsDone(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	Detach(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := killGroup(cmd.Process.Pid); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("killGroup on an exited group = %v, want os.ErrProcessDone", err)
	}
}
