package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// slowRuntime is the mem runtime on a clock that only its calls move: a list takes
// 2 s, a restart 3 s and a compose down 4 s. onList runs once, in the next list; onAct
// in every restart and compose down.
type slowRuntime struct {
	*mem.Runtime
	mu     stdsync.Mutex
	t      time.Time
	onList func()
	onAct  func()
	fail   error // what a restart and a compose down answer
}

func (r *slowRuntime) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.t
}

func (r *slowRuntime) wait(d time.Duration) {
	r.mu.Lock()
	r.t = r.t.Add(d)
	r.mu.Unlock()
}

func (r *slowRuntime) act() {
	if r.onAct != nil {
		r.onAct()
	}
}

func (r *slowRuntime) setFail(err error) { r.fail = err }

func (r *slowRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	r.mu.Lock()
	f := r.onList
	r.onList = nil
	r.mu.Unlock()
	if f != nil {
		f()
	}
	r.wait(2 * time.Second)
	return r.Runtime.ListContainers(ctx, project)
}

func (r *slowRuntime) Restart(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	r.act()
	r.wait(3 * time.Second)
	if r.fail != nil {
		return r.fail
	}
	return r.Runtime.Restart(ctx, app, proj, path, services)
}

func (r *slowRuntime) Down(ctx context.Context, project string) error {
	r.act()
	r.wait(4 * time.Second)
	if r.fail != nil {
		return r.fail
	}
	return r.Runtime.Down(ctx, project)
}

var timesStart = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// slowed puts c on a slowRuntime and its clock.
func slowed(c *Controller) *slowRuntime {
	rt := &slowRuntime{Runtime: mem.New(), t: timesStart}
	c.runtimes["mock"] = rt
	c.now = rt.now
	return rt
}

