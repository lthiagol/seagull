package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestLocalRepoDirAndRemoteURL(t *testing.T) {
	abs, err := filepath.Abs("relative/dir")
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]struct {
		dir    string
		local  bool
		remote string
	}{
		"/srv/x":        {"/srv/x", true, "file:///srv/x"},
		"file:///srv/x": {"/srv/x", true, "file:///srv/x"},
		"relative/dir":  {abs, true, "file://" + abs},
		"https://h/x":   {"", false, "https://h/x"},
		"git@h:x":       {"", false, "git@h:x"},
		"h:x":           {"", false, "h:x"},
		"ssh://h/x":     {"", false, "ssh://h/x"},
		"file://":       {"", false, "file://"},
	} {
		dir, ok := localRepoDir(in)
		if dir != want.dir || ok != want.local {
			t.Errorf("localRepoDir(%q) = %q, %v; want %q, %v", in, dir, ok, want.dir, want.local)
		}
		if got := remoteURLFor(in); got != want.remote {
			t.Errorf("remoteURLFor(%q) = %q; want %q", in, got, want.remote)
		}
	}
}

func TestSafeDirArgs(t *testing.T) {
	if got := safeDirArgs("git@h:x"); got != nil {
		t.Errorf("safeDirArgs(remote) = %v; want none", got)
	}
	want := []string{"-c", "safe.directory=/srv/x", "-c", "safe.directory=/srv/x/.git"}
	for _, repo := range []string{"/srv/x", "file:///srv/x"} {
		if got := safeDirArgs(repo); !reflect.DeepEqual(got, want) {
			t.Errorf("safeDirArgs(%q) = %v; want %v", repo, got, want)
		}
	}
}

// TestCheckoutKeyFormulaPinned: the checkout dir of a bare-path repo is
// keyed by app.Repo, as before the file:// change, so existing checkouts stay.
func TestCheckoutKeyFormulaPinned(t *testing.T) {
	g := NewGit(t.TempDir())
	app := model.App{Name: "hello", Repo: "/srv/x", Ref: "main"}
	const want = "dd6410303ccea3e79d15a611" // sha256("/srv/x\x00main\x00hello")[:12]
	if got := g.CheckoutKey(app); got != want {
		t.Fatalf("CheckoutKey = %s, want %s", got, want)
	}
}

// TestLoadBarePathRepo: a local repo given as a bare path clones and fetches
// through its file:// URL, and the checkout's origin is that URL.
func TestLoadBarePathRepo(t *testing.T) {
	gitIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	repo := t.TempDir()
	gitIn(repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte("services:\n  web:\n    image: busybox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(repo, "add", "-A", "-f")
	gitIn(repo, "commit", "-qm", "init")

	cache := t.TempDir()
	g := NewGit(cache)
	app := model.App{Name: "hello", Repo: repo, Path: "compose.yaml"}
	proj, _, err := g.Load(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	if proj == nil {
		t.Fatal("no project")
	}
	dir := filepath.Join(cache, g.CheckoutKey(app))
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if want := "file://" + repo + "\n"; string(out) != want {
		t.Fatalf("origin = %q, want %q", out, want)
	}
	// A second Load fetches through the same origin.
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatal(err)
	}
}
