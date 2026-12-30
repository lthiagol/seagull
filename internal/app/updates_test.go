package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	orc "github.com/lthiagol/seagull/internal/sync"
	"github.com/lthiagol/seagull/internal/updates"
)

const (
	updDigestOld = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	updDigestNew = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// fakeUpdateRegistry serves tag lists and digests and counts the lookups. rate
// answers every tag list with a 429. hold, when set, keeps every tag list
// waiting until it is closed; entered signals the first wait.
type fakeUpdateRegistry struct {
	mu      sync.Mutex
	tags    map[string][]string
	digests map[string]string
	rate    bool
	calls   int
	hold    chan struct{}
	entered chan struct{}
}

func (f *fakeUpdateRegistry) Tags(_ context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	f.calls++
	hold, entered := f.hold, f.entered
	f.mu.Unlock()
	if hold != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rate {
		return nil, &updates.RateLimitError{RetryAfter: time.Hour}
	}
	return f.tags[repo], nil
}

func (f *fakeUpdateRegistry) Digest(_ context.Context, repo, tag string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	d, ok := f.digests[repo+":"+tag]
	if !ok {
		return "", updates.ErrNotFound
	}
	return d, nil
}

func (f *fakeUpdateRegistry) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeUpdateRegistry) setTags(repo string, tags ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags[repo] = tags
}

func updateEvents(c *Controller, app string) int {
	n := 0
	for _, ev := range c.Store.Events(app, 200) {
		if ev.Action == "update" {
			n++
		}
	}
	return n
}

// within runs f and fails the test when it does not return in time.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		f()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s blocked behind the update check", what)
	}
}

// TestUpdateCheckReportsOnce: a pinned tag with a newer patch shows on the
// status, records one app event and sends one ntfy update; a second check
// still shows it but reports nothing again.
func TestUpdateCheckReportsOnce(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}}}
	rec := &recordNotifier{}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithNotifier(rec), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "blog", true); st == nil || st.Desired == nil {
		t.Fatalf("reconcile = %+v, want a status with the desired state", st)
	}

	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	st, _ := c.Store.Get("blog")
	want := model.ServiceUpdate{Service: "web", Image: "nginx:1.27.1", Kind: "tag", Current: "1.27.1", Latest: "1.27.3"}
	if len(st.Updates) != 1 || st.Updates[0].Service != want.Service || st.Updates[0].Latest != want.Latest ||
		st.Updates[0].Kind != want.Kind || st.Updates[0].Current != want.Current {
		t.Fatalf("Updates = %+v, want %+v", st.Updates, want)
	}
	if n := updateEvents(c, "blog"); n != 1 {
		t.Errorf("update events = %d, want 1", n)
	}
	if len(rec.evs) != 1 || rec.evs[0].Kind != notify.Update {
		t.Fatalf("notifications = %+v, want one update", rec.evs)
	}
	if got := rec.evs[0].Summary; got != "svc web 1.27.1 → 1.27.3" {
		t.Errorf("summary = %q", got)
	}

	// A reconcile keeps the update on the status.
	c.Reconcile(ctx, "blog", false)
	if st, _ := c.Store.Get("blog"); len(st.Updates) != 1 {
		t.Errorf("reconcile dropped the updates: %+v", st.Updates)
	}

	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("second CheckUpdates: %v", err)
	}
	if n := updateEvents(c, "blog"); n != 1 {
		t.Errorf("update events after a second check = %d, want still 1", n)
	}
	if len(rec.evs) != 1 {
		t.Errorf("notifications after a second check = %d, want still 1", len(rec.evs))
	}
}

// TestUpdateCheckDisabled: the block off refuses a check and looks at nothing.
func TestUpdateCheckDisabled(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.3"}}}
	off := false
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	cfg.Updates = config.Updates{Enabled: &off}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Reconcile(context.Background(), "blog", true)
	if err := c.CheckUpdates(context.Background()); !errors.Is(err, model.ErrUpdatesDisabled) {
		t.Fatalf("CheckUpdates = %v, want ErrUpdatesDisabled", err)
	}
	if n := reg.count(); n != 0 {
		t.Errorf("registry lookups = %d, want none", n)
	}
}

