package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/source"
)

// checkoutFixture is a controller on a mem host "mock" whose repos dir is
// under a temp dir, with a clock the test steps: advance moves it.
type checkoutFixture struct {
	t     *testing.T
	c     *Controller
	repos string
	mock  *mem.Runtime
	now   time.Time
}

func newCheckoutFixture(t *testing.T, apps ...config.App) *checkoutFixture {
	t.Helper()
	return newCheckoutFixtureAt(t, filepath.Join(t.TempDir(), "repos"), apps...)
}

// newCheckoutFixtureAt is newCheckoutFixture with its repos dir at repos (which
// may be reached through a symlink).
func newCheckoutFixtureAt(t *testing.T, repos string, apps ...config.App) *checkoutFixture {
	t.Helper()
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}
	c, err := New(cfg, repos)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f := &checkoutFixture{t: t, c: c, repos: repos, mock: mem.New(), now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	c.runtimes["mock"] = f.mock
	c.now = func() time.Time { return f.now }
	if err := os.MkdirAll(repos, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *checkoutFixture) advance(d time.Duration) { f.now = f.now.Add(d) }

// checkout makes a checkout dir called key under repos, with a file in it.
func (f *checkoutFixture) checkout(key string) string {
	f.t.Helper()
	dir := filepath.Join(f.repos, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	// Last written an hour before the fixture's clock: past checkoutQuiet.
	old := f.now.Add(-time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		f.t.Fatal(err)
	}
	return dir
}

// bind starts a container of project proj on the mock host that bind-mounts
// src into /data.
func (f *checkoutFixture) bind(proj, src string) {
	f.t.Helper()
	f.bindOn("mock", proj, src)
}

// bindOn is bind on host.
func (f *checkoutFixture) bindOn(host, proj, src string) {
	f.t.Helper()
	app := model.App{Name: proj, Host: host}
	cp := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Image: "busybox:1.37", Volumes: []string{src + ":/data:ro"}},
	}}
	if err := f.c.runtimes[host].Up(context.Background(), app, cp, filepath.Join(f.repos, "docker-compose.yml")); err != nil {
		f.t.Fatalf("up: %v", err)
	}
}

func (f *checkoutFixture) exists(dir string) bool {
	_, err := os.Lstat(dir)
	return err == nil
}

// cached is the orphan report the last scan cached, checkouts only.
func (f *checkoutFixture) cachedCheckouts() []model.Orphan {
	var out []model.Orphan
	for _, o := range cachedOrphans(f.c) {
		if o.Kind == "checkout" {
			out = append(out, o)
		}
	}
	return out
}

const (
	staleKey = "0123456789abcdef01234567"
	heldKey  = "89abcdef0123456789abcdef"
	ownedKey = "fedcba9876543210fedcba98"
	prevKey  = "aaaaaaaaaaaaaaaaaaaaaaaa"
)

// TestStaleCheckoutRemovedAfterSecondScan: an unused checkout is seen stale by
// the first background scan and removed by the first one a full interval later.
func TestStaleCheckoutRemovedAfterSecondScan(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(staleKey)

	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a stale checkout was removed by the first scan")
	}
	f.advance(30 * time.Second)
	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a stale checkout was removed before a full interval")
	}
	f.advance(30 * time.Second)
	f.c.scanOrphans(context.Background())
	if f.exists(dir) {
		t.Fatal("a stale checkout is still there one interval after it was first seen")
	}
	if got := f.cachedCheckouts(); len(got) != 0 {
		t.Errorf("removed checkout still listed: %+v", got)
	}
}

// TestHeldCheckoutStaysAndIsListed: a container binding a file in a stale
// checkout keeps the dir, and the report lists it with the container's project.
// Once the container is gone the dir is released and removed.
func TestHeldCheckoutStaysAndIsListed(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(heldKey)
	f.bind("web", filepath.Join(dir, "hello.txt"))

	f.c.scanOrphans(context.Background())
	f.advance(2 * time.Minute)
	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a checkout a container binds was removed")
	}
	want := []model.Orphan{{Host: "mock", Kind: "checkout", Name: dir, Project: "web"}}
	if got := f.cachedCheckouts(); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("held checkouts = %+v, want %+v", got, want)
	}

	if err := f.mock.Down(context.Background(), "web"); err != nil {
		t.Fatalf("down: %v", err)
	}
	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a checkout released by its container went at once, without the interval")
	}
	f.advance(time.Minute)
	f.c.scanOrphans(context.Background())
	if f.exists(dir) {
		t.Fatal("a released checkout was not removed")
	}
	if got := f.cachedCheckouts(); len(got) != 0 {
		t.Errorf("released checkout still listed: %+v", got)
	}
}

