package app

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// fetchCompose is the test repo's compose file with web on the given tag.
func fetchCompose(tag string) string {
	return strings.Replace(reloadCompose, "busybox:1.37", "busybox:"+tag, 1)
}

// fetchController has app "a" of a local repo, with a git interval of its own
// (a local repo without one is fetched on every check), synced once.
func fetchController(t *testing.T, interval time.Duration) (*Controller, config.App, string) {
	t.Helper()
	repo := gitRepo(t, "app", fetchCompose("1.37"))
	app := reloadApp("a", repo)
	app.Interval = config.Duration(interval)
	c, err := New(oneHost(app), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if st := c.Reconcile(context.Background(), "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	return c, app, repo
}

func oneHost(apps ...config.App) *config.Config {
	return &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}
}

// fetchedAgo sets an app's last fetch to d ago.
func fetchedAgo(c *Controller, name string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stateLocked(name).fetchAt = time.Now().Add(-d)
}

func hasFetchClock(c *Controller, name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.peekLocked(name).fetchAt.IsZero()
}

// desiredImage is the image the pass wanted for web.
func desiredImage(t *testing.T, st *model.AppStatus) string {
	t.Helper()
	if st == nil || st.Error != "" || st.Desired == nil {
		t.Fatalf("pass = %+v, want a loaded status", st)
	}
	return st.Desired.Services["web"].Image
}

// TestCheckFetchesOncePerGitInterval: a check inside the git interval does not
// see a pushed commit, one after it does, and a manual pass always does.
func TestCheckFetchesOncePerGitInterval(t *testing.T) {
	ctx := context.Background()
	c, _, repo := fetchController(t, time.Hour)
	poll := func() string {
		t.Helper()
		return desiredImage(t, c.reconcile(ctx, "a", false, true))
	}
	fetchedAgo(c, "a", 0)
	commitCompose(t, repo, fetchCompose("1.38"))
	if got := poll(); got != "busybox:1.37" {
		t.Fatalf("check straight after a fetch wants %s, want the fetched busybox:1.37", got)
	}
	// The tolerance is half a check period: 15s.
	fetchedAgo(c, "a", time.Hour-20*time.Second)
	if got := poll(); got != "busybox:1.37" {
		t.Fatalf("check 20s before the interval ends wants %s, want busybox:1.37", got)
	}
	fetchedAgo(c, "a", time.Hour-10*time.Second)
	if got := poll(); got != "busybox:1.38" {
		t.Fatalf("check at the end of the interval wants %s, want the pushed busybox:1.38", got)
	}
	commitCompose(t, repo, fetchCompose("1.39"))
	if got := poll(); got != "busybox:1.38" {
		t.Fatalf("the check after the fetch wants %s, want busybox:1.38: the fetch was not booked", got)
	}
	if got := desiredImage(t, c.Reconcile(ctx, "a", false)); got != "busybox:1.39" {
		t.Fatalf("manual check wants %s, want the pushed busybox:1.39", got)
	}
}

// TestCheckWithoutFetchHeals: between fetches a removed container is reported,
// and with autoSync it is started again from the last fetched commit.
func TestCheckWithoutFetchHeals(t *testing.T) {
	ctx := context.Background()
	c, _, repo := fetchController(t, time.Hour)
	fetchedAgo(c, "a", 0)
	commitCompose(t, repo, fetchCompose("1.38"))
	rt := c.runtimes["mock"].(*mem.Runtime)
	if err := rt.Down(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", false, true); st == nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("check of a removed container = %+v, want OutOfSync", st)
	}
	st := c.reconcile(ctx, "a", true, true)
	if st == nil || st.Sync != model.SyncSynced || st.Health != model.HealthHealthy || len(st.Applied) == 0 {
		t.Fatalf("autoSync check = %+v, want it applied, Synced and Healthy", st)
	}
	live, err := rt.ListContainers(ctx, "a")
	if err != nil || len(live) != 1 || live[0].Image != "busybox:1.37" {
		t.Fatalf("containers after the heal = %+v (%v), want web on the fetched busybox:1.37", live, err)
	}
}

// TestCheckWithoutFetchResetsEdits: a compose file edited in the checkout is
// never deployed by a check that does not fetch.
func TestCheckWithoutFetchResetsEdits(t *testing.T) {
	ctx := context.Background()
	c, _, _ := fetchController(t, time.Hour)
	fetchedAgo(c, "a", 0)
	a, _ := c.appFor("a")
	file := filepath.Join(c.git.CacheDir, c.git.CheckoutKey(a), "docker-compose.yml")
	if err := os.WriteFile(file, []byte(fetchCompose("6.66")), 0o644); err != nil {
		t.Fatal(err)
	}
	st := c.reconcile(ctx, "a", true, true)
	if got := desiredImage(t, st); got != "busybox:1.37" || len(st.Applied) != 0 {
		t.Fatalf("check wants %s and applied %v, want busybox:1.37 and nothing", got, st.Applied)
	}
	if b, _ := os.ReadFile(file); string(b) != fetchCompose("1.37") {
		t.Errorf("checkout file = %q, want the git content", b)
	}
}

// TestFailedLoadFetchesAgain: after a load that failed, for an outage or a
// broken compose file, the next check fetches, whatever the interval.
func TestFailedLoadFetchesAgain(t *testing.T) {
	ctx := context.Background()
	c, _, repo := fetchController(t, time.Hour)
	dir := strings.TrimPrefix(repo, "file://")

	fetchedAgo(c, "a", 2*time.Hour)
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", false, true); st == nil || len(st.Warnings) != 1 || !strings.HasPrefix(st.Warnings[0], "git fetch failed") {
		t.Fatalf("outage check = %+v, want the fetch warning", st)
	}
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	commitCompose(t, repo, fetchCompose("1.38"))
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.38" {
		t.Fatalf("check after the outage wants %s, want the pushed busybox:1.38", got)
	}

	fetchedAgo(c, "a", 2*time.Hour)
	commitCompose(t, repo, "services: [\n")
	if st := c.reconcile(ctx, "a", false, true); st == nil || st.Sync != model.SyncError {
		t.Fatalf("check of a broken compose file = %+v, want an error", st)
	}
	commitCompose(t, repo, fetchCompose("1.39"))
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.39" {
		t.Fatalf("check after the fix wants %s, want busybox:1.39", got)
	}
}

