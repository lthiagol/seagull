package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
)

const gitDownCompose = "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n"

// outageController is a controller with apps on one repo, a record notifier,
// and a func that takes the repo away (moved aside) and one that brings it back.
func outageController(t *testing.T, apps ...config.App) (*Controller, *recordNotifier, func(), func()) {
	t.Helper()
	repo := gitRepo(t, "app", gitDownCompose)
	for i := range apps {
		apps[i].Repo, apps[i].Ref, apps[i].Path, apps[i].Host = repo, "main", "docker-compose.yml", "mock"
	}
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	dir := strings.TrimPrefix(repo, "file://")
	down := func() {
		if err := os.Rename(dir, dir+".gone"); err != nil {
			t.Fatal(err)
		}
	}
	up := func() {
		if err := os.Rename(dir+".gone", dir); err != nil {
			t.Fatal(err)
		}
	}
	return c, rec, down, up
}

func kindsOf(evs []notify.Event) map[notify.Kind]int {
	out := map[notify.Kind]int{}
	for _, ev := range evs {
		out[ev.Kind]++
	}
	return out
}

// TestGitDownShowsCheckout: during a git outage a poll reports Sync and
// Health from the existing checkout with a warning, no error, no failed
// notification and one history event for repeated passes; once git is back
// the warning is gone.
func TestGitDownShowsCheckout(t *testing.T) {
	ctx := context.Background()
	c, rec, down, up := outageController(t, config.App{Name: "gd"})
	if st := c.Reconcile(ctx, "gd", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v", st)
	}
	before := len(c.Store.Events("gd", 50))
	rec.evs = nil
	down()
	for range 2 {
		st := c.reconcile(ctx, "gd", false, true)
		if st.Sync != model.SyncSynced || st.Health != model.HealthHealthy || st.Error != "" {
			t.Fatalf("outage pass: %+v", st)
		}
		if len(st.Warnings) == 0 || !strings.HasPrefix(st.Warnings[0], "git fetch failed, showing the last checkout") {
			t.Fatalf("warnings: %q", st.Warnings)
		}
	}
	if n := len(c.Store.Events("gd", 50)) - before; n != 1 {
		t.Errorf("outage passes wrote %d history events, want 1", n)
	}
	if k := kindsOf(rec.evs); k[notify.Failed] != 0 || k[notify.GitDown] != 1 {
		t.Errorf("outage notifications: %+v", rec.evs)
	}
	rec.evs = nil
	up()
	st := c.reconcile(ctx, "gd", false, true)
	if st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
		t.Fatalf("after recovery: %+v", st)
	}
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 || len(rec.evs) != 1 {
		t.Errorf("recovery notifications: %+v", rec.evs)
	}
}

// TestGitDownNeverHeals: an autoSync app whose container dies during the
// outage is reported OutOfSync/Degraded and not applied.
func TestGitDownNeverHeals(t *testing.T) {
	ctx := context.Background()
	c, _, down, _ := outageController(t, config.App{Name: "gh", AutoSync: true})
	if st := c.Reconcile(ctx, "gh", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v", st)
	}
	down()
	type killer interface {
		KillContainer(ctx context.Context, project, service string) error
	}
	if err := c.runtimes["mock"].(killer).KillContainer(ctx, "gh", "web"); err != nil {
		t.Fatal(err)
	}
	st := c.reconcile(ctx, "gh", true, true)
	if st.Sync != model.SyncOutOfSync || st.Health != model.HealthDegraded || len(st.Applied) != 0 {
		t.Fatalf("outage pass: %+v", st)
	}
	found := false
	for _, w := range st.Warnings {
		found = found || strings.HasPrefix(w, "not applied: git is unreachable")
	}
	if !found {
		t.Errorf("warnings: %q", st.Warnings)
	}
}