// TestOwnedCheckoutNeverTouched: a configured app's checkout and a preview's
// checkout are never removed nor listed, however long they sit.
func TestOwnedCheckoutNeverTouched(t *testing.T) {
	app := config.App{Name: "gitea", Host: "mock", Repo: "/nonexistent/gitea.git", Ref: "main", Path: "docker-compose.yml"}
	f := newCheckoutFixture(t, app)
	appKey := source.NewGit(f.repos).CheckoutKey(model.App{Name: "gitea", Repo: app.Repo, Ref: app.Ref, Host: "mock"})
	appDir := f.checkout(appKey)
	prevDir := f.checkout(prevKey)
	if err := f.c.previews.Put(preview.Entry{Name: "pr-1", App: "gitea", Host: "mock", Project: "pr-1", Checkout: prevKey}); err != nil {
		t.Fatalf("preview: %v", err)
	}

	for range 3 {
		f.c.scanOrphans(context.Background())
		f.advance(2 * time.Minute)
	}
	if !f.exists(appDir) || !f.exists(prevDir) {
		t.Fatal("an owned checkout was removed")
	}
	if got := f.cachedCheckouts(); len(got) != 0 {
		t.Errorf("owned checkouts listed: %+v", got)
	}
}

// TestCheckoutRemovedOnlyByBackgroundScan: a user-triggered orphan scan never
// removes a checkout, however long it is stale.
func TestCheckoutRemovedOnlyByBackgroundScan(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(staleKey)

	f.c.Orphans(context.Background())
	f.advance(5 * time.Minute)
	f.c.Orphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a user-triggered scan removed a checkout")
	}
	f.c.scanOrphans(context.Background())
	if f.exists(dir) {
		t.Fatal("the background scan did not remove a checkout stale for longer than an interval")
	}
}

// TestCheckoutNamesNotOurs: a name that is not a checkout key, a file named
// like one, and a symlink named like one are never touched.
func TestCheckoutNamesNotOurs(t *testing.T) {
	f := newCheckoutFixture(t)
	other := f.checkout("notes")
	upper := f.checkout("0123456789ABCDEF01234567")
	file := filepath.Join(f.repos, ownedKey)
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := f.checkout("target") // outside the key names: a real dir the link points at
	link := filepath.Join(f.repos, prevKey)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	for range 3 {
		f.c.scanOrphans(context.Background())
		f.advance(2 * time.Minute)
	}
	for _, p := range []string{other, upper, file, link, target} {
		if !f.exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if got := f.cachedCheckouts(); len(got) != 0 {
		t.Errorf("listed: %+v", got)
	}
}

// TestUnknownBindsRemoveNothing: a host whose bind list fails may hold any
// checkout, so nothing is removed that scan; what is known is still listed.
func TestUnknownBindsRemoveNothing(t *testing.T) {
	f := newCheckoutFixture(t)
	stale := f.checkout(staleKey)
	held := f.checkout(heldKey)
	f.bind("web", filepath.Join(held, "hello.txt"))
	f.c.scanOrphans(context.Background()) // a good scan first: the held dir is known
	f.c.runtimes["mock"] = failingBinds{f.mock}

	for range 3 {
		f.advance(2 * time.Minute)
		f.c.scanOrphans(context.Background())
	}
	if !f.exists(stale) {
		t.Error("a checkout was removed while a host's binds were unknown")
	}
	want := []model.Orphan{{Host: "mock", Kind: "checkout", Name: held, Project: "web"}}
	if got := f.cachedCheckouts(); len(got) != 1 || got[0] != want[0] {
		t.Errorf("known checkouts = %+v, want %+v", got, want)
	}
	if !f.c.OrphansIncomplete() {
		t.Error("a failed bind list not reported incomplete")
	}
}

// failingBinds is a mock host whose bind list fails.
type failingBinds struct{ *mem.Runtime }

func (failingBinds) AllBinds(context.Context) ([]model.Bind, error) {
	return nil, errors.New("daemon gone")
}

// TestFreshCheckoutKept: a checkout written within checkoutQuiet (a clone for
// a preview or app not registered yet) is not removed, however long ago a
// scan first found it unowned; once it has been quiet long enough it goes.
func TestFreshCheckoutKept(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(staleKey)
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, ".git"), f.now, f.now); err != nil {
		t.Fatal(err)
	}
	// Making .git touched the dir itself: put it back, so only .git is fresh.
	if old := f.now.Add(-time.Hour); os.Chtimes(dir, old, old) != nil {
		t.Fatal("chtimes")
	}
	f.c.scanOrphans(context.Background())
	f.advance(5 * time.Minute)
	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a checkout whose .git was written 5 minutes ago was removed")
	}
	f.advance(6 * time.Minute)
	f.c.scanOrphans(context.Background())
	if f.exists(dir) {
		t.Fatal("a checkout quiet for 11 minutes and stale for longer than an interval was not removed")
	}
}