// TestGitIntervalPrecedence: the app's own interval, else the config's, else
// 30 minutes; a reload's new global value counts at once, without a new poll.
func TestGitIntervalPrecedence(t *testing.T) {
	if DefaultInterval != 30*time.Minute || CheckInterval != 30*time.Second {
		t.Fatalf("defaults = %v, %v; want 30m and 30s", DefaultInterval, CheckInterval)
	}
	plain := reloadApp("plain", "https://git.example.com/plain.git")
	own := reloadApp("own", "https://git.example.com/own.git")
	own.Interval = config.Duration(10 * time.Minute)
	cfg := oneHost(plain, own)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	// check pins the interval of an app at which a poll starts to fetch.
	check := func(name string, want time.Duration) {
		t.Helper()
		a, _ := c.appFor(name)
		fetchedAgo(c, name, want-time.Minute)
		if c.bookFetch(a, true) {
			t.Errorf("%s fetches a minute before its %v interval ends", name, want)
		}
		fetchedAgo(c, name, want)
		if !c.bookFetch(a, true) {
			t.Errorf("%s does not fetch after its %v interval", name, want)
		}
	}
	check("plain", 30*time.Minute)
	check("own", 10*time.Minute)

	next := *cfg
	next.Interval = config.Duration(2 * time.Hour)
	c.mu.Lock()
	c.stateLocked("plain").pollAt = time.Now()
	c.mu.Unlock()
	if _, err := c.Reload(&next, false); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	polled := !c.peekLocked("plain").pollAt.IsZero()
	c.mu.Unlock()
	if !polled || !hasFetchClock(c, "plain") {
		t.Error("a new global interval dropped the app's clocks")
	}
	check("plain", 2*time.Hour)
	check("own", 10*time.Minute)

	if c, err = New(&next, filepath.Join(t.TempDir(), "git")); err != nil {
		t.Fatal(err)
	}
	check("plain", 2*time.Hour)
}

// TestCheckPeriod: containers are checked every 30s, or at the git interval
// when that is shorter, and then every check fetches.
func TestCheckPeriod(t *testing.T) {
	slow := reloadApp("slow", "https://git.example.com/slow.git")
	fast := reloadApp("fast", "https://git.example.com/fast.git")
	fast.Interval = config.Duration(10 * time.Second)
	c, err := New(oneHost(slow, fast), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	for name, period := range map[string]time.Duration{"slow": 30 * time.Second, "fast": 10 * time.Second} {
		a, _ := c.appFor(name)
		for ago, want := range map[time.Duration]bool{period - 2*time.Second: false, period: true} {
			c.mu.Lock()
			c.stateLocked(name).pollAt = time.Now().Add(-ago)
			c.mu.Unlock()
			if got := c.pollDue(a); got != want {
				t.Errorf("%s due %v after its last poll = %v, want %v", name, ago, got, want)
			}
			c.clearPollQueued(name)
		}
	}
	a, _ := c.appFor("fast")
	fetchedAgo(c, "fast", 0)
	if !c.bookFetch(a, true) {
		t.Error("a check of an app on a 10s interval did not fetch")
	}
}

// TestLocalRepoFetchesOnEveryCheck: a repo on this machine is fetched by every
// check, whatever the global interval, unless the app sets its own.
func TestLocalRepoFetchesOnEveryCheck(t *testing.T) {
	repo := gitRepo(t, "app", fetchCompose("1.37"))
	cfg := oneHost(reloadApp("a", repo))
	cfg.Interval = config.Duration(time.Hour)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c.Reconcile(ctx, "a", true)
	fetchedAgo(c, "a", 0)
	commitCompose(t, repo, fetchCompose("1.38"))
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.38" {
		t.Fatalf("check wants %s, want the committed busybox:1.38", got)
	}
}