// TestUpdateCheckSkipsMockDigests: a floating tag on the mock runtime has no
// real running digest, so nothing is looked up.
func TestUpdateCheckSkipsMockDigests(t *testing.T) {
	reg := &fakeUpdateRegistry{}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:latest", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Reconcile(context.Background(), "blog", true)
	if err := c.CheckUpdates(context.Background()); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if n := reg.count(); n != 0 {
		t.Errorf("registry lookups = %d, want none for a mock digest", n)
	}
}

// TestUpdateReloadSwitchesOff: a reload that turns the block off refuses the
// check and clears the updates; turning it on again wakes the loop.
func TestUpdateReloadSwitchesOff(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}}}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "blog", true)
	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}

	off := false
	cfg.Updates = config.Updates{Enabled: &off}
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if st, _ := c.Store.Get("blog"); len(st.Updates) != 0 {
		t.Errorf("updates after switching off = %+v, want none", st.Updates)
	}
	if err := c.CheckUpdates(ctx); !errors.Is(err, model.ErrUpdatesDisabled) {
		t.Errorf("CheckUpdates when off = %v, want ErrUpdatesDisabled", err)
	}

	cfg.Updates = config.Updates{}
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if len(c.updWake) != 1 {
		t.Error("a reload of the updates block did not wake the loop")
	}
	if err := c.CheckUpdates(ctx); err != nil {
		t.Errorf("CheckUpdates after switching on = %v", err)
	}
}

// TestUpdateCheckDoesNotStallController: while a registry lookup is held, a
// reconcile, a status read and a reload all complete.
func TestUpdateCheckDoesNotStallController(t *testing.T) {
	reg := &fakeUpdateRegistry{
		tags:    map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}},
		hold:    make(chan struct{}),
		entered: make(chan struct{}, 1),
	}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "blog", true)

	checked := make(chan error, 1)
	go func() { checked <- c.CheckUpdates(ctx) }()
	select {
	case <-reg.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the check never reached the registry")
	}

	within(t, "reconcile", func() { c.Reconcile(ctx, "blog", false) })
	within(t, "status read", func() { c.Statuses() })
	within(t, "reload", func() {
		if _, err := c.Reload(cfg, false); err != nil {
			t.Errorf("Reload: %v", err)
		}
	})

	close(reg.hold)
	select {
	case err := <-checked:
		if err != nil {
			t.Errorf("CheckUpdates = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check did not finish after release")
	}
	if st, _ := c.Store.Get("blog"); len(st.Updates) != 1 {
		t.Errorf("updates after the check = %+v, want the one tag update", st.Updates)
	}
}

// TestUpdateMajorReportedOnce: a new major that appears while the same-major
// update is already reported gets its own event and message, once.
func TestUpdateMajorReportedOnce(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}}}
	rec := &recordNotifier{}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithNotifier(rec), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "blog", true)
	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if n := updateEvents(c, "blog"); n != 1 || len(rec.evs) != 1 {
		t.Fatalf("first check: %d events, %d notifications; want 1 and 1", n, len(rec.evs))
	}

	reg.setTags("library/nginx", "1.27.1", "1.27.3", "2.0.1")
	cfg.Updates = config.Updates{AllowMajor: true}
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates after the major: %v", err)
	}
	if n := updateEvents(c, "blog"); n != 2 {
		t.Errorf("update events = %d, want 2 (the new major is its own)", n)
	}
	if len(rec.evs) != 2 || rec.evs[1].Kind != notify.Update {
		t.Fatalf("notifications = %+v, want the major as a second update", rec.evs)
	}
	if got := rec.evs[1].Summary; got != "svc web 1.27.1 → 2.0.1 (new major)" {
		t.Errorf("major summary = %q", got)
	}
	st, _ := c.Store.Get("blog")
	if len(st.Updates) != 1 || st.Updates[0].Latest != "1.27.3" || st.Updates[0].Major != "2.0.1" {
		t.Errorf("status updates = %+v, want Latest 1.27.3 and Major 2.0.1", st.Updates)
	}

	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("second CheckUpdates: %v", err)
	}
	if n := updateEvents(c, "blog"); n != 2 || len(rec.evs) != 2 {
		t.Errorf("after another check: %d events, %d notifications; want still 2 and 2", n, len(rec.evs))
	}
}