// failingNets is a mock host whose network list fails; its binds work.
type failingNets struct{ *mem.Runtime }

func (failingNets) AllNetworks(context.Context) ([]model.Network, error) {
	return nil, errors.New("daemon busy")
}

// TestHeldCheckoutThroughSymlink: the repos dir is reached through a symlink
// (the state dir moved). A container binding the checkout, spelled with the
// link or with the real path, holds it: it stays and is listed.
func TestHeldCheckoutThroughSymlink(t *testing.T) {
	for _, spelling := range []string{"link", "real"} {
		t.Run(spelling, func(t *testing.T) {
			base := t.TempDir()
			realRepos := filepath.Join(base, "real", "repos")
			link := filepath.Join(base, "link")
			if err := os.MkdirAll(realRepos, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(base, "real"), link); err != nil {
				t.Fatal(err)
			}
			f := newCheckoutFixtureAt(t, filepath.Join(link, "repos"))
			dir := f.checkout(heldKey)
			src := filepath.Join(link, "repos", heldKey, "hello.txt")
			if spelling == "real" {
				src = filepath.Join(realRepos, heldKey, "hello.txt")
			}
			f.bind("web", src)

			for range 3 {
				f.c.scanOrphans(context.Background())
				f.advance(2 * time.Minute)
			}
			if !f.exists(dir) {
				t.Fatal("a checkout a container binds through a symlink was removed")
			}
			want := model.Orphan{Host: "mock", Kind: "checkout", Name: dir, Project: "web"}
			if got := f.cachedCheckouts(); len(got) != 1 || got[0] != want {
				t.Fatalf("held checkouts = %+v, want %+v", got, want)
			}
		})
	}
}

// TestBindOutsideReposDoesNotHold: a bind of a path that only contains the
// checkout's key, outside the repos dir, does not hold it.
func TestBindOutsideReposDoesNotHold(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(staleKey)
	f.bind("web", filepath.Join("/elsewhere", staleKey, "x"))

	for range 3 {
		f.c.scanOrphans(context.Background())
		f.advance(2 * time.Minute)
	}
	if f.exists(dir) {
		t.Fatal("a bind outside the repos dir held a stale checkout")
	}
	if got := f.cachedCheckouts(); len(got) != 0 {
		t.Errorf("removed checkout listed: %+v", got)
	}
}

// TestHeldCheckoutJoinsProjects: several projects binding one checkout give
// one entry on the host, naming them sorted.
func TestHeldCheckoutJoinsProjects(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(heldKey)
	f.bind("web", filepath.Join(dir, "hello.txt"))
	f.bind("api", dir)

	f.c.scanOrphans(context.Background())
	want := model.Orphan{Host: "mock", Kind: "checkout", Name: dir, Project: "api, web"}
	if got := f.cachedCheckouts(); len(got) != 1 || got[0] != want {
		t.Fatalf("held checkouts = %+v, want %+v", got, want)
	}
}

// TestHeldCheckoutOnEachHost: two hosts binding one checkout give one entry
// each.
func TestHeldCheckoutOnEachHost(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(heldKey)
	f.c.runtimes["other"] = mem.New()
	f.bind("web", dir)
	f.bindOn("other", "web", dir)

	f.c.scanOrphans(context.Background())
	want := []model.Orphan{
		{Host: "mock", Kind: "checkout", Name: dir, Project: "web"},
		{Host: "other", Kind: "checkout", Name: dir, Project: "web"},
	}
	if got := f.cachedCheckouts(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("held checkouts = %+v, want %+v", got, want)
	}
}