func timesController(t *testing.T, autoSync bool) (*Controller, *slowRuntime, *config.Config, string) {
	t.Helper()
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("lc", repo)
	cfg.Apps[0].AutoSync = autoSync
	dir := filepath.Join(t.TempDir(), "git")
	c, err := New(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	return c, slowed(c), cfg, dir
}

// newest is the app's newest event of the action.
func newest(t *testing.T, c *Controller, app, action string) model.Event {
	t.Helper()
	for _, ev := range c.Store.Events(app, 0) {
		if ev.Action == action {
			return ev
		}
	}
	t.Fatalf("%s has no %s event: %+v", app, action, c.Store.Events(app, 0))
	return model.Event{}
}

func wantEvent(t *testing.T, c *Controller, app, action string, took int64, by string) {
	t.Helper()
	if ev := newest(t, c, app, action); ev.TookMs != took || ev.By != by {
		t.Errorf("%s of %q: took %d by %q, want %d by %q (%s)", action, app, ev.TookMs, ev.By, took, by, ev.Summary)
	}
}

func statusNow(t *testing.T, c *Controller, app string) model.AppStatus {
	t.Helper()
	for _, st := range c.Statuses() {
		if st.App == app {
			return st
		}
	}
	t.Fatalf("no status of %s", app)
	return model.AppStatus{}
}

func wantDeploy(t *testing.T, what string, c *Controller, app string, want time.Time) {
	t.Helper()
	if got := statusNow(t, c, app).LastDeploy; !got.Equal(want) {
		t.Errorf("%s: last deploy %v, want %v", what, got, want)
	}
}

// TestEventsTellTheirTimeAndOrigin: the events of passes and lifecycle actions carry
// how long they held the app's slot and who asked for them.
func TestEventsTellTheirTimeAndOrigin(t *testing.T) {
	c, rt, _, _ := timesController(t, false)
	ctx := context.Background()
	c.reconcile(ctx, "lc", false, true)
	wantEvent(t, c, "lc", "check", 2000, model.ByDaemon)
	c.Reconcile(ctx, "lc", false)
	wantEvent(t, c, "lc", "check", 2000, model.ByRequest)
	c.Reconcile(ctx, "lc", true) // lists before and after the apply
	wantEvent(t, c, "lc", "sync", 4000, model.ByRequest)
	c.Lifecycle(ctx, "lc", "restart") // lists before and after the restart
	wantEvent(t, c, "lc", "restart", 7000, model.ByRequest)
	rt.setFail(errors.New("exit status 1"))
	c.Lifecycle(ctx, "lc", "restart")
	wantEvent(t, c, "lc", "restart", 5000, model.ByRequest)

	c.SetReconcilePaused("lc", true)
	wantEvent(t, c, "lc", "pause-reconcile", 0, model.ByRequest)
	c.SetReconcilePaused("lc", false)
	c.Lifecycle(ctx, "lc", "explode")
	wantEvent(t, c, "lc", "explode", 0, model.ByRequest)

	// Refused for a busy app: it never ran, however long the other has.
	if !c.begin("lc", "check", false, true) {
		t.Fatal("the app is busy")
	}
	rt.wait(time.Minute)
	c.Lifecycle(ctx, "lc", "restart")
	wantEvent(t, c, "lc", "restart", 0, model.ByRequest)
	c.end("lc")
}

// TestTookIsMonotonicAndNeverZero: what ran took at least 1 ms, also when the clock
// went back, and a slot keeps the monotonic clock.
func TestTookIsMonotonicAndNeverZero(t *testing.T) {
	c, _, _, _ := timesController(t, false)
	for _, start := range []time.Time{timesStart, timesStart.Add(time.Hour)} {
		if got := c.took(start); got != 1 {
			t.Errorf("took since %v = %d, want 1", start, got)
		}
	}
	c.now = nil
	c.begin("lc", "check", false, true)
	defer c.end("lc")
	if s := c.peekLocked("lc").slot.start.String(); !strings.Contains(s, "m=") {
		t.Errorf("slot start %s has no monotonic clock", s)
	}
}

// TestInFlightTellsSinceAndAction: a status says what runs and since when, a queued
// sync gets its own start, and an idle app says neither.
func TestInFlightTellsSinceAndAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		poll bool
		by   string
	}{{"by hand", false, model.ByRequest}, {"autoSync", true, model.ByDaemon}} {
		t.Run(tc.name, func(t *testing.T) {
			c, rt, _, _ := timesController(t, true)
			ctx := context.Background()
			c.Reconcile(ctx, "lc", true)
			began := rt.now()
			var first, second model.AppStatus
			seen := make(chan struct{})
			rt.onList = func() {
				first = statusNow(t, c, "lc")
				c.reconcile(ctx, "lc", true, tc.poll) // queued
				rt.mu.Lock()
				rt.onList = func() {
					second = statusNow(t, c, "lc")
					close(seen)
				}
				rt.mu.Unlock()
				// This list is the first pass's: the next one is the queued pass's.
				rt.wait(5 * time.Second)
			}
			c.Reconcile(ctx, "lc", false)
			<-seen
			waitIdle(t, c, "the queued sync")
			if !first.InFlight || !first.InFlightSince.Equal(began) || first.InFlightAction != "check" {
				t.Errorf("first pass: %v since %v, %q", first.InFlight, first.InFlightSince, first.InFlightAction)
			}
			if handed := began.Add(7 * time.Second); !second.InFlight || !second.InFlightSince.Equal(handed) || second.InFlightAction != "sync" {
				t.Errorf("queued pass: %v since %v, %q; want since %v", second.InFlight, second.InFlightSince, second.InFlightAction, handed)
			}
			if st := statusNow(t, c, "lc"); st.InFlight || !st.InFlightSince.IsZero() || st.InFlightAction != "" {
				t.Errorf("idle: %v since %v, %q", st.InFlight, st.InFlightSince, st.InFlightAction)
			}
			wantEvent(t, c, "lc", "check", 7000, model.ByRequest)
			if !tc.poll { // an autoSync pass that found nothing records none
				wantEvent(t, c, "lc", "sync", 2000, tc.by)
			}
		})
	}
}

