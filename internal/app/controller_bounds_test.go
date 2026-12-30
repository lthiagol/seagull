package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// TestLifecycleUsesExistingCheckout: a lifecycle action reads the checkout on
// disk: it works with the remote gone, does not reset an edited tracked bind
// file (a later reconcile still reports it), and without a checkout it asks
// for a sync instead of cloning.
func TestLifecycleUsesExistingCheckout(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n    volumes:\n      - ./hello.txt:/srv/hello.txt\n")
	dir := strings.TrimPrefix(repo, "file://")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitIn("add", "-A", "-f")
	gitIn("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "hello")

	cfg := secretSyncConfig("lx", repo)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Lifecycle(ctx, "lx", "stop"); st == nil || !strings.Contains(st.Error, "sync the app first") {
		t.Fatalf("stop before any sync = %+v, want a sync-first error", st)
	}
	if st := c.Reconcile(ctx, "lx", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	// Edit the tracked bind file in place, then take the remote away.
	checkout := filepath.Join(c.git.CacheDir, c.git.CheckoutKey(c.apps[0]))
	hello := filepath.Join(checkout, "hello.txt")
	if err := os.WriteFile(hello, []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved := dir + ".gone"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"stop", "start", "restart"} {
		if st := c.Lifecycle(ctx, "lx", action); st == nil || st.Error != "" {
			t.Fatalf("%s with the remote down = %+v", action, st)
		}
	}
	if b, _ := os.ReadFile(hello); string(b) != "edited\n" {
		t.Fatalf("lifecycle reset the edited file: %q", b)
	}

	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	c.SetReconcilePaused("lx", false) // stop paused it
	st := c.Reconcile(ctx, "lx", false)
	if st == nil || !strings.Contains(eventSummary(st, ""), "edited on disk") {
		t.Fatalf("reconcile after lifecycle lost the edit: %+v", st)
	}
}

// blockingRuntime hangs every orphan-scan and image-inspect call until its
// context ends, like a host frozen with its connection up.
type blockingRuntime struct {
	fakeResRuntime
	entered chan struct{}
}

func (b *blockingRuntime) block(ctx context.Context) {
	b.entered <- struct{}{}
	<-ctx.Done()
}

func (b *blockingRuntime) AllNetworks(ctx context.Context) ([]model.Network, error) {
	b.block(ctx)
	return nil, ctx.Err()
}

func (b *blockingRuntime) AllVolumes(ctx context.Context) ([]model.Volume, error) {
	return nil, ctx.Err()
}

func (b *blockingRuntime) InspectImage(ctx context.Context, _, _ string) (model.ImageInfo, error) {
	b.block(ctx)
	return model.ImageInfo{}, ctx.Err()
}

// TestOrphanScanBounded: a background scan on a hung host ends at its
// deadline, and a tick while it runs is skipped rather than stacked.
func TestOrphanScanBounded(t *testing.T) {
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "h", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.scanTimeout = 300 * time.Millisecond
	rt := &blockingRuntime{entered: make(chan struct{}, 4)}
	c.runtimes["h"] = rt

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.scanOrphans(context.Background())
	}()
	<-rt.entered
	c.scanOrphans(context.Background()) // must return at once: one is running
	select {
	case <-rt.entered:
		t.Fatal("a second scan started while the first ran")
	default:
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("hung scan never hit its deadline")
	}
	if !c.OrphansIncomplete() {
		t.Fatal("timed-out scan not reported incomplete")
	}
	go c.scanOrphans(context.Background()) // the guard is released
	select {
	case <-rt.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("scan after the first ended did not run")
	}
}

// TestInspectImageBounded: a hung image inspect in the update check returns
// at its deadline instead of holding the check forever.
func TestInspectImageBounded(t *testing.T) {
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "h", Runtime: "mem"}},
		Apps:  []config.App{{Name: "a", Host: "h"}},
	}
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.scanTimeout = 100 * time.Millisecond
	c.runtimes["h"] = &blockingRuntime{entered: make(chan struct{}, 1)}
	got := make(chan []string, 1)
	go func() {
		d, read := c.runningRepoDigests(context.Background(), "a", "h", &model.ComposeProject{}, "a-web-1")
		if read {
			t.Error("the hung inspect counts as read")
		}
		got <- d
	}()
	select {
	case d := <-got:
		if d != nil {
			t.Fatalf("digests = %v, want none", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("hung inspect never hit its deadline")
	}
}

// TestQueuedAutoSyncHonoursReload: a sync queued by an autoSync poll behind a
// running pass is dropped when a reload turned autoSync off; with autoSync
// still on, or for a queued manual sync, it runs.
func TestQueuedAutoSyncHonoursReload(t *testing.T) {
	for _, tc := range []struct {
		name       string
		manual     bool
		autoSyncOn bool
		wantSync   bool
	}{
		{"poll, autoSync off", false, false, false},
		{"poll, autoSync on", false, true, true},
		{"manual, autoSync off", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
			cfg := secretSyncConfig("q", repo)
			cfg.Apps[0].AutoSync = true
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
				c.reconcile(ctx, "q", false, true) // a check in flight
			}()
			<-gate.entered
			if st := c.reconcile(ctx, "q", true, !tc.manual); st != nil {
				t.Fatalf("request behind a pass = %+v, want queued (nil)", st)
			}
			// A new commit the queued sync would deploy, then the reload.
			commitCompose(t, repo, secretCompose("busybox:1.36", ""))
			next := secretSyncConfig("q", repo)
			next.Apps[0].AutoSync = tc.autoSyncOn
			if _, err := c.Reload(next, false); err != nil {
				t.Fatalf("Reload: %v", err)
			}
			close(gate.release)
			<-done

			synced := func() bool {
				st, ok := c.Store.Get("q")
				return ok && st.Desired != nil && st.Desired.Services["web"].Image == "busybox:1.36"
			}
			if tc.wantSync {
				waitUntil(t, "the queued sync", synced)
				return
			}
			time.Sleep(300 * time.Millisecond)
			waitUntil(t, "the pass to end", func() bool { return !c.InFlight("q") })
			if synced() {
				t.Fatal("queued autoSync pass ran after a reload turned autoSync off")
			}
		})
	}
}