// TestFirstFetchBooksTheOffset: the fetch after an app's first falls at its
// offset in the git interval, so apps started together spread out.
func TestFirstFetchBooksTheOffset(t *testing.T) {
	c, err := New(oneHost(reloadApp("a", "https://git.example.com/a.git"), reloadApp("b", "https://git.example.com/b.git")),
		filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		a, _ := c.appFor(name)
		if !c.bookFetch(a, true) {
			t.Fatalf("%s: the first check does not fetch", name)
		}
		want := pollOffset(a, DefaultInterval)
		if want < CheckInterval {
			want += DefaultInterval
		}
		c.mu.Lock()
		got := time.Until(c.peekLocked(name).fetchAt.Add(DefaultInterval))
		c.mu.Unlock()
		if d := got - want; d < -time.Second || d > time.Second {
			t.Errorf("%s: next fetch in %v, want its offset %v", name, got, want)
		}
	}
}

// TestReloadSourceChangeFetchesAtOnce: an app moved to another repo and back has
// its old checkout still; the next check fetches rather than deploying it.
func TestReloadSourceChangeFetchesAtOnce(t *testing.T) {
	ctx := context.Background()
	c, app, repo := fetchController(t, time.Hour)
	other := app
	other.Repo = gitRepo(t, "other", fetchCompose("2.0"))
	if _, err := c.Reload(oneHost(other), false); err != nil {
		t.Fatal(err)
	}
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:2.0" {
		t.Fatalf("check after the move wants %s, want the new repo's busybox:2.0", got)
	}
	fetchedAgo(c, "a", 0)
	commitCompose(t, repo, fetchCompose("1.38"))
	if _, err := c.Reload(oneHost(app), false); err != nil {
		t.Fatal(err)
	}
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.38" {
		t.Fatalf("check after the move back wants %s, want the repo's current busybox:1.38", got)
	}
}

// duringLoad runs do once, at the end of the first load.
type duringLoad struct {
	*fetchLogSource
	do func()
}

func (s *duringLoad) Load(ctx context.Context, app model.App) (*model.ComposeProject, string, error) {
	proj, path, err := s.fetchLogSource.Load(ctx, app)
	if do := s.do; do != nil {
		s.do = nil
		do()
	}
	return proj, path, err
}

// TestReloadMidPassFetchesNext: a reload that changes the app while its pass
// loads is not undone by that pass: the next check fetches.
func TestReloadMidPassFetchesNext(t *testing.T) {
	ctx := context.Background()
	c, app, repo := fetchController(t, time.Hour)
	changed := app
	changed.Interval = config.Duration(2 * time.Hour)
	c.source = &duringLoad{fetchLogSource: c.source.(*fetchLogSource), do: func() {
		commitCompose(t, repo, fetchCompose("1.38"))
		if _, err := c.Reload(oneHost(changed), false); err != nil {
			t.Error(err)
		}
	}}
	if got := desiredImage(t, c.Reconcile(ctx, "a", false)); got != "busybox:1.37" {
		t.Fatalf("the pass under the reload wants %s, want busybox:1.37", got)
	}
	if hasFetchClock(c, "a") {
		t.Fatal("the pass put back the fetch clock the reload dropped")
	}
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.38" {
		t.Fatalf("the next check wants %s, want the pushed busybox:1.38", got)
	}
}

// TestStaleSettingsBookNoFetch: a pass that read its settings before a reload
// fetches, but books nothing for the settings that replaced them.
func TestStaleSettingsBookNoFetch(t *testing.T) {
	c, app, _ := fetchController(t, time.Hour)
	stale, _ := c.appFor("a")
	app.Ref = "other"
	if _, err := c.Reload(oneHost(app), false); err != nil {
		t.Fatal(err)
	}
	if !c.bookFetch(stale, true) || hasFetchClock(c, "a") {
		t.Error("a pass with the old settings booked the new settings' fetch")
	}
}

