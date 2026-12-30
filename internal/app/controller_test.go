package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/docker"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

func TestNewSelectsRuntime(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{
			{Name: "mock", Runtime: "mem"},
			{Name: "real", Docker: "unix:///nonexistent.sock"}, // default = docker
		},
		Apps: []config.App{
			{Name: "a", Host: "mock"},
			{Name: "b", Host: "real"},
		},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mockRT, _ := c.RuntimeFor("mock")
	if _, ok := mockRT.(*mem.Runtime); !ok {
		t.Errorf("host mock: want mem runtime, got %T", mockRT)
	}
	realRT, _ := c.RuntimeFor("real")
	if _, ok := realRT.(*docker.Runtime); !ok {
		t.Errorf("host real: want docker runtime, got %T", realRT)
	}
	if _, ok := c.RuntimeFor("nope"); ok {
		t.Error("unknown host should have no runtime")
	}
}

func TestNewRejectsUnknownRuntime(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "bad", Runtime: "wat"}},
		Apps:  []config.App{{Name: "a", Host: "bad"}},
	}
	if _, err := New(cfg, t.TempDir()); err == nil {
		t.Error("New: expected error for unknown runtime, got nil")
	}
}

// gitRepo creates a one-commit repo with a compose file and returns its
// file:// URL.
func gitRepo(t *testing.T, name, compose string) string {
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

// fakeResRuntime satisfies runtime.Runtime + runtime.ResourceInspector for
// orphan-report tests.
type fakeResRuntime struct {
	nets []model.Network
	vols []model.Volume
}

func (f *fakeResRuntime) Name() string { return "fake" }
func (f *fakeResRuntime) ListContainers(context.Context, string) ([]model.Container, error) {
	return nil, nil
}
func (f *fakeResRuntime) Up(context.Context, model.App, *model.ComposeProject, string) error {
	return nil
}
func (f *fakeResRuntime) Down(context.Context, string) error { return nil }
func (f *fakeResRuntime) AllNetworks(context.Context) ([]model.Network, error) {
	return f.nets, nil
}
func (f *fakeResRuntime) AllVolumes(context.Context) ([]model.Volume, error) {
	return f.vols, nil
}

func TestOrphans(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "h1", Runtime: "mem"}, {Name: "h2", Runtime: "mem"}},
		Apps:  []config.App{{Name: "gitea", Host: "h1"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.runtimes["h1"] = &fakeResRuntime{
		nets: []model.Network{
			{Name: "gitea_default", Project: "gitea"},
			{Name: "jellyfin_default", Project: "jellyfin"},
			{Name: "proxy", Project: "root"},
		},
		vols: []model.Volume{{Name: "kanboard_data", Project: "kanboard"}},
	}
	c.runtimes["h2"] = &fakeResRuntime{nets: []model.Network{{Name: "old", Project: "old"}}}

	// Until gitea has loaded, its compose name is unknown: any project on its
	// host may be its own. The other host is not affected.
	h2 := model.Orphan{Host: "h2", Kind: "network", Name: "old", Project: "old"}
	if got := c.Orphans(context.Background()); !slices.Equal(got, []model.Orphan{h2}) {
		t.Errorf("orphans before the first load = %+v, want only %+v", got, h2)
	}
	if err := c.claimProject(c.apps[0], "gitea"); err != nil {
		t.Fatal(err)
	}
	c.apps[0].Host = "h2" // moved there, not loaded there yet
	if got := c.Orphans(context.Background()); slices.Contains(got, h2) {
		t.Errorf("orphans of a host an app moved to = %+v, want none of it", got)
	}
	c.apps[0].Host = "h1"

	orphans := c.Orphans(context.Background())
	want := []model.Orphan{
		{Host: "h1", Kind: "network", Name: "jellyfin_default", Project: "jellyfin"},
		{Host: "h1", Kind: "network", Name: "proxy", Project: "root"},
		{Host: "h1", Kind: "volume", Name: "kanboard_data", Project: "kanboard"},
		h2,
	}
	if len(orphans) != len(want) {
		t.Fatalf("orphans = %+v, want %+v", orphans, want)
	}
	for i := range want {
		if orphans[i] != want[i] {
			t.Errorf("orphans[%d] = %+v, want %+v", i, orphans[i], want[i])
		}
	}
}

// An app whose load fails keeps its project: the volumes and networks under its
// compose name are not orphans. Another host's project of the name still is.
func TestOrphansLeaveOutTheProjectOfAnAppThatFailsToLoad(t *testing.T) {
	repo := gitRepo(t, "app", "name: shop\nservices:\n  web:\n    image: busybox:1.37\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "h1", Runtime: "mem"}, {Name: "h2", Runtime: "mem"}},
		Apps:  []config.App{{Name: "a", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "h1"}},
	}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync = %+v", st)
	}
	dir := strings.TrimPrefix(repo, "file://")
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "commit", "-qam", "typo")
	if st := c.Reconcile(ctx, "a", false); st == nil || st.Sync != model.SyncError || st.Desired != nil {
		t.Fatalf("check of the broken file = %+v, want a failed load", st)
	}
	for _, h := range []string{"h1", "h2"} {
		c.runtimes[h] = &fakeResRuntime{
			nets: []model.Network{{Name: "shop_default", Project: "shop"}},
			vols: []model.Volume{{Name: "shop_data", Project: "shop"}},
		}
	}
	want := []model.Orphan{
		{Host: "h2", Kind: "network", Name: "shop_default", Project: "shop"},
		{Host: "h2", Kind: "volume", Name: "shop_data", Project: "shop"},
	}
	if got := c.Orphans(ctx); !slices.Equal(got, want) {
		t.Errorf("orphans = %+v, want %+v", got, want)
	}
}

// TestStatusesShowPauseAtOnce: a P shows in Statuses at once, and a pass that
// wrote its status from before the P does not hide it.
func TestStatusesShowPauseAtOnce(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "lc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.SetReconcilePaused("lc", true)
	if !statusOf(t, c, "lc").Paused {
		t.Error("paused: Statuses shows running")
	}
	// The pass's write, copied before the P, arrives after it.
	cur, ok := c.Store.Get("lc")
	if !ok {
		t.Fatal("no stored status for lc")
	}
	stale := *cur
	stale.Paused = false
	c.Store.Set(&stale)
	if !statusOf(t, c, "lc").Paused {
		t.Error("a status written before the P hides the pause")
	}
	c.SetReconcilePaused("lc", false)
	if statusOf(t, c, "lc").Paused {
		t.Error("resumed: Statuses still shows paused")
	}
}

func TestLifecycleAndPause(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "lc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	// stop: containers exit, drift is reported honestly, and reconciliation
	// auto-pauses (autoSync would otherwise undo the operator).
	st := c.Lifecycle(ctx, "lc", "stop")
	if st == nil || st.Error != "" {
		t.Fatalf("stop = %+v", st)
	}
	if !st.Paused {
		t.Error("stop should auto-pause reconciliation")
	}
	if st.Health != model.HealthDegraded {
		t.Errorf("health after stop = %s, want degraded", st.Health)
	}
	for _, c2 := range st.Live {
		if c2.Service == "web" && c2.State != "exited" {
			t.Errorf("web state after stop = %s, want exited", c2.State)
		}
	}

	// Reconcile is skipped while paused.
	if st := c.Reconcile(ctx, "lc", true); st != nil {
		t.Fatalf("reconcile while paused = %+v, want nil", st)
	}
	if !c.IsPaused("lc") {
		t.Error("expected paused state")
	}

	// start converges (drift gone); the reconciliation pause set by stop
	// remains until P resumes — the action itself never un-pauses.
	st = c.Lifecycle(ctx, "lc", "start")
	if st == nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("start = %+v", st)
	}
	if !c.IsPaused("lc") {
		t.Error("start must not implicitly resume reconciliation")
	}

	// Resume: reconcile works again.
	c.SetReconcilePaused("lc", false)
	if st := c.Reconcile(ctx, "lc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("reconcile after resume = %+v", st)
	}

	// Restart: converges, never pauses.
	st = c.Lifecycle(ctx, "lc", "restart")
	if st == nil || st.Error != "" || st.Paused || st.Sync != model.SyncSynced {
		t.Fatalf("restart = %+v", st)
	}

	// Events recorded for every action.
	kinds := map[string]bool{}
	for _, ev := range c.Store.Events("lc", 50) {
		kinds[ev.Action] = true
	}
	for _, want := range []string{"stop", "start", "restart"} {
		if !kinds[want] {
			t.Errorf("missing %q event; have %v", want, kinds)
		}
	}

	// Unknown action rejected.
	if st := c.Lifecycle(ctx, "lc", "detonate"); st == nil || st.Error == "" {
		t.Error("unknown action: want error status")
	}

	// pause/unpause: state transitions + strict unpause semantics.
	st = c.Lifecycle(ctx, "lc", "pause")
	if st == nil || !st.Paused {
		t.Fatalf("pause = %+v, want paused", st)
	}
	for _, c2 := range st.Live {
		if c2.State != "paused" {
			t.Errorf("%s state after pause = %s, want paused", c2.Service, c2.State)
		}
	}
	if st = c.Lifecycle(ctx, "lc", "unpause"); st == nil || st.Error != "" {
		t.Fatalf("unpause = %+v", st)
	}
	for _, c2 := range st.Live {
		if c2.State != "running" {
			t.Errorf("%s state after unpause = %s, want running", c2.Service, c2.State)
		}
	}
	if st = c.Lifecycle(ctx, "lc", "unpause"); st == nil || st.Error == "" {
		t.Error("unpause on non-paused: want error (matches compose)")
	}
}

