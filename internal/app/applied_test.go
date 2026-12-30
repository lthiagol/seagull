package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// The controller must wire the applied-config store: without it a commit that
// changes only mem_limit reports Synced and never deploys.
func TestReconcileAppliesUnmodelledKey(t *testing.T) {
	const compose = "services:\n  web:\n    image: busybox:1.37\n    mem_limit: 64m\n"
	repo := gitRepo(t, "web", compose)
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "web", Host: "mock", Repo: repo, Path: "docker-compose.yml"}},
	}
	c, err := New(cfg, filepath.Join(t.TempDir(), "repos"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "web", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	commitCompose(t, repo, strings.Replace(compose, "64m", "128m", 1))
	st := c.Reconcile(ctx, "web", false)
	if st == nil || st.Sync != model.SyncOutOfSync || len(st.Diff.Items) != 1 || !strings.Contains(st.Diff.Items[0].Reason, "mem_limit") {
		t.Fatalf("after a mem_limit commit: %+v", st)
	}
	if st = c.Reconcile(ctx, "web", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("after the sync: %+v", st)
	}
}

// A verify that fails is not repeated by the automatic passes, its error stays
// in the history, and a manual sync tries again.
func TestFailedVerifyIsHeldAcrossPolls(t *testing.T) {
	repo := gitRepo(t, "web", "services:\n  web:\n    image: busybox:1.37\n")
	cfg := &config.Config{
		Hosts: []config.Host{{Name: "mock", Runtime: "mem"}},
		Apps:  []config.App{{Name: "web", Host: "mock", Repo: repo, Path: "docker-compose.yml", AutoSync: true}},
	}
	dir := t.TempDir()
	c, err := New(cfg, filepath.Join(dir, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "web", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	// Without its record the running stack is unverified, as after an upgrade.
	if err := os.Remove(filepath.Join(dir, "state", "web.applied.json")); err != nil {
		t.Fatal(err)
	}
	rt := c.runtimes["mock"].(*mem.Runtime)
	rt.FailUpNoPull = errors.New("boom")

	for i := 1; i <= 3; i++ {
		st := c.reconcile(ctx, "web", true, true)
		if rt.UpNoPullCalls != 1 || st.Sync != model.SyncSynced || len(st.Warnings) != 1 {
			t.Fatalf("pass %d: UpNoPull calls %d, %+v; want one call in all, Synced, one warning", i, rt.UpNoPullCalls, st)
		}
	}
	inHistory := false
	for _, e := range c.Store.Events("web", 50) {
		inHistory = inHistory || strings.Contains(e.Summary, "not verified against git: boom")
	}
	if !inHistory {
		t.Fatal("the verify error is not in the history")
	}
	if st := c.Reconcile(ctx, "web", true); rt.UpNoPullCalls != 2 || len(st.Warnings) != 0 {
		t.Fatalf("manual sync: UpNoPull calls %d, %+v; want verified", rt.UpNoPullCalls, st)
	}
}