// TestCheckoutListedOnceWhenNetworksFail: a host whose network scan fails keeps
// its last entries, but a checkout its binds still show is listed once.
func TestCheckoutListedOnceWhenNetworksFail(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(heldKey)
	f.bind("web", dir)
	f.c.runtimes["mock"] = failingNets{f.mock}

	f.c.scanOrphans(context.Background())
	f.advance(2 * time.Minute)
	f.c.scanOrphans(context.Background())
	if got := f.cachedCheckouts(); len(got) != 1 {
		t.Fatalf("held checkouts = %+v, want one entry", got)
	}
	if !f.c.OrphansIncomplete() {
		t.Error("a failed network list not reported incomplete")
	}
}

// TestFreshDirKept: a checkout whose dir (not .git) was written within
// checkoutQuiet is kept, however long it is stale; once quiet it goes.
func TestFreshDirKept(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(staleKey)
	if err := os.Chtimes(dir, f.now, f.now); err != nil {
		t.Fatal(err)
	}
	f.c.scanOrphans(context.Background())
	f.advance(2 * time.Minute)
	f.c.scanOrphans(context.Background())
	if !f.exists(dir) {
		t.Fatal("a checkout whose dir was written 2 minutes ago was removed")
	}
	f.advance(11 * time.Minute)
	f.c.scanOrphans(context.Background())
	if f.exists(dir) {
		t.Fatal("a checkout quiet for 13 minutes was not removed")
	}
}

// inUseFixture is app gitea synced once, then with nothing running, so that a sync
// applies. Its own interval keeps the next polls from fetching.
func inUseFixture(t *testing.T) (f *checkoutFixture, app config.App, dir string) {
	t.Helper()
	app = config.App{Name: "gitea", Host: "mock", Repo: gitRepo(t, "app", pollLimitCompose), Ref: "main",
		Path: "docker-compose.yml", AutoSync: true, Interval: config.Duration(time.Hour)}
	f = newCheckoutFixture(t, app)
	f.now = time.Now()
	if st := f.c.Reconcile(context.Background(), "gitea", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync = %+v", st)
	}
	if err := f.mock.Down(context.Background(), "gitea"); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(f.repos, f.c.git.CheckoutKey(app.ToModel()))
	return f, app, dir
}

// age makes the last write of a checkout older than checkoutQuiet.
func (f *checkoutFixture) age(dir string) {
	f.t.Helper()
	old := f.now.Add(-2 * checkoutQuiet)
	for _, p := range []string{filepath.Join(dir, ".git"), dir} {
		if err := os.Chtimes(p, old, old); err != nil {
			f.t.Fatal(err)
		}
	}
}

// reload applies a config with the apps.
func (f *checkoutFixture) reload(apps ...config.App) {
	f.t.Helper()
	if _, err := f.c.Reload(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}, false); err != nil {
		f.t.Fatalf("reload: %v", err)
	}
}

// scans runs n background scans, two minutes apart.
func (f *checkoutFixture) scans(n int) {
	for range n {
		f.c.scanOrphans(context.Background())
		f.advance(2 * time.Minute)
	}
}

// TestCheckoutInUseKept: a reload removes or moves an app while something uses
// its checkout, which was last written long ago. The checkout stays until that has
// ended; the scans after it remove it.
func TestCheckoutInUseKept(t *testing.T) {
	for _, tc := range []struct {
		name  string
		op    string // the docker call that hangs
		moved bool   // the reload gives the app another ref; else it removes it
		use   func(ctx context.Context, c *Controller)
	}{
		{"poll, app removed", "up", false, func(ctx context.Context, c *Controller) { c.reconcile(ctx, "gitea", true, true) }},
		{"poll, app moved", "up", true, func(ctx context.Context, c *Controller) { c.reconcile(ctx, "gitea", true, true) }},
		{"queued sync", "up", false, func(ctx context.Context, c *Controller) {
			c.begin("gitea", "check", false, true)
			c.Reconcile(ctx, "gitea", true) // queued behind the check
			c.end("gitea")
			for c.InFlight("gitea") && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
			}
		}},
		{"stop", "stop", true, func(ctx context.Context, c *Controller) { c.Lifecycle(ctx, "gitea", "stop") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, app, dir := inUseFixture(t)
			fetched := f.c.peekLocked("gitea").fetchAt
			h := hang(f.c, tc.op, "")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() { defer close(done); tc.use(ctx, f.c) }()
			waitHung(t, h)
			f.c.mu.Lock()
			again := f.c.peekLocked("gitea").fetchAt
			f.c.mu.Unlock()
			if tc.name != "queued sync" && !again.Equal(fetched) { // a sync by hand fetches
				t.Error("it fetched: its checkout is not an old one")
			}
			f.age(dir)
			if tc.moved {
				app.Ref = "next"
				f.reload(app)
			} else {
				f.reload()
			}
			f.scans(4)
			if !f.exists(dir) {
				t.Error("the checkout was removed while it was in use")
			}
			close(h.release)
			waitClosed(t, "the use to end", done)
			f.age(dir)
			f.scans(1)
			if !f.exists(dir) {
				t.Error("the checkout went at the first scan after its use")
			}
			f.scans(1)
			if f.exists(dir) {
				t.Error("the checkout is still there after two scans")
			}
		})
	}
}

