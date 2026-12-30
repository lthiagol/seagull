package source

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// TestNoRefFollowsTheDefaultBranch: an app without a ref goes with the repo's
// default branch when that changes, in the checkout it already has, and goes on
// once the old branch is deleted.
func TestNoRefFollowsTheDefaultBranch(t *testing.T) {
	repo, cache := pollTestRepo(t, "app"), t.TempDir()
	app := model.App{Name: "a", Repo: repo, Path: "compose.yaml"}
	loadImage(t, NewGit(cache), app)
	g := NewGit(cache)
	kept := filepath.Join(g.checkoutDir(app), "kept")
	writeTestFile(t, kept, "")

	runGitIn(t, repo, "checkout", "-q", "-b", "trunk")
	pushImage(t, repo, "busybox:2")
	if img := loadImage(t, g, app); img != "busybox:2" {
		t.Errorf("image after the switch to trunk = %q, want busybox:2", img)
	}
	runGitIn(t, repo, "branch", "-D", "main")
	pushImage(t, repo, "busybox:3")
	if img := loadImage(t, g, app); img != "busybox:3" {
		t.Errorf("image once main is deleted = %q, want busybox:3", img)
	}
	if !exists(kept) {
		t.Error("the checkout was cloned anew")
	}
}

// TestBranchWinsOverTag: a ref that names a branch and a tag is the branch at
// the clone and at each fetch, and the tag only while there is no such branch.
func TestBranchWinsOverTag(t *testing.T) {
	repo := pollTestRepo(t, "app")
	runGitIn(t, repo, "tag", "rel")
	runGitIn(t, repo, "checkout", "-q", "-b", "rel")
	pushImage(t, repo, "busybox:2")
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: repo, Ref: "rel", Path: "compose.yaml"}
	want := func(what, image string) {
		t.Helper()
		if img := loadImage(t, g, app); img != image {
			t.Errorf("%s: image = %q, want %s", what, img, image)
		}
	}
	want("clone", "busybox:2")
	want("fetch", "busybox:2")
	runGitIn(t, repo, "checkout", "-q", "main")
	runGitIn(t, repo, "branch", "-D", "rel")
	want("the branch is gone", "busybox")
	runGitIn(t, repo, "checkout", "-q", "-b", "rel")
	pushImage(t, repo, "busybox:3")
	want("the branch is back", "busybox:3")
}

// TestMovedTagDoesNotBreakTheFetch: tags moved upstream are no error for an app
// on a branch, and an app on such a tag follows it.
func TestMovedTagDoesNotBreakTheFetch(t *testing.T) {
	for _, ref := range []string{"", "main", "v1"} {
		repo := pollTestRepo(t, "app")
		runGitIn(t, repo, "tag", "v1")
		g := NewGit(t.TempDir())
		app := model.App{Name: "a", Repo: repo, Ref: ref, Path: "compose.yaml"}
		loadImage(t, g, app)
		// Also where the git config asks for all tags.
		runGitIn(t, g.checkoutDir(app), "config", "remote.origin.tagOpt", "--tags")
		for i := 2; i < 4; i++ {
			image := fmt.Sprintf("busybox:%d", i)
			pushImage(t, repo, image)
			runGitIn(t, repo, "tag", "-f", "v1")
			if img := loadImage(t, g, app); img != image {
				t.Errorf("ref %q: image = %q, want %s", ref, img, image)
			}
		}
	}
}

// TestFailedBranchFetchTakesNoTag: only a branch that is not there makes way for
// the tag of its name. On any other failure the load fails, asks no more, and
// the checkout stays at the branch's commit.
func TestFailedBranchFetchTakesNoTag(t *testing.T) {
	log := gitCalls(t)
	repo := pollTestRepo(t, "app")
	runGitIn(t, repo, "tag", "rel")
	runGitIn(t, repo, "checkout", "-q", "-b", "rel")
	pushImage(t, repo, "busybox:2")
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: repo, Ref: "rel", Path: "compose.yaml"}
	loadImage(t, g, app)
	want := runGitIn(t, repo, "rev-parse", "refs/heads/rel")

	next, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *' refs/heads/rel') echo \"$*\" >> \"$GIT_CALL_LOG\"; echo 'fatal: Could not resolve host: git.example' >&2; exit 128 ;; esac\nexec %q \"$@\"\n", next)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Load(context.Background(), app); !unreachable(err) {
		t.Errorf("load = %v, want an unreachable remote", err)
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), " fetch ") != 1 {
		t.Errorf("want one fetch, got:\n%s", b)
	}
	if rev, err := g.Revision(context.Background(), app); err != nil || rev != want {
		t.Errorf("revision = %s, %v; want the branch's %s", rev, err, want)
	}
}

