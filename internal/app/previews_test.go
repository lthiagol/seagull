package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// previewEnv is a state dir with the app web on the mock host, its repo at
// main, and the config that loaded it (for restarts and reloads).
type previewEnv struct {
	cfg   *config.Config
	state string
	repo  string
}

func newPreviewEnv(t *testing.T) (*Controller, previewEnv) {
	t.Helper()
	repo := strings.TrimPrefix(gitRepoTree(t, map[string]string{
		"apps/web/docker-compose.yml": shopCompose,
	}), "file://")
	state := t.TempDir()
	env := previewEnv{state: state, repo: repo, cfg: previewConfig(state, repo, "web")}
	c, err := New(env.cfg, filepath.Join(state, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	if st := c.Reconcile(context.Background(), "web", true); st == nil || st.Error != "" {
		t.Fatalf("first sync of web: %+v", st)
	}
	return c, env
}

func previewConfig(state, repo, app string) *config.Config {
	return &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(state, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps: []config.App{{Name: app, Repo: "file://" + repo, Ref: "main",
			Path: "apps/web/docker-compose.yml", Host: "mock"}},
	}
}

// commitBranch makes branch in repo with the given files changed (from main)
// and leaves the repo on main.
func commitBranch(t *testing.T, repo, branch string, files map[string]string) {
	t.Helper()
	previewGit(t, repo, "checkout", "-q", "-B", branch, "main")
	for name, content := range files {
		full := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	previewGit(t, repo, "add", "-A", "-f")
	previewGit(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "branch "+branch)
	previewGit(t, repo, "checkout", "-q", "main")
}

func previewGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// shopPort is the compose file with its published host port changed.
func shopPort(port string) string {
	return strings.Replace(shopCompose, "8080:80", port+":80", 1)
}

func previewSpec(branch string) model.PreviewSpec {
	return model.PreviewSpec{App: "web", Branch: branch}
}

// TestPreviewCreateNeedsBranch: the branch must exist on the remote and
// its compose file must load; a missing branch deploys nothing and leaves
// no registry entry.
func TestPreviewCreateNeedsBranch(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	if _, err := c.CreatePreview(ctx, previewSpec("nope")); err == nil {
		t.Fatal("missing branch: want an error")
	}
	if len(c.Previews()) != 0 {
		t.Fatalf("missing branch left a preview: %+v", c.Previews())
	}
}

// TestPreviewCreateDeploysNothing: creating a preview fetches its branch,
// names it by default, and runs nothing until it is synced.
func TestPreviewCreateDeploysNothing(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "feature/port", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})

	info, err := c.CreatePreview(ctx, previewSpec("feature/port"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "web-feature-port" || info.Project != "web-feature-port" || info.Branch != "feature/port" {
		t.Fatalf("info = %+v", info)
	}
	if !info.ExpiresAt.IsZero() {
		t.Fatalf("no expiry asked, got %v", info.ExpiresAt)
	}
	if st := c.Reconcile(ctx, "web-feature-port", false); st == nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("preview before sync = %+v, want OutOfSync", st)
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, "web-feature-port"); len(live) != 0 {
		t.Fatalf("create deployed %d containers", len(live))
	}
}

// TestPreviewSyncRunsBesideApp: the preview's project is its own name (the
// compose file says shop), so it runs beside the app, and a new commit on its
// branch is drift that a check shows but does not apply.
func TestPreviewSyncRunsBesideApp(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "feature/port", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "feature/port"}); err != nil {
		t.Fatal(err)
	}
	st := c.Reconcile(ctx, "web-feature-port", true)
	if st == nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("sync preview = %+v", st)
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, "web-feature-port"); len(live) != 1 {
		t.Fatalf("preview containers = %d, want 1", len(live))
	}
	if live, _ := rt.ListContainers(ctx, "shop"); len(live) != 1 {
		t.Fatalf("app containers in project shop = %d, want 1", len(live))
	}
	if p := c.Previews(); len(p) != 1 || p[0].Synced == "" {
		t.Fatalf("synced commit not recorded: %+v", p)
	}

	// A new commit on the branch: drift shown, nothing applied.
	commitBranch(t, env.repo, "feature/port", map[string]string{"apps/web/docker-compose.yml": shopPort("8082")})
	st = c.Reconcile(ctx, "web-feature-port", false)
	if st == nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("after new commit = %+v, want OutOfSync", st)
	}
	if live, _ := rt.ListContainers(ctx, "web-feature-port"); len(live) != 1 {
		t.Fatalf("drift check changed containers: %+v", live)
	}
}

