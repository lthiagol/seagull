package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

const (
	oneHost  = "hosts:\n  - name: mock\n    runtime: mem\n"
	twoHosts = oneHost + "  - name: more\n    runtime: mem\n"
)

// reloadFixture writes the config and starts a controller on it.
func reloadFixture(t *testing.T, body string) (path string, ctrl *app.Controller) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "config.yaml")
	writeConfig(t, path, body)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ctrl, err = app.New(cfg, filepath.Join(dir, "git"))
	if err != nil {
		t.Fatal(err)
	}
	return path, ctrl
}

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantReloadBy checks who the newest reload event says asked for it.
func wantReloadBy(t *testing.T, ctrl *app.Controller, by string) {
	t.Helper()
	evs, _ := ctrl.Store.EventsQuery(nil, 0)
	for _, ev := range evs {
		if ev.Action == "reload" {
			if ev.By != by {
				t.Errorf("reload by %q, want %q", ev.By, by)
			}
			return
		}
	}
	t.Error("no reload event")
}

// reloadEvents counts the controller's "reload" events with the given result.
func reloadEvents(ctrl *app.Controller, result string) int {
	n := 0
	evs, _ := ctrl.Store.EventsQuery(nil, 0)
	for _, ev := range evs {
		if ev.Action == "reload" && ev.Result == result {
			n++
		}
	}
	return n
}

func hasHost(ctrl *app.Controller, name string) bool {
	_, ok := ctrl.RuntimeFor(name)
	return ok
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A SIGHUP reloads the config, as the systemd unit's ExecReload sends it.
func TestReloadLoopSIGHUP(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reloadLoop(ctx, ctrl, path, false, hup, nil, nil, time.Hour)

	writeConfig(t, path, twoHosts)
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the SIGHUP reload", func() bool { return hasHost(ctrl, "more") })
	waitFor(t, "its event", func() bool { return reloadEvents(ctrl, "ok") == 1 })
	wantReloadBy(t, ctrl, model.ByRequest)
}

// A settled save is one reload; the file is not reloaded again until it
// changes.
func TestReloadLoopWatchesOneSave(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	w := config.NewWatcher(path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reloadLoop(ctx, ctrl, path, false, make(chan os.Signal), nil, w, 10*time.Millisecond)

	writeConfig(t, path, twoHosts)
	waitFor(t, "the watched reload", func() bool { return hasHost(ctrl, "more") })
	time.Sleep(100 * time.Millisecond)
	if n := reloadEvents(ctrl, "ok"); n != 1 {
		t.Fatalf("one save made %d reloads, want 1", n)
	}
	wantReloadBy(t, ctrl, model.ByDaemon)
}

// An invalid edit keeps the running config and is recorded once; a later
// valid file applies.
func TestReloadLoopInvalidEditKeepsRunningConfig(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	w := config.NewWatcher(path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reloadLoop(ctx, ctrl, path, false, make(chan os.Signal), nil, w, 10*time.Millisecond)

	writeConfig(t, path, "hosts: [\n")
	waitFor(t, "the failure event", func() bool { return reloadEvents(ctrl, string(model.SyncError)) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := reloadEvents(ctrl, string(model.SyncError)); n != 1 {
		t.Fatalf("one bad save recorded %d failures, want 1", n)
	}
	wantReloadBy(t, ctrl, model.ByDaemon)
	if !hasHost(ctrl, "mock") {
		t.Fatal("a bad config removed the running host")
	}

	writeConfig(t, path, twoHosts)
	waitFor(t, "the fixed config", func() bool { return hasHost(ctrl, "more") })
}

// A file with a mistyped key is refused on reload, and the running config
// stays: the key is no longer silently dropped.
func TestReloadRefusesUnknownKeyKeepsRunningConfig(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	writeConfig(t, path, oneHost+"themes: x\n")
	reloadConfig(ctrl, path, false, "")
	if n := reloadEvents(ctrl, string(model.SyncError)); n != 1 {
		t.Fatalf("unknown key recorded %d failures, want 1", n)
	}
	if !hasHost(ctrl, "mock") {
		t.Fatal("an unknown key removed the running host")
	}
}

// With -no-watch (no watcher), a file change does nothing, and SIGHUP still
// reloads.
func TestReloadLoopNoWatchStillReloadsOnSIGHUP(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reloadLoop(ctx, ctrl, path, false, hup, nil, nil, 10*time.Millisecond)

	writeConfig(t, path, twoHosts)
	time.Sleep(100 * time.Millisecond)
	if hasHost(ctrl, "more") {
		t.Fatal("a file change reloaded without a watcher")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the SIGHUP reload", func() bool { return hasHost(ctrl, "more") })
}

// One save and one SIGHUP (systemctl reload after an edit) is one reload: the
// watcher must not reload the same content again after the HUP.
func TestReloadLoopSaveThenHUPReloadsOnce(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	w := config.NewWatcher(path)
	hup := make(chan os.Signal, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go reloadLoop(ctx, ctrl, path, false, hup, nil, w, 10*time.Millisecond)

	writeConfig(t, path, twoHosts)
	hup <- syscall.SIGHUP
	waitFor(t, "the HUP reload", func() bool { return hasHost(ctrl, "more") })
	time.Sleep(200 * time.Millisecond)
	if n := reloadEvents(ctrl, "ok"); n != 1 {
		t.Fatalf("one save and one HUP made %d reloads, want 1", n)
	}
}

// An app edit writes the file and asks reloadLoop for the reload: that is one
// reload, run on reloadLoop's goroutine, and the watcher, which also sees the
// write, does not reload it again.
func TestReloadLoopEditReloadsOnce(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	w := config.NewWatcher(path)
	edits := make(chan chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The watcher reports a change only once it settled over two polls, so
	// at 50ms the edit's request (sent right after the write) always arrives
	// first; without its Mark the watcher would reload it a second time.
	go reloadLoop(ctx, ctrl, path, false, make(chan os.Signal), edits, w, 50*time.Millisecond)

	writeConfig(t, path, twoHosts)
	editReload(ctx, edits)()
	if !hasHost(ctrl, "more") {
		t.Fatal("the edit returned before its reload applied")
	}
	time.Sleep(400 * time.Millisecond)
	if n := reloadEvents(ctrl, "ok"); n != 1 {
		t.Fatalf("one edit made %d reloads, want 1", n)
	}
	wantReloadBy(t, ctrl, model.ByRequest)
}

// Once serve is stopping (reloadLoop gone), an edit's reload returns.
func TestEditReloadReturnsAfterShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	editReload(ctx, make(chan chan struct{}))()
}
