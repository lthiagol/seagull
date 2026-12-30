package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// shortBound is an injected limit that a hung call runs into.
const shortBound = 50 * time.Millisecond

// hungRuntime is a docker host that accepts the calls hangs picks and answers
// them only once release closes, or never: they end with their context. entered
// gets each one.
type hungRuntime struct {
	*mem.Runtime
	hangs   func(op, project string) bool
	entered chan string
	release chan struct{}
}

func (r *hungRuntime) wait(ctx context.Context, op, project string) error {
	if !r.hangs(op, project) {
		return nil
	}
	r.entered <- op
	select {
	case <-r.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *hungRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if err := r.wait(ctx, "list", project); err != nil {
		return nil, err
	}
	return r.Runtime.ListContainers(ctx, project)
}

func (r *hungRuntime) Down(ctx context.Context, project string) error {
	if err := r.wait(ctx, "down", project); err != nil {
		return err
	}
	return r.Runtime.Down(ctx, project)
}

func (r *hungRuntime) Stop(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	if err := r.wait(ctx, "stop", app.Name); err != nil {
		return err
	}
	return r.Runtime.Stop(ctx, app, proj, path, services)
}

func (r *hungRuntime) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	if err := r.wait(ctx, "up", app.Name); err != nil {
		return err
	}
	return r.Runtime.Up(ctx, app, proj, path)
}

func (r *hungRuntime) InspectImage(ctx context.Context, project, name string) (model.ImageInfo, error) {
	if err := r.wait(ctx, "image", project); err != nil {
		return model.ImageInfo{}, err
	}
	return r.Runtime.InspectImage(ctx, project, name)
}

// setRuntime replaces the runtime of the mock host.
func setRuntime(c *Controller, rt runtime.Runtime) {
	c.mu.Lock()
	c.runtimes["mock"] = rt
	c.mu.Unlock()
}

// hang makes the mock host hang on op for project ("" for every one).
func hang(c *Controller, op, project string) *hungRuntime {
	rt, _ := c.runtimeFor("mock")
	h := &hungRuntime{Runtime: rt.(*mem.Runtime), entered: make(chan string, 16), release: make(chan struct{}),
		hangs: func(o, p string) bool { return o == op && (project == "" || p == project) }}
	setRuntime(c, h)
	return h
}

// inTime fails the test when f does not return. Its context ends with the test,
// so that a call that hangs does not outlive it.
func inTime(t *testing.T, what string, f func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(ctx)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second): // it waits for a lock, not for its context
		}
		t.Fatalf("%s did not end", what)
	}
}

func waitHung(t *testing.T, h *hungRuntime) {
	t.Helper()
	select {
	case <-h.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the docker call never started")
	}
}

// loadAtOnce makes the load of app a take no time, so that a short limit is
// spent in docker and not on git.
func loadAtOnce(t *testing.T, c *Controller) {
	t.Helper()
	app, _ := c.appFor("a")
	proj, path, err := c.source.Load(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	c.source = loadedSource{proj, path}
}

// A stop on a host that hangs ends at the limit, says so, frees the app's slot
// and keeps the pause.
func TestHungLifecycleEndsAtItsLimit(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	loadAtOnce(t, c)
	c.actionTimeout = shortBound
	hang(c, "stop", "")
	var st *model.AppStatus
	inTime(t, "the stop", func(ctx context.Context) { st = c.Lifecycle(ctx, "a", "stop") })
	const want = "gave up after 50ms: context deadline exceeded; some containers may have stopped, so the app stays paused until you resume it"
	if st.Error != want || !st.Paused || st.ObserveFailed {
		t.Errorf("stop = %q, paused %v, observe failed %v; want %q, paused, no failed observe", st.Error, st.Paused, st.ObserveFailed, want)
	}
	if c.InFlight("a") {
		t.Error("the slot is still taken")
	}
}

// The limit is told in minutes, and only for an action that ran into it: not
// for one that failed by itself or that a shutdown ended.
func TestGaveUpText(t *testing.T) {
	c, _ := draftController(t)
	killed := errors.New("signal: killed")
	limit, cancel := context.WithCancelCause(context.Background())
	cancel(errActionLimit)
	if got := c.gaveUp(limit, killed); got.Error() != "gave up after 10 minutes: signal: killed" || !errors.Is(got, killed) {
		t.Errorf("at the limit: %v", got)
	}
	running, stop := c.withActionBound(context.Background())
	defer stop()
	if got := c.gaveUp(running, killed); got != killed {
		t.Errorf("before the limit: %v", got)
	}
	parent, end := context.WithCancel(context.Background())
	ended, stop2 := c.withActionBound(parent)
	defer stop2()
	end()
	if got := c.gaveUp(ended, killed); got != killed {
		t.Errorf("at a shutdown: %v", got)
	}
}

// lateStop is a runtime whose stop works, but takes all the time it has.
type lateStop struct{ *mem.Runtime }

func (r *lateStop) Stop(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	<-ctx.Done()
	return r.Runtime.Stop(context.WithoutCancel(ctx), app, proj, path, services)
}

func (r *lateStop) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.Runtime.ListContainers(ctx, project)
}