// TestLifecycleConcurrentWithReconcile hammers the per-app guard: lifecycle
// actions and reconciles interleave; with -race this pins the store-copy
// and in-flight fixes. Outcomes are not asserted beyond sanity — the point
// is the race detector.
func TestLifecycleConcurrentWithReconcile(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "lc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	var wg stdsync.WaitGroup
	actions := []string{"restart", "stop", "start", "pause", "unpause"}
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			c.Reconcile(ctx, "lc", i%2 == 0)
		}(i)
		go func(i int) {
			defer wg.Done()
			c.Lifecycle(ctx, "lc", actions[i%len(actions)])
		}(i)
	}
	wg.Wait()

	// Leave the app in a known state: resume, then let the queued syncs from
	// the dropped interleavings drain. Only the controller's own queue runs
	// now; the test calls nothing until the app is idle (slow under -race with
	// parallel packages, so the deadline is generous).
	c.SetReconcilePaused("lc", false)
	waitIdle(t, c, "the queued syncs")
	// Idle: the slot is free (a queued pass inherits it, so idle stays idle),
	// and one explicit reconcile gets it.
	if st := c.Reconcile(ctx, "lc", true); st == nil {
		t.Fatal("final reconcile did not get the slot")
	}
	// A pass the final one queued runs after it returns, into the state dir
	// the test removes: let it finish before the test does.
	waitIdle(t, c, "the final reconcile's queue")
}

// waitIdle returns once no pass runs for the app. A queued pass inherits the
// slot from the one before it, so InFlight reading false means idle.
func waitIdle(t *testing.T, c *Controller, what string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for c.InFlight("lc") {
		if time.Now().After(deadline) {
			t.Fatalf("app still busy 30s after %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tokenRuntime blocks each ListContainers call until the test sends a token
// on release, and counts the calls. A sync pass over a synced app lists the
// containers once, so each call is one pass.
type tokenRuntime struct {
	runtime.Runtime
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (r *tokenRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	r.calls.Add(1)
	r.entered <- struct{}{}
	<-r.release
	return r.Runtime.ListContainers(ctx, project)
}

// handoffController is a synced app "lc" behind a tokenRuntime.
func handoffController(t *testing.T, autoSync bool) (*Controller, *tokenRuntime) {
	t.Helper()
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: autoSync}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "lc", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rt := &tokenRuntime{Runtime: c.runtimes["mock"], entered: make(chan struct{}, 8), release: make(chan struct{})}
	c.runtimes["mock"] = rt
	return c, rt
}

func waitTokenEntered(t *testing.T, rt *tokenRuntime, what string) {
	t.Helper()
	select {
	case <-rt.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never started", what)
	}
}

// TestQueuedSyncHandoff: a sync queued behind a pass inherits the slot, so
// InFlight never reads false between the passes and no other caller (here a
// lifecycle action) gets the slot in between.
func TestQueuedSyncHandoff(t *testing.T) {
	c, rt := handoffController(t, false)
	ctx := context.Background()

	aDone := make(chan struct{})
	go func() { // pass A
		defer close(aDone)
		c.Reconcile(ctx, "lc", true)
	}()
	waitTokenEntered(t, rt, "pass A")
	if st := c.Reconcile(ctx, "lc", true); st != nil {
		t.Fatalf("sync during A = %+v, want nil (queued)", st)
	}

	// The poller only reads InFlight: a Lifecycle in a tight loop records a
	// refusal event each call and starves the history writer (pass A).
	var sawIdle atomic.Bool
	stop := make(chan struct{})
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !c.InFlight("lc") {
				sawIdle.Store(true)
			}
		}
	}()

	rt.release <- struct{}{} // A finishes; B takes over
	<-aDone
	// The slot is B's the moment A's pass returns, before B has even started.
	if !c.InFlight("lc") {
		t.Fatal("InFlight false right after A, with B queued")
	}
	// B has not reached the runtime yet: a lifecycle action now must still
	// find the slot taken.
	if st := c.Lifecycle(ctx, "lc", "restart"); st == nil || !strings.Contains(st.Error, "in progress") {
		t.Fatalf("lifecycle between A and B = %+v, want reconcile in progress", st)
	}
	waitTokenEntered(t, rt, "queued pass B")
	if !c.InFlight("lc") {
		t.Fatal("InFlight false while B runs")
	}
	if st := c.Lifecycle(ctx, "lc", "restart"); st == nil || !strings.Contains(st.Error, "in progress") {
		t.Fatalf("lifecycle during B = %+v, want reconcile in progress", st)
	}
	close(stop)
	<-polled
	if sawIdle.Load() {
		t.Fatal("InFlight read false between A and the queued B")
	}
	rt.release <- struct{}{}
	waitIdle(t, c, "B")
	if n := rt.calls.Load(); n != 2 {
		t.Fatalf("passes = %d, want 2 (A and the queued B)", n)
	}
}

// TestQueuedAutoSyncDroppedReleases: a queued autoSync pass for an app that
// no longer auto-syncs is dropped and frees the slot — but a manual sync
// queued while the slot was held for that check still runs.
func TestQueuedAutoSyncDroppedReleases(t *testing.T) {
	c, rt := handoffController(t, false) // autoSync off
	c.mu.Lock()
	c.stateLocked("lc").slot = &slot{}
	c.stateLocked("lc").pending = syncByHand // a manual sync queued during the check
	c.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.queuedPass(context.Background(), "lc", false)
	}()
	waitTokenEntered(t, rt, "the manual sync queued during the check")
	rt.release <- struct{}{}
	<-done
	waitIdle(t, c, "the manual sync")
	if n := rt.calls.Load(); n != 1 {
		t.Fatalf("passes = %d, want 1 (only the manual sync)", n)
	}

	// Nothing queued: the dropped pass just releases.
	c.mu.Lock()
	c.stateLocked("lc").slot = &slot{}
	c.mu.Unlock()
	c.queuedPass(context.Background(), "lc", false)
	if c.InFlight("lc") || rt.calls.Load() != 1 {
		t.Fatalf("dropped autoSync pass: InFlight=%v passes=%d", c.InFlight("lc"), rt.calls.Load())
	}
}

// TestQueuedSyncPausedDropped: a sync queued behind a pass does not run once
// reconciliation is paused, and the slot is released (no hand-off to itself).
func TestQueuedSyncPausedDropped(t *testing.T) {
	c, rt := handoffController(t, true)
	ctx := context.Background()

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Reconcile(ctx, "lc", true)
	}()
	waitTokenEntered(t, rt, "pass A")
	c.Reconcile(ctx, "lc", true) // queued
	c.SetReconcilePaused("lc", true)
	rt.release <- struct{}{}
	<-done
	waitIdle(t, c, "the dropped queued sync")
	if n := rt.calls.Load(); n != 1 {
		t.Fatalf("passes = %d, want 1 (queued sync dropped while paused)", n)
	}
	c.mu.Lock()
	pending := c.peekLocked("lc").pending != syncNone
	c.mu.Unlock()
	if pending {
		t.Fatal("queued sync still pending after the drop")
	}
}

