package source

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// killedGit puts a git first on PATH that runs the real one, until arm is
// called with a subcommand: the next call of it runs the shell line `leave`
// (what a killed git leaves behind) and hangs. The context arm returns ends as
// soon as that call hangs, so the call is killed there.
func killedGit(t *testing.T) (arm func(sub, leave string) context.Context) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	bin, state := t.TempDir(), t.TempDir()
	armed, hung := filepath.Join(state, "armed"), filepath.Join(state, "hung")
	script := fmt.Sprintf(`#!/bin/sh
for last; do :; done
if [ -f %[1]q ]; then
	case " $* " in *" $GIT_KILL_SUB "*)
		eval "$GIT_KILL_LEAVE"
		rm %[1]q
		: > %[2]q
		sleep 60 ;;
	esac
fi
exec %[3]q "$@"
`, armed, hung, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func(sub, leave string) context.Context {
		t.Helper()
		t.Setenv("GIT_KILL_SUB", sub)
		t.Setenv("GIT_KILL_LEAVE", leave)
		_ = os.Remove(hung)
		writeTestFile(t, armed, "")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		t.Cleanup(cancel)
		go func() {
			for ctx.Err() == nil {
				if exists(hung) {
					cancel()
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		return ctx
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func writeTestFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pushImage commits a compose.yaml with image to repo.
func pushImage(t *testing.T, repo, image string) {
	t.Helper()
	writeTestFile(t, filepath.Join(repo, "compose.yaml"), "services:\n  web:\n    image: "+image+"\n")
	runGitIn(t, repo, "commit", "-qam", image)
}

// loadImage loads app and returns its web image.
func loadImage(t *testing.T, g *Git, app model.App) string {
	t.Helper()
	proj, _, err := g.Load(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	return proj.Services["web"].Image
}

// TestKilledFetchDoesNotBlockTheNext: the lock files a killed fetch leaves are
// gone when it returns, and the next load deploys the new commit. A lock that
// was there before the fetch started is someone else's and stays.
func TestKilledFetchDoesNotBlockTheNext(t *testing.T) {
	arm := killedGit(t)
	repo := pollTestRepo(t, "app")
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: repo, Ref: "main", Path: "compose.yaml"}
	loadImage(t, g, app)
	pushImage(t, repo, "busybox:2")

	gitDir := filepath.Join(g.checkoutDir(app), ".git")
	theirs := filepath.Join(gitDir, "config.lock")
	writeTestFile(t, theirs, "")
	before := time.Now().Add(-10 * time.Second)
	if err := os.Chtimes(theirs, before, before); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Load(arm("fetch", ": > .git/shallow.lock; : > .git/refs/heads/main.lock"), app); err == nil {
		t.Fatal("a killed fetch loaded without error")
	}
	for _, l := range []string{"shallow.lock", "refs/heads/main.lock"} {
		if exists(filepath.Join(gitDir, l)) {
			t.Errorf("%s of the killed fetch is still there", l)
		}
	}
	if !exists(theirs) {
		t.Error("a lock older than the killed fetch was removed")
	}
	if img := loadImage(t, g, app); img != "busybox:2" {
		t.Errorf("image after the killed fetch = %q, want busybox:2", img)
	}
}

// TestLeftoverLocksGoByAge: after a restart nobody knows whose a lock is. One
// older than any git call of ours, or from as far in the future, is removed; a
// newer one is kept, and the error it gives is not an outage of the remote.
func TestLeftoverLocksGoByAge(t *testing.T) {
	repo := pollTestRepo(t, "app")
	cache := t.TempDir()
	app := model.App{Name: "a", Repo: repo, Ref: "main", Path: "compose.yaml"}
	loadImage(t, NewGit(cache), app)
	pushImage(t, repo, "busybox:2")

	g := NewGit(cache)
	gitDir := filepath.Join(g.checkoutDir(app), ".git")
	locks := []string{filepath.Join(gitDir, "shallow.lock"), filepath.Join(gitDir, "refs", "heads", "main.lock")}
	date := func(age time.Duration) {
		t.Helper()
		for _, l := range locks {
			writeTestFile(t, l, "")
			made := time.Now().Add(-age)
			if err := os.Chtimes(l, made, made); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, age := range []time.Duration{0, g.Timeout + 30*time.Second} {
		date(age)
		if _, _, err := g.Load(context.Background(), app); err == nil || unreachable(err) {
			t.Fatalf("load with a lock %v old: err %v, unreachable %v; want an error that is no outage", age, err, unreachable(err))
		}
		for _, l := range locks {
			if !exists(l) {
				t.Fatalf("the lock %s, %v old, was removed", l, age)
			}
		}
	}
	for i, age := range []time.Duration{g.Timeout + 2*time.Minute, -24 * time.Hour} {
		image := fmt.Sprintf("busybox:%d", i+3)
		pushImage(t, repo, image)
		date(age)
		if img := loadImage(t, g, app); img != image {
			t.Errorf("image with a lock %v old = %q, want %s", age, img, image)
		}
	}
}

// TestKilledCloneIsClonedAgain: a killed first clone leaves neither a checkout
// nor its temporary folder, and one left by a seagull that was killed itself
// does not stop the next try.
func TestKilledCloneIsClonedAgain(t *testing.T) {
	arm := killedGit(t)
	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: pollTestRepo(t, "app"), Ref: "main", Path: "compose.yaml"}
	if _, _, err := g.Load(arm("clone", `mkdir -p "$last/.git"; : > "$last/.git/shallow.lock"`), app); err == nil {
		t.Fatal("a killed clone loaded without error")
	}
	if ents, err := os.ReadDir(g.CacheDir); err != nil || len(ents) != 0 {
		t.Fatalf("cache after a killed clone = %v, %v; want it empty", ents, err)
	}
	writeTestFile(t, filepath.Join(g.checkoutDir(app)+CloneSuffix, ".git", "shallow.lock"), "")
	if img := loadImage(t, g, app); img != "busybox" {
		t.Errorf("image = %q, want busybox", img)
	}
	if ents, _ := os.ReadDir(g.CacheDir); len(ents) != 1 || ents[0].Name() != g.CheckoutKey(app) {
		t.Errorf("cache after the clone = %v, want only the checkout", ents)
	}
}

// TestHalfCloneHeals: a checkout with only a .git and no commit (a clone
// killed by an older version) is cloned anew. With any other file in it, it may
// have served a deploy: it is left as it is.
func TestHalfCloneHeals(t *testing.T) {
	app := model.App{Name: "a", Repo: pollTestRepo(t, "app"), Ref: "main", Path: "compose.yaml"}
	half := func(g *Git) string {
		dir := g.checkoutDir(app)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		runGitIn(t, dir, "init", "-q", "-b", "main")
		writeTestFile(t, filepath.Join(dir, ".git", "shallow.lock"), "")
		return dir
	}
	g := NewGit(t.TempDir())
	half(g)
	if img := loadImage(t, g, app); img != "busybox" {
		t.Errorf("image = %q, want busybox", img)
	}

	g = NewGit(t.TempDir())
	dir := half(g)
	runGitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "x")
	if neverCloned(dir) {
		t.Error("a checkout with a commit counts as never cloned")
	}

	g = NewGit(t.TempDir())
	served := filepath.Join(half(g), "served.conf")
	writeTestFile(t, served, "bound by a container\n")
	for _, what := range []string{"a broken .git", "no .git"} {
		if _, _, err := g.Load(context.Background(), app); err == nil {
			t.Errorf("a checkout with files and %s loaded without error", what)
		}
		if b, _ := os.ReadFile(served); string(b) != "bound by a container\n" {
			t.Errorf("%s: served.conf = %q, want it untouched", what, b)
		}
		if err := os.RemoveAll(filepath.Join(filepath.Dir(served), ".git")); err != nil {
			t.Fatal(err)
		}
	}
}

// secretApp is an app on repo with a secretEnv file holding DB_PASS=example.
func secretApp(t *testing.T, repo, composePath string) model.App {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "secret.env")
	writeTestFile(t, secret, "DB_PASS=example\n")
	return model.App{Name: "a", Repo: repo, Ref: "main", Path: composePath, SecretEnv: secret}
}

// TestSecretEnvReplacesATrackedOne: a .env the repo tracks, as a file or as a
// symlink, becomes a file of mode 0600 with the secrets, and what the symlink
// names is not written.
func TestSecretEnvReplacesATrackedOne(t *testing.T) {
	for _, kind := range []string{"file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			repo := pollTestRepo(t, "app")
			outside := filepath.Join(t.TempDir(), "outside")
			writeTestFile(t, outside, "keep\n")
			env := filepath.Join(repo, ".env")
			if kind == "file" {
				writeTestFile(t, env, "DB_PASS=\n")
			} else if err := os.Symlink(outside, env); err != nil {
				t.Fatal(err)
			}
			runGitIn(t, repo, "add", "-A", "-f")
			runGitIn(t, repo, "commit", "-qm", "env")

			g := NewGit(t.TempDir())
			app := secretApp(t, repo, "compose.yaml")
			loadImage(t, g, app)
			dst := filepath.Join(g.checkoutDir(app), ".env")
			fi, err := os.Lstat(dst)
			if err != nil || fi.Mode() != 0o600 {
				t.Fatalf(".env mode = %v, %v; want a file of mode 0600", fi.Mode(), err)
			}
			if b, _ := os.ReadFile(dst); string(b) != "DB_PASS=example\n" {
				t.Errorf(".env = %q, want the secret", b)
			}
			// v0.17.0 left the right secret in a file others can read.
			if err := os.Chmod(dst, 0o644); err != nil {
				t.Fatal(err)
			}
			loadImage(t, g, app)
			if fi, err := os.Lstat(dst); err != nil || fi.Mode() != 0o600 {
				t.Errorf("mode of an open .env after a load = %v, %v; want 0600", fi.Mode(), err)
			}
			if b, _ := os.ReadFile(outside); string(b) != "keep\n" {
				t.Errorf("the symlink's target = %q, want it untouched", b)
			}
			if left, _ := filepath.Glob(dst + ".tmp-*"); len(left) != 0 {
				t.Errorf("temporary files left: %v", left)
			}
		})
	}
}

// TestSecretEnvStaysInTheCheckout: a compose folder that is a symlink out of
// the checkout is refused and nothing is written there; one that stays inside
// works.
func TestSecretEnvStaysInTheCheckout(t *testing.T) {
	repo, outside := pollTestRepo(t, "app"), t.TempDir()
	writeTestFile(t, filepath.Join(outside, "compose.yaml"), "services:\n  web:\n    image: busybox\n")
	writeTestFile(t, filepath.Join(repo, "real", "compose.yaml"), "services:\n  web:\n    image: busybox\n")
	for name, target := range map[string]string{"out": outside, "in": "real"} {
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
	runGitIn(t, repo, "add", "-A", "-f")
	runGitIn(t, repo, "commit", "-qm", "links")
	g := NewGit(t.TempDir())

	_, _, err := g.Load(context.Background(), secretApp(t, repo, "out/compose.yaml"))
	if err == nil || !strings.Contains(err.Error(), "the folder of out/compose.yaml is outside the checkout") {
		t.Errorf("folder outside the checkout: err = %v, want it refused", err)
	}
	if exists(filepath.Join(outside, ".env")) {
		t.Error("the secrets were written outside the checkout")
	}

	app := secretApp(t, repo, "in/compose.yaml")
	loadImage(t, g, app)
	if b, _ := os.ReadFile(filepath.Join(g.checkoutDir(app), "real", ".env")); string(b) != "DB_PASS=example\n" {
		t.Errorf("real/.env = %q, want the secret", b)
	}
}

// TestUnchangedCheckDoesNotReset: a load that finds no new commit and no edit
// runs no git reset and leaves the files alone, also with the secrets written
// over a tracked .env. A new commit is still checked out.
func TestUnchangedCheckDoesNotReset(t *testing.T) {
	log := gitCalls(t)
	ctx := context.Background()
	for _, ref := range []string{"main", "", "v1"} {
		t.Run("ref "+ref, func(t *testing.T) {
			repo := pollTestRepo(t, "app")
			writeTestFile(t, filepath.Join(repo, ".env"), "DB_PASS=\n")
			runGitIn(t, repo, "add", "-A", "-f")
			runGitIn(t, repo, "commit", "-qm", "env")
			runGitIn(t, repo, "tag", "-a", "-m", "v1", "v1")
			g := NewGit(t.TempDir())
			app := secretApp(t, repo, "compose.yaml")
			app.Ref = ref
			loadImage(t, g, app)
			env := filepath.Join(g.checkoutDir(app), ".env")
			first, err := os.Stat(env)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(log); err != nil {
				t.Fatal(err)
			}
			loadImage(t, g, app)
			if _, _, _, err := g.LoadFetched(ctx, app); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(log); strings.Contains(string(b), "reset") || !strings.Contains(string(b), "fetch") {
				t.Errorf("git calls of two unchanged checks: want a fetch and no reset, got:\n%s", b)
			}
			if now, err := os.Stat(env); err != nil || !os.SameFile(first, now) {
				t.Errorf(".env was written again (%v)", err)
			}

			pushImage(t, repo, "busybox:2")
			if ref == "v1" {
				runGitIn(t, repo, "tag", "-f", "-a", "-m", "v1", "v1")
			}
			if img := loadImage(t, g, app); img != "busybox:2" {
				t.Errorf("image after a push = %q, want busybox:2", img)
			}
		})
	}
}

// TestNoReflogInCheckouts: a clone and the updates after it write no reflog,
// and one from an older version is dropped by the first load after a start.
func TestNoReflogInCheckouts(t *testing.T) {
	for _, ref := range []string{"main", ""} {
		repo := pollTestRepo(t, "app")
		cache := t.TempDir()
		app := model.App{Name: "a", Repo: repo, Ref: ref, Path: "compose.yaml"}
		g := NewGit(cache)
		logs := filepath.Join(g.checkoutDir(app), ".git", "logs")
		check := func(when string) {
			t.Helper()
			loadImage(t, g, app)
			_ = filepath.WalkDir(logs, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					t.Errorf("ref %q, %s: reflog %s", ref, when, p)
				}
				return nil
			})
		}
		check("clone")
		pushImage(t, repo, "busybox:2")
		check("update")
		writeTestFile(t, filepath.Join(logs, "HEAD"), "old\n")
		g = NewGit(cache)
		check("first load after a start")
	}
}