// The read after an action has its own time: a stop that used all of its own is
// not reported as a host that cannot be read.
func TestReadAfterActionHasItsOwnTime(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	loadAtOnce(t, c)
	c.actionTimeout = shortBound
	setRuntime(c, &lateStop{c.runtimes["mock"].(*mem.Runtime)})
	var st *model.AppStatus
	inTime(t, "the stop", func(ctx context.Context) { st = c.Lifecycle(ctx, "a", "stop") })
	if st.Error != "" || st.ObserveFailed || len(st.Live) != 1 || st.Live[0].State != "exited" {
		t.Errorf("stop = %+v, want its exited container", st)
	}
}

// The read after an action is bounded too.
func TestHungReadAfterActionEnds(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	c.scanTimeout = shortBound
	hang(c, "list", "")
	var st *model.AppStatus
	inTime(t, "the read after the stop", func(ctx context.Context) { st = c.Lifecycle(ctx, "a", "stop") })
	if st.Error != "observe after stop: context deadline exceeded" || !st.ObserveFailed || c.InFlight("a") {
		t.Errorf("stop = %+v, want a failed observe and a free slot", st)
	}
}

// A discard on a host that hangs ends at the limit and keeps the draft, which
// can be discarded later.
func TestHungDraftDiscardEndsAtItsLimit(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	c.actionTimeout = shortBound
	h := hang(c, "down", "")
	var err error
	inTime(t, "the discard", func(ctx context.Context) { err = c.DiscardDraft(ctx, "web", "web") })
	const want = "compose down web: gave up after 50ms: context deadline exceeded (the draft is kept)"
	if err == nil || err.Error() != want {
		t.Errorf("discard = %v, want %q", err, want)
	}
	if len(c.Drafts()) != 1 || c.InFlight("web") {
		t.Errorf("drafts %d, slot taken %v; want the draft kept and a free slot", len(c.Drafts()), c.InFlight("web"))
	}
	setRuntime(c, h.Runtime)
	if err := c.DiscardDraft(context.Background(), "web", "web"); err != nil || len(c.Drafts()) != 0 {
		t.Errorf("discard once docker answers = %v, %d drafts left", err, len(c.Drafts()))
	}
}

// expireEvents are the results of the preview's expiry events, newest first.
func expireEvents(c *Controller, name string) []string {
	var out []string
	for _, ev := range c.Store.Events(name, 50) {
		if ev.Action == expireAction {
			out = append(out, ev.Result+": "+ev.Summary)
		}
	}
	return out
}