// TestActionsNameTheirSlot: while an action holds an app's slot, its status names it.
func TestActionsNameTheirSlot(t *testing.T) {
	ctx := context.Background()
	during := func(t *testing.T, c *Controller, rt *slowRuntime, app, want string, run func() error) {
		t.Helper()
		began, ran := rt.now(), false
		rt.onAct = func() {
			ran = true
			if st := statusNow(t, c, app); !st.InFlight || st.InFlightAction != want || !st.InFlightSince.Equal(began) {
				t.Errorf("%s: in flight %v, %q since %v; want since %v", want, st.InFlight, st.InFlightAction, st.InFlightSince, began)
			}
		}
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if rt.onAct = nil; !ran {
			t.Errorf("%s did not reach the runtime", want)
		}
	}

	c, rt, _, _ := timesController(t, false)
	c.Reconcile(ctx, "lc", true)
	during(t, c, rt, "lc", "restart", func() error { c.Lifecycle(ctx, "lc", "restart"); return nil })

	c, _ = draftController(t)
	rt = slowed(c)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	during(t, c, rt, "web", "discard", func() error { return c.DiscardDraft(ctx, "web", "web") })

	c, env := newPreviewEnv(t)
	rt = slowed(c)
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	for want, run := range map[string]func() error{
		"discard":        func() error { return c.DiscardPreview(ctx, "web-x", "web-x") },
		"preview-expire": func() error { c.expirePreview(ctx, "web-x"); return nil },
	} {
		if _, err := c.CreatePreview(ctx, previewSpec("x")); err != nil {
			t.Fatal(err)
		}
		passExpiry(t, c, "web-x")
		c.Reconcile(ctx, "web-x", false)
		during(t, c, rt, "web-x", want, run)
	}
}

// TestQueuedSyncIsTold: subscribers hear of the slot that goes to a queued sync before
// that sync does anything.
func TestQueuedSyncIsTold(t *testing.T) {
	c, rt, _, _ := timesController(t, false)
	c.Reconcile(context.Background(), "lc", true)
	if !c.begin("lc", "check", false, true) || c.begin("lc", "sync", true, true) {
		t.Fatal("the sync was not queued")
	}
	release := make(chan struct{})
	rt.onList = func() { <-release }
	told, stop := c.Subscribe()
	defer stop()
	c.end("lc")
	select {
	case <-told:
	default:
		t.Error("no notice of the queued sync")
	}
	if st := statusNow(t, c, "lc"); !st.InFlight || st.InFlightAction != "sync" {
		t.Errorf("queued sync: in flight %v, %q", st.InFlight, st.InFlightAction)
	}
	close(release)
	waitIdle(t, c, "the queued sync")
}

// TestQueuedAutoSyncIsSeagulls: the event of a queued autoSync pass is seagull's own.
func TestQueuedAutoSyncIsSeagulls(t *testing.T) {
	c, rt, _, _ := timesController(t, true)
	rt.onList = func() { c.reconcile(context.Background(), "lc", true, true) }
	c.Reconcile(context.Background(), "lc", false)
	waitIdle(t, c, "the queued sync")
	wantEvent(t, c, "lc", "sync", 4000, model.ByDaemon)
}