// TestGitDownNoCheckout: an app that never had a checkout keeps the load error.
func TestGitDownNoCheckout(t *testing.T) {
	c, _, down, _ := outageController(t, config.App{Name: "nc"})
	down()
	st := c.reconcile(context.Background(), "nc", false, true)
	if st.Sync != model.SyncError || !strings.HasPrefix(st.Error, "load desired state: ") {
		t.Fatalf("status: %+v", st)
	}
}

// TestGitDownOneNotificationPerHost: two apps on one repo host give one
// git-down and one git-back.
func TestGitDownOneNotificationPerHost(t *testing.T) {
	ctx := context.Background()
	c, rec, down, up := outageController(t, config.App{Name: "a1"}, config.App{Name: "a2"})
	for _, n := range []string{"a1", "a2"} {
		c.Reconcile(ctx, n, true)
	}
	rec.evs = nil
	down()
	for range 2 {
		c.reconcile(ctx, "a1", false, true)
		c.reconcile(ctx, "a2", false, true)
	}
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 || len(rec.evs) != 1 {
		t.Errorf("outage: %+v", rec.evs)
	}
	rec.evs = nil
	up()
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 || len(rec.evs) != 1 {
		t.Errorf("recovery: %+v", rec.evs)
	}
}

func TestRepoHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://tok@git.example.com:3000/o/r.git": "git.example.com",
		"ssh://git@git.example.com/o/r":            "git.example.com",
		"git@git.example.com:o/r.git":              "git.example.com",
		"file:///srv/r":                            "local",
		"/srv/r":                                   "local",
	} {
		if got := repoHost(in); got != want {
			t.Errorf("repoHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestGitDownFailedLoadIsNotBack: during an outage an app that cannot fall
// back (here: its compose file is not in the checkout) fails to load; that
// is not git coming back.
func TestGitDownFailedLoadIsNotBack(t *testing.T) {
	ctx := context.Background()
	c, rec, down, _ := outageController(t, config.App{Name: "a1"}, config.App{Name: "a2"})
	c.mu.Lock()
	for i := range c.apps {
		if c.apps[i].Name == "a2" {
			c.apps[i].Path = "missing.yml"
		}
	}
	c.mu.Unlock()
	c.Reconcile(ctx, "a1", true)
	rec.evs = nil
	down()
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 || k[notify.GitBack] != 0 {
		t.Errorf("outage with a failed load: %+v", rec.evs)
	}
}

// gitCmd runs git in dir.
func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// TestGitDownMixedHost: two apps on one repo host with separate repos, only
// one of them gone. Over 3 poll cycles: one git-down, no git-back (the app
// that loads is not a recovery); once the failing one loads, one git-back.
func TestGitDownMixedHost(t *testing.T) {
	ctx := context.Background()
	r1, r2 := gitRepo(t, "a1", gitDownCompose), gitRepo(t, "a2", gitDownCompose)
	apps := []config.App{
		{Name: "a1", Repo: r1, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
		{Name: "a2", Repo: r2, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
	}
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	c.Reconcile(ctx, "a1", true)
	c.Reconcile(ctx, "a2", true)
	rec.evs = nil
	dir := strings.TrimPrefix(r1, "file://")
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		c.reconcile(ctx, "a1", false, true)
		c.reconcile(ctx, "a2", false, true)
	}
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 || len(rec.evs) != 1 {
		t.Fatalf("mixed outage: %+v", rec.evs)
	}
	rec.evs = nil
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	c.reconcile(ctx, "a2", false, true)
	c.reconcile(ctx, "a1", false, true)
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 || len(rec.evs) != 1 {
		t.Errorf("recovery: %+v", rec.evs)
	}
}

// TestGitDownReloadForgets: Reload drops a removed app, and one whose repo
// changed, from the fallback sets without a git-back; the next outage pass
// sends git-down again.
func TestGitDownReloadForgets(t *testing.T) {
	ctx := context.Background()
	apps := []config.App{{Name: "a1"}, {Name: "a2"}}
	c, rec, down, _ := outageController(t, apps...)
	cfg := func(as ...config.App) *config.Config {
		return &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: as}
	}
	c.Reconcile(ctx, "a1", true)
	c.Reconcile(ctx, "a2", true)
	down()
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	rec.evs = nil

	moved := apps[1]
	moved.Repo = gitRepo(t, "other", gitDownCompose)
	if _, err := c.Reload(cfg(moved), false); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	left := gitDownApps(c)
	c.mu.Unlock()
	if len(left) != 0 || len(rec.evs) != 0 {
		t.Fatalf("after reload: gitDown=%v events=%+v", left, rec.evs)
	}
	// Back on the gone repo: a new outage, so a new git-down.
	if _, err := c.Reload(cfg(apps[1]), false); err != nil {
		t.Fatal(err)
	}
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 || len(rec.evs) != 1 {
		t.Errorf("after re-pointing: %+v", rec.evs)
	}
}

// TestGitDownDeletedRefIsNotOutage: a branch deleted upstream while git works
// is an error to fix: the load error, no fallback, no git-down.
func TestGitDownDeletedRefIsNotOutage(t *testing.T) {
	ctx := context.Background()
	c, rec, _, _ := outageController(t, config.App{Name: "br"})
	repo := strings.TrimPrefix(c.apps[0].Repo, "file://")
	gitCmd(t, repo, "branch", "feat")
	c.mu.Lock()
	c.apps[0].Ref = "feat"
	c.mu.Unlock()
	if st := c.Reconcile(ctx, "br", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v", st)
	}
	rec.evs = nil
	gitCmd(t, repo, "branch", "-D", "feat")
	st := c.reconcile(ctx, "br", false, true)
	if st.Sync != model.SyncError || !strings.HasPrefix(st.Error, "load desired state: ") || len(st.Warnings) != 0 {
		t.Fatalf("status: %+v", st)
	}
	if k := kindsOf(rec.evs); k[notify.GitDown] != 0 {
		t.Errorf("notifications: %+v", rec.evs)
	}
}

// plainErrSource fails every Load with an error that is not a fetch failure
// (as a compose parse error would) while the checkout stays readable.
type plainErrSource struct{ *fetchLogSource }

func (s plainErrSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	return nil, "", errors.New("compose: services must be a mapping")
}

// TestGitDownOtherLoadErrorIsNotOutage: a load error that is not a fetch
// failure never falls back, even with a readable checkout.
func TestGitDownOtherLoadErrorIsNotOutage(t *testing.T) {
	ctx := context.Background()
	c, rec, _, _ := outageController(t, config.App{Name: "pe"})
	if st := c.Reconcile(ctx, "pe", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v", st)
	}
	rec.evs = nil
	c.source = plainErrSource{c.source.(*fetchLogSource)}
	st := c.reconcile(ctx, "pe", false, true)
	if st.Sync != model.SyncError || !strings.HasPrefix(st.Error, "load desired state: compose:") || len(st.Warnings) != 0 {
		t.Fatalf("status: %+v", st)
	}
	if k := kindsOf(rec.evs); k[notify.GitDown] != 0 {
		t.Errorf("notifications: %+v", rec.evs)
	}
}

// TestGitDownBackOnlyWhenAllRecover: two repos on one host both down; the
// first to recover sends nothing, the last sends the one git-back.
func TestGitDownBackOnlyWhenAllRecover(t *testing.T) {
	ctx := context.Background()
	r1, r2 := gitRepo(t, "a1", gitDownCompose), gitRepo(t, "a2", gitDownCompose)
	apps := []config.App{
		{Name: "a1", Repo: r1, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
		{Name: "a2", Repo: r2, Ref: "main", Path: "docker-compose.yml", Host: "mock"},
	}
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}, Apps: apps}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	c.Reconcile(ctx, "a1", true)
	c.Reconcile(ctx, "a2", true)
	d1, d2 := strings.TrimPrefix(r1, "file://"), strings.TrimPrefix(r2, "file://")
	for _, d := range []string{d1, d2} {
		if err := os.Rename(d, d+".gone"); err != nil {
			t.Fatal(err)
		}
	}
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	rec.evs = nil
	if err := os.Rename(d1+".gone", d1); err != nil {
		t.Fatal(err)
	}
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	if len(rec.evs) != 0 {
		t.Fatalf("one of two repos back: %+v, want no event", rec.evs)
	}
	if err := os.Rename(d2+".gone", d2); err != nil {
		t.Fatal(err)
	}
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 || len(rec.evs) != 1 {
		t.Fatalf("all back: %+v, want one git-back", rec.evs)
	}
}

// TestGitDownBackWhenGitAnswersButLoadFails: git comes back to a commit whose
// compose file is broken: the pass fails, but git answered, so the host is
// back, and the next outage is notified again.
func TestGitDownBackWhenGitAnswersButLoadFails(t *testing.T) {
	ctx := context.Background()
	c, rec, down, up := outageController(t, config.App{Name: "a1"})
	c.Reconcile(ctx, "a1", true)
	repo, _ := c.appFor("a1")
	down()
	c.reconcile(ctx, "a1", false, true)
	up()
	commitCompose(t, repo.Repo, "services: [not, a, map]\n")
	rec.evs = nil
	if st := c.reconcile(ctx, "a1", false, true); st.Sync != model.SyncError {
		t.Fatalf("broken compose after recovery: %+v", st)
	}
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 {
		t.Fatalf("git answered, load failed: %+v, want one git-back", rec.evs)
	}
	rec.evs = nil
	down()
	c.reconcile(ctx, "a1", false, true)
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 {
		t.Fatalf("next outage: %+v, want one git-down", rec.evs)
	}
}

// TestGitDownGoneAppDoesNotHoldHost: an app that leaves without a reload (a
// preview removed or expired, a draft discarded) stops counting: its host is
// not held down, and the next outage is notified.
func TestGitDownGoneAppDoesNotHoldHost(t *testing.T) {
	ctx := context.Background()
	c, rec, down, up := outageController(t, config.App{Name: "a1"}, config.App{Name: "a2"})
	c.Reconcile(ctx, "a1", true)
	c.Reconcile(ctx, "a2", true)
	down()
	c.reconcile(ctx, "a1", false, true)
	c.reconcile(ctx, "a2", false, true)
	// a1 leaves the way a removed preview does: dropped from the app list.
	c.mu.Lock()
	for i, a := range c.apps {
		if a.Name == "a1" {
			c.apps = append(c.apps[:i], c.apps[i+1:]...)
			break
		}
	}
	c.mu.Unlock()
	up()
	rec.evs = nil
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitBack] != 1 || len(rec.evs) != 1 {
		t.Fatalf("last live app back: %+v, want one git-back", rec.evs)
	}
	rec.evs = nil
	down()
	c.reconcile(ctx, "a2", false, true)
	if k := kindsOf(rec.evs); k[notify.GitDown] != 1 {
		t.Fatalf("next outage: %+v, want one git-down", rec.evs)
	}
}

// TestGitDownRevisionIsTheCheckout: a fallback pass names the commit of the
// checkout it read, not whatever revision a load stored last.
func TestGitDownRevisionIsTheCheckout(t *testing.T) {
	ctx := context.Background()
	c, _, down, _ := outageController(t, config.App{Name: "gd"})
	st := c.Reconcile(ctx, "gd", true)
	if st == nil || st.Revision == "" {
		t.Fatalf("initial sync: %+v", st)
	}
	want := st.Revision
	fs := c.source.(*fetchLogSource)
	fs.mu.Lock()
	fs.revs["gd"] = "0000000000000000000000000000000000000000"
	fs.mu.Unlock()
	down()
	st = c.reconcile(ctx, "gd", false, true)
	if st.Error != "" || st.Revision != want {
		t.Fatalf("outage pass revision = %q (err %q), want the checkout's %q", st.Revision, st.Error, want)
	}
}