// While the teardown of an expired preview hangs, another preview is polled and
// changed, the project stays claimed, and no second teardown starts. Once docker
// answers, one event tells the expiry.
func TestHungPreviewTeardownHoldsOnlyItsOwnSlot(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	var ahead atomic.Int64
	c.now = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	for branch, port := range map[string]string{"old": "8081", "new": "8082"} {
		commitBranch(t, env.repo, branch, map[string]string{"apps/web/docker-compose.yml": shopPort(port)})
		if _, err := c.CreatePreview(ctx, previewSpec(branch)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SetPreviewExpiry("web-old", "1h"); err != nil {
		t.Fatal(err)
	}
	ahead.Store(int64(2 * time.Hour))
	h := hang(c, "down", "web-old")
	c.expireDue(ctx)
	waitHung(t, h)

	inTime(t, "the poll of another preview", func(ctx context.Context) {
		if st := c.reconcile(ctx, "web-new", false, true); st == nil || st.Sync != model.SyncOutOfSync {
			t.Errorf("poll = %+v, want OutOfSync", st)
		}
	})
	inTime(t, "an expiry change", func(context.Context) {
		if err := c.SetPreviewExpiry("web-new", "24h"); err != nil {
			t.Errorf("of another preview: %v", err)
		}
		if err := c.SetPreviewExpiry("web-old", "24h"); err == nil || !strings.Contains(err.Error(), "is being removed") {
			t.Errorf("of the one that goes = %v, want a refusal", err)
		}
	})
	if left := c.takeProject("mock", "web-old", "other"); left != "web-old" {
		t.Errorf("owner of the project during the down = %q, want web-old", left)
	}

	booked := func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.expiring["web-old"]
	}
	first := booked()
	ahead.Add(int64(5 * time.Minute))
	c.expireDue(ctx)
	if got := booked(); !got.Equal(first) {
		t.Errorf("a second teardown was booked for %v while the first runs", got)
	}

	close(h.release)
	waitUntil(t, "the teardown", func() bool { return len(expireEvents(c, "web-old")) > 0 && !c.InFlight("web-old") })
	if got := expireEvents(c, "web-old"); len(got) != 1 || !strings.HasPrefix(got[0], "ok: ") {
		t.Errorf("expiry events = %q, want one ok", got)
	}
	if c.isPreview("web-old") || !c.isPreview("web-new") {
		t.Errorf("previews left = %+v, want web-new", c.Previews())
	}
}

// A teardown on a host that hangs ends at the limit, keeps the preview, and is
// tried again a minute after its end.
func TestHungPreviewTeardownEndsAtItsLimit(t *testing.T) {
	c, env := newPreviewEnv(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(context.Background(), previewSpec("x")); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPreviewExpiry("web-x", "1h"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	c.actionTimeout = shortBound
	hang(c, "down", "")
	inTime(t, "the teardown", func(ctx context.Context) { c.expirePreview(ctx, "web-x") })
	const want = "error: preview expiry failed, retrying: compose down web-x: gave up after 50ms: context deadline exceeded (the preview is kept)"
	if got := expireEvents(c, "web-x"); len(got) != 1 || got[0] != want {
		t.Errorf("events = %q, want %q", got, want)
	}
	if !c.isPreview("web-x") || c.InFlight("web-x") {
		t.Error("want the preview kept and its slot free")
	}
	if next := c.expiring["web-x"]; !next.Equal(now.Add(time.Minute)) {
		t.Errorf("next try at %v, want a minute from now", next)
	}
}

// A preview whose expiry was extended after the tick that found it passed stays,
// with nothing recorded, and its next expiry is not held back.
func TestExtendedPreviewIsNotTornDown(t *testing.T) {
	c, env := newPreviewEnv(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	commitBranch(t, env.repo, "x", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(context.Background(), previewSpec("x")); err != nil {
		t.Fatal(err)
	}
	for _, expire := range []string{"24h", ""} {
		c.expiring["web-x"] = now.Add(time.Minute) // as expireDue leaves it
		if err := c.SetPreviewExpiry("web-x", expire); err != nil {
			t.Fatal(err)
		}
		c.expirePreview(context.Background(), "web-x")
		if !c.isPreview("web-x") {
			t.Fatalf("expiry %q: the preview was removed", expire)
		}
		if got := expireEvents(c, "web-x"); len(got) != 0 {
			t.Errorf("expiry %q: events = %q, want none", expire, got)
		}
		if next, ok := c.expiring["web-x"]; ok || c.InFlight("web-x") {
			t.Errorf("expiry %q: still booked for %v, or its slot is taken", expire, next)
		}
	}
}

// The expiry of a preview that is gone meanwhile has nothing to tell.
func TestExpiryOfAGonePreviewRecordsNothing(t *testing.T) {
	c, _ := newPreviewEnv(t)
	c.expirePreview(context.Background(), "web-x")
	if got := expireEvents(c, "web-x"); len(got) != 0 {
		t.Errorf("events = %q, want none", got)
	}
	if _, _, err := c.removePreview(context.Background(), "web-x", discardAction); !errors.Is(err, preview.ErrNoPreview) {
		t.Errorf("removal = %v, want ErrNoPreview", err)
	}
}

// clashSetup is a draft web ready to seal with token, beside an app whose
// containers its clash check reads, and the config in effect.
func clashSetup(t *testing.T) (c *Controller, cfg *config.Config, token string) {
	t.Helper()
	other := config.App{Name: "other", Repo: gitRepo(t, "app", pausedCompose), Ref: "main", Path: "docker-compose.yml", Host: "mock"}
	c, base := draftController(t, other)
	cfg = &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}, {Name: "mock2", Runtime: "mem"}},
		Apps:   []config.App{other},
	}
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatal(err)
	}
	if st := c.Reconcile(context.Background(), "other", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync of other = %+v", st)
	}
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	createDraft(t, c, "side")
	pv, err := c.SealPreview(context.Background(), "web")
	if err != nil || pv.Token == "" {
		t.Fatalf("seal preview = %+v, %v", pv, err)
	}
	return c, cfg, pv.Token
}

// While the clash check of a draft waits for a host that hangs, a config reload
// and a write to another draft go on; and the check itself ends at its limit.
func TestHungClashCheckHoldsUpNothing(t *testing.T) {
	for name, run := range map[string]func(ctx context.Context, c *Controller, token string) error{
		"seal preview": func(ctx context.Context, c *Controller, _ string) error {
			_, err := c.SealPreview(ctx, "web")
			return err
		},
		"seal": func(ctx context.Context, c *Controller, token string) error {
			_, err := c.SealDraft(ctx, "web", token, "one")
			return err
		},
		"create": func(ctx context.Context, c *Controller, _ string) error {
			_, err := c.CreateDraft(ctx, model.DraftSpec{Name: "fresh", Host: "mock", From: "other"})
			return err
		},
	} {
		t.Run(name+" frees the lock", func(t *testing.T) {
			c, cfg, token := clashSetup(t)
			h := hang(c, "list", "other")
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- run(ctx, c, token) }()
			waitHung(t, h)
			free := make(chan struct{})
			go func() {
				defer close(free)
				if _, err := c.Reload(cfg, false); err != nil {
					t.Errorf("reload: %v", err)
				}
				if _, err := c.DraftWrite("side", "notes.txt", "x\n", ""); err != nil {
					t.Errorf("write to another draft: %v", err)
				}
			}()
			select {
			case <-free:
			case <-time.After(10 * time.Second):
				t.Error("a reload and another draft wait for the hung host")
			}
			cancel()
			<-done
			<-free
		})
		t.Run(name+" ends", func(t *testing.T) {
			c, _, token := clashSetup(t)
			c.scanTimeout = shortBound
			hang(c, "list", "other")
			var err error
			inTime(t, name, func(ctx context.Context) { err = run(ctx, c, token) })
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want the deadline", err)
			}
			if n := sealCount(t, c, "web"); n != 0 {
				t.Errorf("%d seals, want 0", n)
			}
		})
	}
}

