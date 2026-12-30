package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

const reloadCompose = "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n"

// trackNotifier records what it was sent and whether it was drained.
type trackNotifier struct {
	evs    []notify.Event
	closed bool
}

func (n *trackNotifier) Notify(ev notify.Event) { n.evs = append(n.evs, ev) }
func (n *trackNotifier) Close()                 { n.closed = true }

// netRuntime is a mem runtime that also reports one network per project, as a
// docker host would.
type netRuntime struct {
	runtime.Runtime
	nets []model.Network
}

func (r *netRuntime) AllNetworks(context.Context) ([]model.Network, error) { return r.nets, nil }
func (r *netRuntime) AllVolumes(context.Context) ([]model.Volume, error)   { return nil, nil }

// reloadEvents are the "reload" events of the history, newest first.
func reloadEvents(c *Controller) []model.Event {
	var out []model.Event
	evs, _ := c.Store.EventsQuery(nil, 0)
	for _, ev := range evs {
		if ev.Action == "reload" {
			out = append(out, ev)
		}
	}
	return out
}

// reloadApp is an app of the test repo on the mock host.
func reloadApp(name, repo string) config.App {
	return config.App{Name: name, Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"}
}

func TestReloadAddChangeRemoveApps(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	cfg := &config.Config{Hosts: hosts, Apps: []config.App{reloadApp("a", repo), reloadApp("b", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	for _, name := range []string{"a", "b"} {
		if st := c.Reconcile(ctx, name, true); st == nil || st.Sync != model.SyncSynced {
			t.Fatalf("initial sync of %s = %+v", name, st)
		}
	}
	c.stateLocked("a").pollAt = time.Now()

	changed := reloadApp("a", repo)
	changed.Interval = config.Duration(time.Minute)
	next := &config.Config{Hosts: hosts, Apps: []config.App{changed, reloadApp("c", repo)}}
	sum, err := c.Reload(next, false)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if want := (ReloadSummary{AppsAdded: 1, AppsRemoved: 1, AppsChanged: 1}); sum != want {
		t.Fatalf("summary = %+v, want %+v", sum, want)
	}
	if got := c.Names(); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("apps = %v, want [a c]", got)
	}
	if _, ok := c.Store.Get("b"); ok {
		t.Error("removed app b still has a status")
	}
	if !c.peekLocked("a").pollAt.IsZero() {
		t.Error("changed app a keeps its poll clock: its loop must restart")
	}
	if n := len(c.Store.Events("a", 0)); n == 0 {
		t.Error("changed app a lost its event history")
	}
	if n := len(c.Store.Events("b", 0)); n == 0 {
		t.Error("removed app b lost its event history")
	}
	evs := reloadEvents(c)
	if len(evs) != 1 || evs[0].Result != "ok" || !strings.Contains(evs[0].Summary, "1 app(s) added, 1 removed, 1 changed") {
		t.Fatalf("reload events = %+v, want one ok event with the counts", evs)
	}
	if evs[0].App != "" {
		t.Errorf("reload event app = %q, want app-less", evs[0].App)
	}
}

// A removed app's containers stay on the host: they are no longer known to
// any app, so they show up as orphans.
func TestReloadRemovedAppKeepsContainers(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	cfg := &config.Config{Hosts: hosts, Apps: []config.App{reloadApp("b", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "b", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.runtimes["mock"] = &netRuntime{Runtime: c.runtimes["mock"], nets: []model.Network{{Name: "b_default", Project: "b"}}}
	rt := c.runtimes["mock"]
	before, err := rt.ListContainers(ctx, "b")
	if err != nil || len(before) == 0 {
		t.Fatalf("app b has no containers before the reload: %v, %v", before, err)
	}

	if _, err := c.Reload(&config.Config{Hosts: hosts}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	after, err := rt.ListContainers(ctx, "b")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("containers changed by the reload: before %+v, after %+v (%v)", before, after, err)
	}
	orphans := c.Orphans(ctx)
	if len(orphans) != 1 || orphans[0].Project != "b" || orphans[0].Name != "b_default" {
		t.Fatalf("orphans = %+v, want the network of removed app b", orphans)
	}
}

func TestReloadHostChangeAndRemoval(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	keep := config.Host{Name: "keep", Runtime: "mem"}
	mockHost := config.Host{Name: "mock", Runtime: "mem"}
	cfg := &config.Config{Hosts: []config.Host{keep, mockHost}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	keepRT, _ := c.RuntimeFor("keep")
	mockRT, _ := c.RuntimeFor("mock")

	// Only mock changes: it gets a new runtime, keep keeps its own.
	changed := config.Host{Name: "mock", Runtime: "docker", Docker: "unix:///nonexistent.sock"}
	sum, err := c.Reload(&config.Config{Hosts: []config.Host{keep, changed}, Apps: cfg.Apps}, false)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if sum.HostsChanged != 1 {
		t.Errorf("HostsChanged = %d, want 1", sum.HostsChanged)
	}
	if rt, _ := c.RuntimeFor("keep"); rt != keepRT {
		t.Error("unchanged host got a new runtime")
	}
	if rt, _ := c.RuntimeFor("mock"); rt == mockRT || rt == nil {
		t.Errorf("changed host runtime = %T, want a new one", rt)
	}

	// The host goes away while app a is on it: a is an error until fixed.
	sum, err = c.Reload(&config.Config{Hosts: []config.Host{keep}, Apps: cfg.Apps}, false)
	if err != nil {
		t.Fatalf("Reload without mock: %v", err)
	}
	if sum.HostsChanged != 1 {
		t.Errorf("HostsChanged = %d, want 1 for the removed host", sum.HostsChanged)
	}
	if _, ok := c.RuntimeFor("mock"); ok {
		t.Error("removed host still has a runtime")
	}
	st, ok := c.Store.Get("a")
	if !ok || st.Sync != model.SyncError || !strings.Contains(st.Error, "unknown host mock") {
		t.Fatalf("app a on a removed host = %+v, want an unknown-host error", st)
	}
	if got := c.Reconcile(context.Background(), "a", true); got == nil || got.Sync != model.SyncError {
		t.Fatalf("sync of app a on a removed host = %+v, want an error", got)
	}
}

func TestReloadSwapsNotifier(t *testing.T) {
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
	first := &trackNotifier{}
	var built []config.Notify
	var serious []bool
	factory := func(n config.Notify, s bool) Notifier {
		built = append(built, n)
		serious = append(serious, s)
		if n.Ntfy == nil {
			return nil
		}
		return &trackNotifier{}
	}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithNotifier(first), WithNotifierFactory(factory))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatal(err)
	}
	if len(built) != 0 || first.closed {
		t.Fatalf("unchanged notify block and serious rebuilt the notifier: built %d, closed %v", len(built), first.closed)
	}

	withNtfy := &config.Config{Hosts: cfg.Hosts, Notify: config.Notify{Ntfy: &config.Ntfy{Server: "https://ntfy.example", Topic: "t"}}}
	if _, err := c.Reload(withNtfy, false); err != nil {
		t.Fatal(err)
	}
	if !first.closed {
		t.Error("the old notifier was not drained")
	}
	if n, ok := c.notifier.(*trackNotifier); !ok || n == first {
		t.Fatalf("notifier after the reload = %T, want the new one", c.notifier)
	}

	// Only serious changes: the notifier is rebuilt with the new setting.
	if _, err := c.Reload(withNtfy, true); err != nil {
		t.Fatal(err)
	}
	if len(built) != 2 || !serious[1] {
		t.Fatalf("serious toggle: factory calls %d, serious %v", len(built), serious)
	}

	// The ntfy block goes away: no notifier.
	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, true); err != nil {
		t.Fatal(err)
	}
	if c.notifier != nil {
		t.Errorf("notifier after removing the block = %T, want nil", c.notifier)
	}
}

// tui.serious switches the event log's gull field, and a reload does it too.
func TestReloadSeriousSwitchesGullLog(t *testing.T) {
	var buf bytes.Buffer
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	mine := model.Event{
		Time: time.Now(), App: "a", Action: "sync", Result: string(model.SyncSynced),
		Summary: "applied 1 change(s)", Changes: []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "image"}}},
	}
	c.appendEventHealth(mine, model.HealthHealthy)
	if !strings.Contains(buf.String(), "gull=MINE!") {
		t.Fatalf("before serious: log %q has no gull field", buf.String())
	}

	buf.Reset()
	if _, err := c.Reload(cfg, true); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	c.appendEventHealth(mine, model.HealthHealthy)
	if strings.Contains(buf.String(), "gull=") {
		t.Fatalf("after serious reload: log %q still has a gull field", buf.String())
	}
}

// An invalid config changes nothing, and its error is recorded once until a
// reload succeeds.
func TestReloadInvalidKeepsConfigAndRecordsOnce(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	good := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(good, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	bad := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "wat"}}}
	_, err = c.Reload(bad, false)
	if err == nil {
		t.Fatal("Reload accepted an unknown runtime")
	}
	if got := c.Names(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("apps after a failed reload = %v, want [a]", got)
	}
	if _, ok := c.RuntimeFor("mock"); !ok {
		t.Fatal("the running runtime was replaced by a failed reload")
	}
	evs := reloadEvents(c)
	if len(evs) != 1 || evs[0].Result != string(model.SyncError) || !strings.HasPrefix(evs[0].Summary, "config reload failed: ") {
		t.Fatalf("events after a failed reload = %+v, want one failure", evs)
	}

	c.ReloadFailed(err)
	if n := len(reloadEvents(c)); n != 1 {
		t.Fatalf("the same failure again recorded %d events, want 1", n)
	}
	if _, err := c.Reload(good, false); err != nil {
		t.Fatal(err)
	}
	c.ReloadFailed(err)
	if n := len(reloadEvents(c)); n != 3 {
		t.Fatalf("after a good reload, the failure recorded again: %d events, want 3", n)
	}
	c.ReloadFailed(errors.New("config: another"))
	if n := len(reloadEvents(c)); n != 4 {
		t.Fatalf("a different failure recorded %d events, want 4", n)
	}
}

