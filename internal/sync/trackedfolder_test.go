package sync_test

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/sync"
)

// gitRig is one app deployed from a real git repo whose compose file, at path,
// binds vols into web.
type gitRig struct {
	repo  string
	src   *source.Git
	rt    *recreateRecorder
	store *mapBindState
	rec   *sync.Reconciler
	app   model.App
}

func newGitRig(t *testing.T, path string, vols []string, files map[string]string) *gitRig {
	t.Helper()
	g := &gitRig{repo: t.TempDir(), src: source.NewGit(t.TempDir()), rt: &recreateRecorder{Runtime: mem.New()}, store: &mapBindState{}}
	g.git(t, "init", "-q", "-b", "main")
	g.write(t, path, composeWith("busybox:1.37", vols))
	for name, content := range files {
		g.write(t, name, content)
	}
	g.commit(t)
	g.app = model.App{Name: "bound", Host: "test", Repo: "file://" + g.repo, Path: path}
	g.rec = &sync.Reconciler{Source: g.src, Runtime: g.rt, BindState: g.store}
	return g
}

func composeWith(dbImage string, vols []string) string {
	out := "services:\n  db:\n    image: " + dbImage + "\n  web:\n    image: busybox:1.37\n    volumes:\n"
	for _, v := range vols {
		out += "      - " + v + "\n"
	}
	return out
}

func (g *gitRig) git(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--literal-pathspecs", "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Dir = g.repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (g *gitRig) commit(t *testing.T) {
	t.Helper()
	g.git(t, "add", "-A", "-f")
	g.git(t, "commit", "-qm", "c")
}

func (g *gitRig) write(t *testing.T, name, content string) {
	t.Helper()
	writeFile(t, filepath.Join(g.repo, name), content)
}

func writeFile(t *testing.T, full, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// checkout is the path of name in the app's checkout.
func (g *gitRig) checkout(name string) string {
	return filepath.Join(g.src.CacheDir, g.src.CheckoutKey(g.app), name)
}

// sync runs a sync pass that must end Synced, and returns what it recreated.
func (g *gitRig) sync(t *testing.T, what string) [][]string {
	t.Helper()
	g.rt.recreated = nil
	st, err := g.rec.Reconcile(context.Background(), g.app, true)
	if err != nil || st.Error != "" || st.Sync != model.SyncSynced {
		t.Fatalf("%s: %+v, %v; want Synced", what, st, err)
	}
	return g.rt.recreated
}

func (g *gitRig) wantNone(t *testing.T, what string) {
	t.Helper()
	if got := g.sync(t, what); len(got) != 0 {
		t.Fatalf("%s: recreated %v, want none", what, got)
	}
}

// wantOnce is a change the next sync recreates web for, and only that one.
func (g *gitRig) wantOnce(t *testing.T, what string) {
	t.Helper()
	if got := g.sync(t, what); !reflect.DeepEqual(got, [][]string{{"web"}}) {
		t.Fatalf("%s: recreated %v, want [[web]]", what, got)
	}
	g.wantNone(t, "after "+what)
}

// lsFilesGit puts a git first on PATH that logs each ls-files call, and fails
// it while the returned file fail exists.
func lsFilesGit(t *testing.T) (calls func() int, fail string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	bin := t.TempDir()
	log, fail := filepath.Join(bin, "log"), filepath.Join(bin, "fail")
	script := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in *' ls-files '*)\n  echo call >> %q\n  [ -e %q ] && exit 128\nesac\nexec %q \"$@\"\n", log, fail, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.Count(string(data), "call")
	}, fail
}

