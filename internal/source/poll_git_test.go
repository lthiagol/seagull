package source

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// pollTestRepo makes a repo with one commit of compose.yaml and returns its path.
func pollTestRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: busybox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, dir, "add", "-A", "-f")
	runGitIn(t, dir, "commit", "-qm", "init")
	return dir
}

func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitCalls puts a git first on PATH that appends its arguments to a log (the
// returned path) and then runs the real git, so a test can see which git
// calls a controller path makes.
func gitCalls(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> \"$GIT_CALL_LOG\"\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv("GIT_CALL_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// TestRevisionMatchesRevParse: the revision read from the ref files is the one
// git reports, for a branch, a packed branch and a detached HEAD, and the
// file read settles each of them without git.
func TestRevisionMatchesRevParse(t *testing.T) {
	repo := pollTestRepo(t, "rev")
	g := NewGit(t.TempDir())
	app := model.App{Name: "rev", Repo: repo, Ref: "main", Path: "compose.yaml"}
	ctx := context.Background()
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	dir := g.checkoutDir(app)
	check := func(what string) {
		t.Helper()
		want := runGitIn(t, dir, "rev-parse", "HEAD")
		got, err := g.Revision(ctx, app)
		if err != nil || got != want {
			t.Fatalf("%s: Revision = %q, %v; want %s", what, got, err, want)
		}
		if id, ok := headCommit(dir); !ok || id != want {
			t.Fatalf("%s: headCommit = %q, %v; want %s read from the ref files", what, id, ok, want)
		}
	}

	check("branch")

	// A second commit, pulled by a second load: the loose ref moves.
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte("services:\n  web:\n    image: busybox:1.36\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "commit", "-qam", "bump")
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	check("branch after a pull")

	runGitIn(t, dir, "pack-refs", "--all")
	if _, err := os.Stat(filepath.Join(dir, ".git", "refs", "heads", "main")); !os.IsNotExist(err) {
		t.Fatalf("pack-refs left a loose main: %v", err)
	}
	check("packed-refs")

	runGitIn(t, dir, "checkout", "-q", "--detach")
	check("detached")
}

// TestSecondPollSkipsSetURL: the origin is set when the checkout is cloned and
// when its URL changes, and not again while it stays the same. Each poll still
// fetches.
func TestSecondPollSkipsSetURL(t *testing.T) {
	log := gitCalls(t)
	first, second := pollTestRepo(t, "first"), pollTestRepo(t, "second")
	g := NewGit(t.TempDir())
	app := model.App{Name: "blog-x", Repo: first, Ref: "main", Path: "compose.yaml", Project: "blog-x"}
	ctx := context.Background()
	// poll loads app and returns the git calls that load made.
	poll := func(a model.App) string {
		t.Helper()
		if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if _, _, err := g.Load(ctx, a); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(log)
		return string(b)
	}

	if out := poll(app); strings.Contains(out, "remote set-url") {
		t.Fatalf("clone ran set-url:\n%s", out)
	}
	out := poll(app)
	if strings.Contains(out, "remote set-url") || !strings.Contains(out, "fetch") {
		t.Fatalf("second poll with the same URL: want fetch and no set-url, got:\n%s", out)
	}

	app.Repo = second
	if out := poll(app); strings.Count(out, "remote set-url") != 1 {
		t.Fatalf("changed URL: want exactly one set-url, got:\n%s", out)
	}
	dir := g.checkoutDir(app)
	if got := runGitIn(t, dir, "remote", "get-url", "origin"); got != "file://"+second {
		t.Fatalf("origin = %q, want file://%s", got, second)
	}
	if out := poll(app); strings.Contains(out, "remote set-url") {
		t.Fatalf("poll after the change: want no set-url, got:\n%s", out)
	}
}

// TestCheckoutLocksFollowUse: a key's lock entry lives while a caller holds or
// waits for it, and a removed checkout's origin memo goes with it.
func TestCheckoutLocksFollowUse(t *testing.T) {
	repo := pollTestRepo(t, "locks")
	g := NewGit(t.TempDir())
	app := model.App{Name: "blog", Repo: repo, Ref: "main", Path: "compose.yaml"}
	ctx := context.Background()
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	counts := func() (locks, origins int) {
		g.metaMu.Lock()
		defer g.metaMu.Unlock()
		return len(g.locks), len(g.origins)
	}
	if locks, origins := counts(); locks != 0 || origins != 1 {
		t.Fatalf("after a load: %d locks, %d origins; want 0 and 1", locks, origins)
	}

	dir := g.checkoutDir(app)
	a := g.lockFor(dir)
	b := g.lockFor(dir)
	if a != b {
		t.Fatal("two callers got different locks for one key")
	}
	g.unlockFor(dir)
	if locks, _ := counts(); locks != 1 {
		t.Fatalf("with one caller still waiting: %d locks, want 1", locks)
	}
	g.unlockFor(dir)
	if locks, _ := counts(); locks != 0 {
		t.Fatalf("after the last caller: %d locks, want 0", locks)
	}

	if err := g.Forget(g.CheckoutKey(app)); err != nil {
		t.Fatal(err)
	}
	if locks, origins := counts(); locks != 0 || origins != 0 {
		t.Fatalf("after Forget: %d locks, %d origins; want 0 and 0", locks, origins)
	}
}