// The name checks before a draft or preview is made are bounded as well.
func TestHungNameCheckEnds(t *testing.T) {
	c, _ := newPreviewEnv(t)
	c.scanTimeout = shortBound
	hang(c, "list", "")
	inTime(t, "the creates", func(ctx context.Context) {
		if _, err := c.CreateDraft(ctx, model.DraftSpec{Name: "fresh", Host: "mock"}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("draft: %v, want the deadline", err)
		}
		if _, err := c.CreatePreview(ctx, previewSpec("main")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("preview: %v, want the deadline", err)
		}
	})
}

// What changes while a seal checks for clashes counts: other files or another
// draft of the name are refused, and an autoSync change is kept.
func TestSealSeesChangesMadeDuringTheClashCheck(t *testing.T) {
	const changed = "changed since the preview"
	for name, tc := range map[string]struct {
		change  func(*testing.T, *Controller)
		wantErr string
	}{
		"file": {func(t *testing.T, c *Controller) { writeDraft(t, c, "web", "compose.yaml", draftCompose2) }, changed},
		"another draft": {func(t *testing.T, c *Controller) {
			ctx := context.Background()
			if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.CreateDraft(ctx, model.DraftSpec{Name: "web", Host: "mock2"}); err != nil {
				t.Fatal(err)
			}
			writeDraft(t, c, "web", "compose.yaml", draftCompose1)
		}, changed},
		"taken over": {func(_ *testing.T, c *Controller) {
			c.mu.Lock()
			c.owned["web"] = true
			c.mu.Unlock()
		}, "is now app web"},
		"autoSync": {func(t *testing.T, c *Controller) {
			if err := c.SetDraftAutoSync("web", true); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, token := clashSetup(t)
			h := hang(c, "list", "other")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := c.SealDraft(ctx, "web", token, "one")
				done <- err
			}()
			waitHung(t, h)
			tc.change(t, c)
			close(h.release)
			err := <-done
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || sealCount(t, c, "web") != 0 {
					t.Errorf("seal = %v with %d seals, want %q and none", err, sealCount(t, c, "web"), tc.wantErr)
				}
				return
			}
			if e, _ := c.drafts.Get("web"); err != nil || !e.AutoSync || e.Seals != 1 {
				t.Errorf("seal = %v, entry %+v; want one seal with autoSync kept", err, e)
			}
		})
	}
}