// A pass that started before a reload finishes on the runtime it started
// with, and its status lands.
func TestReloadDoesNotInterruptPass(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	gate := &gatedRuntime{Runtime: c.runtimes["mock"], entered: make(chan struct{}, 1), release: make(chan struct{})}
	c.runtimes["mock"] = gate
	done := make(chan *model.AppStatus, 1)
	go func() { done <- c.Reconcile(ctx, "a", false) }()
	waitEntered(t, gate)

	swapped := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "docker", Docker: "unix:///nonexistent.sock"}},
		Apps:  []config.App{{Name: "a", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock", Interval: config.Duration(time.Minute)}},
	}
	if _, err := c.Reload(swapped, false); err != nil {
		t.Fatalf("Reload during a pass: %v", err)
	}
	close(gate.release)
	st := waitStatus(t, done)
	if st == nil || st.Sync != model.SyncSynced || st.Error != "" {
		t.Fatalf("pass interrupted by the reload: %+v", st)
	}
	if got, ok := c.Store.Get("a"); !ok || got.Sync != model.SyncSynced {
		t.Fatalf("status of a after the pass = %+v", got)
	}
}

// A pass for an app that a reload removed must not bring its status back.
func TestReloadRemovedAppPassDoesNotRestoreStatus(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	gate := &gatedRuntime{Runtime: c.runtimes["mock"], entered: make(chan struct{}, 1), release: make(chan struct{})}
	c.runtimes["mock"] = gate
	done := make(chan *model.AppStatus, 1)
	go func() { done <- c.Reconcile(ctx, "a", false) }()
	waitEntered(t, gate)

	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, false); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	waitStatus(t, done)
	if _, ok := c.Store.Get("a"); ok {
		t.Fatal("a pass that ended after its app was removed restored the status")
	}
}

