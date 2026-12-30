package source

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestUploadPackFor(t *testing.T) {
	for _, repo := range []string{"https://h/x", "git@h:x", "ssh://h/x"} {
		if got := uploadPackFor(repo); got != "" {
			t.Errorf("uploadPackFor(%q) = %q; want none", repo, got)
		}
	}
	dir := "/srv/it's a repo"
	want := `git -c 'safe.directory=/srv/it'\''s a repo/.git' -c 'safe.directory=/srv/it'\''s a repo' -c 'safe.directory=/srv/it'\''s a repo.git/.git' -c 'safe.directory=/srv/it'\''s a repo.git' upload-pack`
	for _, repo := range []string{dir, "file://" + "/srv/it's%20a%20repo"} {
		if got := uploadPackFor(repo); got != want {
			t.Errorf("uploadPackFor(%q) =\n %s\nwant\n %s", repo, got, want)
		}
	}
	// Round-trip through sh: each argument comes back intact.
	out, err := exec.Command("sh", "-c", "printf '%s\\n' "+uploadPackFor(dir)).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, w := string(out), "git\n-c\nsafe.directory="+dir+"/.git\n-c\nsafe.directory="+dir+"\n-c\nsafe.directory="+dir+".git/.git\n-c\nsafe.directory="+dir+".git\nupload-pack\n"; got != w {
		t.Errorf("sh split = %q; want %q", got, w)
	}
}

// TestLoadForeignOwnedLocalRepo: a local repo owned by another user clones
// and fetches with no global trust for it, because the safe.directory trust
// reaches the upload-pack child.
func TestLoadForeignOwnedLocalRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	out, err := exec.Command("git", "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		t.Skipf("unknown git version %q", out)
	}
	maj, _ := strconv.Atoi(m[1])
	mnr, _ := strconv.Atoi(m[2])
	if maj < 2 || maj == 2 && mnr < 36 {
		t.Skipf("git %s.%s < 2.36", m[1], m[2])
	}

	cases := []struct {
		name, ref string
		url       bool
	}{
		{"bare path", "", false},
		{"file url", "", true},
		{"named ref", "main", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gitIn := func(dir string, args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "safe.directory=*"}, args...)...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			commit := func(repo, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				gitIn(repo, "add", "-A", "-f")
				gitIn(repo, "commit", "-qm", "c")
			}
			src := t.TempDir()
			gitIn(src, "init", "-q", "-b", "main")
			commit(src, "services:\n  web:\n    image: busybox\n")

			cache := t.TempDir()
			g := NewGit(cache)
			repo := src
			if tc.url {
				repo = "file://" + src
			}
			app := model.App{Name: "hello", Repo: repo, Ref: tc.ref, Path: "compose.yaml"}
			dir := filepath.Join(cache, g.CheckoutKey(app))

			// Trust only seagull's own checkout, never the source repo.
			cfg := filepath.Join(t.TempDir(), "gitconfig")
			if err := os.WriteFile(cfg, []byte("[safe]\n\tdirectory = "+dir+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_CONFIG_GLOBAL", cfg)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")

			if err := exec.Command("git", "-c", "safe.directory="+src, "ls-remote", "file://"+src).Run(); err == nil {
				t.Skipf("git %s.%s does not check ownership in upload-pack", m[1], m[2])
			}

			if _, _, err := g.Load(context.Background(), app); err != nil {
				t.Fatalf("clone: %v", err)
			}
			commit(src, "services:\n  web:\n    image: busybox:2\n")
			proj, _, err := g.Load(context.Background(), app)
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if got := proj.Services["web"].Image; got != "busybox:2" {
				t.Fatalf("image after fetch = %q; want busybox:2", got)
			}
		})
	}
}