// An image read on a host that hangs ends.
func TestHungImageReadEnds(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	c.scanTimeout = shortBound
	hang(c, "image", "")
	inTime(t, "the image read", func(ctx context.Context) {
		if _, err := c.Image(ctx, "a", "a-web-1"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	})
}

// The check of the first app on a host that hangs ends: an add holds up the
// other config edits while it runs.
func TestHungAppCheckEnds(t *testing.T) {
	c, _ := draftController(t)
	c.scanTimeout = shortBound
	hang(c, "list", "")
	repo := gitRepo(t, "app", pausedCompose)
	inTime(t, "the check", func(ctx context.Context) {
		chk, err := c.CheckApp(ctx, model.AppSpec{Name: "blog", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "mock"})
		if err != nil || chk.OK || !strings.Contains(strings.Join(chk.Problems, "\n"), "deadline exceeded") {
			t.Errorf("check = %+v, %v; want a problem with the deadline", chk, err)
		}
	})
}

// Two creates of one name at the same time: only the first gets it, and a create
// that fails gives the name back.
func TestDraftAndPreviewNeverShareAName(t *testing.T) {
	c, env := newPreviewEnv(t)
	commitBranch(t, env.repo, "b", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	spec := model.PreviewSpec{App: "web", Branch: "b", Name: "p"}

	if err := c.reserveName("mock", "p"); err != nil { // a draft being made
		t.Fatal(err)
	}
	if _, err := c.CreatePreview(context.Background(), spec); err == nil || !strings.Contains(err.Error(), `name "p" is already`) {
		t.Errorf("preview of a reserved name = %v, want a refusal", err)
	}
	c.mu.Lock()
	c.releaseClaimLocked("p")
	c.mu.Unlock()

	if _, err := c.CreatePreview(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := c.addDraft(model.DraftSpec{Name: "p", Host: "mock"}, "empty", nil); err == nil || !strings.Contains(err.Error(), `name "p" is already`) {
		t.Errorf("draft of a preview's name = %v, want a refusal", err)
	}

	folder := c.draftFolder("q").Root
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := c.addDraft(model.DraftSpec{Name: "q", Host: "mock"}, "empty", nil); err == nil {
		t.Error("a draft was made over a folder that exists")
	}
	if owner, held := c.claimedBy("mock", "q"); held {
		t.Errorf("project q is still owned by %q", owner)
	}
}

// A host that hangs before anything is applied ends the pass at the check
// limit, for a sync as for a check, and the status says so.
func TestHungObserveEndsAtTheCheckLimit(t *testing.T) {
	for _, doSync := range []bool{false, true} {
		c, _, _, _ := pausedSetup(t)
		loadAtOnce(t, c)
		c.checkTimeout = shortBound
		hang(c, "list", "")
		var st *model.AppStatus
		inTime(t, "the pass", func(ctx context.Context) { st = c.Reconcile(ctx, "a", doSync) })
		const want = "gave up after 50ms: observe live state: context canceled"
		if st == nil || st.Sync != model.SyncError || st.Error != want {
			t.Errorf("sync %v = %+v, want the error %q", doSync, st, want)
		}
		if c.InFlight("a") {
			t.Errorf("sync %v: the slot is still taken", doSync)
		}
	}
}

// upSetup is app a with nothing deployed, on a host whose compose up hangs.
func upSetup(t *testing.T) (*Controller, *hungRuntime) {
	t.Helper()
	c, _, _, _ := pausedSetup(t)
	loadAtOnce(t, c)
	setRuntime(c, mem.New())
	return c, hang(c, "up", "")
}

// An apply goes on past the check limit, as a pull on a slow link needs.
func TestApplyOutlastsTheCheckLimit(t *testing.T) {
	c, h := upSetup(t)
	c.checkTimeout = 2 * shortBound
	var st *model.AppStatus
	inTime(t, "the sync", func(ctx context.Context) {
		done := make(chan struct{})
		go func() { defer close(done); st = c.Reconcile(ctx, "a", true) }()
		waitHung(t, h)
		select {
		case <-done:
		case <-time.After(3 * shortBound):
		}
		close(h.release)
		<-done
	})
	if st == nil || st.Sync != model.SyncSynced || st.Error != "" {
		t.Errorf("sync = %+v, want synced", st)
	}
}

// An apply that hangs ends at its own limit.
func TestHungApplyEndsAtItsLimit(t *testing.T) {
	c, _ := upSetup(t)
	c.applyTimeout = 2 * shortBound
	var st *model.AppStatus
	inTime(t, "the sync", func(ctx context.Context) { st = c.Reconcile(ctx, "a", true) })
	const want = "gave up after 100ms: apply: context deadline exceeded; next try at "
	if st == nil || st.Sync != model.SyncError || !strings.HasPrefix(st.Error, want) {
		t.Errorf("sync = %+v, want the error %q", st, want)
	}
}

// A stop of seagull ends an apply at once, and that is no time limit.
func TestStopEndsAnApplyAtOnce(t *testing.T) {
	c, h := upSetup(t)
	var st *model.AppStatus
	inTime(t, "the sync", func(ctx context.Context) {
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		go func() { waitHung(t, h); stop() }()
		st = c.Reconcile(ctx, "a", true)
	})
	const want = "apply: context canceled; next try at "
	if st == nil || !strings.HasPrefix(st.Error, want) {
		t.Errorf("sync = %+v, want the error %q", st, want)
	}
}

func TestPassLimits(t *testing.T) {
	if defaultCheckTimeout != 5*time.Minute || defaultApplyTimeout != 30*time.Minute {
		t.Errorf("a check has %v and an apply %v, want 5m and 30m", defaultCheckTimeout, defaultApplyTimeout)
	}
	if got := passLimit(defaultApplyTimeout).Error(); got != "gave up after 30 minutes" {
		t.Errorf("text = %q", got)
	}
}
