package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

const pausedCompose = "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n"

// pausedSetup is a synced autoSync app and a way to restart seagull: a new
// controller over the same state dir and the same containers.
func pausedSetup(t *testing.T) (c *Controller, cfg *config.Config, state string, restart func(*config.Config) *Controller) {
	t.Helper()
	cfg = &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "a", Repo: gitRepo(t, "app", pausedCompose), Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	state = t.TempDir()
	c, err := New(cfg, filepath.Join(state, "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync = %+v", st)
	}
	rt := c.runtimes["mock"]
	restart = func(cfg *config.Config) *Controller {
		t.Helper()
		n, err := New(cfg, filepath.Join(state, "git"))
		if err != nil {
			t.Fatalf("restart: %v", err)
		}
		n.runtimes["mock"] = rt
		return n
	}
	return c, cfg, state, restart
}

// A stopped autoSync app stays stopped when seagull restarts, and its state is
// still read once: without that it had no status at all.
func TestStoppedAppStaysStoppedAfterRestart(t *testing.T) {
	c, cfg, _, restart := pausedSetup(t)
	ctx := context.Background()
	if st := c.Lifecycle(ctx, "a", "stop"); st == nil || st.Error != "" {
		t.Fatalf("stop = %+v", st)
	}

	c = restart(cfg)
	if !c.IsPaused("a") {
		t.Fatal("the pause is lost after a restart")
	}
	if st := c.Reconcile(ctx, "a", true); st != nil {
		t.Fatalf("a manual sync of a paused app ran: %+v", st)
	}
	st := c.reconcile(ctx, "a", true, true) // an autoSync poll
	if st == nil || !st.Paused || st.Sync != model.SyncOutOfSync || len(st.Live) != 1 || st.Live[0].State != "exited" {
		t.Fatalf("first poll after the restart = %+v, want a paused, OutOfSync app with its exited container", st)
	}
	if n := c.UnreconciledApps(); n != 0 {
		t.Errorf("%d apps not reconciled, want 0", n)
	}
	if st := c.reconcile(ctx, "a", true, true); st != nil {
		t.Errorf("second poll ran: %+v, want none while paused", st)
	}

	// Resumed: autoSync starts it, and the next start knows of no pause.
	if err := c.SetReconcilePaused("a", false); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("poll after resume = %+v", st)
	}
	if restart(cfg).IsPaused("a") {
		t.Error("a resumed app is paused after a restart")
	}
}

// The pause goes with the app, whether a reload removes it or it left the
// config while seagull was down: added again, it starts without one.
func TestPauseIsForgottenWithTheApp(t *testing.T) {
	without := func(cfg *config.Config) *config.Config { return &config.Config{Hosts: cfg.Hosts} }
	t.Run("reload", func(t *testing.T) {
		c, cfg, _, restart := pausedSetup(t)
		if err := c.SetReconcilePaused("a", true); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Reload(without(cfg), false); err != nil {
			t.Fatal(err)
		}
		if restart(cfg).IsPaused("a") {
			t.Error("paused after it was removed and added")
		}
	})
	t.Run("while down", func(t *testing.T) {
		c, cfg, _, restart := pausedSetup(t)
		if err := c.SetReconcilePaused("a", true); err != nil {
			t.Fatal(err)
		}
		restart(without(cfg))
		if restart(cfg).IsPaused("a") {
			t.Error("paused after it was removed and added")
		}
	})
}

// A pause that cannot be saved holds for now, and says that it will not last.
func TestPauseNotSavedIsTold(t *testing.T) {
	c, _, state, _ := pausedSetup(t)
	if err := os.MkdirAll(filepath.Join(state, pausedFile, "x"), 0o755); err != nil { // a folder in its place
		t.Fatal(err)
	}
	st := c.Lifecycle(context.Background(), "a", "stop")
	if st == nil || !st.Paused || !strings.Contains(strings.Join(st.Warnings, "\n"), "the pause is not saved") {
		t.Errorf("stop = %+v, want paused with a warning", st)
	}
	if err := c.SetReconcilePaused("a", true); err == nil || !c.IsPaused("a") {
		t.Errorf("pause: err %v, paused %v; want an error and paused", err, c.IsPaused("a"))
	}
}

// wantPausedFile checks the bytes of paused.json.
func wantPausedFile(t *testing.T, c *Controller, want string) {
	t.Helper()
	if raw, err := os.ReadFile(filepath.Join(c.stateDir, pausedFile)); err != nil || string(raw) != want {
		t.Errorf("%s = %q, %v; want %q", pausedFile, raw, err, want)
	}
}

