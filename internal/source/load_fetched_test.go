package source

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestLoadFetchedStaysAtTheLastFetch: LoadFetched runs no fetch and stays at the
// commit the last Load fetched, for a named ref and for the default branch.
func TestLoadFetchedStaysAtTheLastFetch(t *testing.T) {
	log := gitCalls(t)
	ctx := context.Background()
	for _, ref := range []string{"main", ""} {
		repo := pollTestRepo(t, "app")
		g := NewGit(t.TempDir())
		app := model.App{Name: "a", Repo: repo, Ref: ref, Path: "compose.yaml"}
		if _, _, err := g.Load(ctx, app); err != nil {
			t.Fatal(err)
		}
		first := runGitIn(t, repo, "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte("services:\n  web:\n    image: busybox:2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGitIn(t, repo, "commit", "-qam", "two")
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
		proj, _, fetched, err := g.LoadFetched(ctx, app)
		if err != nil || fetched {
			t.Fatalf("ref %q: LoadFetched: fetched %v, err %v", ref, fetched, err)
		}
		if img := proj.Services["web"].Image; img != "busybox" {
			t.Errorf("ref %q: image = %q, want the last fetched busybox", ref, img)
		}
		if rev, _ := g.Revision(ctx, app); rev != first {
			t.Errorf("ref %q: revision = %s, want %s", ref, rev, first)
		}
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "fetch") || strings.Contains(string(b), "clone") {
			t.Errorf("ref %q: LoadFetched used the remote:\n%s", ref, b)
		}
	}
}

// TestLoadFetchedResetsAndReportsEdits: a tracked file edited in the checkout is
// reset and reported by LoadFetched exactly as by Load.
func TestLoadFetchedResetsAndReportsEdits(t *testing.T) {
	ctx := context.Background()
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: pollTestRepo(t, "app"), Ref: "main", Path: "compose.yaml"}
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(g.checkoutDir(app), "compose.yaml")
	edit := func() {
		t.Helper()
		if err := os.WriteFile(file, []byte("services:\n  web:\n    image: tampered\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit()
	want, _, err := g.Load(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	edit()
	got, _, fetched, err := g.LoadFetched(ctx, app)
	if err != nil || fetched {
		t.Fatalf("LoadFetched: fetched %v, err %v", fetched, err)
	}
	if !reflect.DeepEqual(got.LocalEdits, []string{file}) || !reflect.DeepEqual(got, want) {
		t.Errorf("LoadFetched = %+v, want what Load gave: %+v", got, want)
	}
	if b, _ := os.ReadFile(file); string(b) != "services:\n  web:\n    image: busybox\n" {
		t.Errorf("compose.yaml after LoadFetched = %q, want the git content", b)
	}
	again, _, _, err := g.LoadFetched(ctx, app)
	if err != nil || len(again.LocalEdits) != 0 {
		t.Errorf("second LoadFetched: edits %v, err %v; want none", again.LocalEdits, err)
	}
}

// TestLoadFetchedFetchesWhenItMust: with no checkout, or one whose origin is
// another repo (a preview whose app moved), LoadFetched is a full Load, and it
// says so also when that fails.
func TestLoadFetchedFetchesWhenItMust(t *testing.T) {
	ctx := context.Background()
	g := NewGit(t.TempDir())
	app := model.App{Name: "p", Repo: pollTestRepo(t, "first"), Ref: "main", Path: "compose.yaml", Project: "p"}
	if _, _, fetched, err := g.LoadFetched(ctx, app); err != nil || !fetched {
		t.Fatalf("no checkout: fetched %v, err %v; want a clone", fetched, err)
	}
	second := pollTestRepo(t, "second")
	runGitIn(t, second, "commit", "-q", "--allow-empty", "-m", "two")
	app.Repo = second
	if _, _, fetched, err := g.LoadFetched(ctx, app); err != nil || !fetched {
		t.Fatalf("other origin: fetched %v, err %v; want a fetch", fetched, err)
	}
	if rev, _ := g.Revision(ctx, app); rev != runGitIn(t, second, "rev-parse", "HEAD") {
		t.Errorf("revision = %s, want the second repo's HEAD", rev)
	}
	app.Repo = filepath.Join(t.TempDir(), "missing")
	if _, _, fetched, err := g.LoadFetched(ctx, app); !unreachable(err) || !fetched {
		t.Errorf("missing repo: fetched %v, err %v; want an unreachable fetch", fetched, err)
	}
}

// TestLoadFetchedDropsHandMadeCommits: a commit or a checkout made by hand in
// the checkout is not what git served, so LoadFetched resets it.
func TestLoadFetchedDropsHandMadeCommits(t *testing.T) {
	ctx := context.Background()
	for _, ref := range []string{"main", ""} {
		g := NewGit(t.TempDir())
		repo := pollTestRepo(t, "app")
		app := model.App{Name: "a", Repo: repo, Ref: ref, Path: "compose.yaml"}
		// The clone and the fetch each record their commit: a new one is pushed
		// in between.
		for i := range 2 {
			if i == 1 {
				runGitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "two")
			}
			if _, _, err := g.Load(ctx, app); err != nil {
				t.Fatal(err)
			}
			dir := g.checkoutDir(app)
			want := runGitIn(t, repo, "rev-parse", "HEAD")
			if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: tampered\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGitIn(t, dir, "commit", "-qam", "by hand")
			proj, _, fetched, err := g.LoadFetched(ctx, app)
			if err != nil || fetched {
				t.Fatalf("ref %q load %d: fetched %v, err %v", ref, i, fetched, err)
			}
			if img := proj.Services["web"].Image; img != "busybox" {
				t.Errorf("ref %q load %d: image = %q, want the fetched busybox", ref, i, img)
			}
			if rev, _ := g.Revision(ctx, app); rev != want {
				t.Errorf("ref %q load %d: revision = %s, want %s", ref, i, rev, want)
			}
		}
	}
}

// TestLoadFetchedReftable: the fetched commit is recorded too when git keeps
// its refs in a format only git reads (a git without it uses files: no harm).
func TestLoadFetchedReftable(t *testing.T) {
	ctx := context.Background()
	t.Setenv("GIT_DEFAULT_REF_FORMAT", "reftable")
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: pollTestRepo(t, "app"), Ref: "main", Path: "compose.yaml"}
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	if _, _, fetched, err := g.LoadFetched(ctx, app); err != nil || fetched {
		t.Fatalf("LoadFetched: fetched %v, err %v; want the recorded commit", fetched, err)
	}
}

// TestLoadFetchedAfterFailedRepoChange: when the fetch of a new repo fails, the
// old repo's commit is not taken for it: the next load fetches.
func TestLoadFetchedAfterFailedRepoChange(t *testing.T) {
	ctx := context.Background()
	g := NewGit(t.TempDir())
	app := model.App{Name: "p", Repo: pollTestRepo(t, "first"), Ref: "main", Path: "compose.yaml", Project: "p"}
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	app.Repo = filepath.Join(t.TempDir(), "missing")
	for i := range 2 {
		if _, _, fetched, err := g.LoadFetched(ctx, app); err == nil || !fetched {
			t.Errorf("load %d: fetched %v, err %v; want a failed fetch", i, fetched, err)
		}
	}
}