// TestPreviewCommitWithoutDiffIsDrift: a commit that changes nothing the
// compose file deploys still shows as drift until it is synced.
func TestPreviewCommitWithoutDiffIsDrift(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "docs", map[string]string{"apps/web/docker-compose.yml": shopPort("8081"), "README.md": "hello\n"})
	if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "docs"}); err != nil {
		t.Fatal(err)
	}
	if st := c.Reconcile(ctx, "web-docs", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync = %+v", st)
	}
	commitBranch(t, env.repo, "docs", map[string]string{"apps/web/docker-compose.yml": shopPort("8081"), "README.md": "changed\n"})
	if st := c.Reconcile(ctx, "web-docs", false); st == nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("commit without a compose change = %+v, want OutOfSync", st)
	}
}

// TestPreviewSyncRefusedByClash: a host port the app already publishes is a
// blocking clash, so the sync is refused with the clash in its error.
func TestPreviewSyncRefusedByClash(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "clash", map[string]string{"apps/web/docker-compose.yml": shopCompose + "# clash\n"})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "clash"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasBlocking(info.Clashes) {
		t.Fatalf("create listed no blocking clash: %+v", info.Clashes)
	}
	st := c.Reconcile(ctx, info.Name, true)
	if st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "clash") {
		t.Fatalf("sync = %+v, want a clash refusal", st)
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, info.Name); len(live) != 0 {
		t.Fatalf("refused sync still deployed %d containers", len(live))
	}
}

func hasBlocking(cl []model.DraftClash) bool {
	for _, c := range cl {
		if c.Blocking {
			return true
		}
	}
	return false
}