// waitPaused waits until the pause of app a reads as want.
func waitPaused(t *testing.T, c *Controller, want bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); c.IsPaused("a") != want; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("paused is not %v", want)
		}
	}
}

// The file is written without c.mu, which every snapshot takes: when an app is
// held, when one is resumed, and when a reload drops one.
func TestPauseIsWrittenOutsideTheLock(t *testing.T) {
	c, cfg, _, _ := pausedSetup(t)
	real, writes := c.writePaused, 0
	c.writePaused = func(path string, data []byte, mode os.FileMode) error {
		writes++
		if c.mu.TryLock() {
			c.mu.Unlock()
		} else {
			t.Error("c.mu is held over the write")
		}
		if c.pausedMu.TryLock() {
			c.pausedMu.Unlock()
			t.Error("another write may run at the same time")
		}
		return real(path, data, mode)
	}
	for _, step := range []struct {
		paused bool
		want   string
	}{{true, `{"apps":["a"]}`}, {false, `{"apps":[]}`}, {true, `{"apps":["a"]}`}} {
		if err := c.SetReconcilePaused("a", step.paused); err != nil {
			t.Fatal(err)
		}
		wantPausedFile(t, c, step.want+"\n")
	}
	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, false); err != nil {
		t.Fatal(err)
	}
	wantPausedFile(t, c, `{"apps":[]}`+"\n")
	if writes != 4 {
		t.Errorf("%d writes, want 4", writes)
	}
}

// Two changes whose writes both wait for a slow one: each then writes what holds
// at that time, so the older change cannot end up on disk.
func TestLastPauseChangeEndsOnDisk(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	var wrote []string // guarded by pausedMu
	real := c.writePaused
	c.writePaused = func(path string, data []byte, mode os.FileMode) error {
		wrote = append(wrote, string(data))
		return real(path, data, mode)
	}
	done := make(chan error, 2)
	c.pausedMu.Lock() // a write is under way
	go func() { done <- c.SetReconcilePaused("a", true) }()
	waitPaused(t, c, true)
	go func() { done <- c.SetReconcilePaused("a", false) }()
	waitPaused(t, c, false)
	c.pausedMu.Unlock()
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	const none = `{"apps":[]}` + "\n"
	if len(wrote) != 2 || wrote[0] != none || wrote[1] != none {
		t.Errorf("wrote %q, want the resumed state twice", wrote)
	}
	wantPausedFile(t, c, none)
}

// A file of v0.17.0 loads as it is, and is not written again.
func TestPausedFileOfV0170Loads(t *testing.T) {
	_, cfg, state, restart := pausedSetup(t)
	const old = `{"apps":["a"]}` + "\n"
	path := filepath.Join(state, pausedFile)
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	c := restart(cfg)
	if !c.IsPaused("a") {
		t.Error("the pause is lost")
	}
	wantPausedFile(t, c, old)
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("the file was replaced (%v)", err)
	}
}

// A corrupt file stops the start: going on would start apps someone stopped.
func TestCorruptPausedFileStopsTheStart(t *testing.T) {
	_, cfg, state, _ := pausedSetup(t)
	if err := os.WriteFile(filepath.Join(state, pausedFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg, filepath.Join(state, "git")); err == nil || !strings.Contains(err.Error(), pausedFile) {
		t.Errorf("New = %v, want an error naming %s", err, pausedFile)
	}
}

// cutStop is a runtime whose stop fails: after stopping everything when half is
// set, else without touching a container. saw is told whether the app was paused
// when the stop ran.
type cutStop struct {
	*mem.Runtime
	half     bool
	saw      func()
	failList bool
}

func (r *cutStop) Stop(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	r.saw()
	if r.half {
		if err := r.Runtime.Stop(ctx, app, proj, path, services); err != nil {
			return err
		}
	}
	return errors.New("compose stop: timed out")
}

func (r *cutStop) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if r.failList {
		return nil, errors.New("daemon gone")
	}
	return r.Runtime.ListContainers(ctx, project)
}

// stateOf is the state of the only container of project a.
func stateOf(t *testing.T, rt *mem.Runtime) string {
	t.Helper()
	live, err := rt.ListContainers(context.Background(), "a")
	if err != nil || len(live) != 1 {
		t.Fatalf("containers = %+v, %v; want one", live, err)
	}
	return live[0].State
}