// What a container writes into its own bound folder never recreates it, be the
// folder tracked, or made by docker at the first start.
func TestContainerWritesInBoundFolderAreNotDrift(t *testing.T) {
	g := newGitRig(t, "compose.yaml", []string{"./conf:/conf", "./data:/data"}, map[string]string{"conf/app.conf": "a"})
	g.sync(t, "first sync")
	if got := g.store.hashes["./data"]; got != "" {
		t.Fatalf("missing folder recorded as %q, want \"\"", got)
	}
	if got := g.store.hashes["./conf"]; !strings.HasPrefix(got, "git:") {
		t.Fatalf("tracked folder recorded as %q, want git:...", got)
	}
	recorded := maps.Clone(g.store.hashes)
	if err := os.Mkdir(g.checkout("data"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "docker made the folder")
	for poll := range 5 {
		writeFile(t, g.checkout("data/db"), strings.Repeat("x", poll+1))
		writeFile(t, g.checkout("conf/cache"), strings.Repeat("x", poll+1))
		g.wantNone(t, fmt.Sprintf("poll %d", poll))
	}
	// Untracked files do not count for the limits, and a socket does not matter.
	for i := range 201 {
		writeFile(t, g.checkout(fmt.Sprintf("conf/run/%d", i)), "")
	}
	l, err := net.Listen("unix", socketPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Symlink(l.Addr().String(), g.checkout("conf/sock")); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "a socket and many files")
	if !maps.Equal(g.store.hashes, recorded) {
		t.Fatalf("state = %q, want it unchanged: %q", g.store.hashes, recorded)
	}
	g.write(t, "conf/app.conf", "b")
	g.commit(t)
	g.wantOnce(t, "a commit beside the container's files")
	if err := os.RemoveAll(g.checkout("data")); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "an untracked folder is gone")
}

// socketPath is a path short enough for a socket.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