func TestReconcileRecordsEvents(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "ev", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// check pass: event with pending changes
	if st := c.Reconcile(context.Background(), "ev", false); st == nil {
		t.Fatal("reconcile(check) returned nil")
	}
	evs := c.Store.Events("ev", 10)
	if len(evs) != 1 || evs[0].Action != "check" || evs[0].Result != string(model.SyncOutOfSync) {
		t.Fatalf("after check: %+v", evs)
	}
	if !strings.Contains(evs[0].Summary, "pending") {
		t.Errorf("check summary = %q, want pending count", evs[0].Summary)
	}

	// sync pass: event with no pending changes
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("reconcile(sync) = %+v", st)
	}
	evs = c.Store.Events("ev", 10)
	if len(evs) != 2 || evs[0].Action != "sync" || evs[0].Result != string(model.SyncSynced) {
		t.Fatalf("after sync: %+v", evs)
	}
	if want := "applied 1 change(s) at " + shortRev(evs[0].Revision) + ": web"; evs[0].Revision == "" || evs[0].Summary != want {
		t.Errorf("sync summary = %q (rev %q), want %q", evs[0].Summary, evs[0].Revision, want)
	}

	// unknown app: explicit error status, no events
	if st := c.Reconcile(context.Background(), "nope", true); st == nil || st.Sync != model.SyncError || st.Error != "unknown app" {
		t.Fatalf("unknown app reconcile = %+v, want error status", st)
	}
	if n := len(c.Store.Events("nope", 10)); n != 0 {
		t.Fatalf("unknown app recorded %d events", n)
	}
}

// secretSyncConfig is a one-app mem config for app ev named name, whose
// compose file is repo.
func secretSyncConfig(name, repo string) *config.Config {
	return &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: name, Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
}

// secretCompose is web with an image and a command carrying a secret argument.
func secretCompose(image, extra string) string {
	return "services:\n  web:\n    image: " + image + "\n    command: [\"sleep\", \"infinity\"" + extra + "]\n"
}

// TestReconcileRecordsAppliedChanges: a sync event carries the field changes it
// applied, redacted (the secret in the command never reaches the store, the
// history file or the wire form), and they survive a restart.
func TestReconcileRecordsAppliedChanges(t *testing.T) {
	const secret = "hunter2"
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("ev", repo)
	stateDir := t.TempDir()
	cacheDir := filepath.Join(stateDir, "git")
	c, err := New(cfg, cacheDir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	// Change the image and add a secret argument, then sync.
	commitCompose(t, repo, secretCompose("busybox:1.38", ", \"--password="+secret+"\""))
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("update sync = %+v", st)
	}

	evs := c.Store.Events("ev", 10)
	if len(evs) != 2 || evs[0].Action != "sync" {
		t.Fatalf("events = %+v", evs)
	}
	got := evs[0].Changes
	if len(got) != 2 || got[0].Service != "web" || got[0].Field != "image" ||
		got[0].Old != "busybox:1.37" || got[0].New != "busybox:1.38" || got[1].Field != "command" {
		t.Fatalf("changes = %+v, want the image and command changes of web", got)
	}
	if want := "applied 2 change(s) at " + shortRev(evs[0].Revision) + ": web"; evs[0].Summary != want || evs[0].ChangesMore != 0 {
		t.Errorf("summary %q, more %d; want %q and 0", evs[0].Summary, evs[0].ChangesMore, want)
	}
	if want := []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "created"}}}; !reflect.DeepEqual(evs[1].Changes, want) {
		t.Errorf("initial sync changes = %+v, want %+v", evs[1].Changes, want)
	}

	// The secret is masked in the store, the wire form and the history file.
	wire, err := json.Marshal(evs)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(stateDir, "events", "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), secret) || strings.Contains(string(raw), secret) {
		t.Fatalf("secret %q leaked: wire %s", secret, wire)
	}

	// The history reload restores the changes.
	c2, err := New(cfg, cacheDir)
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	if reloaded := c2.Store.Events("ev", 10); len(reloaded) != 2 || !reflect.DeepEqual(reloaded[0].Changes, got) {
		t.Fatalf("reloaded changes = %+v, want %+v", reloaded, got)
	}
}

// TestReconcileRecordsRemovedService: a sync that removes a service records
// it as removed, with no values.
func TestReconcileRecordsRemovedService(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n  old:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	c, err := New(secretSyncConfig("ev", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	commitCompose(t, repo, "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("remove sync = %+v", st)
	}
	evs := c.Store.Events("ev", 10)
	want := []model.EventChange{{Service: "old", FieldChange: model.FieldChange{Field: "removed"}}}
	if len(evs) != 2 || !reflect.DeepEqual(evs[0].Changes, want) || evs[0].Summary != "applied 1 change(s) at "+shortRev(evs[0].Revision)+": old" {
		t.Fatalf("remove event = %+v, want changes %+v", evs, want)
	}
}

// TestSyncSecretEventFixture: the event of a sync that applies a secret
// argument, as the controller records it. It is the fixture the TUI test
// renders (internal/tui/testdata/sync-secret-event.json); SEAGULL_UPDATE_GOLDENS=1
// rewrites it.
func TestSyncSecretEventFixture(t *testing.T) {
	const secret = "hunter2"
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("blog", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Reconcile(context.Background(), "blog", true)
	commitCompose(t, repo, secretCompose("busybox:1.38", ", \"--password="+secret+"\""))
	c.Reconcile(context.Background(), "blog", true)

	evs := c.Store.Events("blog", 10)
	if len(evs) != 2 || len(evs[0].Changes) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	ev := evs[0]
	ev.Time = time.Date(2026, 12, 18, 18, 41, 30, 0, time.UTC) // the TUI goldens' clock
	ev.TookMs = 1200
	// The commit differs per run (the test makes a new repo): pin it the same
	// way, and the summary's short form with it.
	const pinned = "bfb50560f038164a1eaaf049ddd3396a3ac1b953"
	ev.Summary = strings.Replace(ev.Summary, shortRev(ev.Revision), shortRev(pinned), 1)
	ev.Revision = pinned
	b, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if strings.Contains(string(b), secret) {
		t.Fatalf("fixture leaks %q:\n%s", secret, b)
	}
	path := filepath.Join("..", "tui", "testdata", "sync-secret-event.json")
	if os.Getenv("SEAGULL_UPDATE_GOLDENS") == "1" {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture (regenerate with SEAGULL_UPDATE_GOLDENS=1): %v", err)
	}
	if string(want) != string(b) {
		t.Fatalf("fixture %s is stale:\n%s", path, b)
	}
}

// gatedRuntime blocks ListContainers until release is closed, so a test can
// observe a pass while it is in flight.
type gatedRuntime struct {
	runtime.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
	return g.Runtime.ListContainers(ctx, project)
}

// TestInFlightAndSubscribe: a pass shows InFlight on the statuses handed out,
// and subscribers are notified when it starts and when it ends.
func TestInFlightAndSubscribe(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "fl", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "fl", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	gate := &gatedRuntime{Runtime: c.runtimes["mock"], entered: make(chan struct{}, 1), release: make(chan struct{})}
	c.runtimes["mock"] = gate
	changes, unsub := c.Subscribe()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Reconcile(ctx, "fl", true)
	}()
	<-gate.entered
	if !c.InFlight("fl") {
		t.Fatal("InFlight false during a pass")
	}
	if sts := c.Statuses(); len(sts) != 1 || !sts[0].InFlight {
		t.Fatalf("Statuses during a pass = %+v", sts)
	}
	select {
	case <-changes:
	default:
		t.Fatal("pass start did not notify")
	}

	close(gate.release)
	<-done
	if c.InFlight("fl") {
		t.Fatal("InFlight still true after the pass")
	}
	if sts := c.Statuses(); sts[0].InFlight {
		t.Fatal("Statuses still InFlight after the pass")
	}
	select {
	case <-changes:
	default:
		t.Fatal("pass end did not notify")
	}
}

// noLogs hides the mock's Logger capability: only the Runtime methods are
// promoted, so the controller's type assertion fails.
type noLogs struct{ runtime.Runtime }

// TestLogsThroughRuntime: an app's container log is read through its host's
// runtime under the app's project; a runtime without log support is refused.
func TestLogsThroughRuntime(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lg", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "lg", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	lines, err := c.Logs(ctx, "lg", "lg-web-1", 2)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if len(lines) != 2 {
		t.Errorf("tail 2 returned %d lines", len(lines))
	}
	if _, err := c.Logs(ctx, "lg", "lg-nope-1", 0); err == nil {
		t.Error("missing container read without error")
	}
	if _, err := c.Logs(ctx, "unknown", "lg-web-1", 0); err == nil {
		t.Error("unknown app read without error")
	}

	rt, _ := c.RuntimeFor("mock")
	c.runtimes["mock"] = noLogs{rt}
	if _, err := c.Logs(ctx, "lg", "lg-web-1", 0); err == nil || !strings.Contains(err.Error(), "does not support container logs") {
		t.Errorf("runtime without logs: err = %v", err)
	}
}

// TestComposeView: the Compose read serves the committed file and a rendered
// copy with the injected secret file's values masked; never before a load.
func TestComposeView(t *testing.T) {
	compose := "services:\n  web:\n    image: busybox:1.37\n    environment:\n      PW: ${DB_PW}\n    command: [\"sleep\", \"infinity\"]\n"
	repo := gitRepo(t, "app", compose)
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("DB_PW=s3cr3t-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "cv", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", SecretEnv: secret}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := c.Compose(ctx, "cv"); err == nil {
		t.Error("compose served before any load")
	}
	if _, err := c.Compose(ctx, "nope"); err == nil {
		t.Error("unknown app served")
	}
	c.Reconcile(ctx, "cv", false)
	v, err := c.Compose(ctx, "cv")
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if v.Raw != compose || v.Path != "docker-compose.yml" || v.Err != "" {
		t.Errorf("view = %+v", v)
	}
	if strings.Contains(v.Rendered, "s3cr3t") || !strings.Contains(v.Rendered, "PW: '***'") {
		t.Errorf("rendered = %q", v.Rendered)
	}
	// Not synced: web has no container, a Create item marks its key line alone.
	if want := []model.ComposeMark{{Line: 2, Service: "web"}}; !reflect.DeepEqual(v.Marks, want) {
		t.Errorf("marks = %+v, want %+v", v.Marks, want)
	}
}

// gitRepoFiles creates a one-commit repo with the given files and returns
// its file:// URL.
func gitRepoFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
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

// TestComposeReadsGitObject: the view comes from the git object of the
// loaded revision, not the worktree: a committed .env interpolates (masked)
// when no secretEnv is set, and worktree edits never show.
func TestComposeReadsGitObject(t *testing.T) {
	compose := "services:\n  web:\n    image: busybox:${TAG}\n    environment:\n      PW: ${DB_PW}\n"
	repo := gitRepoFiles(t, map[string]string{"docker-compose.yml": compose, ".env": "TAG=1.37\nDB_PW=committed-pw\n"})
	cache := t.TempDir()
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "gv", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, cache)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "gv", false)
	// Scribble over the worktree, as a mid-reset checkout could look.
	matches, _ := filepath.Glob(filepath.Join(cache, "*", "docker-compose.yml"))
	if len(matches) != 1 {
		t.Fatalf("checkout not found: %v", matches)
	}
	if err := os.WriteFile(matches[0], []byte("garbage: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(filepath.Dir(matches[0]), ".env"))
	v, err := c.Compose(ctx, "gv")
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if v.Raw != compose || v.Err != "" {
		t.Errorf("view = %+v", v)
	}
	if !strings.Contains(v.Rendered, "busybox:***") || strings.Contains(v.Rendered, "committed-pw") {
		t.Errorf("rendered = %q", v.Rendered)
	}
}

// TestComposeStableDuringReconcile: reconciles (git reset + secret .env
// re-inject) running in a loop never change the view of a fixed revision.
func TestComposeStableDuringReconcile(t *testing.T) {
	compose := "services:\n  web:\n    image: busybox:1.37\n    environment:\n      PW: ${DB_PW:?need it}\n    command: [\"sleep\", \"infinity\"]\n"
	repo := gitRepo(t, "app", compose)
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("DB_PW=s3cr3t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "st", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", SecretEnv: secret}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "st", true)
	want, err := c.Compose(ctx, "st")
	if err != nil || want.Err != "" {
		t.Fatalf("Compose: %v %+v", err, want)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 15; i++ {
			c.Reconcile(ctx, "st", i%2 == 0)
		}
	}()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		got, err := c.Compose(ctx, "st")
		if err != nil || got.Raw != want.Raw || got.Rendered != want.Rendered || got.Err != "" {
			t.Fatalf("view changed mid-reconcile: %v %+v", err, got)
		}
	}
}

