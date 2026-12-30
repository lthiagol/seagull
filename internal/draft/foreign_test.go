package draft

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestPublishRefusesForeignOwnedLocalRepo: a push into a local repo owned by
// another user is refused before git touches it, with a hint; its hooks never
// run as us.
func TestPublishRefusesForeignOwnedLocalRepo(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first cut")
	bare, url := bareRemote(t)
	pwned := filepath.Join(t.TempDir(), "PWNED")
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte("#!/bin/sh\ntouch "+pwned+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := ownUID
	ownUID = func() int { return old() + 1 } // every file now belongs to "someone else"
	t.Cleanup(func() { ownUID = old })

	rel, err := filepath.Rel(s.Dir, bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{url, bare, rel, strings.TrimSuffix(bare, ".git")} {
		_, err := s.Publish(context.Background(), PublishOpts{URL: u, Branch: "main"}, "")
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "does not push into another user's repo") {
			t.Fatalf("publish to %s: %v, want the foreign-owner refusal", u, err)
		}
	}
	// git expands ~/ from $HOME and ~user from the passwd entry: both forms
	// are refused, not checked as a path under the store.
	t.Setenv("HOME", filepath.Dir(bare))
	for _, u := range []string{"~/" + filepath.Base(bare), "~root/x.git"} {
		_, err = s.Publish(context.Background(), PublishOpts{URL: u, Branch: "main"}, "")
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("publish to %s: %v, want the ~ refusal", u, err)
		}
	}
	if _, err := os.Stat(pwned); err == nil {
		t.Fatal("the remote's hook ran")
	}
	if out, _ := runGit(bare, "for-each-ref"); out != "" {
		t.Fatalf("the remote got refs: %s", out)
	}
}

// TestPublishRelativeURL: a relative local URL is taken from the store's dir,
// as git takes it, for the owner check and the push.
func TestPublishRelativeURL(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first cut")
	bare, _ := bareRemote(t)
	rel, err := filepath.Rel(s.Dir, bare)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Publish(context.Background(), PublishOpts{URL: rel, Branch: "main"}, "")
	if err != nil {
		t.Fatalf("publish to %s: %v", rel, err)
	}
	if head := gitIn(t, bare, "rev-parse", "main"); head != got.Commit {
		t.Errorf("remote head %s, publish said %s", head, got.Commit)
	}
}

// TestPublishRefusesDirBesideForeignDotGit: a plain dir we own with a dir.git
// owned by someone else. git opens dir.git (dir is not a repo), so the push
// is refused even though dir is ours.
func TestPublishRefusesDirBesideForeignDotGit(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first cut")
	dir := filepath.Join(t.TempDir(), "r")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	foreignPath(t, dir+".git")

	_, err := s.Publish(context.Background(), PublishOpts{URL: dir, Branch: "main"}, "")
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "does not push into another user's repo") {
		t.Fatalf("publish to %s: %v, want the foreign-owner refusal", dir, err)
	}
}

// foreignPath makes name, which must not exist, owned by someone other than
// the test's uid: a symlink to the root-owned "/" for a user, or a directory
// chowned to nobody for root (a symlink would be followed to root's own "/").
func foreignPath(t *testing.T, name string) {
	t.Helper()
	if os.Geteuid() == 0 {
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(name, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		return
	}
	if fi, err := os.Stat("/"); err != nil || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("needs a root-owned /")
	}
	if err := os.Symlink("/", name); err != nil {
		t.Fatal(err)
	}
}