// TestHandoverDropsTheClocks: an app that takes a draft over on reload runs from
// another repo, so it polls and fetches at once.
func TestHandoverDropsTheClocks(t *testing.T) {
	c, base := draftController(t)
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	url := bareRepo(t)
	publishTo(t, c, "web", url)
	fetchedAgo(c, "web", 0)
	c.mu.Lock()
	c.stateLocked("web").pollAt = time.Now()
	c.mu.Unlock()
	app := config.App{Name: "web", Host: "mock", Repo: url, Ref: "main", Path: "compose.yaml"}
	if _, err := c.Reload(appCfg(base, app), false); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	polled := !c.peekLocked("web").pollAt.IsZero()
	c.mu.Unlock()
	if polled || hasFetchClock(c, "web") {
		t.Error("the app that took the draft over keeps the draft's clocks")
	}
}

// TestCheckWithoutFetchLeavesGitState: a check that did not fetch neither marks
// a host down nor back.
func TestCheckWithoutFetchLeavesGitState(t *testing.T) {
	ctx := context.Background()
	c, rec, down, _ := outageController(t, config.App{Name: "a", Interval: config.Duration(time.Hour)})
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rec.evs = nil
	down()
	for _, want := range []map[string]string{{}, {"a": "local"}} {
		c.mu.Lock()
		s := c.stateLocked("a")
		s.gitDownHost, s.gitDown = want["a"]
		c.mu.Unlock()
		fetchedAgo(c, "a", 0)
		if st := c.reconcile(ctx, "a", false, true); st == nil || st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
			t.Fatalf("check between fetches = %+v, want Synced without a warning", st)
		}
		c.mu.Lock()
		got := gitDownApps(c)
		c.mu.Unlock()
		if !maps.Equal(got, want) || len(rec.evs) != 0 {
			t.Errorf("git state %v became %v, notifications %+v; want no change", want, got, rec.evs)
		}
	}
}

// TestPassWithoutLoadBooksNoFetch: a pass that never loads (an unsealed draft)
// does not use up the app's fetch.
func TestPassWithoutLoadBooksNoFetch(t *testing.T) {
	c, _ := draftController(t)
	createDraft(t, c, "web")
	if st := c.reconcile(context.Background(), "web", false, true); st == nil || st.Sync != model.SyncUnknown {
		t.Fatalf("unsealed pass = %+v", st)
	}
	if hasFetchClock(c, "web") {
		t.Error("the pass of an unsealed draft booked a fetch")
	}
}

// TestDroppedManualCheckFetchesNext: a manual check that finds a pass running is
// dropped, and the next check fetches what it asked for.
func TestDroppedManualCheckFetchesNext(t *testing.T) {
	ctx := context.Background()
	c, _, repo := fetchController(t, time.Hour)
	fetchedAgo(c, "a", 0)
	commitCompose(t, repo, fetchCompose("1.38"))
	c.mu.Lock()
	c.stateLocked("a").slot = &slot{}
	c.mu.Unlock()
	if st := c.Reconcile(ctx, "a", false); st != nil {
		t.Fatalf("manual check of a busy app = %+v, want it dropped", st)
	}
	c.mu.Lock()
	c.stateLocked("a").slot = nil
	c.mu.Unlock()
	if got := desiredImage(t, c.reconcile(ctx, "a", false, true)); got != "busybox:1.38" {
		t.Fatalf("the next check wants %s, want the pushed busybox:1.38", got)
	}
}

// TestPreviewTakesTheAppsInterval: a preview is fetched as often as its app.
func TestPreviewTakesTheAppsInterval(t *testing.T) {
	src := model.App{Name: "a", Repo: "https://git.example.com/a.git", Interval: 5 * time.Minute}
	if got := previewModel(src, preview.Entry{Name: "p", Branch: "x"}).Interval; got != 5*time.Minute {
		t.Errorf("preview interval = %v, want its app's 5m", got)
	}
}

// TestCheckWithoutFetchKeepsTheProjectClaim: a load without a fetch is refused
// as a fetching one is when another app owns the compose project.
func TestCheckWithoutFetchKeepsTheProjectClaim(t *testing.T) {
	c, _, _ := fetchController(t, time.Hour)
	fetchedAgo(c, "a", 0)
	src := c.source.(*fetchLogSource)
	src.claim = func(model.App, string) error { return errors.New("project taken") }
	if st := c.reconcile(context.Background(), "a", false, true); st == nil || !strings.Contains(st.Error, "project taken") {
		t.Fatalf("check = %+v, want the claim refused", st)
	}
}