// TestOrphanScanHungHostKeepsOthers: a hung host does not blank a healthy
// host's orphans, and keeps its own entries from the last scan.
func TestOrphanScanHungHostKeepsOthers(t *testing.T) {
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "a", Runtime: "mem"}, {Name: "b", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.scanTimeout = 200 * time.Millisecond
	c.runtimes["a"] = &fakeResRuntime{vols: []model.Volume{{Name: "old_data", Project: "old"}}}
	c.runtimes["b"] = &fakeResRuntime{vols: []model.Volume{{Name: "gone_data", Project: "gone"}}}
	if got := c.Orphans(context.Background()); len(got) != 2 {
		t.Fatalf("first scan = %+v", got)
	}
	c.runtimes["a"] = &blockingRuntime{entered: make(chan struct{}, 4)}
	got := c.Orphans(context.Background())
	want := []model.Orphan{
		{Host: "a", Kind: "volume", Name: "old_data", Project: "old"},
		{Host: "b", Kind: "volume", Name: "gone_data", Project: "gone"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("scan with a hung host = %+v, want %+v", got, want)
	}
	if !c.OrphansIncomplete() {
		t.Fatal("hung host not reported incomplete")
	}
}

// TestOrphanScanOfACallerThatLeft: a scan its caller gave up on leaves the last
// report as it was, and does not call it incomplete.
func TestOrphanScanOfACallerThatLeft(t *testing.T) {
	c, err := New(&config.Config{Hosts: []config.Host{{Name: "a", Runtime: "mem"}}}, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.runtimes["a"] = &fakeResRuntime{vols: []model.Volume{{Name: "old_data", Project: "old"}}}
	c.Orphans(context.Background())
	rt := &blockingRuntime{entered: make(chan struct{}, 1)}
	c.runtimes["a"] = rt
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Orphans(ctx)
	}()
	<-rt.entered
	last := cachedOrphans(c)
	cancel()
	<-done
	want := model.Orphan{Host: "a", Kind: "volume", Name: "old_data", Project: "old"}
	got := cachedOrphans(c)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("report = %+v, want only %+v", got, want)
	}
	if c.OrphansIncomplete() {
		t.Error("a cancelled scan marked the report incomplete")
	}
	if &got[0] != &last[0] { // every scan that counts makes a new list
		t.Error("a cancelled scan counts as the last one")
	}
}

// TestLifecycleRefusesForeignProject: a lifecycle action does not act on a
// compose project another app or draft owns.
func TestLifecycleRefusesForeignProject(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("own", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "own", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.mu.Lock()
	c.claimLocked("mock", "own", "other")
	c.mu.Unlock()
	st := c.Lifecycle(ctx, "own", "stop")
	if st == nil || !strings.Contains(st.Error, "owned by other") {
		t.Fatalf("stop of a foreign project = %+v", st)
	}
	live, _ := c.runtimes["mock"].ListContainers(ctx, "own")
	for _, ct := range live {
		if ct.State != "running" {
			t.Fatalf("container %s is %s after a refused stop", ct.Name, ct.State)
		}
	}
}
