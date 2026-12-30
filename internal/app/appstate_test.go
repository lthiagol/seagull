package app

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/updates"
)

// Reload is ReloadBy with nobody named.
func (c *Controller) Reload(cfg *config.Config, serious bool) (ReloadSummary, error) {
	return c.ReloadBy("", cfg, serious)
}

// ReloadFailed is ReloadFailedBy with nobody named.
func (c *Controller) ReloadFailed(err error) { c.ReloadFailedBy("", err) }

// InFlight reports whether a pass or an action runs for the app.
func (c *Controller) InFlight(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLocked(name).slot != nil
}

// WithUpdateRegistry replaces the Docker Hub client of the image update check.
func WithUpdateRegistry(r updates.Registry) Option {
	return func(c *Controller) { c.updReg = r }
}

// cachedOrphans is the report of the last orphan scan.
func cachedOrphans(c *Controller) []model.Orphan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.orphans
}

// gitDownApps are the apps marked with a git outage and their repo hosts. The
// caller holds c.mu.
func gitDownApps(c *Controller) map[string]string {
	out := map[string]string{}
	for name, s := range c.states {
		if s.gitDown {
			out[name] = s.gitDownHost
		}
	}
	return out
}

// stateFields calls do for each field of an app's state, those of its groups included.
func stateFields(s *appState, do func(name string, f reflect.Value)) {
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		for i := range v.NumField() {
			if v.Type().Field(i).Anonymous {
				walk(v.Field(i))
				continue
			}
			do(v.Type().Field(i).Name, v.Field(i))
		}
	}
	walk(reflect.ValueOf(s).Elem())
}

// fieldsSet names the fields of an app's state that are not zero.
func fieldsSet(s *appState) []string {
	var set []string
	stateFields(s, func(name string, f reflect.Value) {
		if !f.IsZero() {
			set = append(set, name)
		}
	})
	return set
}

// passFields are what the running pass owns.
var passFields = []string{"slot", "pending", "pollHeld"}

// fillState sets every field of an app's state, but those in skip. It finds them by
// reflection, so a new field is in the tests that use it.
func fillState(t *testing.T, s *appState, skip ...string) {
	t.Helper()
	stateFields(s, func(name string, f reflect.Value) {
		if slices.Contains(skip, name) {
			return
		}
		f = reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem() // it is unexported
		switch {
		case f.Type() == reflect.TypeFor[time.Time]():
			f.Set(reflect.ValueOf(time.Now()))
		case f.Kind() == reflect.Bool:
			f.SetBool(true)
		case f.Kind() == reflect.String:
			f.SetString("x")
		case f.CanInt():
			f.SetInt(1)
		case f.Kind() == reflect.Pointer:
			f.Set(reflect.New(f.Type().Elem()))
		case f.Kind() == reflect.Chan:
			f.Set(reflect.MakeChan(f.Type(), 1))
		case f.Kind() == reflect.Map:
			f.Set(reflect.MakeMap(f.Type()))
		default:
			t.Fatalf("no value to set %s (%s) to", name, f.Type())
		}
	})
}

// stateController has the apps a and b on one repo.
func stateController(t *testing.T) (*Controller, config.App, config.App) {
	t.Helper()
	repo := gitRepo(t, "app", reloadCompose)
	a, b := reloadApp("a", repo), reloadApp("b", repo)
	c, err := New(oneHost(a, b), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	return c, a, b
}

func mustReload(t *testing.T, c *Controller, cfg *config.Config) {
	t.Helper()
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatal(err)
	}
}

// TestStateKeptByEachEnd pins what outlives an app that is gone, a change of its
// settings and one of its source. A new field that is in no group fails it.
func TestStateKeptByEachEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(s *appState)
		keep []string
	}{
		"gone":         {(*appState).gone, passFields},
		"new settings": {(*appState).newSettings, append(slices.Clone(passFields), "paused", "pollQueued", "gitDown", "gitDownHost", "goodRev", "lastDeploy", "looked", "unsettled", "muted")},
		"new source": {func(s *appState) { s.newSource(false) },
			append(slices.Clone(passFields), "paused", "pollQueued", "gitDown", "gitDownHost", "notConverged", "failed")},
		"new repo": {func(s *appState) { s.newSource(true) },
			append(slices.Clone(passFields), "paused", "pollQueued", "notConverged", "failed")},
	} {
		s := &appState{}
		fillState(t, s)
		tc.end(s)
		if got := fieldsSet(s); !slices.Equal(got, tc.keep) {
			t.Errorf("%s keeps %v, want %v", name, got, tc.keep)
		}
	}
}