// panicRuntime panics when a pass reads the containers.
type panicRuntime struct{ *mem.Runtime }

func (panicRuntime) ListContainers(context.Context, string) ([]model.Container, error) {
	panic("list")
}

// TestCheckoutOwnedByNoDeadPass: a pass that panics, is refused or finds no app
// leaves no checkout owned.
func TestCheckoutOwnedByNoDeadPass(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *checkoutFixture)
	}{
		{"panic", func(t *testing.T, f *checkoutFixture) {
			setRuntime(f.c, panicRuntime{f.mock})
			defer setRuntime(f.c, f.mock)
			defer func() {
				if recover() == nil {
					t.Error("the pass did not panic")
				}
			}()
			f.c.Reconcile(ctx, "gitea", false)
		}},
		{"paused", func(t *testing.T, f *checkoutFixture) {
			if err := f.c.SetReconcilePaused("gitea", true); err != nil {
				t.Fatal(err)
			}
			f.c.Reconcile(ctx, "gitea", true)
		}},
		{"queued, then paused", func(t *testing.T, f *checkoutFixture) {
			f.c.begin("gitea", "check", false, true)
			f.c.Reconcile(ctx, "gitea", true)
			if err := f.c.SetReconcilePaused("gitea", true); err != nil {
				t.Fatal(err)
			}
			f.c.end("gitea")
			waitUntil(t, "the queued sync to be dropped", func() bool { return !f.c.InFlight("gitea") })
		}},
		{"shutdown", func(t *testing.T, f *checkoutFixture) {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			f.c.reconcile(ended, "gitea", true, true)
		}},
		{"unknown app", func(t *testing.T, f *checkoutFixture) { f.c.Reconcile(ctx, "ghost", true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, dir := inUseFixture(t)
			tc.run(t, f)
			f.c.mu.Lock()
			left := 0
			for _, s := range f.c.states {
				if s.slot != nil {
					left++
				}
			}
			f.c.mu.Unlock()
			if left != 0 {
				t.Errorf("%d slots left, want 0", left)
			}
			f.age(dir)
			f.reload()
			f.scans(2)
			if f.exists(dir) {
				t.Error("the checkout is still owned")
			}
		})
	}
}

// TestCheckoutUsedSinceTheScanKept: the check made at the moment of the removal
// refuses a checkout that is in use, and one that was used since the scan decided.
func TestCheckoutUsedSinceTheScanKept(t *testing.T) {
	f, app, dir := inUseFixture(t)
	f.age(dir)
	stale := func() bool { return f.c.stillStale(f.c.git, dir) }
	f.reload()
	f.scans(1) // a scan finds it stale
	if !stale() {
		t.Fatal("a checkout nothing uses is not stale")
	}
	f.reload(app)
	f.c.begin("gitea", "sync", false, true)
	f.c.slotApp("gitea")
	f.reload()
	f.c.mu.Lock()
	f.c.staleSince[dir] = f.now
	f.c.mu.Unlock()
	if stale() {
		t.Error("a checkout in use is stale")
	}
	f.c.slotApp("gitea") // the app is gone: the slot keeps the checkout it has
	if stale() {
		t.Error("the slot lost its checkout when its app left")
	}
	f.c.end("gitea")
	if !stale() {
		t.Error("a checkout whose use has ended is still owned")
	}

	f.reload(app)
	f.c.begin("gitea", "sync", false, true)
	f.c.slotApp("gitea")
	f.reload()
	f.c.end("gitea")
	if stale() {
		t.Error("a checkout used since the scan is removed by its decision")
	}
}