// Each commit that changes a tracked file of a bound folder recreates the
// service once, wherever the folder lies in the repo.
func TestCommitInBoundFolderRecreatesOnce(t *testing.T) {
	for _, tc := range []struct{ name, compose, vol, folder string }{
		{"beside the compose file at the root", "compose.yaml", "./conf:/conf", "conf"},
		{"app in a subfolder", "apps/web/compose.yaml", "./conf/:/conf", "apps/web/conf"},
		{"shared by apps", "apps/web/compose.yaml", "../shared:/conf", "apps/shared"},
		{"a name that is a git pattern", "compose.yaml", "./c[1]:/conf", "c[1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitRig(t, tc.compose, []string{tc.vol}, map[string]string{
				tc.folder + "/app.conf": "a", tc.folder + "/sub/x": "x", "conf2/other": "o",
			})
			in := func(name string) string { return tc.folder + "/" + name }
			g.sync(t, "first sync")
			g.wantNone(t, "nothing new")

			g.write(t, in("app.conf"), "b")
			g.commit(t)
			g.wantOnce(t, "a changed file")
			g.write(t, in("sub/new"), "n")
			g.commit(t)
			g.wantOnce(t, "an added file")
			if err := os.Chmod(filepath.Join(g.repo, in("app.conf")), 0o755); err != nil {
				t.Fatal(err)
			}
			g.commit(t)
			g.wantOnce(t, "a changed mode")
			g.git(t, "mv", in("sub/new"), in("sub/moved"))
			g.commit(t)
			g.wantOnce(t, "a renamed file")
			g.git(t, "rm", "-q", in("sub/x"))
			g.commit(t)
			g.wantOnce(t, "a removed file")
			if err := os.Symlink("app.conf", filepath.Join(g.repo, in("link"))); err != nil {
				t.Fatal(err)
			}
			g.commit(t)
			g.wantOnce(t, "an added link")
			if err := os.Remove(filepath.Join(g.repo, in("link"))); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("sub/moved", filepath.Join(g.repo, in("link"))); err != nil {
				t.Fatal(err)
			}
			g.commit(t)
			g.wantOnce(t, "a link that points elsewhere")

			g.write(t, "conf2/other", "p")
			g.commit(t)
			g.wantNone(t, "a file outside the folder")

			g.git(t, "rm", "-rq", tc.folder)
			g.commit(t)
			g.wantOnce(t, "the folder removed")
			g.write(t, in("app.conf"), "back")
			g.commit(t)
			g.wantOnce(t, "the folder added")
			// The container's own file keeps the folder there.
			writeFile(t, g.checkout(in("pid")), "1")
			g.git(t, "rm", "-rq", tc.folder)
			g.commit(t)
			g.wantOnce(t, "the tracked files removed")
			if _, err := os.Stat(g.checkout(in("pid"))); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Content hashes an older version recorded for folders are replaced once,
// without a recreate. The hash of a single file still counts.
func TestOldFolderHashesAreReplacedOnce(t *testing.T) {
	ctx := context.Background()
	g := newGitRig(t, "compose.yaml", []string{"./app.conf:/app.conf", "./conf:/conf", "./data:/data"},
		map[string]string{"app.conf": "port = 80\n", "conf/a": "a"})
	g.sync(t, "first sync")
	want := maps.Clone(g.store.hashes)
	if want["./app.conf"] != "01ea9bc79534" {
		t.Fatalf("hash of a single file = %q", want["./app.conf"])
	}
	writeFile(t, g.checkout("data/db"), "x")
	old := map[string]string{"./app.conf": "01ea9bc79534", "./conf": "4b8ba3d40c306cc436cefbb1", "./data": "cab54052d30b96cd9107dd5f"}
	for _, apply := range []bool{false, true} {
		g.store.hashes, g.store.saves, g.rt.recreated = maps.Clone(old), 0, nil
		for range 3 {
			st, err := g.rec.Reconcile(ctx, g.app, apply)
			if err != nil || st.Error != "" || st.Sync != model.SyncSynced {
				t.Fatalf("apply %v: %+v, %v; want Synced", apply, st, err)
			}
		}
		if len(g.rt.recreated) != 0 || g.store.saves != 1 || !maps.Equal(g.store.hashes, want) {
			t.Fatalf("apply %v: recreated %v, %d saves, state %q; want none, 1 and %q", apply, g.rt.recreated, g.store.saves, g.store.hashes, want)
		}
	}

	g.store.hashes = maps.Clone(old)
	g.store.hashes["./app.conf"] = "000000000000"
	g.wantOnce(t, "a single file that changed")
}

// A failed git call is no drift and no error of the pass, and the change it hid
// is drift in the next one, also when that pass applied something else.
func TestFailedFolderListingKeepsBaseline(t *testing.T) {
	calls, fail := lsFilesGit(t)
	vols := []string{"./conf:/conf"}
	g := newGitRig(t, "compose.yaml", vols, map[string]string{"conf/a": "a"})
	g.sync(t, "first sync")
	recorded := maps.Clone(g.store.hashes)
	g.write(t, "conf/a", "b")
	g.commit(t)

	writeFile(t, fail, "")
	calls()
	g.wantNone(t, "git fails")
	if n := calls(); n != 1 {
		t.Fatalf("%d ls-files calls, want 1", n)
	}
	g.write(t, "compose.yaml", composeWith("busybox:1.38", vols))
	g.commit(t)
	g.wantNone(t, "git fails while db is updated")
	if !maps.Equal(g.store.hashes, recorded) {
		t.Fatalf("state = %q, want the baseline %q", g.store.hashes, recorded)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	g.wantOnce(t, "git works again")
}

// Git fails in the pass that would replace a hash of an older version: the hash
// is kept, replaced by the next pass, and a commit after that is drift.
func TestFailedListingKeepsOldFolderHash(t *testing.T) {
	_, fail := lsFilesGit(t)
	g := newGitRig(t, "compose.yaml", []string{"./conf:/conf"}, map[string]string{"conf/a": "a"})
	g.sync(t, "first sync")
	old := map[string]string{"./conf": "4b8ba3d40c306cc436cefbb1"}
	g.store.hashes = maps.Clone(old)
	writeFile(t, fail, "")
	g.wantNone(t, "git fails")
	if !maps.Equal(g.store.hashes, old) {
		t.Fatalf("state = %q, want %q", g.store.hashes, old)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	g.wantNone(t, "git works again")
	g.write(t, "conf/a", "b")
	g.commit(t)
	g.wantOnce(t, "a commit")
}

// The .env that seagull injects is not tracked, but a container that binds its
// folder may read it: a new secret recreates it, and what it writes does not.
func TestNewSecretInBoundFolderRecreatesOnce(t *testing.T) {
	for _, vol := range []string{"./:/app", "../web:/app"} {
		g := newGitRig(t, "apps/web/compose.yaml", []string{vol, "./conf:/conf"}, map[string]string{"apps/web/conf/a": "a"})
		secret := filepath.Join(t.TempDir(), "web.env")
		writeFile(t, secret, "TOKEN=one\n")
		g.app.SecretEnv = secret
		g.sync(t, "first sync")
		writeFile(t, g.checkout("apps/web/db"), "x")
		g.wantNone(t, vol+": the container writes")
		writeFile(t, secret, "TOKEN=two\n")
		g.wantOnce(t, vol+": a new secret")
	}
}

// A pass lists the folders with one git call, and asks nothing when the app
// binds none.
func TestOneListingPerPass(t *testing.T) {
	calls, _ := lsFilesGit(t)
	files := map[string]string{"conf/a": "a", "public/b": "b", "app.conf": "c"}
	for _, tc := range []struct {
		vols []string
		want int
	}{
		{[]string{"./conf:/conf", "./public:/public", "./app.conf:/app.conf"}, 1},
		{[]string{"./app.conf:/app.conf", "./missing:/missing", "/srv/data:/data"}, 0},
	} {
		g := newGitRig(t, "compose.yaml", tc.vols, files)
		g.sync(t, "first sync")
		calls()
		g.wantNone(t, "poll")
		if n := calls(); n != tc.want {
			t.Errorf("%v: %d ls-files calls, want %d", tc.vols, n, tc.want)
		}
	}
}

// Over 200 files or 2 MiB of tracked content the folder is not watched; at the
// limit it is.
func TestTrackedFolderLimits(t *testing.T) {
	many := map[string]string{}
	for i := range 200 {
		many[fmt.Sprintf("conf/%03d", i)] = "x"
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		over  string // the file that crosses the limit
	}{
		{"files", many, "conf/200"},
		{"bytes", map[string]string{"conf/big": strings.Repeat("x", 2<<20)}, "conf/one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitRig(t, "compose.yaml", []string{"./conf:/conf"}, tc.files)
			g.sync(t, "first sync")
			at := g.store.hashes["./conf"]
			if !strings.HasPrefix(at, "git:") {
				t.Fatalf("at the limit: recorded %q, want git:...", at)
			}
			g.write(t, tc.over, "x")
			g.commit(t)
			g.wantNone(t, "over the limit")
			if got := g.store.hashes["./conf"]; got != at {
				t.Fatalf("over the limit: recorded %q, want %q kept", got, at)
			}
		})
	}
}

// A bind that is itself a link to a folder stays unwatched, and one below such
// a link is found at its real place.
func TestBoundFolderBehindALink(t *testing.T) {
	g := newGitRig(t, "compose.yaml", []string{"./link:/a", "./link/sub:/b"}, map[string]string{"real/sub/f": "1"})
	if err := os.Symlink("real", filepath.Join(g.repo, "link")); err != nil {
		t.Fatal(err)
	}
	g.commit(t)
	g.sync(t, "first sync")
	if got, ok := g.store.hashes["./link"]; ok {
		t.Fatalf("the link is recorded as %q, want no record", got)
	}
	g.write(t, "real/sub/f", "2")
	g.commit(t)
	g.wantOnce(t, "a change behind the link")
}