// TestCommitIDAsRef: a full commit id is fetched as it is, with one call.
func TestCommitIDAsRef(t *testing.T) {
	log := gitCalls(t)
	repo := pollTestRepo(t, "app")
	first := runGitIn(t, repo, "rev-parse", "HEAD")
	pushImage(t, repo, "busybox:2")
	g := NewGit(t.TempDir())
	// A preview keeps its checkout when its ref changes.
	app := model.App{Name: "p", Repo: repo, Ref: "main", Path: "compose.yaml", Project: "p"}
	loadImage(t, g, app)
	app.Ref = first
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if img := loadImage(t, g, app); img != "busybox" {
		t.Errorf("image at the first commit = %q, want busybox", img)
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), " fetch ") != 1 {
		t.Errorf("want one fetch, got:\n%s", b)
	}
}

// TestTagRefInAnyLocale: git's messages are read, so they must not come
// translated: a tag is found after git says that there is no such branch.
func TestTagRefInAnyLocale(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	repo := pollTestRepo(t, "app")
	runGitIn(t, repo, "tag", "v1")
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\ncase \"$LC_ALL $*\" in 'C '*) ;; *refs/heads/v1*) echo 'fatal: Remote-Referenz nicht gefunden' >&2; exit 128 ;; esac\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: repo, Ref: "v1", Path: "compose.yaml"}
	for range 2 {
		if img := loadImage(t, g, app); img != "busybox" {
			t.Errorf("image = %q, want busybox", img)
		}
	}
}

// TestEditsSurviveAFailedLoad: an edited file that a load reset is reported by
// the first load that succeeds, once, with what was edited in between.
func TestEditsSurviveAFailedLoad(t *testing.T) {
	ctx := context.Background()
	repo := pollTestRepo(t, "app")
	writeTestFile(t, filepath.Join(repo, "app.conf"), "a\n")
	writeTestFile(t, filepath.Join(repo, "b.conf"), "b\n")
	runGitIn(t, repo, "add", "-A")
	runGitIn(t, repo, "commit", "-qm", "conf")
	g := NewGit(t.TempDir())
	app := secretApp(t, repo, "compose.yaml")
	loadImage(t, g, app)
	secret, err := os.ReadFile(app.SecretEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(app.SecretEnv); err != nil {
		t.Fatal(err)
	}
	one, two := filepath.Join(g.checkoutDir(app), "app.conf"), filepath.Join(g.checkoutDir(app), "b.conf")
	for _, f := range []string{one, two, one} {
		writeTestFile(t, f, "edited\n")
		if _, _, err := g.Load(ctx, app); err == nil {
			t.Fatal("a load without its secret file succeeded")
		}
		if b, _ := os.ReadFile(f); string(b) == "edited\n" {
			t.Fatalf("%s was not reset", f)
		}
	}
	// What a lifecycle action loads does not take the edits.
	writeTestFile(t, app.SecretEnv, string(secret))
	if proj, _, err := g.LoadExisting(ctx, app); err != nil || len(proj.LocalEdits) != 0 {
		t.Fatalf("LoadExisting: %+v, %v; want no edits", proj, err)
	}
	proj, _, _, err := g.LoadFetched(ctx, app)
	if err != nil || !reflect.DeepEqual(proj.LocalEdits, []string{one, two}) {
		t.Fatalf("first good load: %+v, %v; want the edits %v", proj, err, []string{one, two})
	}
	if proj, _, err := g.Load(ctx, app); err != nil || len(proj.LocalEdits) != 0 {
		t.Fatalf("second good load: %+v, %v; want no edits", proj, err)
	}
}

// TestForgetDropsKeptEdits: edits kept from a failed load go with the checkout,
// so a new one does not report them.
func TestForgetDropsKeptEdits(t *testing.T) {
	ctx := context.Background()
	g := NewGit(t.TempDir())
	app := secretApp(t, pollTestRepo(t, "app"), "compose.yaml")
	loadImage(t, g, app)
	secret := app.SecretEnv
	app.SecretEnv = filepath.Join(t.TempDir(), "missing")
	file := filepath.Join(g.checkoutDir(app), "compose.yaml")
	writeTestFile(t, file, "edited\n")
	if _, _, err := g.Load(ctx, app); err == nil {
		t.Fatal("a load without its secret file succeeded")
	}
	if got := g.edits[g.checkoutDir(app)]; !reflect.DeepEqual(got, []string{file}) {
		t.Fatalf("kept edits = %v, want %s", got, file)
	}
	if err := g.Forget(g.CheckoutKey(app)); err != nil {
		t.Fatal(err)
	}
	app.SecretEnv = secret
	if proj, _, err := g.Load(ctx, app); err != nil || len(proj.LocalEdits) != 0 {
		t.Fatalf("load after Forget: %+v, %v; want no edits", proj, err)
	}
}
