package multi

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/server"
)

const busyboxCompose = "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n"

// gitRepoWith is a one-commit repo holding compose as docker-compose.yml, as a
// file:// URL.
func gitRepoWith(t *testing.T, compose string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "."},
		{"add", "-A", "-f"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return "file://" + dir
}

// daemon is a controller with one app "web" on a mem host, synced once. It
// serves on a unix socket until its stop func runs.
type daemon struct {
	ctrl   *app.Controller
	socket string
	stop   func()
}

func newDaemon(t *testing.T, sockDir string, name string) *daemon {
	t.Helper()
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "web", Repo: gitRepoWith(t, busyboxCompose), Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	ctrl, err := app.New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("%s: New: %v", name, err)
	}
	if st := ctrl.Reconcile(context.Background(), "web", true); st == nil || st.Error != "" {
		t.Fatalf("%s: first sync = %+v", name, st)
	}
	d := &daemon{ctrl: ctrl, socket: filepath.Join(sockDir, name+".sock")}
	d.start(t)
	// A closure: a test may restart the daemon, and the stop to run is then
	// the newest one.
	t.Cleanup(func() { d.stop() })
	return d
}

// start serves the controller on the daemon's socket.
func (d *daemon) start(t *testing.T) {
	t.Helper()
	ln, err := server.Listen(d.socket, 0o600)
	if err != nil {
		t.Fatalf("listen %s: %v", d.socket, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- server.ServeOn(ctx, ln, server.Handler(local.New(d.ctrl)))
	}()
	d.stop = func() {
		cancel()
		<-done
	}
}

// sockDir is a short directory for the sockets: unix socket paths are capped
// at about 100 bytes, which t.TempDir can exceed.
func sockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "seagull-multi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// attachTwo is a multi client on two daemons, lakeside and seashore, which
// both run an app "web" on a host "mock".
func attachTwo(t *testing.T) (*Backend, *daemon, *daemon) {
	t.Helper()
	dir := sockDir(t)
	a := newDaemon(t, dir, "lakeside")
	b := newDaemon(t, dir, "seashore")
	be, err := New(
		Member{Name: "lakeside", Transport: "socket", B: remote.New(a.socket)},
		Member{Name: "seashore", Transport: "socket", B: remote.New(b.socket)},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = be.Close() })
	return be, a, b
}

func appOf(s client.Snapshot, key string) (found bool, paused bool) {
	for _, a := range s.Apps {
		if a.App == key {
			return true, a.Paused
		}
	}
	return false, false
}

// TestTwoRealDaemonsSameAppName reads both daemons, and checks that a command
// on one daemon's "web" leaves the other's alone.
func TestTwoRealDaemonsSameAppName(t *testing.T) {
	be, _, _ := attachTwo(t)
	ctx := context.Background()
	s, err := be.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lakeside/web", "seashore/web"} {
		if ok, _ := appOf(s, key); !ok {
			t.Errorf("snapshot has no %s", key)
		}
	}
	for _, st := range s.Daemons {
		if st.State != client.DaemonConnected || st.API != client.APIVersion {
			t.Errorf("daemon %s = %+v, want connected on API %d", st.Name, st, client.APIVersion)
		}
	}
	if err := be.SetPaused(ctx, "lakeside/web", true); err != nil {
		t.Fatalf("pause: %v", err)
	}
	s = fresh(t, be)
	if _, paused := appOf(s, "lakeside/web"); !paused {
		t.Error("lakeside/web not paused")
	}
	if _, paused := appOf(s, "seashore/web"); paused {
		t.Error("seashore/web paused by a command for lakeside")
	}
}

// TestDaemonStopGreysOnlyItsCardsAndRestartReconnects stops one daemon: its
// last snapshot stays, its actions are refused, the other keeps working; a
// restart brings it back.
func TestDaemonStopGreysOnlyItsCardsAndRestartReconnects(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = 0
	defer func() { UnreachableAfter = old }()
	be, _, b := attachTwo(t)
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}

	b.stop()
	s := fresh(t, be)
	if ok, _ := appOf(s, "seashore/web"); !ok {
		t.Error("the stopped daemon's last snapshot was dropped")
	}
	if st := s.Daemons[1]; st.State != client.DaemonUnreachable || st.Since.IsZero() {
		t.Errorf("seashore = %+v, want unreachable with its last good read", st)
	}
	if err := be.Sync(ctx, "seashore/web"); err == nil || err.Error() != "daemon seashore is unreachable" {
		t.Errorf("action on the stopped daemon: %v", err)
	}
	if err := be.Sync(ctx, "lakeside/web"); err != nil {
		t.Errorf("action on the running daemon: %v", err)
	}

	b.start(t)
	s = fresh(t, be)
	if st := s.Daemons[1]; st.State != client.DaemonConnected {
		t.Errorf("after restart seashore = %+v, want connected", st)
	}
	if err := be.Sync(ctx, "seashore/web"); err != nil {
		t.Errorf("action after restart: %v", err)
	}
}

// TestLifecycleReachesOnlyItsDaemon stops lakeside's web: the stop auto-pauses
// that app there, and seashore's web is left alone.
func TestLifecycleReachesOnlyItsDaemon(t *testing.T) {
	be, _, _ := attachTwo(t)
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := be.Lifecycle(ctx, "lakeside/web", "stop"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	s := fresh(t, be)
	if _, paused := appOf(s, "lakeside/web"); !paused {
		t.Error("lakeside/web not auto-paused by its stop")
	}
	if _, paused := appOf(s, "seashore/web"); paused {
		t.Error("seashore/web changed by a stop on lakeside")
	}
}
