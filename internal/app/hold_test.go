package app

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// stuckRuntime wraps a runtime whose Up does nothing while stuck is set: an
// apply that leaves the pending set as it was. ups counts the Up calls. When
// gate is set, Up reports on entered and waits for gate before it runs.
type stuckRuntime struct {
	runtime.Runtime
	stuck   bool
	gate    chan struct{}
	entered chan struct{}
	ups     atomic.Int32
}

func (r *stuckRuntime) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	r.ups.Add(1)
	if r.gate != nil {
		r.entered <- struct{}{}
		<-r.gate
	}
	if r.stuck {
		return nil
	}
	return r.Runtime.Up(ctx, app, proj, path)
}

// notAppliedWarningOf returns the "compose did not apply" warning of a status.
func notAppliedWarningOf(st *model.AppStatus) string {
	for _, w := range st.Warnings {
		if strings.HasPrefix(w, "compose did not apply") {
			return w
		}
	}
	return ""
}

// holds is the number of per-app holds the controller keeps.
func holds(c *Controller) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.states {
		if s.notConverged != "" {
			n++
		}
	}
	return n
}

// TestAutoSyncHoldsUnconvergedSet: an autoSync apply that leaves the same
// changes pending is not repeated by the later automatic passes, and a manual
// sync applies again. The held status says so, and the history does not grow
// on every poll.
func TestAutoSyncHoldsUnconvergedSet(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("hd", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "hd", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rt := &stuckRuntime{Runtime: c.runtimes["mock"], stuck: true}
	c.runtimes["mock"] = rt
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	count := func() int { return len(c.Store.Events("hd", 50)) }
	base := count()

	// Pass 1 applies, the set stays pending: warned, recorded once.
	st := c.reconcile(ctx, "hd", true, true)
	if rt.ups.Load() != 1 || st.Sync != model.SyncOutOfSync || len(st.Applied) == 0 {
		t.Fatalf("pass 1: ups=%d sync=%s applied=%d, want one apply left out of sync", rt.ups.Load(), st.Sync, len(st.Applied))
	}
	first := notAppliedWarningOf(st)
	if first == "" {
		t.Fatalf("pass 1 warnings = %q, want the not-applied warning", st.Warnings)
	}
	if n := count(); n != base+1 {
		t.Fatalf("pass 1: %d events, want %d", n, base+1)
	}

	// Passes 2 and 3: held, no apply, the same warning, no new event.
	for i := 2; i <= 3; i++ {
		st = c.reconcile(ctx, "hd", true, true)
		if rt.ups.Load() != 1 {
			t.Fatalf("pass %d: ups=%d, want the held set not applied again", i, rt.ups.Load())
		}
		if w := notAppliedWarningOf(st); w != first {
			t.Fatalf("pass %d warning = %q, want %q", i, w, first)
		}
		if st.Sync != model.SyncOutOfSync || len(st.Applied) != 0 {
			t.Fatalf("pass %d: sync=%s applied=%v", i, st.Sync, st.Applied)
		}
	}
	if n := count(); n != base+1 {
		t.Fatalf("held passes: %d events, want %d", n, base+1)
	}

	// A manual sync always applies, held or not.
	if st := c.Reconcile(ctx, "hd", true); st == nil || rt.ups.Load() != 2 {
		t.Fatalf("manual sync: ups=%d (st=%+v), want it applied", rt.ups.Load(), st)
	}

	// The desired state moves on: the changed set is applied by the next pass.
	commitCompose(t, repo, secretCompose("busybox:1.39", ""))
	st = c.reconcile(ctx, "hd", true, true)
	if rt.ups.Load() != 3 || len(st.Applied) == 0 {
		t.Fatalf("changed set: ups=%d applied=%v, want applied", rt.ups.Load(), st.Applied)
	}
}

// TestQueuedManualSyncBypassesHold: a manual sync requested while a pass runs
// is queued, and the queued pass applies even though the set is held.
func TestQueuedManualSyncBypassesHold(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("qm", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "qm", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rt := &stuckRuntime{Runtime: c.runtimes["mock"], stuck: true, entered: make(chan struct{}, 8)}
	c.runtimes["mock"] = rt
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	if st := c.reconcile(ctx, "qm", true, true); st.Sync != model.SyncOutOfSync {
		t.Fatalf("pass 1 = %+v, want the set left pending", st)
	}
	if holds(c) != 1 {
		t.Fatalf("pass 1 left %d holds, want the set held", holds(c))
	}

	// Pass 2 is a manual sync, held inside Up. A sync asked for meanwhile is
	// queued, not run.
	rt.gate = make(chan struct{})
	done := make(chan struct{})
	go func() {
		c.Reconcile(ctx, "qm", true)
		close(done)
	}()
	select {
	case <-rt.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("pass 2 never reached Up: a manual sync is held")
	}
	if st := c.Reconcile(ctx, "qm", true); st != nil {
		t.Fatalf("sync during a pass = %+v, want it queued (nil)", st)
	}
	close(rt.gate)
	<-done

	// The queued manual pass runs after pass 2 ends, and applies the held set.
	deadline := time.Now().Add(10 * time.Second)
	for rt.ups.Load() != 3 || c.InFlight("qm") {
		if time.Now().After(deadline) {
			t.Fatalf("queued sync: ups=%d inFlight=%v, want the queued pass to apply the held set", rt.ups.Load(), c.InFlight("qm"))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAutoSyncConvergedClearsHold: an apply that converges records nothing
// to hold and raises no warning.
func TestAutoSyncConvergedClearsHold(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("cv", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "cv", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	st := c.reconcile(ctx, "cv", true, true)
	if st.Sync != model.SyncSynced || notAppliedWarningOf(st) != "" {
		t.Fatalf("converged pass = %+v, want Synced with no warning", st)
	}
	if holds(c) != 0 {
		t.Fatalf("%d holds after a converged apply, want none", holds(c))
	}
}

// TestReloadRemovalClearsHold: removing an app drops its hold.
func TestReloadRemovalClearsHold(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("rm", repo)
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "rm", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	c.runtimes["mock"] = &stuckRuntime{Runtime: c.runtimes["mock"], stuck: true}
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	c.reconcile(ctx, "rm", true, true)
	c.mu.Lock()
	held := c.peekLocked("rm").notConverged
	c.mu.Unlock()
	if held == "" {
		t.Fatalf("no hold after a stuck apply")
	}

	if _, err := c.Reload(&config.Config{Hosts: cfg.Hosts}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if holds(c) != 0 {
		t.Fatalf("hold survived the app's removal")
	}
}

// TestDiscardDraftClearsHold: a draft's hold goes with the draft, so the
// config app that takes the name up later is not held on a set it never applied.
func TestDiscardDraftClearsHold(t *testing.T) {
	c, _ := draftController(t)
	ctx := context.Background()
	createDraft(t, c, "web")
	writeDraft(t, c, "web", "compose.yaml", draftCompose1)
	runDraft(t, c, "web")
	c.mu.Lock()
	c.runtimes["mock"] = &stuckRuntime{Runtime: c.runtimes["mock"], stuck: true}
	c.mu.Unlock()
	writeDraft(t, c, "web", "compose.yaml", draftCompose2)
	sealDraft(t, c, "web", "second")
	c.reconcile(ctx, "web", true, true)
	if holds(c) != 1 {
		t.Fatalf("holds = %d after a stuck draft apply, want the set held", holds(c))
	}

	if err := c.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if holds(c) != 0 {
		t.Fatalf("discarded draft left %d holds", holds(c))
	}
}

// TestQueuedAutoSyncHonoursHold: an autoSync pass queued behind another and
// handed the slot (queuedPass) does not re-apply a held set either.
func TestQueuedAutoSyncHonoursHold(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cfg := secretSyncConfig("qa", repo)
	cfg.Apps[0].AutoSync = true
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "qa", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	rt := &stuckRuntime{Runtime: c.runtimes["mock"], stuck: true}
	c.runtimes["mock"] = rt
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	if st := c.reconcile(ctx, "qa", true, true); st.Sync != model.SyncOutOfSync || holds(c) != 1 {
		t.Fatalf("pass 1 = %+v, holds=%d; want the set held", st, holds(c))
	}

	// A pass holds the slot with an autoSync pass queued; ending it hands
	// the slot to the queued pass.
	c.mu.Lock()
	c.stateLocked("qa").slot = &slot{}
	c.stateLocked("qa").pending = syncAuto
	c.mu.Unlock()
	c.end("qa")
	deadline := time.Now().Add(10 * time.Second)
	for c.InFlight("qa") {
		if time.Now().After(deadline) {
			t.Fatal("queued autoSync pass never released the slot")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := rt.ups.Load(); n != 1 {
		t.Fatalf("ups = %d, want the queued autoSync pass to hold the set (1)", n)
	}
}