// TestLastDeploy: which passes count as a deploy, that it outlives the others, and
// that a restart tells the same from the history.
func TestLastDeploy(t *testing.T) {
	c, rt, cfg, dir := timesController(t, true)
	ctx := context.Background()
	repo := cfg.Apps[0].Repo
	again := func(what string, want time.Time) {
		t.Helper()
		wantDeploy(t, what, c, "lc", want)
		c2, err := New(cfg, dir)
		if err != nil {
			t.Fatal(err)
		}
		c2.reconcile(ctx, "lc", false, true)
		wantDeploy(t, what+", after a restart", c2, "lc", want)
	}

	c.Reconcile(ctx, "lc", false)
	again("a check", time.Time{})
	c.reconcile(ctx, "lc", true, true)
	first := rt.now()
	again("the first deploy, by autoSync", first) // it only created services

	c.reconcile(ctx, "lc", true, true)
	c.Reconcile(ctx, "lc", false)
	c.Lifecycle(ctx, "lc", "restart")
	c.SetReconcilePaused("lc", true)
	c.SetReconcilePaused("lc", false)
	again("a poll, a check, a restart and a pause", first)

	c.Reconcile(ctx, "lc", true)
	byHand := rt.now()
	again("a sync by hand that found nothing", byHand)

	commitCompose(t, repo, "services: [\n")
	if st := c.Reconcile(ctx, "lc", true); st.Sync != model.SyncError {
		t.Fatalf("broken compose file: %+v", st)
	}
	again("a failed sync", byHand)
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	c.reconcile(ctx, "lc", true, true)
	again("a change by autoSync", rt.now())
}