// TestImageThroughRuntime: the controller inspects the image of a container
// of the app's project, redacted; other containers and runtimes without image
// inspection are refused.
func TestImageThroughRuntime(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "im", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "im", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rt, _ := c.RuntimeFor("mock")
	rt.(*mem.Runtime).Images = map[string]model.ImageInfo{"busybox:1.37": {
		ID:     "sha256:abc",
		Cmd:    []string{"run", "--password", "cmd-SECRET"},
		Labels: map[string]string{"auth_token": "label-SECRET", "src": "https://u:url-SECRET@h/x"},
	}}

	info, err := c.Image(ctx, "im", "im-web-1")
	if err != nil {
		t.Fatalf("Image: %v", err)
	}
	if info.ID != "sha256:abc" || strings.Contains(fmt.Sprint(info), "SECRET") {
		t.Errorf("info = %+v, want it redacted", info)
	}
	if _, err := c.Image(ctx, "im", "other-web-1"); err == nil {
		t.Error("a container outside the project was inspected")
	}
	if _, err := c.Image(ctx, "unknown", "im-web-1"); err == nil {
		t.Error("unknown app read without error")
	}
	c.runtimes["mock"] = noLogs{rt}
	if _, err := c.Image(ctx, "im", "im-web-1"); !errors.Is(err, model.ErrImageUnsupported) {
		t.Errorf("runtime without image inspection: err = %v", err)
	}
}

// TestContainerCommand: the image read brings the container's own argv, entrypoint and
// command as last observed, with its secrets masked: a flag that ends the entrypoint
// masks the command's first item. No env value comes with it, and the snapshot has no argv.
func TestContainerCommand(t *testing.T) {
	repo := gitRepo(t, "app", `services:
  web:
    image: busybox:1.37
    environment: {MODE: env-SECRET}
    entrypoint: ["/bin/run", "--password"]
    command: ["flag-SECRET", "API_TOKEN=name-SECRET", "--db", "postgres://u:url-SECRET@db/x", "--port", "80"]
  plain:
    image: busybox:1.37
`)
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "im", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", AutoSync: true}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "im", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	info, err := c.Image(ctx, "im", "im-web-1")
	if err != nil {
		t.Fatalf("Image: %v", err)
	}
	want := []string{"/bin/run", "--password", "***", "API_TOKEN=***", "--db", "postgres://***", "--port", "80"}
	if !slices.Equal(info.Command, want) || strings.Contains(fmt.Sprint(info), "SECRET") {
		t.Errorf("command %q, want %q", info.Command, want)
	}
	if info, err := c.Image(ctx, "im", "im-plain-1"); err != nil || info.Command != nil {
		t.Errorf("a container with no argv: %q, %v", info.Command, err)
	}
	for _, lc := range c.Statuses()[0].Live {
		if lc.Command != nil || lc.Entrypoint != nil {
			t.Errorf("the snapshot has an argv: %+v", lc)
		}
	}
}