// TestUpdateCheckBackoffRefusesForced: after a 429 the registry's Retry-After
// holds, and a forced check (U, POST) says so and looks at nothing.
func TestUpdateCheckBackoffRefusesForced(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.3"}}, rate: true}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "blog", true)

	err = c.CheckUpdates(ctx)
	if !errors.Is(err, model.ErrUpdatesBackoff) || !strings.Contains(err.Error(), "next check after") {
		t.Fatalf("first CheckUpdates = %v, want the back-off with the next check time", err)
	}
	calls := reg.count()
	err = c.CheckUpdates(ctx)
	if !errors.Is(err, model.ErrUpdatesBackoff) {
		t.Errorf("forced CheckUpdates inside the back-off = %v, want ErrUpdatesBackoff", err)
	}
	if reg.count() != calls {
		t.Errorf("registry lookups inside the back-off: %d -> %d, want none", calls, reg.count())
	}
}

// hubNamed is the mock runtime under a docker name, so its running digests are
// compared with the registry (the mock's own digests are synthetic).
type hubNamed struct{ *mem.Runtime }

func (hubNamed) Name() string { return "docker" }

// TestUpdateRunningDigestsAllCounted: the running image's repo digests reach
// the check whole. A current digest among several means no update; a foreign
// repo's digest does not count.
func TestUpdateRunningDigestsAllCounted(t *testing.T) {
	cases := []struct {
		name    string
		running []string
		want    bool
	}{
		{"current among several", []string{"nginx@" + updDigestOld, "nginx@" + updDigestNew}, false},
		{"older only", []string{"nginx@" + updDigestOld}, true},
		{"foreign repo only", []string{"myreg/nginx@" + updDigestNew}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := &fakeUpdateRegistry{digests: map[string]string{"library/nginx:latest": updDigestNew}}
			cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:latest", "")))
			c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			c.Reconcile(ctx, "blog", true)
			base := c.runtimes["mock"].(*mem.Runtime)
			base.Images = map[string]model.ImageInfo{"nginx:latest": {Digest: tc.running[0], RepoDigests: tc.running}}
			c.runtimes["mock"] = hubNamed{base}

			if err := c.CheckUpdates(ctx); err != nil {
				t.Fatalf("CheckUpdates: %v", err)
			}
			st, _ := c.Store.Get("blog")
			if got := len(st.Updates) == 1; got != tc.want {
				t.Errorf("updates = %+v, want an update: %v", st.Updates, tc.want)
			}
		})
	}
}

// TestUpdateCheckPrunesOnlyWhenEveryAppHasState: until every configured app
// has a desired state, a check keeps the reported keys of images no app runs;
// once every app has passed, the check drops them.
func TestUpdateCheckPrunesOnlyWhenEveryAppHasState(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1"}}}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	cfg.Apps = append(cfg.Apps, config.App{Name: "shop", Repo: gitRepo(t, "shop", secretCompose("nginx:1.27.1", "")),
		Ref: "main", Path: "docker-compose.yml", Host: "mock"})
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	const stale = "ntfy nginx:0.9 → 2"
	c.updates.MarkNotified([]string{stale})

	if _, complete := c.observations(ctx); complete {
		t.Fatal("complete before any pass, want not complete")
	}
	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates before any pass: %v", err)
	}
	if fresh := c.updates.MarkNotified([]string{stale}); fresh[0] {
		t.Fatal("a check before every app passed dropped a reported key")
	}

	c.Reconcile(ctx, "blog", true)
	if _, complete := c.observations(ctx); complete {
		t.Fatal("complete with shop still without a pass, want not complete")
	}
	c.Reconcile(ctx, "shop", true)
	if _, complete := c.observations(ctx); !complete {
		t.Fatal("not complete after every app passed")
	}
	// A draft (no desired state yet) does not count; a config app does.
	c.mu.Lock()
	c.apps = append(c.apps, model.App{Name: "wip", Host: c.apps[0].Host})
	c.draftNames["wip"] = true
	c.mu.Unlock()
	if _, complete := c.observations(ctx); !complete {
		t.Fatal("an unsealed draft kept the run incomplete")
	}
	c.mu.Lock()
	delete(c.draftNames, "wip")
	c.mu.Unlock()
	if _, complete := c.observations(ctx); complete {
		t.Fatal("a config app with no status counted as complete")
	}
	c.mu.Lock()
	c.apps = c.apps[:len(c.apps)-1]
	c.mu.Unlock()
	if err := c.CheckUpdates(ctx); err != nil {
		t.Fatalf("CheckUpdates after every pass: %v", err)
	}
	if fresh := c.updates.MarkNotified([]string{stale}); !fresh[0] {
		t.Error("a complete check kept the key of an image no app runs")
	}
}