// A stop or pause that worked holds the app even when docker cannot be read
// after it, also after a restart, and the app is looked at again once docker is
// back, which clears the host's unreachable mark.
func TestStopHoldsWhenTheReadAfterItFails(t *testing.T) {
	for action, want := range map[string]string{"stop": "exited", "pause": "paused"} {
		t.Run(action, func(t *testing.T) {
			c, cfg, _, restart := pausedSetup(t)
			ctx := context.Background()
			rt := c.runtimes["mock"].(*mem.Runtime)
			c.runtimes["mock"] = &memListFail{Runtime: rt}
			st := c.Lifecycle(ctx, "a", action)
			if st == nil || !st.ObserveFailed || !st.Paused {
				t.Fatalf("%s = %+v, want a failed observe of a paused app", action, st)
			}
			c.runtimes["mock"] = rt

			st = c.reconcile(ctx, "a", true, true)
			if st == nil || st.Error != "" || !st.Paused {
				t.Fatalf("poll after docker is back = %+v, want one good look", st)
			}
			if c.HostPills()[0].Unreachable {
				t.Error("the host is still unreachable")
			}
			if st := c.reconcile(ctx, "a", true, true); st != nil {
				t.Errorf("next poll ran: %+v, want none while paused", st)
			}
			if got := stateOf(t, rt); got != want {
				t.Errorf("container is %s, want %s", got, want)
			}
			if !restart(cfg).IsPaused("a") {
				t.Error("the pause is lost after a restart")
			}
		})
	}
}

// The pause is there before the runtime is called, and stays when the call
// fails, whatever runs then: docker may still be stopping containers. The next
// check shows what runs.
func TestFailedStopKeepsThePause(t *testing.T) {
	const kept = "; some containers may have stopped, so the app stays paused until you resume it"
	for _, tc := range []struct {
		name                         string
		half, failList, pausedBefore bool
		wantErr                      string
	}{
		{name: "nothing stopped yet", wantErr: "compose stop: timed out" + kept},
		{name: "stopped half way", half: true, wantErr: "compose stop: timed out" + kept},
		{name: "docker unreadable", failList: true, wantErr: "compose stop: timed out" + kept},
		{name: "paused before", pausedBefore: true, wantErr: "compose stop: timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, cfg, _, restart := pausedSetup(t)
			if tc.pausedBefore {
				if err := c.SetReconcilePaused("a", true); err != nil {
					t.Fatal(err)
				}
			}
			rt := c.runtimes["mock"].(*mem.Runtime)
			during, saved := false, false
			c.runtimes["mock"] = &cutStop{Runtime: rt, half: tc.half, failList: tc.failList, saw: func() {
				during, saved = c.IsPaused("a"), restart(cfg).IsPaused("a")
			}}
			st := c.Lifecycle(context.Background(), "a", "stop")
			if !during || !saved {
				t.Errorf("while the stop ran: paused %v, saved %v; want both", during, saved)
			}
			if st == nil || st.Error != tc.wantErr || !st.Paused {
				t.Fatalf("stop = %+v, want error %q, paused", st, tc.wantErr)
			}
			if !restart(cfg).IsPaused("a") {
				t.Error("the pause is lost after a restart")
			}
			c.runtimes["mock"] = rt
			want := "running"
			if tc.half {
				want = "exited"
			}
			st = c.reconcile(context.Background(), "a", true, true)
			if st == nil || st.Error != "" || !st.Paused || len(st.Live) != 1 || st.Live[0].State != want {
				t.Errorf("poll after the failed stop = %+v, want a look that shows the container %s", st, want)
			}
		})
	}
}

// The error of a stop says that its pause is not saved, whether the stop itself
// failed or the read after it.
func TestPauseNotSavedIsToldOnFailure(t *testing.T) {
	for name, wrap := range map[string]func(*mem.Runtime) runtime.Runtime{
		"stop fails": func(rt *mem.Runtime) runtime.Runtime { return &cutStop{Runtime: rt, half: true, saw: func() {}} },
		"read fails": func(rt *mem.Runtime) runtime.Runtime { return &memListFail{Runtime: rt} },
	} {
		t.Run(name, func(t *testing.T) {
			c, _, state, _ := pausedSetup(t)
			if err := os.MkdirAll(filepath.Join(state, pausedFile, "x"), 0o755); err != nil { // a folder in its place
				t.Fatal(err)
			}
			c.runtimes["mock"] = wrap(c.runtimes["mock"].(*mem.Runtime))
			st := c.Lifecycle(context.Background(), "a", "stop")
			if st == nil || !st.Paused || !strings.Contains(st.Error, "the pause is not saved") {
				t.Errorf("stop = %+v, want paused with the warning in its error", st)
			}
		})
	}
}