// TestPreviewExpiryTearsDown: at expiry (fake clock) the project goes down
// without volumes, the checkout and entry are removed, and the registry
// survives a restart until then.
func TestPreviewExpiryTearsDown(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	rt, _ := c.RuntimeFor("mock")
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	commitBranch(t, env.repo, "exp", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "exp", Expire: "24h"})
	if err != nil {
		t.Fatal(err)
	}
	if want := now.Add(24 * time.Hour); !info.ExpiresAt.Equal(want) {
		t.Fatalf("expiresAt = %v, want %v", info.ExpiresAt, want)
	}
	c.Reconcile(ctx, info.Name, true)
	webLive := liveCount(t, rt, ctx, "shop") // web's project: its compose name
	if webLive == 0 {
		t.Fatal("web runs no containers before the test")
	}

	// Restart before expiry: the preview is still there, expiry intact. The
	// mock runtime is per controller, so the restarted one deploys both apps.
	c2, err := New(env.cfg, filepath.Join(env.state, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	rt2, _ := c2.RuntimeFor("mock")
	c2.now = func() time.Time { return now.Add(23 * time.Hour) }
	if p := c2.Previews(); len(p) != 1 || !p[0].ExpiresAt.Equal(info.ExpiresAt) {
		t.Fatalf("after restart previews = %+v", p)
	}
	c2.Reconcile(ctx, "web", true)
	if st := c2.Reconcile(ctx, info.Name, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync after restart = %+v", st)
	}
	c2.expireDue(ctx)
	time.Sleep(50 * time.Millisecond)
	if len(c2.Previews()) != 1 {
		t.Fatal("preview expired before its time")
	}

	// The expiry tick tears the preview down and leaves web's project alone.
	key := checkoutOf(t, c2, info.Name)
	c2.now = func() time.Time { return now.Add(25 * time.Hour) }
	c2.expireDue(ctx)
	waitPreviewsGone(t, c2)
	if live := liveCount(t, rt2, ctx, info.Name); live != 0 {
		t.Fatalf("expiry left %d containers of the preview", live)
	}
	if _, err := os.Stat(filepath.Join(env.state, "repos", key)); err == nil {
		t.Fatal("expiry left the checkout")
	}
	if live := liveCount(t, rt2, ctx, "shop"); live != webLive {
		t.Fatalf("expiry changed web's containers: %d, want %d", live, webLive)
	}

	// A restart with a preview already past its expiry: the tick still tears
	// it down, and web is still untouched.
	commitBranch(t, env.repo, "exp2", map[string]string{"apps/web/docker-compose.yml": shopPort("8082")})
	c2.now = func() time.Time { return now.Add(25 * time.Hour) }
	late, err := c2.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "exp2", Expire: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	c2.Reconcile(ctx, late.Name, true)
	c3, err := New(env.cfg, filepath.Join(env.state, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	rt3, _ := c3.RuntimeFor("mock")
	c3.now = func() time.Time { return now.Add(27 * time.Hour) }
	c3.Reconcile(ctx, "web", true)
	if st := c3.Reconcile(ctx, late.Name, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync of the expired preview after restart = %+v", st)
	}
	c3.expireDue(ctx)
	waitPreviewsGone(t, c3)
	if live := liveCount(t, rt3, ctx, late.Name); live != 0 {
		t.Fatalf("expired-at-restart preview left %d containers", live)
	}
	if live := liveCount(t, rt3, ctx, "shop"); live != webLive {
		t.Fatalf("expiry at restart changed web's containers: %d, want %d", live, webLive)
	}
}

// liveCount is the number of containers in project on the runtime.
func liveCount(t *testing.T, rt runtime.Runtime, ctx context.Context, project string) int {
	t.Helper()
	live, err := rt.ListContainers(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	return len(live)
}

// waitPreviewsGone waits for the expiry goroutines to finish: no preview is
// listed any more.
func waitPreviewsGone(t *testing.T, c *Controller) {
	t.Helper()
	for i := 0; i < 500 && len(c.Previews()) > 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if p := c.Previews(); len(p) != 0 {
		t.Fatalf("previews still listed after expiry: %+v", p)
	}
}

// TestPreviewDiscard: discard needs the typed name, then takes the project
// down, removes the checkout and entry, and releases the name.
func TestPreviewDiscard(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "gone", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	c.Reconcile(ctx, info.Name, true)
	if err := c.DiscardPreview(ctx, info.Name, "wrong"); err == nil {
		t.Fatal("discard without the typed name: want an error")
	}
	if err := c.DiscardPreview(ctx, info.Name, info.Name); err != nil {
		t.Fatal(err)
	}
	if len(c.Previews()) != 0 {
		t.Fatalf("discard left %+v", c.Previews())
	}
	if _, ok := c.appFor(info.Name); ok {
		t.Fatal("discarded preview is still an app")
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, info.Name); len(live) != 0 {
		t.Fatalf("discard left %d containers", len(live))
	}
}

// TestPreviewSourceRemoved: when the app it copies leaves the config, the
// preview keeps its containers, shows an error status and can be discarded.
func TestPreviewSourceRemoved(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "left", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "left"})
	if err != nil {
		t.Fatal(err)
	}
	c.Reconcile(ctx, info.Name, true)
	if _, err := c.Reload(previewConfig(env.state, env.repo, "other"), false); err != nil {
		t.Fatal(err)
	}
	st := c.Reconcile(ctx, info.Name, true)
	if st == nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "source app web is no longer in the config") {
		t.Fatalf("after source removed = %+v", st)
	}
	if p := c.Previews(); len(p) != 1 || !p[0].SourceGone {
		t.Fatalf("previews = %+v, want the preview kept with SourceGone", p)
	}
	rt, _ := c.RuntimeFor("mock")
	if live, _ := rt.ListContainers(ctx, info.Name); len(live) != 1 {
		t.Fatalf("source removal touched the preview's containers: %d", len(live))
	}
	if err := c.DiscardPreview(ctx, info.Name, info.Name); err != nil {
		t.Fatal(err)
	}
}

// When the source app moves to another repo, the app and its preview both forget
// the revision deployed from the old one: an error names no commit of it. A
// reload that moves nothing keeps it.
func TestMovedSourceForgetsTheDeployedRevision(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "left", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	info, err := c.CreatePreview(ctx, previewSpec("left"))
	if err != nil {
		t.Fatal(err)
	}
	if st := c.Reconcile(ctx, info.Name, true); st == nil || st.Sync != model.SyncSynced || st.Revision == "" {
		t.Fatalf("preview's sync = %+v, want synced with a revision", st)
	}
	if _, err := c.Reload(env.cfg, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", info.Name} {
		c.mu.Lock()
		rev := c.peekLocked(name).goodRev
		c.mu.Unlock()
		if rev == "" {
			t.Errorf("%s lost its revision at a reload that changed nothing", name)
		}
	}
	// The new repo has neither the compose file nor the preview's branch.
	other := strings.TrimPrefix(gitRepoTree(t, map[string]string{"README": "x"}), "file://")
	if _, err := c.Reload(previewConfig(env.state, other, "web"), false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", info.Name} {
		if st := c.Reconcile(ctx, name, false); st == nil || st.Sync != model.SyncError || st.Revision != "" {
			t.Errorf("%s on the new repo = %+v, want an error that names no revision", name, st)
		}
	}
}

// TestPreviewNameRules: the name is checked (draft rules, free as an app)
// and the expiry is a duration.
func TestPreviewNameRules(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "main", Name: "web"}); err == nil {
		t.Fatal("a name that is an app: want an error")
	}
	if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "main", Expire: "soon"}); err == nil {
		t.Fatal("a bad expiry: want an error")
	}
	if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "-x"}); err == nil {
		t.Fatal("a branch that is an option: want an error")
	}
}