// TestReloadKeepsStateOfAChangedApp: a reload that changes an app keeps what is
// still true of it.
func TestReloadKeepsStateOfAChangedApp(t *testing.T) {
	marks := []string{"gitDown", "gitDownHost"}
	for name, tc := range map[string]struct {
		change func(a *config.App)
		keep   []string
	}{
		"nothing": {func(*config.App) {}, []string{"paused", "pollQueued", "gitDown", "gitDownHost", "pollAt", "fetchAt",
			"notConverged", "failed", "goodRev", "lastDeploy", "looked", "unsettled", "muted"}},
		"interval": {func(a *config.App) { a.Interval = config.Duration(time.Minute) },
			slices.Concat([]string{"paused", "pollQueued"}, marks, []string{"goodRev", "lastDeploy", "looked", "unsettled", "muted"})},
		"ref":  {func(a *config.App) { a.Ref = "next" }, slices.Concat([]string{"paused", "pollQueued"}, marks)},
		"repo": {func(a *config.App) { a.Repo += "-moved" }, []string{"paused", "pollQueued"}},
	} {
		t.Run(name, func(t *testing.T) {
			c, a, b := stateController(t)
			fillState(t, c.stateLocked("b"), passFields...)
			tc.change(&b)
			mustReload(t, c, oneHost(a, b))
			if got := fieldsSet(c.states["b"]); !slices.Equal(got, tc.keep) {
				t.Errorf("kept %v, want %v", got, tc.keep)
			}
		})
	}
}

// TestReaddedAppStartsClean: an app that is removed and added again has nothing of
// the one before it.
func TestReaddedAppStartsClean(t *testing.T) {
	c, a, b := stateController(t)
	fillState(t, c.stateLocked("b"), passFields...)
	mustReload(t, c, oneHost(a))
	if s, ok := c.states["b"]; ok {
		t.Errorf("the removed app has an entry with %v", fieldsSet(s))
	}
	mustReload(t, c, oneHost(a, b))
	if s, ok := c.states["b"]; ok {
		t.Errorf("the app added again starts with %v", fieldsSet(s))
	}
	wantPausedFile(t, c, `{"apps":[]}`+"\n")
}

// TestAppRemovedWhileItsPassRuns: the entry keeps what the pass owns until end,
// which gives back the slot and the poll slot, runs the queued sync and leaves no
// entry of an app that is gone.
func TestAppRemovedWhileItsPassRuns(t *testing.T) {
	for _, back := range []bool{false, true} {
		c, a, b := stateController(t)
		ctx := context.Background()
		host, ok := c.takePollSlot(ctx, "b")
		if !ok || !c.begin("b", "check", false, false) {
			t.Fatal("b is busy")
		}
		c.stateLocked("b").pollHeld = host
		if st := c.Reconcile(ctx, "b", true); st != nil {
			t.Fatalf("sync of a busy app = %+v, want it queued", st)
		}
		fillState(t, c.stateLocked("b"), passFields...)

		mustReload(t, c, oneHost(a))
		if got := fieldsSet(c.states["b"]); !slices.Equal(got, passFields) {
			t.Fatalf("the removed app keeps %v while its pass runs, want %v", got, passFields)
		}
		if back {
			mustReload(t, c, oneHost(a, b))
		}
		c.end("b")
		waitUntil(t, "the queued sync to end", func() bool { return !c.InFlight("b") })
		wantNoSlots(t, c)
		st, synced := c.Store.Get("b")
		if synced != back || back && st.Sync != model.SyncSynced {
			t.Errorf("app back %v: status %+v, want the queued sync to run for it only", back, st)
		}
		if left := appStateLeft(c, "b"); !back && len(left) != 0 {
			t.Errorf("the removed app is left in %v", left)
		}
	}
}

// TestPassOfARemovedAppLeavesNothing: what a pass writes after its app left goes
// when it ends.
func TestPassOfARemovedAppLeavesNothing(t *testing.T) {
	c, a, _ := stateController(t)
	src := c.source.(*fetchLogSource)
	left := false
	src.claim = func(model.App, string) error {
		mustReload(t, c, oneHost(a))
		left = true
		return nil // so that the load notes its revision
	}
	c.Reconcile(context.Background(), "b", false)
	if !left {
		t.Fatal("the app was not removed during its pass")
	}
	if got := appStateLeft(c, "b"); len(got) != 0 {
		t.Errorf("the removed app is left in %v", got)
	}
}