// TestLastDeployNotTheFirstStatus: the first status after a start is recorded as a
// sync of an autoSync app, though it deployed nothing.
func TestLastDeployNotTheFirstStatus(t *testing.T) {
	c, rt, cfg, dir := timesController(t, true)
	c.reconcile(context.Background(), "lc", true, true)
	want := rt.now()
	c2, err := New(cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	c2.runtimes["mock"], c2.now = rt, rt.now
	rt.wait(time.Hour)
	c2.reconcile(context.Background(), "lc", true, true)
	if ev := newest(t, c2, "lc", "sync"); !ev.Time.After(want) || len(ev.Changes) != 0 {
		t.Fatalf("no event of the first status: %+v", ev)
	}
	wantDeploy(t, "the first status", c2, "lc", want)
}

// TestLastDeployIn: the rule over a history, newest first, with an older seagull's
// events and with those of another app that had the name.
func TestLastDeployIn(t *testing.T) {
	at := func(n int) time.Time { return timesStart.Add(time.Duration(n) * time.Minute) }
	changed := []model.EventChange{{Service: "web"}}
	sync := model.Event{Action: "sync", Result: "Synced", Changes: changed, Time: at(1)}
	hand := model.Event{Action: "sync", Result: "Synced", By: model.ByRequest, Time: at(2)}
	with := func(ev model.Event, edit func(*model.Event)) model.Event { edit(&ev); return ev }
	ok := func(action string) model.Event { return model.Event{Action: action, Result: "ok", Time: at(3)} }
	for _, tc := range []struct {
		name string
		evs  []model.Event
		want time.Time
	}{
		{"none", nil, time.Time{}},
		{"an older seagull's with changes", []model.Event{sync}, at(1)},
		{"only changes that were dropped", []model.Event{with(sync, func(e *model.Event) { e.Changes, e.ChangesMore = nil, 3 })}, at(1)},
		{"an older seagull's without", []model.Event{with(hand, func(e *model.Event) { e.By = "" }), sync}, at(1)},
		{"by hand", []model.Event{hand, sync}, at(2)},
		{"left out of sync", []model.Event{with(hand, func(e *model.Event) { e.Result = "OutOfSync" }), sync}, at(2)},
		{"seagull's with nothing", []model.Event{with(hand, func(e *model.Event) { e.By = model.ByDaemon }), sync}, at(1)},
		{"failed", []model.Event{with(hand, func(e *model.Event) { e.Result = "Error" }), sync}, at(1)},
		{"of a draft with no seal", []model.Event{with(hand, func(e *model.Event) { e.Result = "Unknown" }), sync}, at(1)},
		{"git unreachable", []model.Event{with(hand, func(e *model.Event) { e.Summary = "no changes; " + orc.NotAppliedGitDown }), sync}, at(1)},
		{"a check", []model.Event{with(hand, func(e *model.Event) { e.Action = "check" }), sync}, at(1)},
		{"a new draft", []model.Event{ok("draft-create"), sync}, time.Time{}},
		{"a discarded draft", []model.Event{ok("discard"), sync}, time.Time{}},
		{"a draft that an app had taken over", []model.Event{with(ok("discard"), func(e *model.Event) { e.Summary = discardedOwned + "web keeps its containers" }), sync}, at(1)},
		{"a handover", []model.Event{ok("handover"), sync}, time.Time{}},
		{"a new preview", []model.Event{ok("preview-create"), sync}, time.Time{}},
		{"a discarded preview", []model.Event{ok("preview-discard"), sync}, time.Time{}},
		{"an expired preview", []model.Event{ok("preview-expire"), sync}, time.Time{}},
		{"a preview that did not go", []model.Event{with(ok("preview-expire"), func(e *model.Event) { e.Result = "error" }), sync}, at(1)},
		{"synced since", []model.Event{hand, ok("draft-create"), sync}, at(2)},
	} {
		if got := lastDeployIn(tc.evs); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestLastDeployGitDown: a sync by hand while git is unreachable applied nothing.
func TestLastDeployGitDown(t *testing.T) {
	c, _, down, _ := outageController(t, config.App{Name: "web"})
	ctx := context.Background()
	c.Reconcile(ctx, "web", true)
	want := statusNow(t, c, "web").LastDeploy
	if want.IsZero() {
		t.Fatal("the first sync did not count")
	}
	down()
	if st := c.Reconcile(ctx, "web", true); st == nil || !strings.Contains(strings.Join(st.Warnings, "\n"), orc.NotAppliedGitDown) {
		t.Fatalf("no outage: %+v", st)
	}
	wantDeploy(t, "git down", c, "web", want)
}

// TestLastDeployGoesWithItsSource: a reload that changes where an app deploys from or
// to drops it, another setting does not, and an app added again starts anew.
func TestLastDeployGoesWithItsSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*config.Config)
		kept bool
	}{
		{"interval", func(cfg *config.Config) { cfg.Apps[0].Interval = config.Duration(time.Hour) }, true},
		{"path", func(cfg *config.Config) { cfg.Apps[0].Path = "other/compose.yml" }, false},
		{"host", func(cfg *config.Config) { cfg.Apps[0].Host = "more" }, false},
		{"name", func(cfg *config.Config) { cfg.Apps[0].Name = "new" }, false},
		{"away and back", func(cfg *config.Config) { cfg.Apps = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rt, cfg, _ := timesController(t, false)
			cfg.Hosts = append(cfg.Hosts, config.Host{Name: "more", Runtime: "mem"})
			if _, err := c.Reload(cfg, false); err != nil {
				t.Fatal(err)
			}
			c.Reconcile(context.Background(), "lc", true)
			want := rt.now()
			wantDeploy(t, "before", c, "lc", want)
			next := *cfg
			next.Apps = append([]config.App(nil), cfg.Apps...)
			tc.edit(&next)
			if _, err := c.Reload(&next, false); err != nil {
				t.Fatal(err)
			}
			if len(next.Apps) == 0 {
				if _, err := c.Reload(cfg, false); err != nil {
					t.Fatal(err)
				}
			}
			name := "lc"
			if len(next.Apps) > 0 {
				name = next.Apps[0].Name
			}
			c.Reconcile(context.Background(), name, false)
			if !tc.kept {
				want = time.Time{}
			}
			wantDeploy(t, "after", c, name, want)
		})
	}
}

// TestLastDeployOfAnAppThatMovedMidSync: a sync that ends after a reload moved its app
// deployed the old source.
func TestLastDeployOfAnAppThatMovedMidSync(t *testing.T) {
	c, rt, cfg, _ := timesController(t, false)
	next := *cfg
	next.Apps = append([]config.App(nil), cfg.Apps...)
	next.Apps[0].Path = "other/compose.yml"
	rt.onList = func() {
		if _, err := c.Reload(&next, false); err != nil {
			t.Error(err)
		}
	}
	if st := c.Reconcile(context.Background(), "lc", true); st.Sync != model.SyncSynced {
		t.Fatalf("the sync did not end: %+v", st)
	}
	wantDeploy(t, "moved mid-sync", c, "lc", time.Time{})
}