// twoUpdateApps is a controller with blog on nginx and shop on redis, each
// with a newer patch in the registry.
func twoUpdateApps(t *testing.T) (*Controller, *fakeUpdateRegistry) {
	t.Helper()
	reg := &fakeUpdateRegistry{tags: map[string][]string{
		"library/nginx": {"1.27.1", "1.27.3"}, "library/redis": {"7.4.1", "7.4.2"}}}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	cfg.Apps = append(cfg.Apps, config.App{Name: "shop", Repo: gitRepo(t, "shop", secretCompose("redis:7.4.1", "")),
		Ref: "main", Path: "docker-compose.yml", Host: "mock"})
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, reg
}

// latestOf is the one update an app's status shows ("" for none).
func latestOf(c *Controller, app string) string {
	st, ok := c.Store.Get(app)
	if !ok || len(st.Updates) != 1 {
		return ""
	}
	return st.Updates[0].Latest
}

// startLoop runs f until the test ends, and waits for it to return.
func startLoop(t *testing.T, f func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// TestStartChecksUpdatesAfterFirstPasses: a new install looks its images up
// once every app had its first pass, a paused app too.
func TestStartChecksUpdatesAfterFirstPasses(t *testing.T) {
	c, reg := twoUpdateApps(t)
	if err := c.SetReconcilePaused("shop", true); err != nil {
		t.Fatalf("pause: %v", err)
	}
	startLoop(t, c.Start)
	waitUntil(t, "the updates of both apps", func() bool {
		return latestOf(c, "blog") == "1.27.3" && latestOf(c, "shop") == "7.4.2"
	})
	if n := reg.count(); n != 2 {
		t.Errorf("registry lookups = %d, want 2", n)
	}
}

// TestUpdateLoopWaitsForEveryApp: with one app still without a pass the loop
// does not check; its pass lets the check run, with both images.
func TestUpdateLoopWaitsForEveryApp(t *testing.T) {
	c, reg := twoUpdateApps(t)
	c.Reconcile(context.Background(), "blog", true)
	startLoop(t, c.updateLoop)
	c.Reconcile(context.Background(), "shop", true)
	waitUntil(t, "the updates of both apps", func() bool {
		return latestOf(c, "blog") == "1.27.3" && latestOf(c, "shop") == "7.4.2"
	})
	if n := reg.count(); n != 2 {
		t.Errorf("registry lookups = %d, want 2", n)
	}
}

// TestUpdateLoopStopsWaiting: an app that never ends its first pass holds the
// check only until the limit.
func TestUpdateLoopStopsWaiting(t *testing.T) {
	c, reg := twoUpdateApps(t)
	c.firstPassWait = 20 * time.Millisecond
	c.Reconcile(context.Background(), "blog", true)
	startLoop(t, c.updateLoop)
	waitUntil(t, "the update of blog", func() bool { return latestOf(c, "blog") == "1.27.3" })
	if n := reg.count(); n != 1 {
		t.Errorf("registry lookups = %d, want 1", n)
	}
}

// TestUpdateCheckUnreachableHost: an app on a host that did not answer had its
// pass, so nothing waits for it, but the check is not complete without its
// containers.
func TestUpdateCheckUnreachableHost(t *testing.T) {
	c, _ := twoUpdateApps(t)
	ctx := context.Background()
	c.Reconcile(ctx, "blog", true)
	c.Reconcile(ctx, "shop", true)
	st, _ := c.Store.Get("shop")
	st.Sync, st.ObserveFailed, st.Live = model.SyncError, true, nil
	c.putStatus(st)

	if !c.allPassed() {
		t.Error("the app on the unreachable host does not count as passed")
	}
	obs, complete := c.observations(ctx)
	if complete || len(obs) != 2 {
		t.Errorf("observations = %d, complete %v; want 2, not complete", len(obs), complete)
	}
	for _, o := range obs {
		if o.Unseen != (o.App == "shop") {
			t.Errorf("%s Unseen = %v, want it on shop only", o.App, o.Unseen)
		}
	}
}

// TestUpdateLoopWithoutApps: a start with no apps does not use up the day's
// check. The first app added is looked up after its first pass.
func TestUpdateLoopWithoutApps(t *testing.T) {
	reg := &fakeUpdateRegistry{tags: map[string][]string{"library/nginx": {"1.27.1", "1.27.3"}}}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:1.27.1", "")))
	c, err := New(&config.Config{Hosts: cfg.Hosts}, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	startLoop(t, c.updateLoop)
	// Taking the wake means that the loop is past its first look.
	c.updWake <- struct{}{}
	waitUntil(t, "the loop to look once", func() bool { return len(c.updWake) == 0 })

	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	waitUntil(t, "the loop to see the reload", func() bool { return len(c.updWake) == 0 })
	c.Reconcile(context.Background(), "blog", true)
	waitUntil(t, "the update of the added app", func() bool { return latestOf(c, "blog") == "1.27.3" })
}

// TestUpdateLoopStoppedWhileWaiting: a stop before every app had its first pass
// runs no check, so the next start still has one due.
func TestUpdateLoopStoppedWhileWaiting(t *testing.T) {
	c, reg := twoUpdateApps(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.updateLoop(ctx)
	if !c.updates.Due(24 * time.Hour) {
		t.Error("the stopped loop used up the check")
	}
	if n := reg.count(); n != 0 {
		t.Errorf("registry lookups = %d, want none", n)
	}
}

// inspectHook is hubNamed with a hook that runs before each image inspect; its
// error fails the inspect.
type inspectHook struct {
	hubNamed
	before func() error
}

func (r inspectHook) InspectImage(ctx context.Context, project, name string) (model.ImageInfo, error) {
	if err := r.before(); err != nil {
		return model.ImageInfo{}, err
	}
	return r.hubNamed.InspectImage(ctx, project, name)
}

// brokenBindState cannot read the saved bind hashes, which ends a pass before
// it looks at the containers.
type brokenBindState struct{ orc.BindStateStore }

func (brokenBindState) LoadBindHashes(string) (map[string]string, error) {
	return nil, errors.New("unreadable")
}

// floatingApp is blog running an old nginx:latest on a runtime whose inspects
// call *before first.
func floatingApp(t *testing.T) (c *Controller, reg *fakeUpdateRegistry, before *func() error) {
	t.Helper()
	reg = &fakeUpdateRegistry{digests: map[string]string{"library/nginx:latest": updDigestNew}}
	cfg := secretSyncConfig("blog", gitRepo(t, "app", secretCompose("nginx:latest", "")))
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(reg))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.Reconcile(context.Background(), "blog", true)
	base := c.runtimes["mock"].(*mem.Runtime)
	base.Images = map[string]model.ImageInfo{"nginx:latest": {RepoDigests: []string{"nginx@" + updDigestOld}}}
	hook := func() error { return nil }
	c.runtimes["mock"] = inspectHook{hubNamed{base}, func() error { return hook() }}
	return c, reg, &hook
}

// TestUpdateKeptWhenContainersNotRead: a check that could not read a container
// keeps the update it knows, and is not complete, so another follows soon.
func TestUpdateKeptWhenContainersNotRead(t *testing.T) {
	cases := map[string]func(t *testing.T, c *Controller, before *func() error){
		"the inspect fails": func(_ *testing.T, _ *Controller, before *func() error) {
			*before = func() error { return errors.New("inspect failed") }
		},
		"the pass failed before it looked": func(t *testing.T, c *Controller, _ *func() error) {
			c.bindState = brokenBindState{c.bindState}
			st := c.Reconcile(context.Background(), "blog", false)
			if st.Desired == nil || st.Error == "" || st.ObserveFailed || len(st.Live) != 0 {
				t.Fatalf("status = %+v, want an error with a desired state and no containers", st)
			}
		},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c, _, before := floatingApp(t)
			if err := c.CheckUpdates(ctx); err != nil {
				t.Fatalf("CheckUpdates: %v", err)
			}
			if got := latestOf(c, "blog"); got != "222222222222" {
				t.Fatalf("update = %q, want 222222222222 to start with", got)
			}
			fail(t, c, before)
			if obs, complete := c.observations(ctx); complete || len(obs) != 1 || !obs[0].Unseen {
				t.Errorf("observations = %+v, complete %v; want one Unseen, not complete", obs, complete)
			}
			if err := c.CheckUpdates(ctx); err != nil {
				t.Fatalf("second CheckUpdates: %v", err)
			}
			if got := latestOf(c, "blog"); got != "222222222222" {
				t.Errorf("update after the check = %q, want it kept", got)
			}
		})
	}
}