// TestReloadRemovedAppLifecycleDoesNotRestoreStatusOrPause: a stop that ends
// after a reload removed its app leaves no status row and no pause behind.
func TestReloadRemovedAppLifecycleDoesNotRestoreStatusOrPause(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	gate := &gatedMem{Runtime: c.runtimes["mock"].(*mem.Runtime), entered: make(chan struct{}, 1), release: make(chan struct{})}
	c.runtimes["mock"] = gate
	done := make(chan *model.AppStatus, 1)
	go func() { done <- c.Lifecycle(ctx, "a", "stop") }()
	select {
	case <-gate.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the stop never reached the runtime")
	}

	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, false); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	waitStatus(t, done)
	if _, ok := c.Store.Get("a"); ok {
		t.Fatal("a stop that ended after its app was removed restored the status")
	}
	if c.IsPaused("a") {
		t.Fatal("a stop that ended after its app was removed paused the name")
	}
	if names := c.Names(); len(names) != 0 {
		t.Fatalf("apps = %v, want none", names)
	}
}

// gatedMem is a mem runtime whose ListContainers waits for release, to hold a
// lifecycle action after its runtime calls.
type gatedMem struct {
	*mem.Runtime
	entered chan struct{}
	release chan struct{}
}

func (g *gatedMem) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
	return g.Runtime.ListContainers(ctx, project)
}

func waitEntered(t *testing.T, g *gatedRuntime) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass never reached the runtime")
	}
}

func waitStatus(t *testing.T, done <-chan *model.AppStatus) *model.AppStatus {
	t.Helper()
	select {
	case st := <-done:
		return st
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not finish")
	}
	return nil
}

// closeRT is a runtime that records whether it was closed.
type closeRT struct {
	runtime.Runtime
	closed bool
}

func (r *closeRT) Close() error { r.closed = true; return nil }