// checkoutOf is the checkout directory key of a preview in the registry.
func checkoutOf(t *testing.T, c *Controller, name string) string {
	t.Helper()
	e, ok := c.previews.Get(name)
	if !ok {
		t.Fatalf("no preview %s", name)
	}
	return e.Checkout
}

// TestPreviewSyncedCommitKeepsExpiry: an expiry change made while a sync
// records its commit is not written back over. The change is forced into the
// window between the record's read and its write: with the lock it waits for
// the write, without it the change lands in the window and the stale write
// drops it.
func TestPreviewSyncedCommitKeepsExpiry(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "race", map[string]string{"apps/web/docker-compose.yml": shopPort("8083")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "race"})
	if err != nil {
		t.Fatal(err)
	}
	if st := c.Reconcile(ctx, info.Name, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync of the preview = %+v", st)
	}
	a, ok := c.appFor(info.Name)
	if !ok {
		t.Fatal("preview is not an app")
	}
	// Clear the recorded commit, so the status call writes it.
	c.previewMu.Lock()
	e, _ := c.previews.Get(info.Name)
	e.Synced = ""
	if err := c.previews.Put(e); err != nil {
		t.Fatal(err)
	}
	c.previewMu.Unlock()

	set := make(chan error, 1)
	c.afterPreviewRead = func() {
		c.afterPreviewRead = nil
		go func() { set <- c.SetPreviewExpiry(info.Name, "24h") }()
		select {
		case <-set:
			t.Error("expiry change ran inside the record's window: the record is not locked")
		case <-time.After(time.Second):
		}
	}
	stat := &model.AppStatus{App: info.Name, Sync: model.SyncSynced}
	c.previewStatus(a, stat, true)
	select {
	case err := <-set:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("expiry change did not finish")
	}
	e, _ = c.previews.Get(info.Name)
	if e.ExpiresAt.IsZero() || e.Synced == "" {
		t.Fatalf("expiry or synced commit lost: expires %v, synced %q", e.ExpiresAt, e.Synced)
	}
}