// After a start, a paused app is checked until one check read both git and
// docker, and never synced.
func TestPausedAppIsLookedAtUntilOneGoodLook(t *testing.T) {
	c, cfg, _, restart := pausedSetup(t)
	ctx := context.Background()
	if st := c.Lifecycle(ctx, "a", "stop"); st == nil || st.Error != "" {
		t.Fatalf("stop = %+v", st)
	}
	rt := c.runtimes["mock"].(*mem.Runtime)
	dir := strings.TrimPrefix(cfg.Apps[0].Repo, "file://")

	c = restart(cfg)
	c.runtimes["mock"] = &memListFail{Runtime: rt}
	if st := c.reconcile(ctx, "a", true, true); st == nil || !st.ObserveFailed {
		t.Fatalf("look without docker = %+v, want a failed observe", st)
	}
	c.runtimes["mock"] = rt
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Error != "" || len(st.Warnings) == 0 {
		t.Fatalf("look without git = %+v, want the old checkout with a warning", st)
	}
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Error != "" || len(st.Warnings) != 0 {
		t.Fatalf("look with both = %+v, want a good one", st)
	}
	if c.HostPills()[0].Unreachable {
		t.Error("the host is still unreachable")
	}
	if st := c.reconcile(ctx, "a", true, true); st != nil {
		t.Errorf("a poll after the good look ran: %+v", st)
	}
	if got := stateOf(t, rt); got != "exited" {
		t.Errorf("container is %s, want exited", got)
	}
}

// A paused app that a reload moved is looked at once more, where it now is.
// Another change of its settings does not need a look.
func TestReloadThatMovesAPausedAppLooksOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*testing.T, *config.App)
		looks  bool
	}{
		"host":     {func(_ *testing.T, a *config.App) { a.Host = "other" }, true},
		"repo":     {func(t *testing.T, a *config.App) { a.Repo = gitRepo(t, "app2", pausedCompose) }, true},
		"ref":      {func(_ *testing.T, a *config.App) { a.Ref = "gone" }, true},
		"path":     {func(_ *testing.T, a *config.App) { a.Path = "gone.yml" }, true},
		"interval": {func(_ *testing.T, a *config.App) { a.Interval = config.Duration(time.Minute) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, cfg, _, _ := pausedSetup(t)
			ctx := context.Background()
			if err := c.SetReconcilePaused("a", true); err != nil {
				t.Fatal(err)
			}
			app := cfg.Apps[0]
			tc.change(t, &app)
			next := &config.Config{Hosts: append(cfg.Hosts[:1:1], config.Host{Name: "other", Runtime: "mem"}), Apps: []config.App{app}}
			if _, err := c.Reload(next, false); err != nil {
				t.Fatal(err)
			}
			st := c.reconcile(ctx, "a", true, true)
			if (st != nil) != tc.looks {
				t.Fatalf("poll after the reload = %+v, want a look: %v", st, tc.looks)
			}
			if name != "host" {
				return
			}
			if st.Host != "other" || st.Sync != model.SyncOutOfSync || len(st.Live) != 0 {
				t.Errorf("look = %+v, want nothing deployed on the new host", st)
			}
			if st := c.reconcile(ctx, "a", true, true); st != nil {
				t.Errorf("second poll ran: %+v", st)
			}
		})
	}
}

// After a stop that failed, one early look is not enough: docker may finish the
// stop later.
func TestFailedStopIsLookedAtUntilItSettles(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &cutStop{Runtime: rt, saw: func() {}}
	c.Lifecycle(ctx, "a", "stop")
	c.runtimes["mock"] = rt
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("early look = %+v, want Synced", st)
	}
	app, _ := c.appFor("a")
	proj, path, err := c.source.Load(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Stop(ctx, app, proj, path, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(settleTime - time.Second)
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Live[0].State != "exited" {
		t.Fatalf("later look = %+v, want the exited container", st)
	}
	now = now.Add(time.Second)
	if st := c.reconcile(ctx, "a", true, true); st != nil {
		t.Errorf("a poll after it settled ran: %+v", st)
	}
}

// The look at a stopped app sends no alert about its containers being down.
// When they still are after the resume, it does.
func TestStoppedAppSendsNoAlert(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	rec := &recordNotifier{}
	c.notifier = rec
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &cutStop{Runtime: rt, half: true, saw: func() {}}
	if st := c.Lifecycle(ctx, "a", "stop"); st == nil || st.Error == "" {
		t.Fatalf("stop = %+v, want an error", st)
	}
	c.runtimes["mock"] = rt
	rec.evs = nil
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("look = %+v, want OutOfSync", st)
	}
	if len(rec.evs) != 0 {
		t.Errorf("alerts = %+v, want none", rec.evs)
	}
	if err := c.SetReconcilePaused("a", false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c.Reconcile(ctx, "a", false)
	}
	if n := kindsOf(rec.evs); n[notify.Failed] != 1 || n[notify.Drift] != 1 {
		t.Errorf("alerts after the resume = %+v, want one of each kind", rec.evs)
	}
}