// TestStateDirBindWarning: a bind inside the app's own checkout is supported
// and never reported; a bind under the state dir outside the checkout is
// reported in the status and the event. Neither makes the app drift.
func TestStateDirBindWarning(t *testing.T) {
	stateDir := t.TempDir()
	own := gitRepo(t, "own", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n    volumes:\n      - ./data:/data\n")
	state := gitRepo(t, "state", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n    volumes:\n      - "+filepath.Join(stateDir, "data")+":/data\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps: []config.App{
			{Name: "own", Repo: own, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
			{Name: "state", Repo: state, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
		},
	}
	c, err := New(cfg, filepath.Join(stateDir, "repos"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	st := c.Reconcile(context.Background(), "own", true)
	if st == nil || len(st.Warnings) != 0 || st.Sync != model.SyncSynced {
		t.Errorf("own = %+v, want no warnings and Synced", st)
	}

	st = c.Reconcile(context.Background(), "state", true)
	if st == nil || len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "bind mount under the seagull state dir") {
		t.Fatalf("state warnings = %+v, want one state-dir bind warning", st)
	}
	if st.Sync != model.SyncSynced {
		t.Errorf("state sync = %s, want Synced: a warning is not drift", st.Sync)
	}
	evs := c.Store.Events("state", 10)
	if len(evs) != 1 || !strings.Contains(evs[0].Summary, "bind mount under the seagull state dir") {
		t.Errorf("state events = %+v, want the warning in the summary", evs)
	}
}

// TestCapChanges: an event keeps at most maxEventChanges changes and counts the rest.
func TestCapChanges(t *testing.T) {
	applied := make([]model.EventChange, maxEventChanges+3)
	kept, more := capChanges(applied)
	if len(kept) != maxEventChanges || more != 3 {
		t.Fatalf("capChanges: kept %d, more %d; want %d and 3", len(kept), more, maxEventChanges)
	}
	if kept, more := capChanges(applied[:2]); len(kept) != 2 || more != 0 {
		t.Fatalf("under the cap: kept %d, more %d; want 2 and 0", len(kept), more)
	}
}

// waitUntil polls ok until it holds, failing the test after 10 seconds.
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestPollRecordsOnlyChanges: a periodic poll records an event (and logs it)
// only when it applies something, or finds something new; a manual pass
// always records.
func TestPollRecordsOnlyChanges(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	var buf bytes.Buffer
	c, err := New(secretSyncConfig("pl", repo), filepath.Join(t.TempDir(), "git"),
		WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	count := func() int { return len(c.Store.Events("pl", 50)) }
	check := func(want int) {
		t.Helper()
		if n := count(); n != want {
			t.Fatalf("%d events, want %d", n, want)
		}
		if n := strings.Count(buf.String(), "msg=event"); n != want {
			t.Fatalf("%d event log lines, want %d", n, want)
		}
	}

	// The first status after start is recorded.
	if st := c.Reconcile(ctx, "pl", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	check(1)

	// Nothing found, check or autoSync poll: no event, no log line.
	for _, doSync := range []bool{false, true} {
		if st := c.reconcile(ctx, "pl", doSync, true); st == nil || st.Sync != model.SyncSynced {
			t.Fatalf("poll(sync=%v) = %+v", doSync, st)
		}
	}
	check(1)

	// A pending change found by a check poll is recorded once; the identical
	// repeats that follow record nothing.
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	c.reconcile(ctx, "pl", false, true)
	c.reconcile(ctx, "pl", false, true)
	evs := c.Store.Events("pl", 50)
	if len(evs) != 2 || evs[0].Action != "check" || evs[0].Result != string(model.SyncOutOfSync) {
		t.Fatalf("pending polls: %+v", evs)
	}
	check(2)

	// An applied change found by an autoSync poll is recorded as a sync.
	c.reconcile(ctx, "pl", true, true)
	evs = c.Store.Events("pl", 50)
	if len(evs) != 3 || evs[0].Action != "sync" || evs[0].Summary != "applied 1 change(s) at "+shortRev(evs[0].Revision)+": web" {
		t.Fatalf("applying poll: %+v", evs)
	}
	check(3)

	// Quiet again once nothing is left.
	c.reconcile(ctx, "pl", true, true)
	c.reconcile(ctx, "pl", false, true)
	check(3)

	// Manual passes record even when they find nothing.
	c.Reconcile(ctx, "pl", false)
	c.Reconcile(ctx, "pl", true)
	check(5)
}

// TestPollRecordsChangedPending: a pending diff recorded once is not recorded
// again while it stays the same; a changed value or a new item records again.
func TestPollRecordsChangedPending(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("cp", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	count := func() int { return len(c.Store.Events("cp", 50)) }
	if st := c.Reconcile(ctx, "cp", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	c.reconcile(ctx, "cp", false, true)
	c.reconcile(ctx, "cp", false, true)
	if n := count(); n != 2 {
		t.Fatalf("repeated pending: %d events, want 2", n)
	}

	commitCompose(t, repo, secretCompose("busybox:1.39", ""))
	c.reconcile(ctx, "cp", false, true)
	c.reconcile(ctx, "cp", false, true)
	if n := count(); n != 3 {
		t.Fatalf("changed value: %d events, want 3", n)
	}

	commitCompose(t, repo, "services:\n  web:\n    image: busybox:1.39\n    command: [\"sleep\", \"infinity\"]\n  cache:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	c.reconcile(ctx, "cp", false, true)
	c.reconcile(ctx, "cp", false, true)
	if n := count(); n != 4 {
		t.Fatalf("new item: %d events, want 4", n)
	}
}

// errRuntime fails ListContainers with err while it is set.
type errRuntime struct {
	runtime.Runtime
	err error
}

func (e *errRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if e.err != nil {
		return nil, e.err
	}
	return e.Runtime.ListContainers(ctx, project)
}

// TestPollRecordsErrors: a failing poll records once per distinct error. An
// identical repeat records nothing, a different error text records again, and
// recovery records once.
func TestPollRecordsErrors(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("pe", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	count := func() int { return len(c.Store.Events("pe", 50)) }
	if st := c.Reconcile(ctx, "pe", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	er := &errRuntime{Runtime: c.runtimes["mock"], err: errors.New("daemon one")}
	c.runtimes["mock"] = er

	c.reconcile(ctx, "pe", false, true)
	c.reconcile(ctx, "pe", false, true)
	if n := count(); n != 2 {
		t.Fatalf("identical error: %d events, want 2", n)
	}

	er.err = errors.New("daemon two")
	if st := c.reconcile(ctx, "pe", false, true); st == nil || st.Sync != model.SyncError {
		t.Fatalf("changed error poll = %+v", st)
	}
	if n := count(); n != 3 {
		t.Fatalf("changed error text: %d events, want 3", n)
	}

	er.err = nil
	if st := c.reconcile(ctx, "pe", false, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("recovered poll = %+v", st)
	}
	c.reconcile(ctx, "pe", true, true)
	if n := count(); n != 4 {
		t.Fatalf("recovery: %d events, want 4", n)
	}
}

// The causes an up can end with.
const (
	portTaken = "Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint shop-web-1 (3687d39c502b99f7d989592fd960149db7d65728e4ccd5d2a22f79753967e538): Bind for 0.0.0.0:8080 failed: port is already allocated"
	noNetwork = "Error response from daemon: network edge not found"
)

// upOutput is the error of a compose up that builds web, starts two services at
// the same time and then fails with cause.
func upOutput(first, second, built, cause string) string {
	return "compose up: exit status 1:\n" +
		" Container shop-" + first + "-1  Creating\n Container shop-" + second + "-1  Creating\n" +
		"#9 [web 2/4] RUN make\n#9 " + built + " cc -o shop main.c\n#9 DONE 2.3s\n" +
		" Container shop-" + first + "-1  Started\n Container shop-" + second + "-1  Started\n" +
		" Container shop-web-1  Starting\n" + cause
}

// TestErrorKey: error texts that differ only in per-attempt data are the same
// failure; a different cause is not.
func TestErrorKey(t *testing.T) {
	const idA = "3687d39c502b99f7d989592fd960149db7d65728e4ccd5d2a22f79753967e538"
	const idB = "9ac1e0f47b2d3c58e6a0b1d2c3e4f5061728394a5b6c7d8e9f0a1b2c3d4e5f60"
	for _, tc := range []struct {
		name, a, b string
		same       bool
	}{
		{"endpoint id",
			"driver failed programming external connectivity on endpoint web-1 (" + idA + "): bind: address already in use",
			"driver failed programming external connectivity on endpoint web-1 (" + idB + "): bind: address already in use", true},
		{"IPv4 with port",
			"dial tcp 10.0.0.5:443: i/o timeout", "dial tcp 10.0.0.9:443: i/o timeout", true},
		{"IPv6 with port",
			"dial tcp [2001:db8::5]:443: i/o timeout", "dial tcp [2001:db8::7]:443: i/o timeout", true},
		{"durations and timestamps",
			"2026-12-19T10:00:00Z pull took 1m2.5s", "2026-12-19T10:05:00Z pull took 3s", true},
		{"curl ms",
			"Failed to connect to git.example.com port 443 after 1234 ms: Couldn't connect to server",
			"Failed to connect to git.example.com port 443 after 130021 ms: Couldn't connect to server", true},
		{"curl milliseconds",
			"Connection timed out after 10001 milliseconds", "Connection timed out after 9998 milliseconds", true},
		{"seconds with a space",
			"fetch gave up in 3.2 s", "fetch gave up in 4 seconds", true},
		{"different cause",
			"listen tcp4 0.0.0.0:32784: bind: address already in use",
			"listen tcp4 0.0.0.0:32784: bind: permission denied", false},
		{"different image",
			"no such image: busybox:9", "no such image: busybox:8", false},
		{"progress in another order", upOutput("db", "cache", "0.412", portTaken), upOutput("cache", "db", "0.419", portTaken), true},
		{"same progress, another cause", upOutput("db", "cache", "0.412", portTaken), upOutput("db", "cache", "0.412", noNetwork), false},
		{"another command, same cause", "compose up: exit status 1:\nx\n" + portTaken, "compose pull: exit status 1:\nx\n" + portTaken, false},
		{"git, another line between", "fetch: exit status 128:\nWarning: host added\nHost key verification failed.\nand the repository exists.",
			"fetch: exit status 128:\nWarning: host added\nPermission denied (publickey).\nand the repository exists.", false},
		{"another next try", upOutput("db", "cache", "0.412", portTaken) + "; next try at 15:04:05 UTC",
			upOutput("cache", "db", "0.419", portTaken) + "; next try at 15:06:05 UTC", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorKey(tc.a) == errorKey(tc.b); got != tc.same {
				t.Fatalf("keys %q and %q: same = %v, want %v", errorKey(tc.a), errorKey(tc.b), got, tc.same)
			}
		})
	}
}

// TestPollRecordsErrorKeys: a persistent failure whose text changes only in
// per-attempt data records once; a different cause records again, and the
// event keeps the raw text.
func TestPollRecordsErrorKeys(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("ek", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	count := func() int { return len(c.Store.Events("ek", 50)) }
	if st := c.Reconcile(ctx, "ek", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	er := &errRuntime{Runtime: c.runtimes["mock"]}
	c.runtimes["mock"] = er
	poll := func(raw string) {
		t.Helper()
		er.err = errors.New(raw)
		if st := c.reconcile(ctx, "ek", false, true); st == nil || st.Sync != model.SyncError {
			t.Fatalf("poll = %+v, want error status", st)
		}
	}

	const first = "failed programming external connectivity on endpoint web-1 (3687d39c502b99f7d989592fd960149db7d65728e4ccd5d2a22f79753967e538): bind: address already in use"
	const second = "failed programming external connectivity on endpoint web-1 (9ac1e0f47b2d3c58e6a0b1d2c3e4f5061728394a5b6c7d8e9f0a1b2c3d4e5f60): bind: address already in use"
	poll(first)
	if n := count(); n != 2 {
		t.Fatalf("first failure: %d events, want 2", n)
	}
	poll(second)
	if n := count(); n != 2 {
		t.Fatalf("endpoint id changed: %d events, want 2", n)
	}
	if sum := c.Store.Events("ek", 50)[0].Summary; !strings.Contains(sum, "3687d39c502b99f7") {
		t.Fatalf("event summary %q does not keep the raw text", sum)
	}

	poll("dial tcp 10.0.0.5:443: i/o timeout")
	poll("dial tcp 10.0.0.9:443: i/o timeout")
	if n := count(); n != 3 {
		t.Fatalf("registry ip changed: %d events, want 3", n)
	}

	poll("no such image: busybox:9")
	if n := count(); n != 4 {
		t.Fatalf("different cause: %d events, want 4", n)
	}

	poll(upOutput("db", "cache", "0.412", portTaken))
	poll(upOutput("cache", "db", "0.419", portTaken))
	if n := count(); n != 5 {
		t.Fatalf("progress in another order: %d events, want 5", n)
	}
}

// TestPassChanged pins the poll rule on statuses alone: a pass records when
// something it found is new, and not when it repeats the previous pass.
func TestPassChanged(t *testing.T) {
	pending := func(reason string) *model.Diff {
		return &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffUpdate, Reason: reason}}}
	}
	base := func() *model.AppStatus {
		return &model.AppStatus{Sync: model.SyncSynced, Health: model.HealthHealthy, Warnings: []string{"a bind", "b bind"}}
	}
	for _, tc := range []struct {
		name       string
		seen       bool
		prev, stat func(st *model.AppStatus)
		want       bool
	}{
		{"identical repeat", true, nil, nil, false},
		{"first status after start", false, nil, nil, true},
		{"warnings reordered", true, nil, func(st *model.AppStatus) { st.Warnings = []string{"b bind", "a bind"} }, false},
		{"warning added", true, nil, func(st *model.AppStatus) { st.Warnings = append(st.Warnings, "c bind") }, true},
		{"warning replaced", true, nil, func(st *model.AppStatus) { st.Warnings = []string{"a bind", "c bind"} }, true},
		{"pending repeated", true, func(st *model.AppStatus) { st.Diff = pending("x") }, func(st *model.AppStatus) { st.Diff = pending("x") }, false},
		{"pending changed", true, func(st *model.AppStatus) { st.Diff = pending("x") }, func(st *model.AppStatus) { st.Diff = pending("y") }, true},
		{"pending appears", true, nil, func(st *model.AppStatus) { st.Diff = pending("x") }, true},
		{"applied change", true, nil, func(st *model.AppStatus) { st.Applied = []model.EventChange{{Service: "web"}} }, true},
		{"sync changed", true, nil, func(st *model.AppStatus) { st.Sync = model.SyncOutOfSync }, true},
		{"health changed", true, nil, func(st *model.AppStatus) { st.Health = model.HealthDegraded }, true},
		{"same error", true,
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "x" },
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "x" }, false},
		{"error text changed", true,
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "x" },
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "y" }, true},
		{"error recovered", true,
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "x" },
			func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev, stat := base(), base()
			if tc.prev != nil {
				tc.prev(prev)
			}
			if tc.stat != nil {
				tc.stat(stat)
			}
			var seenPrev *model.AppStatus
			if tc.seen {
				seenPrev = prev
			}
			if got := passChanged(seenPrev, tc.seen, stat); got != tc.want {
				t.Fatalf("passChanged = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestPollRecordsFailuresAndTransitions: a failing poll records its error
// once, the recovery (a status change) once, and the quiet polls after it
// record nothing.
func TestPollRecordsFailuresAndTransitions(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("pf", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "pf", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	d := &downRuntime{Runtime: c.runtimes["mock"], down: true}
	c.runtimes["mock"] = d
	for i := 0; i < 2; i++ {
		if st := c.reconcile(ctx, "pf", false, true); st == nil || st.Sync != model.SyncError {
			t.Fatalf("failing poll = %+v, want error status", st)
		}
	}
	if n := len(c.Store.Events("pf", 50)); n != 2 {
		t.Fatalf("%d events after two identical failing polls, want 2", n)
	}

	d.down = false
	if st := c.reconcile(ctx, "pf", false, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("recovered poll = %+v", st)
	}
	if n := len(c.Store.Events("pf", 50)); n != 3 {
		t.Fatalf("%d events after recovery, want 3", n)
	}
	c.reconcile(ctx, "pf", false, true)
	c.reconcile(ctx, "pf", true, true)
	if n := len(c.Store.Events("pf", 50)); n != 3 {
		t.Fatalf("%d events after quiet polls, want 3", n)
	}
}

// TestPollFirstStatusAfterStartRecorded: a restarted controller has no
// status for its apps yet, so the first poll records even a no-op. An
// identical second poll records nothing.
func TestPollFirstStatusAfterStartRecorded(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("pr", repo)
	cache := filepath.Join(t.TempDir(), "git")
	ctx := context.Background()
	c1, err := New(cfg, cache)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c1.Reconcile(ctx, "pr", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c2, err := New(cfg, cache)
	if err != nil {
		t.Fatalf("reload New: %v", err)
	}
	c2.runtimes["mock"] = c1.runtimes["mock"] // the same cluster, a new process
	if st := c2.reconcile(ctx, "pr", false, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first poll = %+v", st)
	}
	evs := c2.Store.Events("pr", 50)
	if len(evs) != 2 || evs[0].Action != "check" {
		t.Fatalf("events after first poll = %+v, want the reloaded sync and the new check", evs)
	}

	// An identical second poll records nothing: the first record came from
	// the first status, not from every poll.
	if st := c2.reconcile(ctx, "pr", false, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("second poll = %+v", st)
	}
	if n := len(c2.Store.Events("pr", 50)); n != 2 {
		t.Fatalf("%d events after an identical second poll, want 2", n)
	}
}

// TestQueuedPassKeepsKind: a request queued behind a running pass runs as the
// kind that queued it. A queued manual sync is recorded even when it finds
// nothing; a queued poll is not.
func TestQueuedPassKeepsKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		poll bool
		want int
	}{
		{"manual", false, 2},
		{"poll", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
			cfg := secretSyncConfig("q", repo)
			cfg.Apps[0].AutoSync = true // a queued poll sync runs only for an autoSync app
			c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			if st := c.Reconcile(ctx, "q", true); st == nil || st.Sync != model.SyncSynced {
				t.Fatalf("initial sync = %+v", st)
			}
			gate := &gatedRuntime{Runtime: c.runtimes["mock"], entered: make(chan struct{}, 1), release: make(chan struct{})}
			c.runtimes["mock"] = gate

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.reconcile(ctx, "q", true, true) // a poll in flight
			}()
			<-gate.entered
			if st := c.reconcile(ctx, "q", true, tc.poll); st != nil {
				t.Fatalf("request behind a pass = %+v, want queued (nil)", st)
			}
			close(gate.release)
			<-done

			select {
			case <-gate.entered: // the queued pass has started
			case <-time.After(10 * time.Second):
				t.Fatal("queued pass did not run")
			}
			waitUntil(t, "the queued pass to end", func() bool { return !c.InFlight("q") })
			if n := len(c.Store.Events("q", 50)); n != tc.want {
				t.Fatalf("%d events, want %d", n, tc.want)
			}
		})
	}
}

// TestStartPollRecordsOnlyChanges: the poll loop follows the same rule:
// quiet polls write nothing, and a change the autoSync poll applies is
// recorded.
func TestStartPollRecordsOnlyChanges(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("sp", repo)
	cfg.Apps[0].AutoSync = true
	cfg.Apps[0].Interval = config.Duration(time.Millisecond)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if st := c.Reconcile(ctx, "sp", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	lastSync := func() time.Time {
		st, _ := c.Store.Get("sp")
		return st.LastSync
	}
	go c.Start(ctx)

	// Start ticks once a second. Three polls ran (each sets LastSync), and
	// the third has finished its pass before the count is read.
	base := lastSync()
	for i := 0; i < 3; i++ {
		waitUntil(t, "a poll", func() bool { return lastSync().After(base) })
		base = lastSync()
	}
	if n := len(c.Store.Events("sp", 50)); n != 1 {
		t.Fatalf("quiet polls recorded %d events, want 1", n)
	}

	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	waitUntil(t, "the autoSync poll to apply the change", func() bool {
		evs := c.Store.Events("sp", 50)
		return len(evs) == 2 && evs[0].Action == "sync" && evs[0].Revision != "" &&
			evs[0].Summary == "applied 1 change(s) at "+shortRev(evs[0].Revision)+": web"
	})
}

// TestEventLogGull: an event's log line carries gull=MINE! for a sync that
// applied changes and ended Synced, gull=SQUAWK! for an error or a degraded
// app, and no field otherwise. Serious mode drops the field. Text and JSON.
func TestEventLogGull(t *testing.T) {
	synced := string(model.SyncSynced)
	healed := model.Event{App: "ev", Action: "sync", Result: synced, Summary: "applied 1 change(s)",
		Changes: []model.EventChange{{Service: "web"}}}
	failed := model.Event{App: "ev", Action: "sync", Result: string(model.SyncError), Summary: "boom"}
	cases := []struct {
		name    string
		ev      model.Event
		health  model.Health
		serious bool
		want    string
	}{
		{"applied sync is MINE", healed, "", false, "MINE!"},
		{"capped changes are MINE", model.Event{App: "ev", Action: "sync", Result: synced, ChangesMore: 2}, "", false, "MINE!"},
		{"sync without changes is plain", model.Event{App: "ev", Action: "sync", Result: synced, Summary: "no changes"}, "", false, ""},
		{"check is plain", model.Event{App: "ev", Action: "check", Result: string(model.SyncOutOfSync)}, "", false, ""},
		{"error is SQUAWK", failed, "", false, "SQUAWK!"},
		{"degraded is SQUAWK", model.Event{App: "ev", Action: "check", Result: string(model.SyncOutOfSync)}, model.HealthDegraded, false, "SQUAWK!"},
		{"serious drops MINE", healed, "", true, ""},
		{"serious drops SQUAWK", failed, "", true, ""},
	}
	for _, c := range cases {
		for _, format := range []string{"text", "json"} {
			t.Run(c.name+"/"+format, func(t *testing.T) {
				var buf bytes.Buffer
				h := slog.Handler(slog.NewTextHandler(&buf, nil))
				if format == "json" {
					h = slog.NewJSONHandler(&buf, nil)
				}
				ctrl, err := New(secretSyncConfig("ev", ""), t.TempDir(), WithLogger(slog.New(h)), WithSerious(c.serious))
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				ctrl.appendEventHealth(c.ev, c.health)
				line := buf.String()
				got := ""
				if format == "json" {
					var rec map[string]any
					if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
						t.Fatalf("log line %q: %v", line, err)
					}
					got, _ = rec["gull"].(string)
				} else if i := strings.Index(line, " gull="); i >= 0 {
					got = strings.Fields(line[i+1:])[0][len("gull="):]
				}
				if got != c.want {
					t.Fatalf("gull = %q, want %q in %s", got, c.want, line)
				}
			})
		}
	}
}

// TestReconcileLogsGull: a deploy logs gull=MINE!, a failed poll gull=SQUAWK!,
// and serious mode logs neither.
func TestReconcileLogsGull(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	for _, serious := range []bool{false, true} {
		var buf bytes.Buffer
		c, err := New(secretSyncConfig("lg", repo), filepath.Join(t.TempDir(), "git"),
			WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), WithSerious(serious))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx := context.Background()
		if st := c.Reconcile(ctx, "lg", true); st == nil || st.Sync != model.SyncSynced {
			t.Fatalf("deploy = %+v", st)
		}
		c.runtimes["mock"] = &errRuntime{Runtime: c.runtimes["mock"], err: errors.New("daemon down")}
		c.reconcile(ctx, "lg", false, true)

		log := buf.String()
		if serious {
			if strings.Contains(log, "gull=") {
				t.Fatalf("serious log has a gull field:\n%s", log)
			}
			continue
		}
		if !strings.Contains(log, "gull=MINE!") || !strings.Contains(log, "gull=SQUAWK!") {
			t.Fatalf("log lacks the gull fields:\n%s", log)
		}
	}
}

// TestEventLogRevAndServices: the log line of a sync carries the revision it
// read (rev, seven characters) and the unique services it applied (sorted);
// an event without either, or a check, carries neither field.
func TestEventLogRevAndServices(t *testing.T) {
	changes := []model.EventChange{{Service: "web"}, {Service: "api"}, {Service: "web"}}
	cases := []struct {
		name     string
		ev       model.Event
		wantRev  string
		wantSvcs string
	}{
		{"sync with revision and services", model.Event{App: "ev", Action: "sync", Result: string(model.SyncSynced),
			Revision: "13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90", Changes: changes}, "13b390d", "api,web"},
		{"sync without revision", model.Event{App: "ev", Action: "sync", Result: string(model.SyncSynced), Changes: changes}, "", "api,web"},
		{"check with revision", model.Event{App: "ev", Action: "check", Result: string(model.SyncOutOfSync),
			Revision: "13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90"}, "13b390d", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var buf bytes.Buffer
			ctrl, err := New(secretSyncConfig("ev", ""), t.TempDir(), WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctrl.appendEventHealth(c.ev, "")
			var rec map[string]any
			if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
				t.Fatalf("log line %q: %v", buf.String(), err)
			}
			if got, _ := rec["rev"].(string); got != c.wantRev {
				t.Errorf("rev = %q, want %q", got, c.wantRev)
			}
			if got, _ := rec["services"].(string); got != c.wantSvcs {
				t.Errorf("services = %q, want %q", got, c.wantSvcs)
			}
		})
	}
}

// A pass that fails after a good sync must not name the good revision: the
// checkout is at the broken commit, which the failed load never stored.
func TestFailedPassEventHasNoRevision(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "ev", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "ev", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync = %+v", st)
	}
	if evs := c.Store.Events("ev", 1); len(evs) != 1 || evs[0].Revision == "" {
		t.Fatalf("good sync event = %+v, want a revision", evs)
	}
	dir := strings.TrimPrefix(repo, "file://")
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services: [broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "broken")
	st := c.Reconcile(context.Background(), "ev", true)
	if st == nil || st.Error == "" {
		t.Fatalf("broken sync = %+v, want an error", st)
	}
	evs := c.Store.Events("ev", 1)
	if len(evs) != 1 || evs[0].Revision != "" || strings.Contains(evs[0].Summary, " at ") {
		t.Fatalf("failed sync event = %+v, want no revision", evs)
	}
}

func TestStatusRevisionFollowsLastPass(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "rv", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	st := c.Reconcile(context.Background(), "rv", true)
	evs := c.Store.Events("rv", 1)
	if st == nil || st.Sync != model.SyncSynced || st.Revision == "" || len(evs) != 1 || st.Revision != evs[0].Revision {
		t.Fatalf("good sync status = %+v, event = %+v, want the event's revision", st, evs)
	}
	if got := c.Statuses(); len(got) != 1 || got[0].Revision != st.Revision {
		t.Fatalf("snapshot revision = %+v, want %q", got, st.Revision)
	}
	dir := strings.TrimPrefix(repo, "file://")
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services: [broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "broken")
	good := st.Revision
	st = c.Reconcile(context.Background(), "rv", true)
	// The containers still run the last good revision: the status keeps it
	// (the failed pass's event names none, TestFailedPassEventHasNoRevision).
	if st == nil || st.Error == "" || st.Revision != good {
		t.Fatalf("broken sync status = %+v, want an error and the last good revision %q", st, good)
	}
	if got := c.Statuses(); len(got) != 1 || got[0].Revision != good {
		t.Fatalf("snapshot after broken sync = %+v, want %q", got, good)
	}
	if st.LastSync.IsZero() {
		t.Fatalf("broken sync LastSync is zero: app ls would say never")
	}
}

// An app whose first pass fails has no good revision to show.
func TestFirstFailedPassHasNoRevision(t *testing.T) {
	repo := gitRepo(t, "app", "services: [broken\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "ff", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "ff", true); st == nil || st.Error == "" || st.Revision != "" {
		t.Fatalf("first broken sync = %+v, want an error and no revision", st)
	}
}

// revCompose is a one-service compose file whose image names the revision.
func revCompose(image string) string {
	return "services:\n  web:\n    image: " + image + "\n    command: [\"sleep\", \"infinity\"]\n"
}

// A failed pass names the revision the containers run: the last one a pass
// ended Synced on. A check that found the new revision OutOfSync deployed
// nothing, so a failed sync after it still names the old one.
func TestFailedSyncKeepsDeployedRevision(t *testing.T) {
	repo := gitRepo(t, "app", revCompose("busybox:1.37"))
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "dr", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	first := c.Reconcile(ctx, "dr", true)
	if first == nil || first.Sync != model.SyncSynced || first.Revision == "" {
		t.Fatalf("sync A = %+v", first)
	}
	a := first.Revision
	commitCompose(t, repo, revCompose("busybox:1.38"))
	check := c.Reconcile(ctx, "dr", false)
	if check == nil || check.Sync != model.SyncOutOfSync || check.Revision == "" || check.Revision == a {
		t.Fatalf("check B = %+v, want OutOfSync at the new revision", check)
	}
	commitCompose(t, repo, "services: [broken\n")
	for i := 0; i < 2; i++ {
		st := c.Reconcile(ctx, "dr", true)
		if st == nil || st.Error == "" || st.Revision != a {
			t.Fatalf("broken sync %d = %+v, want an error still running %q", i, st, a)
		}
		if got := c.Statuses(); len(got) != 1 || got[0].Revision != a {
			t.Fatalf("snapshot after broken sync %d = %+v, want %q", i, got, a)
		}
	}
	commitCompose(t, repo, revCompose("busybox:1.36"))
	st := c.Reconcile(ctx, "dr", true)
	if st == nil || st.Error != "" || st.Sync != model.SyncSynced || st.Revision == "" || st.Revision == a || st.Revision == check.Revision {
		t.Fatalf("good sync after errors = %+v, want Synced at a new revision", st)
	}
}

// A check that finds nothing to do (a commit that changes no service) is a
// pass that ended Synced: the revision it read is what the containers run.
func TestFailedSyncAfterNoopCheckNamesItsRevision(t *testing.T) {
	repo := gitRepo(t, "app", revCompose("busybox:1.37"))
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "nc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "nc", true); st == nil || st.Revision == "" {
		t.Fatalf("sync A = %+v", st)
	}
	commitCompose(t, repo, "# note\n"+revCompose("busybox:1.37"))
	check := c.Reconcile(ctx, "nc", false)
	if check == nil || check.Sync != model.SyncSynced || check.Revision == "" {
		t.Fatalf("check B = %+v, want Synced", check)
	}
	commitCompose(t, repo, "services: [broken\n")
	if st := c.Reconcile(ctx, "nc", true); st == nil || st.Error == "" || st.Revision != check.Revision {
		t.Fatalf("broken sync = %+v, want an error still running %q", st, check.Revision)
	}
}

// A lifecycle action between a check that found the new revision OutOfSync
// and a failed sync does not change what the containers run.
func TestFailedSyncAfterLifecycleKeepsDeployedRevision(t *testing.T) {
	repo := gitRepo(t, "app", revCompose("busybox:1.37"))
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "lc", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	first := c.Reconcile(ctx, "lc", true)
	if first == nil || first.Revision == "" {
		t.Fatalf("sync A = %+v", first)
	}
	a := first.Revision
	commitCompose(t, repo, revCompose("busybox:1.38"))
	if check := c.Reconcile(ctx, "lc", false); check == nil || check.Sync != model.SyncOutOfSync {
		t.Fatalf("check B = %+v, want OutOfSync", check)
	}
	if got := c.Lifecycle(ctx, "lc", "restart"); got == nil || got.Error != "" {
		t.Fatalf("restart = %+v", got)
	}
	commitCompose(t, repo, "services: [broken\n")
	if st := c.Reconcile(ctx, "lc", true); st == nil || st.Error == "" || st.Revision != a {
		t.Fatalf("broken sync = %+v, want an error still running %q", st, a)
	}
}

// A moved app (its host or repo changed in the config) has deployed nothing
// from its new place yet: a failed first pass there names no revision.
func TestFailedPassAfterMoveNamesNoRevision(t *testing.T) {
	moves := map[string]func(*testing.T, *config.App){
		"host": func(t *testing.T, a *config.App) { a.Host = "mock2" },
		"repo": func(t *testing.T, a *config.App) { a.Repo = gitRepo(t, "app", "services: [broken\n") },
	}
	for name, move := range moves {
		t.Run(name, func(t *testing.T) {
			repo := gitRepo(t, "app", revCompose("busybox:1.37"))
			hosts := []config.Host{{Name: "mock", Runtime: "mem"}, {Name: "mock2", Runtime: "mem"}}
			app := config.App{Name: "mv", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}
			c, err := New(&config.Config{Hosts: hosts, Apps: []config.App{app}}, t.TempDir())
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			if st := c.Reconcile(ctx, "mv", true); st == nil || st.Revision == "" {
				t.Fatalf("sync = %+v", st)
			}
			commitCompose(t, repo, "services: [broken\n")
			move(t, &app)
			if _, err := c.Reload(&config.Config{Hosts: hosts, Apps: []config.App{app}}, false); err != nil {
				t.Fatalf("Reload: %v", err)
			}
			if st := c.Reconcile(ctx, "mv", true); st == nil || st.Error == "" || st.Revision != "" {
				t.Fatalf("first pass after the move = %+v, want an error and no revision", st)
			}
		})
	}
}

// An app removed from the config and added back under its name has deployed
// nothing under the name: a failed first pass names no revision.
func TestReAddedAppFailedPassNamesNoRevision(t *testing.T) {
	repo := gitRepo(t, "app", revCompose("busybox:1.37"))
	app := config.App{Name: "ra", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	c, err := New(&config.Config{Hosts: hosts, Apps: []config.App{app}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "ra", true); st == nil || st.Revision == "" {
		t.Fatalf("sync = %+v", st)
	}
	if _, err := c.Reload(&config.Config{Hosts: hosts}, false); err != nil {
		t.Fatalf("Reload without the app: %v", err)
	}
	commitCompose(t, repo, "services: [broken\n")
	if _, err := c.Reload(&config.Config{Hosts: hosts, Apps: []config.App{app}}, false); err != nil {
		t.Fatalf("Reload with the app back: %v", err)
	}
	if st := c.Reconcile(ctx, "ra", true); st == nil || st.Error == "" || st.Revision != "" {
		t.Fatalf("first pass after re-adding = %+v, want an error and no revision", st)
	}
}

// A lifecycle action reads no new revision, so the status keeps the one the
// last pass loaded.
func TestLifecycleKeepsRevision(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "ev", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	st := c.Reconcile(context.Background(), "ev", true)
	if st == nil || st.Revision == "" {
		t.Fatalf("sync = %+v, want a revision", st)
	}
	rev := st.Revision
	if got := c.Lifecycle(context.Background(), "ev", "restart"); got == nil || got.Error != "" || got.Revision != rev {
		t.Fatalf("restart status = %+v, want revision %s", got, rev)
	}
}

// A pass that ran an app's old settings does not record its revision after a
// reload changed them: the new settings have deployed nothing yet.
func TestSameSourceGuardsDeployedRevision(t *testing.T) {
	a := model.App{Name: "x", Repo: "r", Ref: "main", Path: "c.yml", Host: "h1"}
	if !sameSource(a, a) {
		t.Fatal("an app is not the same source as itself")
	}
	for _, b := range []model.App{
		{Name: "x", Repo: "r2", Ref: "main", Path: "c.yml", Host: "h1"},
		{Name: "x", Repo: "r", Ref: "dev", Path: "c.yml", Host: "h1"},
		{Name: "x", Repo: "r", Ref: "main", Path: "d.yml", Host: "h1"},
		{Name: "x", Repo: "r", Ref: "main", Path: "c.yml", Host: "h2"},
	} {
		if sameSource(a, b) {
			t.Errorf("sameSource(%+v, %+v) = true", a, b)
		}
	}
}