// TestPollOfARemovedAppLeavesNothing: an app that leaves just before its poll is
// booked gets no entry that stays, whether the poll runs or seagull stops first.
func TestPollOfARemovedAppLeavesNothing(t *testing.T) {
	for _, stops := range []bool{false, true} {
		c, a, _ := stateController(t)
		app, _ := c.appFor("b")
		mustReload(t, c, oneHost(a))
		if !c.pollDue(app) {
			t.Fatal("the poll is not booked")
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if stops {
			// No slot is free, so the poll never begins.
			for slots := c.hostSlots("b"); len(slots) < cap(slots); {
				slots <- struct{}{}
			}
			cancel()
		}
		c.reconcile(ctx, "b", false, true)
		if got := appStateLeft(c, "b"); len(got) != 0 {
			t.Errorf("seagull stops %v: the removed app is left in %v", stops, got)
		}
	}
}

// TestReadsMakeNoState: asking about an app makes no entry for it.
func TestReadsMakeNoState(t *testing.T) {
	c, _, _ := stateController(t)
	c.Store.Set(&model.AppStatus{App: "a", Host: "mock"})
	app, _ := c.appFor("a")
	c.Statuses()
	c.IsPaused("a")
	c.slotTook("a")
	c.needsLook("a")
	c.tearingDown("a")
	c.newApplyTries(app, true, true)
	c.clearPollQueued("a")
	if err := c.savePaused(); err != nil {
		t.Fatal(err)
	}
	if len(c.states) != 0 {
		t.Errorf("%d entries after reads only, want none", len(c.states))
	}
}

// TestBlockedPreviewHoldsNoHostDown: a preview whose app left the config fetches no
// more, so an outage it saw must not keep its repo host down: the last app that
// reads git again says the host is back.
func TestBlockedPreviewHoldsNoHostDown(t *testing.T) {
	c, a, b := stateController(t)
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	if err := c.previews.Put(preview.Entry{Name: "b-pr", App: "b", Branch: "main", Host: "mock", Project: "b-pr"}); err != nil {
		t.Fatal(err)
	}
	mustReload(t, c, oneHost(a, b))
	for _, name := range []string{"a", "b-pr"} {
		app, ok := c.appFor(name)
		if !ok {
			t.Fatalf("no app %s", name)
		}
		c.noteGit(app, true, "")
	}
	mustReload(t, c, oneHost(a))
	rec.evs = nil
	c.reconcile(context.Background(), "a", false, true)
	if n := kindsOf(rec.evs)[notify.GitBack]; n != 1 {
		t.Errorf("%d git-back notifications, want 1: %+v", n, rec.evs)
	}
}

// handedOverDraft has the draft web, deployed and published, and the config app of that
// name that took it over.
func handedOverDraft(t *testing.T) (c *Controller, base string, app config.App) {
	t.Helper()
	c, base = draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	app = config.App{Name: "web", Host: "mock", Repo: bareRepo(t), Ref: "main", Path: "compose.yaml"}
	publishTo(t, c, "web", app.Repo)
	mustReload(t, c, appCfg(base, app))
	if !c.handedOver("web") {
		t.Fatal("the app did not take the draft over")
	}
	return c, base, app
}

// fillAndSave gives web every field of its state, with its pause on disk.
func fillAndSave(t *testing.T, c *Controller) {
	t.Helper()
	c.mu.Lock()
	fillState(t, c.stateLocked("web"), passFields...)
	c.mu.Unlock()
	if err := c.savePaused(); err != nil {
		t.Fatal(err)
	}
}

// ofTheContainers is what stays when the settings of an app change, but for its
// repo's outage mark: its pause and what is known of its source.
var ofTheContainers = []string{"paused", "pollQueued", "gitDown", "gitDownHost", "goodRev", "lastDeploy", "looked", "unsettled", "muted"}

func wantState(t *testing.T, c *Controller, want []string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var got []string
	if s := c.states["web"]; s != nil {
		got = fieldsSet(s)
	}
	if !slices.Equal(got, want) {
		t.Errorf("web has %v, want %v", got, want)
	}
}

// TestDiscardKeepsStateOfItsApp: the app that owns a draft's containers keeps its
// pause and what it knows when the draft goes; an app that the draft blocked, or one
// that left meanwhile, gets nothing of the draft's.
func TestDiscardKeepsStateOfItsApp(t *testing.T) {
	const paused, none = `{"apps":["web"]}` + "\n", `{"apps":[]}` + "\n"
	ctx := context.Background()
	t.Run("owner", func(t *testing.T) {
		c, _, _ := handedOverDraft(t)
		fillAndSave(t, c)
		if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
			t.Fatal(err)
		}
		wantState(t, c, ofTheContainers)
		wantPausedFile(t, c, paused)
	})
	t.Run("blocked", func(t *testing.T) {
		c, base := draftController(t)
		createDraft(t, c, "web")
		writeDraft(t, c, "web", "compose.yaml", draftCompose1)
		mustReload(t, c, appCfg(base, config.App{Name: "web", Host: "mock", Repo: bareRepo(t), Ref: "main", Path: "compose.yaml"}))
		fillAndSave(t, c)
		if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
			t.Fatal(err)
		}
		wantState(t, c, []string{"pollQueued"})
		wantPausedFile(t, c, none)
	})
	t.Run("app that came", func(t *testing.T) {
		c, _ := draftController(t)
		createDraft(t, c, "web")
		fillAndSave(t, c)
		h := hang(c, "down", "web")
		done := make(chan error, 1)
		go func() { done <- c.DiscardDraft(ctx, "web", "web") }()
		waitHung(t, h)
		// As a reload leaves it that adds the app once the draft's entry is gone.
		app := config.App{Name: "web", Host: "mock", Repo: bareRepo(t), Ref: "main", Path: "compose.yaml"}
		c.mu.Lock()
		c.cfgApps, c.apps = []config.App{app}, []model.App{app.ToModel()}
		c.mu.Unlock()
		close(h.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		wantState(t, c, []string{"pollQueued"})
		wantPausedFile(t, c, none)
	})
	t.Run("owner that left", func(t *testing.T) {
		c, _, _ := handedOverDraft(t)
		fillAndSave(t, c)
		c.draftMu.Lock()
		done := make(chan error, 1)
		go func() { done <- c.DiscardDraft(ctx, "web", "web") }()
		waitUntil(t, "the discard", func() bool { return c.InFlight("web") })
		time.Sleep(20 * time.Millisecond) // it has read who owns the containers; if not, this is a plain discard
		c.mu.Lock()
		c.cfgApps = nil
		c.mu.Unlock()
		c.draftMu.Unlock()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if st, ok := c.Store.Get("web"); ok {
			t.Errorf("the app that left still has the status %+v", st)
		}
		wantState(t, c, nil)
		wantPausedFile(t, c, none)
	})
}