// TestPreviewOfPreviewOrDraftRefused: a preview is of a config app only.
func TestPreviewOfPreviewOrDraftRefused(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "p", map[string]string{"apps/web/docker-compose.yml": shopPort("8084")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "p"})
	if err != nil {
		t.Fatal(err)
	}
	createDraft(t, c, "dr")
	for app, want := range map[string]string{info.Name: "is a preview", "dr": "is a draft"} {
		_, err := c.CreatePreview(ctx, model.PreviewSpec{App: app, Branch: "main"})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("preview of %s: %v, want %q", app, err, want)
		}
	}
	if n := len(c.Previews()); n != 1 {
		t.Fatalf("refused previews were kept: %d listed", n)
	}
}

// TestPreviewCorruptRegistryStopsStart: a corrupt previews.json stops start-up
// with an error that names the file, as a corrupt drafts.json does.
func TestPreviewCorruptRegistryStopsStart(t *testing.T) {
	_, env := newPreviewEnv(t)
	if err := os.WriteFile(filepath.Join(env.state, previewsFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(env.cfg, filepath.Join(env.state, "repos"))
	if err == nil || !strings.Contains(err.Error(), "previews registry") {
		t.Fatalf("New with a corrupt registry: %v, want an error naming it", err)
	}
}

// TestPreviewDiscardForgetsAppState: a discarded preview leaves no per-app
// entry behind in the controller, its source or its pass tracker.
func TestPreviewDiscardForgetsAppState(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "gone", map[string]string{"apps/web/docker-compose.yml": shopPort("8082")})
	info, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	c.Reconcile(ctx, info.Name, true)
	c.mu.Lock()
	c.previewClashes[info.Name] = nil
	c.expiring[info.Name] = time.Now()
	s := c.stateLocked(info.Name)
	s.pollAt = time.Now()
	s.paused = true
	s.gitDown, s.gitDownHost = true, "git.example"
	c.mu.Unlock()
	before := appStateLeft(c, info.Name)
	for _, want := range []string{"previewClashes", "expiring", "pollAt", "gitDown", "goodRev", "claimOf", "source.revs", "tracker", "status"} {
		if !slices.Contains(before, want) {
			t.Fatalf("before the discard %s holds no entry for %s: %v", want, info.Name, before)
		}
	}

	if err := c.DiscardPreview(ctx, info.Name, info.Name); err != nil {
		t.Fatal(err)
	}
	if left := appStateLeft(c, info.Name); len(left) != 0 {
		t.Errorf("after the discard the controller still holds %s in %v", info.Name, left)
	}
	wantPausedFile(t, c, `{"apps":[]}`+"\n")
}

// An app that takes the project while the preview's branch is cloned keeps it:
// the preview is refused and leaves no entry.
func TestPreviewCreateRefusedWhenAnAppTookTheProjectMeanwhile(t *testing.T) {
	c, env := newPreviewEnv(t)
	ctx := context.Background()
	commitBranch(t, env.repo, "slow", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	cfg := previewConfig(env.state, env.repo, "web")
	cfg.Apps = append(cfg.Apps, config.App{Name: "y", Host: "mock", Repo: composeRepo(t, namedCompose("p")), Ref: "main", Path: "compose.yaml"})

	// The clock is read right after the clone: y is added and synced then.
	before := len(c.checkoutDirs(filepath.Join(env.state, "repos")))
	took := false
	c.now = func() time.Time {
		if !took && len(c.checkoutDirs(filepath.Join(env.state, "repos"))) > before {
			took = true
			if _, err := c.Reload(cfg, false); err != nil {
				t.Errorf("reload: %v", err)
			}
			if st := c.Reconcile(ctx, "y", true); st == nil || st.Sync != model.SyncSynced {
				t.Errorf("sync of y = %+v", st)
			}
		}
		return time.Now()
	}
	_, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "slow", Name: "p"})
	if !took {
		t.Fatal("y was never added")
	}
	if err == nil || !strings.Contains(err.Error(), "project p owned by y on host mock") {
		t.Fatalf("create = %v, want the project owned by y", err)
	}
	if p := c.Previews(); len(p) != 0 {
		t.Errorf("a refused preview was kept: %+v", p)
	}
	if owner, _ := c.claimedBy("mock", "p"); owner != "y" {
		t.Errorf("project p is owned by %q, want y", owner)
	}
}

