package setup

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/remote"
)

// TestServiceSocketDeniedRealClient: the real remote client on a socket the
// user may not open (an operator not yet logged in again into group seagull)
// makes the service step unknown, not a restart plan for a healthy service.
func TestServiceSocketDeniedRealClient(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens a mode-0 socket anyway")
	}
	e := newEnv(t)
	e.run.active = true
	dir, err := os.MkdirTemp("", "sgp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(sock, 0); err != nil {
		t.Fatal(err)
	}
	e.Backend = func(string) client.Backend { return remote.New(sock) }
	if st, cmds, note := check(t, e, serviceStep{}); st != Unknown || cmds != nil || note != "unknown (needs root)" {
		t.Errorf("denied socket, real client: %v %q %q", st, cmds, note)
	}
}

// TestForcesRestartSteps pins which pending steps make Print plan a restart:
// the ones whose Run marks the service changed.
func TestForcesRestartSteps(t *testing.T) {
	var got []string
	for _, s := range Steps() {
		if forcesRestart(s) {
			got = append(got, s.Name())
		}
	}
	want := []string{"binary in /usr/local/bin", "directories", "systemd unit", "state dir /var/lib/seagull"}
	if len(got) != len(want) {
		t.Fatalf("restart-forcing steps %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("restart-forcing steps %q, want %q", got, want)
		}
	}
}
