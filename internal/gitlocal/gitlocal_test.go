package gitlocal

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestRepoDirBase(t *testing.T) {
	for _, tc := range []struct{ repo, base, dir string }{
		{"../r.git", "/srv/drafts/x", "/srv/drafts/r.git"},
		{"/srv/r.git", "/elsewhere", "/srv/r.git"},
		{"file:///srv/r.git", "/elsewhere", "/srv/r.git"},
	} {
		if dir, ok := RepoDir(tc.repo, tc.base); !ok || dir != tc.dir {
			t.Errorf("RepoDir(%q, %q) = %q, %v; want %q", tc.repo, tc.base, dir, ok, tc.dir)
		}
	}
	for _, remote := range []string{"https://h/r.git", "git@h:r.git", "ssh://h/r"} {
		if UploadPack(remote, "") != "" {
			t.Errorf("%s: remote repo got a local pack command", remote)
		}
	}
}

func TestOtherOwner(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "r")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	me := os.Geteuid()
	if _, other, err := OtherOwner(repo, me); err != nil || other {
		t.Errorf("own repo: other=%v err=%v", other, err)
	}
	if owner, other, err := OtherOwner(repo, me+1); err != nil || !other || owner != me {
		t.Errorf("foreign repo: owner=%d other=%v err=%v", owner, other, err)
	}
	// A path that does not exist: git opens <path>.git, so that is checked.
	if err := os.Mkdir(filepath.Join(base, "b.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, other, err := OtherOwner(filepath.Join(base, "b"), me+1); err != nil || !other {
		t.Errorf("dir.git: other=%v err=%v", other, err)
	}
	if _, other, err := OtherOwner(filepath.Join(base, "none"), me+1); err != nil || other {
		t.Errorf("missing repo: other=%v err=%v", other, err)
	}
}

// TestUploadPackTrustsDotGitName: a path written without .git trusts the
// <path>.git git opens for it, and the .git inside that.
func TestUploadPackTrustsDotGitName(t *testing.T) {
	up := UploadPack("/srv/r", "")
	for _, p := range []string{"/srv/r.git", "/srv/r.git/.git", "/srv/r/.git"} {
		if !strings.Contains(up, ShQuote("safe.directory="+p)) {
			t.Errorf("UploadPack = %s, want trust for %s", up, p)
		}
	}
}

// foreignPath makes name, which must not exist, owned by someone other than
// the test's uid, and returns that owner: a symlink to the root-owned "/" for
// a user (uid 0), or a directory chowned to nobody for root (uid 65534; a
// symlink would be followed to root's own "/").
func foreignPath(t *testing.T, name string) (owner int) {
	t.Helper()
	if os.Geteuid() == 0 {
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(name, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		return 65534
	}
	if fi, err := os.Stat("/"); err != nil || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("needs a root-owned /")
	}
	if err := os.Symlink("/", name); err != nil {
		t.Fatal(err)
	}
	return 0
}

// TestOtherOwnerChecksEveryCandidate: a foreign candidate git would open is
// found even when dir exists (git tries dir.git after a dir that is not a
// repo) and when it is dir.git/.git.
func TestOtherOwnerChecksEveryCandidate(t *testing.T) {
	me := os.Geteuid()
	base := t.TempDir()
	dir := filepath.Join(base, "r")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := foreignPath(t, dir+".git")
	if owner, other, err := OtherOwner(dir, me); err != nil || !other || owner != want {
		t.Errorf("dir exists, dir.git foreign: owner=%d other=%v err=%v, want owner %d", owner, other, err, want)
	}

	base = t.TempDir()
	dir = filepath.Join(base, "r")
	if err := os.Mkdir(dir+".git", 0o755); err != nil {
		t.Fatal(err)
	}
	want = foreignPath(t, filepath.Join(dir+".git", ".git"))
	if owner, other, err := OtherOwner(dir, me); err != nil || !other || owner != want {
		t.Errorf("dir.git/.git foreign: owner=%d other=%v err=%v, want owner %d", owner, other, err, want)
	}
}