// TestReloadClosesDroppedRuntimes: a changed or removed host's old runtime is
// closed (the docker runtime holds a client and, on ssh://, its helper); a
// carried-over one is not.
func TestReloadClosesDroppedRuntimes(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	keep := config.Host{Name: "keep", Runtime: "mem"}
	mockHost := config.Host{Name: "mock", Runtime: "mem"}
	gone := config.Host{Name: "gone", Runtime: "mem"}
	cfg := &config.Config{Hosts: []config.Host{keep, mockHost, gone}, Apps: []config.App{reloadApp("a", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rts := map[string]*closeRT{}
	c.mu.Lock()
	for name, rt := range c.runtimes {
		rts[name] = &closeRT{Runtime: rt}
		c.runtimes[name] = rts[name]
	}
	c.mu.Unlock()

	changed := config.Host{Name: "mock", Runtime: "docker", Docker: "unix:///nonexistent.sock"}
	if _, err := c.Reload(&config.Config{Hosts: []config.Host{keep, changed}, Apps: cfg.Apps}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if rts["keep"].closed {
		t.Error("carried-over runtime was closed")
	}
	if !rts["mock"].closed {
		t.Error("changed host's old runtime was not closed")
	}
	if !rts["gone"].closed {
		t.Error("removed host's runtime was not closed")
	}
}

// TestNotifyChannelsNamesTheChannelInEffect: the setup checklist learns which
// channels are set from the names only, and a reload that adds or drops the
// block changes the answer.
func TestNotifyChannelsNamesTheChannelInEffect(t *testing.T) {
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
	factory := func(n config.Notify, s bool) Notifier { return &trackNotifier{} }
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithNotifierFactory(factory))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := c.NotifyChannels(); got != nil {
		t.Fatalf("no notify block: channels %v, want none", got)
	}

	withNtfy := &config.Config{Hosts: cfg.Hosts, Notify: config.Notify{Ntfy: &config.Ntfy{Server: "https://ntfy.example", Topic: "topic-secret"}}}
	if _, err := c.Reload(withNtfy, false); err != nil {
		t.Fatal(err)
	}
	got := c.NotifyChannels()
	if !reflect.DeepEqual(got, []string{"ntfy"}) {
		t.Fatalf("ntfy block: channels %v, want [ntfy]", got)
	}
	if joined := strings.Join(got, " "); strings.Contains(joined, "ntfy.example") || strings.Contains(joined, "topic-secret") {
		t.Fatalf("channel names leak the server or topic: %q", joined)
	}

	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatal(err)
	}
	if got := c.NotifyChannels(); got != nil {
		t.Fatalf("block removed by a reload: channels %v, want none", got)
	}
}

// appStateLeft names what the controller still holds under an app's name once
// the app is gone: an entry of any string-keyed map field of Controller (found
// by reflection, so a new per-app map is checked too), the fields set in its
// appState (or "states", when the entry has none), the pass history, the
// last revision and the status. It is empty when nothing is left.
func appStateLeft(c *Controller, name string) []string {
	var left []string
	c.mu.Lock()
	c.viewMu.Lock()
	v := reflect.ValueOf(c).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.Kind() == reflect.Map && f.Type().Key().Kind() == reflect.String && f.MapIndex(reflect.ValueOf(name)).IsValid() {
			if s := c.states[name]; v.Type().Field(i).Name == "states" && !reflect.ValueOf(s).Elem().IsZero() {
				left = append(left, fieldsSet(s)...)
				continue
			}
			left = append(left, v.Type().Field(i).Name)
		}
	}
	c.viewMu.Unlock()
	c.mu.Unlock()
	if fs, ok := c.source.(*fetchLogSource); ok {
		fs.mu.Lock()
		if _, ok := fs.revs[name]; ok {
			left = append(left, "source.revs")
		}
		fs.mu.Unlock()
	}
	c.tracker.mu.Lock()
	if _, ok := c.tracker.apps[name]; ok {
		left = append(left, "tracker")
	}
	c.tracker.mu.Unlock()
	if _, ok := c.Store.Get(name); ok {
		left = append(left, "status")
	}
	return left
}

// TestReloadRemovalForgetsAppState: an app removed from the config leaves no
// per-app entry anywhere in the controller, its source or its pass tracker.
func TestReloadRemovalForgetsAppState(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	cfg := &config.Config{Hosts: hosts, Apps: []config.App{reloadApp("a", repo), reloadApp("b", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "b", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync of b = %+v", st)
	}
	c.mu.Lock()
	s := c.stateLocked("b")
	s.gitDown, s.gitDownHost = true, "git.example"
	s.pollAt = time.Now()
	s.notConverged = "pending"
	s.failed = &failedApply{desired: "x"}
	s.paused = true
	c.mu.Unlock()
	before := appStateLeft(c, "b")
	for _, want := range []string{"gitDown", "pollAt", "notConverged", "failed", "paused", "looked", "goodRev", "source.revs", "tracker", "status"} {
		if !slices.Contains(before, want) {
			t.Fatalf("before the removal %s holds no entry for b: %v", want, before)
		}
	}

	if _, err := c.Reload(&config.Config{Hosts: hosts, Apps: []config.App{reloadApp("a", repo)}}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if left := appStateLeft(c, "b"); len(left) != 0 {
		t.Errorf("after the removal the controller still holds b in %v", left)
	}
}