// TestUpdateCheckStoppedWhileReading: a stop while the digests are read starts
// no run, so the next start still has a check due.
func TestUpdateCheckStoppedWhileReading(t *testing.T) {
	c, reg, before := floatingApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	*before = func() error { cancel(); return ctx.Err() }
	c.maybeCheckUpdates(ctx)
	if ctx.Err() == nil {
		t.Fatal("the check read no digest")
	}
	if !c.updates.Due(24 * time.Hour) {
		t.Error("the stopped check used up the day's check")
	}
	if n := reg.count(); n != 0 {
		t.Errorf("registry lookups = %d, want none", n)
	}
}

// TestUpdateCheckClientLeaves: a forced check whose client goes away while the
// digests are read says so and leaves the saved answers as they were.
func TestUpdateCheckClientLeaves(t *testing.T) {
	c, _, before := floatingApp(t)
	if err := c.CheckUpdates(context.Background()); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	path := filepath.Join(c.stateDir, "updates.json")
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	*before = func() error { cancel(); return ctx.Err() }
	if err := c.CheckUpdates(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("CheckUpdates = %v, want context.Canceled", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(saved) {
		t.Errorf("saved answers changed:\n%s\nwant\n%s", after, saved)
	}
	if got := latestOf(c, "blog"); got != "222222222222" {
		t.Errorf("update = %q, want it kept", got)
	}
}

// TestForcedCheckWithoutApps: U with no apps is no error, and leaves the day's
// check for the first app.
func TestForcedCheckWithoutApps(t *testing.T) {
	c, err := New(&config.Config{
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Drafts: config.Drafts{Dir: filepath.Join(t.TempDir(), "drafts")},
	}, filepath.Join(t.TempDir(), "git"), WithUpdateRegistry(&fakeUpdateRegistry{}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.CheckUpdates(context.Background()); err != nil {
		t.Fatalf("CheckUpdates: %v", err)
	}
	if !c.updates.Due(24 * time.Hour) {
		t.Error("a check with no apps used up the day's check")
	}

	// With only a draft the person still gets the check that was asked for.
	if _, err := c.CreateDraft(context.Background(), model.DraftSpec{Name: "sketch", Host: "mock", Starter: "minimal"}); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if err := c.CheckUpdates(context.Background()); err != nil {
		t.Fatalf("CheckUpdates with a draft: %v", err)
	}
	if c.updates.Due(24 * time.Hour) {
		t.Error("the check asked for with only a draft did not run")
	}
	if _, complete := c.observations(context.Background()); complete {
		t.Error("a check with only a draft counts as complete: the first app would wait a day")
	}
}
