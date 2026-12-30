package source

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/sync"
)

// TestTrackedFiles: the files of each folder below the checkout's root, from
// the index, with the repo gone. The root itself, a folder outside and a
// submodule's entry have none.
func TestTrackedFiles(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGitIn(t, repo, "init", "-q", "-b", "main")
	for name, body := range map[string]string{
		"compose.yaml": "services:\n  web:\n    image: busybox\n",
		"conf/a b":     "hello\n",
		"conf/sub/x":   "",
		":x/a":         "",
	} {
		full := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitIn(t, repo, "add", "-A", "-f")
	runGitIn(t, repo, "update-index", "--add", "--cacheinfo", "160000,ce013625030ba8dba906f756967f9e9ca394464a,mod")
	runGitIn(t, repo, "update-index", "--add", "--cacheinfo", "160000,ce013625030ba8dba906f756967f9e9ca394464a,conf/mod")
	runGitIn(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c")

	g := NewGit(t.TempDir())
	app := model.App{Name: "a", Repo: "file://" + repo, Path: "compose.yaml"}
	if _, _, err := g.Load(ctx, app); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	dir, outside := g.checkoutDir(app), t.TempDir()
	conf, colon, sub, mod, own := filepath.Join(dir, "conf"), filepath.Join(dir, ":x"), filepath.Join(dir, "conf", "sub"), filepath.Join(dir, "mod"), filepath.Join(dir, "own")
	for _, d := range []string{mod, own} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const empty = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	got, err := g.TrackedFiles(ctx, app, []string{conf, colon, sub, mod, own, dir, outside})
	want := map[string][]sync.TrackedFile{
		conf: {{Path: "a b", Mode: "100644", Blob: "ce013625030ba8dba906f756967f9e9ca394464a"}, {Path: "sub/x", Mode: "100644", Blob: empty}},
		sub:  {{Path: "x", Mode: "100644", Blob: empty}},
		// git would read the name as a pattern
		colon: {{Path: "a", Mode: "100644", Blob: empty}},
		mod:   nil,
		own:   nil,
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("tracked = %v, %v\nwant %v", got, err, want)
	}
	if got, err := g.TrackedFiles(ctx, app, []string{dir, outside}); err != nil || len(got) != 0 {
		t.Fatalf("root and outside = %v, %v; want none", got, err)
	}
}
