package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

// folderRepo commits files (slash paths) and the symlinks (name to target)
// into a new repo, and returns its file:// URL.
func folderRepo(t *testing.T, files map[string]string, links map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "."},
		{"add", "-A", "-f"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return "file://" + dir
}

const folderCompose = "services:\n  web:\n    image: nginx:1.27\n"

// TestFolderAtReadsTheCompose folder at the revision, sorted, with the paths
// relative to the compose file's folder.
func TestFolderAtReadsTheCompose(t *testing.T) {
	repo := folderRepo(t, map[string]string{
		"apps/web/compose.yaml": folderCompose,
		"apps/web/conf/a.txt":   "a\n",
		"apps/web/.env":         "X=1\n",
		"apps/other.txt":        "outside\n",
	}, nil)
	app := model.App{Name: "web", Repo: repo, Ref: "main", Path: "apps/web/compose.yaml"}
	g := NewGit(t.TempDir())
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatalf("load: %v", err)
	}
	rev, err := g.Revision(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	files, err := g.FolderAt(context.Background(), app, rev)
	if err != nil {
		t.Fatalf("FolderAt: %v", err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	if want := ".env,compose.yaml,conf/a.txt"; strings.Join(got, ",") != want {
		t.Errorf("paths = %v, want %s", got, want)
	}
	if string(files[1].Data) != folderCompose {
		t.Errorf("compose bytes = %q", files[1].Data)
	}
}

// TestFolderAtRefusesSymlinks: a link under the folder is not copied.
func TestFolderAtRefusesSymlinks(t *testing.T) {
	repo := folderRepo(t, map[string]string{"web/compose.yaml": folderCompose, "secret.txt": "s\n"},
		map[string]string{"web/link": "../secret.txt"})
	app := model.App{Name: "web", Repo: repo, Ref: "main", Path: "web/compose.yaml"}
	g := NewGit(t.TempDir())
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatalf("load: %v", err)
	}
	rev, _ := g.Revision(context.Background(), app)
	if _, err := g.FolderAt(context.Background(), app, rev); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("FolderAt with a symlink: %v, want a symlink refusal", err)
	}
}

// TestComposeAtEnvLimit: an env file that a load refuses is refused here too.
func TestComposeAtEnvLimit(t *testing.T) {
	app := model.App{Name: "web", Repo: folderRepo(t, map[string]string{"compose.yaml": folderCompose}, nil), Ref: "main", Path: "compose.yaml"}
	g := NewGit(t.TempDir())
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	app.SecretEnv = filepath.Join(t.TempDir(), "web.env")
	if err := os.WriteFile(app.SecretEnv, []byte("#"+strings.Repeat("x", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = "read the env file of web: the file is larger than 1 MiB"
	if _, _, err := g.ComposeAt(context.Background(), app, "HEAD"); err == nil || err.Error() != want {
		t.Errorf("error %v, want %q", err, want)
	}
}
