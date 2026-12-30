package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// TestPollsIgnoreContainerFiles: an autoSync app that writes into its own bound
// folder is not applied again by the polls, with or without a fetch and during
// a git outage; a commit to the folder is applied once.
func TestPollsIgnoreContainerFiles(t *testing.T) {
	ctx := context.Background()
	c, _, down, up := outageController(t, config.App{Name: "bf", AutoSync: true})
	a, _ := c.appFor("bf")
	repo := strings.TrimPrefix(a.Repo, "file://")
	commit := func(content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(repo, "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "data", "seed"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		gitCmd(t, repo, "add", "data")
		commitCompose(t, a.Repo, gitDownCompose+"    volumes: [\"./data:/data\"]\n")
	}
	commit("1")
	if st := c.Reconcile(ctx, "bf", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("first sync: %+v", st)
	}
	poll := func(what string) *model.AppStatus {
		t.Helper()
		db := filepath.Join(c.git.CacheDir, c.git.CheckoutKey(a), "data", "db")
		if err := os.WriteFile(db, []byte(what), 0o644); err != nil {
			t.Fatal(err)
		}
		st := c.reconcile(ctx, "bf", true, true)
		if st == nil || st.Error != "" || st.Sync != model.SyncSynced {
			t.Fatalf("%s: %+v, want Synced", what, st)
		}
		return st
	}
	quiet := func(what string) {
		t.Helper()
		if st := poll(what); len(st.Applied) != 0 {
			t.Fatalf("%s: applied %v, want nothing", what, st.Applied)
		}
	}
	setInterval := func(d time.Duration) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.apps[0].Interval = d
	}
	quiet("a poll that fetches")
	down()
	setInterval(time.Hour)
	fetchedAgo(c, "bf", 0)
	if st := poll("a poll of the last fetched commit"); len(st.Applied) != 0 || len(st.Warnings) != 0 {
		t.Fatalf("a poll of the last fetched commit: applied %v, warnings %q; want none", st.Applied, st.Warnings)
	}
	setInterval(0)
	if st := poll("a poll during a git outage"); !st.Diff.Empty() || len(st.Warnings) == 0 {
		t.Fatalf("a poll during a git outage: diff %v, warnings %q; want no diff and a warning", st.Diff, st.Warnings)
	}
	up()
	commit("2")
	if st := poll("a commit to the folder"); len(st.Applied) != 1 {
		t.Fatalf("a commit to the folder: applied %v, want one change", st.Applied)
	}
	quiet("after the commit")
}