// TestHandoverFoundAtStart: a config that takes a published draft over while seagull is
// down leaves what a live reload does: one event, also in the history, and no last deploy
// of the draft's.
func TestHandoverFoundAtStart(t *testing.T) {
	c, base := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	if statusNow(t, c, "web").LastDeploy.IsZero() {
		t.Fatal("the draft's sync did not count")
	}
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	cfg := appCfg(base, config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"})
	for _, start := range []string{"first start", "second start"} {
		c, err := New(cfg, filepath.Join(base, "repos"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, ev := range c.Store.Events("web", 0) {
			if ev.Action == "handover" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s: %d handover events, want 1", start, n)
		}
		wantEvent(t, c, "web", "handover", 0, "") // no one can tell who edited the config
		newest(t, c, "web", "publish")            // the draft's own history is kept
		if !c.handedOver("web") {
			t.Errorf("%s: not handed over", start)
		}
		c.Reconcile(ctx, "web", false)
		wantDeploy(t, start, c, "web", time.Time{})
	}
}

// TestDraftsAndPreviewsKeepTheirHistory: a restart loads the events of an app that is not
// in the config, and its last deploy with them.
func TestDraftsAndPreviewsKeepTheirHistory(t *testing.T) {
	check := func(c *Controller, cfg *config.Config, cache, app string) {
		t.Helper()
		want := statusNow(t, c, app).LastDeploy
		if want.IsZero() {
			t.Fatalf("the sync of %s did not count", app)
		}
		c.appendEvent(model.Event{Time: time.Now(), Action: "reload", Result: "ok", Summary: "config reloaded"})
		c2, err := New(cfg, cache)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(c2.Store.Events("", 0), func(ev model.Event) bool { return ev.App == "" && ev.Action == "reload" }) {
			t.Error("a restart lost the events of no app")
		}
		c2.Reconcile(context.Background(), app, false)
		wantDeploy(t, app+" after a restart", c2, app, want)
	}
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	check(c, appCfg(base), filepath.Join(base, "repos"), "web")

	c, env := newPreviewEnv(t)
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(context.Background(), previewSpec("x")); err != nil {
		t.Fatal(err)
	}
	c.Reconcile(context.Background(), "web-x", true)
	check(c, env.cfg, filepath.Join(env.state, "repos"), "web-x")
}

// TestDraftTimes: the events of a draft's life, and that a draft made again under the
// name, or the app that takes it over, starts with no last deploy.
func TestDraftTimes(t *testing.T) {
	c, base := draftController(t)
	rt := slowed(c)
	ctx := context.Background()
	createDraft(t, c, "web")
	wantEvent(t, c, "web", "draft-create", 0, model.ByRequest)
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	c.Reconcile(ctx, "web", true)
	wantDeploy(t, "no seal yet", c, "web", time.Time{})
	seal := sealDraft(t, c, "web", "first cut")
	wantEvent(t, c, "web", "seal", 1, model.ByRequest)
	wantEvent(t, c, "web", "check", 2000, model.ByRequest)
	if err := c.RollbackDraft("web", seal.Hash, "web"); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web", "rollback", 0, model.ByRequest)
	if err := c.SetDraftAutoSync("web", false); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web", "autosync", 0, model.ByRequest)
	c.Reconcile(ctx, "web", true)
	wantDeploy(t, "deployed", c, "web", rt.now())
	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web", "discard", 4000, model.ByRequest)

	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	c.Reconcile(ctx, "web", false)
	wantDeploy(t, "made again", c, "web", time.Time{})
	runDraft(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	wantEvent(t, c, "web", "publish", 1, model.ByRequest)
	cfg := appCfg(base, config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"})
	if _, err := c.ReloadBy(model.ByDaemon, cfg, false); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web", "handover", 0, model.ByDaemon)
	c.Reconcile(ctx, "web", false)
	wantDeploy(t, "handed over", c, "web", time.Time{})
	c.Reconcile(ctx, "web", true)
	want := rt.now()
	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatal(err)
	}
	wantDeploy(t, "its draft discarded", c, "web", want)
	c2, err := New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	c2.Reconcile(ctx, "web", false)
	wantDeploy(t, "its draft discarded, after a restart", c2, "web", want)
}

// TestPublishHandoverIsByRequest: a publish that hands the draft over was asked for.
func TestPublishHandoverIsByRequest(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	if _, err := c.Reload(appCfg(base, config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}), false); err != nil {
		t.Fatal(err)
	}
	publishTo(t, c, "web", url)
	wantEvent(t, c, "web", "handover", 0, model.ByRequest)
}

// TestPreviewTimes: a preview's create and discard tell their time and were asked for,
// its expiry is seagull's; a teardown that failed tells its time too.
func TestPreviewTimes(t *testing.T) {
	c, env := newPreviewEnv(t)
	rt := slowed(c)
	ctx := context.Background()
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	create := func() {
		t.Helper()
		if _, err := c.CreatePreview(ctx, previewSpec("x")); err != nil {
			t.Fatal(err)
		}
	}
	create()
	wantEvent(t, c, "web-x", "preview-create", 4000, model.ByRequest) // its own project, then web's
	if err := c.SetPreviewExpiry("web-x", "1h"); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web-x", "preview-expiry", 0, model.ByRequest)
	if err := c.DiscardPreview(ctx, "web-x", "web-x"); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "web-x", "preview-discard", 4000, model.ByRequest)

	create()
	passExpiry(t, c, "web-x")
	rt.setFail(errors.New("exit status 1"))
	c.expirePreview(ctx, "web-x")
	wantEvent(t, c, "web-x", "preview-expire", 4000, model.ByDaemon)
	rt.setFail(nil)
	c.begin("web-x", "check", false, true)
	c.expirePreview(ctx, "web-x")
	wantEvent(t, c, "web-x", "preview-expire", 0, model.ByDaemon) // refused: the app is busy
	c.end("web-x")
	c.expirePreview(ctx, "web-x")
	if ev := newest(t, c, "web-x", "preview-expire"); ev.Result != "ok" || ev.TookMs != 4000 || ev.By != model.ByDaemon {
		t.Errorf("expired: %+v", ev)
	}
}

// TestAppLessEventsTellTheirOrigin: reloads say what their caller knows, a credential
// was asked for, a found image was not, whoever asked for the check.
func TestAppLessEventsTellTheirOrigin(t *testing.T) {
	e := newCredEnv(t, "")
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, e.c, "", "credential", 0, model.ByRequest)
	for _, by := range []string{model.ByRequest, model.ByDaemon, ""} {
		cfg, err := config.Load(e.path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.c.ReloadBy(by, cfg, false); err != nil {
			t.Fatal(err)
		}
		wantEvent(t, e.c, "", "reload", 0, by)
		e.c.ReloadFailedBy(by, fmt.Errorf("bad %q", by))
		if ev := newest(t, e.c, "", "reload"); ev.Result != string(model.SyncError) || ev.By != by {
			t.Errorf("failed reload: %+v, want by %q", ev, by)
		}
	}
}

// TestFoundUpdateIsSeagulls: a found image is seagull's own event.
func TestFoundUpdateIsSeagulls(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}}}
	c, err := New(secretSyncConfig("lc", gitRepo(t, "app", secretCompose("nginx:1.27.1", ""))),
		filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatal(err)
	}
	c.Reconcile(context.Background(), "lc", true)
	if err := c.CheckUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantEvent(t, c, "lc", "update", 0, model.ByDaemon)
}