// TestReloadDuringADiscard: the app that owns a draft stays in the list between the end
// of the draft's entry and the end of the discard. A poll that ends then does not take
// its pause, and a move to another repo there drops what was the old one's.
func TestReloadDuringADiscard(t *testing.T) {
	c, _, app := handedOverDraft(t)
	fillAndSave(t, c)
	if !c.begin("web", "discard", false, true) {
		t.Fatal("web is busy")
	}
	if err := c.drafts.Delete("web"); err != nil {
		t.Fatal(err)
	}
	app.Repo = bareRepo(t)
	c.mu.Lock()
	c.cfgApps = []config.App{app}
	c.placeDrafts() // draftNames still has the name
	c.mu.Unlock()
	c.clearPollQueued("web")
	if a, ok := c.appFor("web"); !ok || a.Repo != app.Repo {
		t.Errorf("web is placed as %+v, %v", a, ok)
	}
	c.end("web")
	wantState(t, c, []string{"paused", "notConverged", "failed"}) // the discard drops the hold
}

// TestPollEndsDuringAnAction: a booked poll that ends while an action holds the app's
// slot leaves the app's state to the action's end.
func TestPollEndsDuringAnAction(t *testing.T) {
	c, a, _ := stateController(t)
	fillState(t, c.stateLocked("b"), passFields...)
	if !c.begin("b", "discard", false, true) {
		t.Fatal("b is busy")
	}
	apps := c.apps
	c.apps = []model.App{a.ToModel()} // out of the list for a moment
	c.clearPollQueued("b")
	c.apps = apps
	c.end("b")
	if !c.IsPaused("b") {
		t.Error("the app lost its pause")
	}
}

// TestHandedOverAppPollsAtOnce: changed settings make the app of a handed-over draft
// check at once.
func TestHandedOverAppPollsAtOnce(t *testing.T) {
	c, base, app := handedOverDraft(t)
	fillAndSave(t, c)
	app.Interval = config.Duration(time.Minute)
	mustReload(t, c, appCfg(base, app))
	wantState(t, c, ofTheContainers)
}

// TestQueuedSyncStaysByHand: a sync that a request queued stays one when an autoSync
// poll queues another behind it.
func TestQueuedSyncStaysByHand(t *testing.T) {
	c, _, _ := stateController(t)
	c.begin("a", "check", false, false)
	c.begin("a", "sync", true, true)
	c.begin("a", "sync", true, false)
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := c.peekLocked("a").pending; got != syncByHand {
		t.Errorf("queued sync = %v, want the one by hand", got)
	}
}

// TestPausedAppDropsWhatIsQueued: the replay of a paused app ends with its slot free,
// also when another sync was queued meanwhile.
func TestPausedAppDropsWhatIsQueued(t *testing.T) {
	c, _, _ := stateController(t)
	c.begin("a", "sync", false, true)
	c.begin("a", "sync", true, true)
	c.mu.Lock()
	c.stateLocked("a").paused = true
	c.mu.Unlock()
	c.queuedPass(context.Background(), "a", true)
	if c.InFlight("a") {
		t.Error("the slot went to the queued sync of a paused app")
	}
}