// TestCutCloneRemovedWithItsCheckout: what a killed first clone left goes like a
// stale checkout, with or without the checkout itself, and not while the clone
// is fresh.
func TestCutCloneRemovedWithItsCheckout(t *testing.T) {
	f := newCheckoutFixture(t)
	alone := f.checkout(staleKey + source.CloneSuffix)
	dir, beside := f.checkout(heldKey), f.checkout(heldKey+source.CloneSuffix)
	fresh := f.checkout(prevKey + source.CloneSuffix)
	later := f.now.Add(time.Hour)
	if err := os.Chtimes(fresh, later, later); err != nil {
		t.Fatal(err)
	}
	f.c.scanOrphans(context.Background())
	f.advance(2 * time.Minute)
	f.c.scanOrphans(context.Background())
	for _, d := range []string{alone, dir, beside} {
		if f.exists(d) {
			t.Errorf("%s is still there after the second scan", d)
		}
	}
	if !f.exists(fresh) {
		t.Error("a clone still being written was removed")
	}
}

// TestStaleTimerRestartsWhenOwnedAgain: a checkout owned by a scan and then
// unowned again needs a full interval stale again before it is removed.
func TestStaleTimerRestartsWhenOwnedAgain(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(prevKey)
	ctx := context.Background()

	f.c.scanOrphans(ctx) // first seen stale
	f.advance(30 * time.Second)
	if err := f.c.previews.Put(preview.Entry{Name: "pr-1", App: "gitea", Host: "mock", Project: "pr-1", Checkout: prevKey}); err != nil {
		t.Fatalf("preview: %v", err)
	}
	f.c.scanOrphans(ctx) // owned
	if err := f.c.previews.Delete("pr-1"); err != nil {
		t.Fatalf("delete preview: %v", err)
	}
	f.advance(30 * time.Second)
	f.c.scanOrphans(ctx) // unowned again: first seen now
	f.advance(30 * time.Second)
	f.c.scanOrphans(ctx) // half an interval since then
	if !f.exists(dir) {
		t.Fatal("a checkout unowned again was removed before a full interval")
	}
	f.advance(30 * time.Second)
	f.c.scanOrphans(ctx) // a full interval since then
	if f.exists(dir) {
		t.Fatal("a checkout stale again for a full interval was not removed")
	}
}

// TestStillStaleRechecksOwnersAndQuiet: the check under the key's lock refuses
// a checkout that an app or preview now owns, or that was written recently.
func TestStillStaleRechecksOwnersAndQuiet(t *testing.T) {
	f := newCheckoutFixture(t)
	dir := f.checkout(prevKey)
	g := f.c.git
	f.c.scanOrphans(context.Background()) // finds it stale
	if !f.c.stillStale(g, dir) {
		t.Fatal("an unowned, quiet checkout is not still stale")
	}
	if err := f.c.previews.Put(preview.Entry{Name: "pr-1", App: "gitea", Host: "mock", Project: "pr-1", Checkout: prevKey}); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if f.c.stillStale(g, dir) {
		t.Fatal("a checkout a preview owns is still stale")
	}
	if err := f.c.previews.Delete("pr-1"); err != nil {
		t.Fatalf("delete preview: %v", err)
	}
	if err := os.Chtimes(dir, f.now, f.now); err != nil {
		t.Fatal(err)
	}
	if f.c.stillStale(g, dir) {
		t.Fatal("a checkout written just now is still stale")
	}
}

// TestHeldCheckoutReposIsLink: repos itself links to a dir with another name;
// a bind spelled with the real path still holds the checkout.
func TestHeldCheckoutReposIsLink(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "cache")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repos := filepath.Join(base, "repos")
	if err := os.Symlink(realDir, repos); err != nil {
		t.Fatal(err)
	}
	f := newCheckoutFixtureAt(t, repos)
	dir := f.checkout(heldKey)
	f.bind("web", filepath.Join(realDir, heldKey, "hello.txt"))
	for range 3 {
		f.c.scanOrphans(context.Background())
		f.advance(2 * time.Minute)
	}
	if !f.exists(dir) {
		t.Fatal("a checkout bound through the repos link's real path was removed")
	}
}