// passExpiry gives a preview an expiry that has passed.
func passExpiry(t *testing.T, c *Controller, name string) {
	t.Helper()
	e, ok := c.previews.Get(name)
	if !ok {
		t.Fatalf("no preview %s", name)
	}
	e.ExpiresAt = time.Unix(1, 0).UTC()
	if err := c.previews.Put(e); err != nil {
		t.Fatal(err)
	}
}

// A preview whose project another app owns goes without a compose down, on a
// discard and at expiry: the app keeps its containers and the project.
func TestPreviewRemovalLeavesAnotherAppsProject(t *testing.T) {
	const tail = ": its project belongs to y, whose containers are left alone; checkout and registry entry removed"
	for name, tc := range map[string]struct {
		remove          func(*Controller) error
		action, summary string
	}{
		"discard": {func(c *Controller) error { return c.DiscardPreview(context.Background(), "p", "p") },
			"preview-discard", "preview discarded" + tail},
		"expiry": {func(c *Controller) error { c.expirePreview(context.Background(), "p"); return nil },
			"preview-expire", "preview expired" + tail},
	} {
		t.Run(name, func(t *testing.T) {
			c, env := newPreviewEnv(t)
			ctx := context.Background()
			commitBranch(t, env.repo, "b", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
			cfg := previewConfig(env.state, env.repo, "web")
			cfg.Apps = append(cfg.Apps, config.App{Name: "y", Host: "mock", Repo: composeRepo(t, namedCompose("p")), Ref: "main", Path: "compose.yaml"})
			if _, err := c.Reload(cfg, false); err != nil {
				t.Fatal(err)
			}
			if _, err := c.CreatePreview(ctx, model.PreviewSpec{App: "web", Branch: "b", Name: "p"}); err != nil {
				t.Fatal(err)
			}
			passExpiry(t, c, "p")
			key := checkoutOf(t, c, "p")
			loseProject(t, c, "p", "y")
			before := liveIDs(t, c, "p")

			if err := tc.remove(c); err != nil {
				t.Fatal(err)
			}
			if got := liveIDs(t, c, "p"); got != before || got == "" {
				t.Errorf("y's containers = %q, want %q", got, before)
			}
			if owner, _ := c.claimedBy("mock", "p"); owner != "y" {
				t.Errorf("project p is owned by %q, want y", owner)
			}
			if p := c.Previews(); len(p) != 0 {
				t.Errorf("the preview is still listed: %+v", p)
			}
			if _, err := os.Stat(filepath.Join(env.state, "repos", key)); !os.IsNotExist(err) {
				t.Errorf("the checkout is still there: %v", err)
			}
			if evs := c.Store.Events("p", 1); len(evs) != 1 || evs[0].Action != tc.action || evs[0].Summary != tc.summary {
				t.Errorf("last event = %+v, want %s %q", evs, tc.action, tc.summary)
			}
		})
	}
}

// A preview that cannot be written to the registry frees its project again.
func TestPreviewNotSavedFreesTheProject(t *testing.T) {
	c, env := newPreviewEnv(t)
	commitBranch(t, env.repo, "b", map[string]string{"apps/web/docker-compose.yml": shopPort("8081")})
	if err := os.MkdirAll(filepath.Join(env.state, "previews.json", "x"), 0o755); err != nil { // a folder in its place
		t.Fatal(err)
	}
	if _, err := c.CreatePreview(context.Background(), model.PreviewSpec{App: "web", Branch: "b", Name: "p"}); err == nil {
		t.Fatal("a preview that could not be saved was created")
	}
	if owner, held := c.claimedBy("mock", "p"); held {
		t.Errorf("project p is still owned by %q", owner)
	}
}

// loseProject makes app the owner of the project of a draft or preview, and
// deploys it: the state an older seagull could leave.
func loseProject(t *testing.T, c *Controller, name, app string) {
	t.Helper()
	c.mu.Lock()
	c.releaseClaimLocked(name)
	c.mu.Unlock()
	if st := c.Reconcile(context.Background(), app, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync of %s = %+v", app, st)
	}
}
