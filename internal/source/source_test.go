package source

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/model"
)

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://oauth2:TOKEN@git.example/x.git": "https://***@git.example/x.git",
		"https://ghp_TOKEN@github.com/o/x.git":   "https://***@github.com/o/x.git",
		"https://git.example/x.git":              "https://git.example/x.git",
		"git@git.example:o/x.git":                "git@git.example:o/x.git",
		"me:TOKEN@git.example:x.git":             "***@git.example:x.git",
		"TOKEN@git.example:x.git":                "***@git.example:x.git",
		"https://u:TO%zzKEN@git.example/x":       "https://***@git.example/x",
		"https://u:1234/5678@h/x":                "https://***",
		"https://u:12?w@h/x":                     "https://***",
		"https://h/x.git?private_token=SECRET":   "https://h/x.git?private_token=***",
		"https://u:T@h/x.git?a=1&SECRET":         "https://***@h/x.git?a=***&***",
		"https://h/x.git#SECRET":                 "https://h/x.git#***",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
	// git's message echoes the URL: a credential after the authority is hidden too.
	bad := "https://u:1234/5678@h/x"
	if got := scrub("fatal: unable to access '"+bad+"/': refused", bad); strings.Contains(got, "1234") {
		t.Errorf("scrub kept credential: %s", got)
	}
	if got := scrub("fatal: unable to access 'https://u:TOKEN@h/x/': refused", ""); strings.Contains(got, "TOKEN") {
		t.Errorf("scrub kept token: %s", got)
	}
}

// TestCloneFailureIsRedactedFetchError: a failed clone is a FetchError and
// never carries the URL's credentials.
func TestCloneFailureIsRedactedFetchError(t *testing.T) {
	g := NewGit(t.TempDir())
	_, _, err := g.Load(context.Background(), model.App{Name: "a", Repo: "http://oauth2:TOKEN@127.0.0.1:1/x.git", Path: "c.yml"})
	var fe *FetchError
	if !errors.As(err, &fe) {
		t.Fatalf("want FetchError, got %v", err)
	}
	if strings.Contains(err.Error(), "TOKEN") || strings.Contains(fe.Repo, "TOKEN") {
		t.Fatalf("token leaked: %v / %s", err, fe.Repo)
	}
}

// TestPreviewCheckoutFollowsName: a preview's checkout is named by the preview,
// so a change of its source repo URL keeps the same checkout dir, and its
// origin is re-pointed to the new URL.
func TestPreviewCheckoutFollowsName(t *testing.T) {
	gitIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	mkRepo := func(name string) string {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(dir, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: busybox\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(dir, "add", "-A", "-f")
		gitIn(dir, "commit", "-qm", "init")
		return dir
	}
	first, second := mkRepo("first"), mkRepo("second")
	cache := t.TempDir()
	g := NewGit(cache)
	app := model.App{Name: "blog-x", Repo: first, Ref: "main", Path: "compose.yaml", Project: "blog-x"}
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	key := g.CheckoutKey(app)

	app.Repo = second
	if got := g.CheckoutKey(app); got != key {
		t.Fatalf("checkout key moved with the repo URL: %s, want %s", got, key)
	}
	if _, _, err := g.Load(context.Background(), app); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", filepath.Join(cache, key), "remote", "get-url", "origin").CombinedOutput()
	// A local repo's origin is its file:// URL (see remoteURLFor).
	if err != nil || strings.TrimSpace(string(out)) != "file://"+second {
		t.Fatalf("origin = %q, %v; want file://%s", out, err, second)
	}
	if err := g.Forget(key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cache, key)); !os.IsNotExist(err) {
		t.Fatalf("checkout survived Forget: %v", err)
	}
}

func TestLoadReportsLocalEdits(t *testing.T) {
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
	for name, body := range map[string]string{
		"compose.yaml": "services:\n  web:\n    image: busybox\n    volumes:\n      - ./hello.txt:/srv/hello.txt\n",
		"hello.txt":    "hello\n",
		"other.txt":    "other\n",
		"a.txt":        "a\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(repo, "add", "-A", "-f")
	gitIn(repo, "commit", "-qm", "init")

	cache := t.TempDir()
	g := NewGit(cache)
	app := model.App{Name: "hello", Repo: "file://" + repo, Path: "compose.yaml"}
	load := func() []string {
		t.Helper()
		proj, _, err := g.Load(context.Background(), app)
		if err != nil {
			t.Fatal(err)
		}
		return proj.LocalEdits
	}
	if got := load(); len(got) != 0 {
		t.Fatalf("fresh clone LocalEdits = %v, want none", got)
	}
	dir := filepath.Join(cache, g.CheckoutKey(app))
	hello := filepath.Join(dir, "hello.txt")
	f, err := os.OpenFile(hello, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("tampered\n")
	f.Close()
	if err := os.Remove(filepath.Join(dir, "other.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A staged rename lists both paths: the original is what a bind names.
	gitIn(dir, "mv", "a.txt", "b.txt")

	got := load()
	sort.Strings(got)
	want := []string{filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt"), hello, filepath.Join(dir, "other.txt")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("LocalEdits = %v, want %v", got, want)
	}
	if data, _ := os.ReadFile(hello); string(data) != "hello\n" {
		t.Fatalf("hello.txt after load = %q, want the git content", data)
	}
	if got := load(); len(got) != 0 {
		t.Fatalf("clean checkout LocalEdits = %v, want none", got)
	}
}

// TestLoadSecretEnvCopyIsNoLocalEdit: with secretEnv, Load writes .env after
// every reset. When the repo tracks .env, that write is ours, not an edit.
func TestLoadSecretEnvCopyIsNoLocalEdit(t *testing.T) {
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
	for name, body := range map[string]string{
		"compose.yaml": "services:\n  web:\n    image: busybox\n    volumes:\n      - ./.env:/srv/env\n",
		".env":         "GREETING=from-git\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(repo, "add", "-A", "-f")
	gitIn(repo, "commit", "-qm", "init")
	secret := filepath.Join(t.TempDir(), "secret.env")
	if err := os.WriteFile(secret, []byte("GREETING=from-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := NewGit(t.TempDir())
	app := model.App{Name: "hello", Repo: "file://" + repo, Path: "compose.yaml", SecretEnv: secret}
	for i := 0; i < 3; i++ {
		proj, _, err := g.Load(context.Background(), app)
		if err != nil {
			t.Fatal(err)
		}
		if len(proj.LocalEdits) != 0 {
			t.Fatalf("load %d: LocalEdits = %v, want none (the .env copy is ours)", i+1, proj.LocalEdits)
		}
	}
}

// TestRunOwnSession: a controller git call runs in its own session, so it
// has no controlling tty to prompt on.
func TestRunOwnSession(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("needs /proc")
	}
	out, err := run(context.Background(), nil, t.TempDir(), "sh", "-c", "echo $$ $(cut -d' ' -f6 /proc/$$/stat)")
	if err != nil {
		t.Fatal(err)
	}
	var pid, sid string
	if _, err := fmt.Sscan(out, &pid, &sid); err != nil || pid != sid {
		t.Fatalf("ran as pid %q in session %q, want its own session", pid, sid)
	}
}

// fakeGit puts a git first on PATH that records its pid and session id in a
// log (the returned path), then exits 0 (a clone makes its folder first). A caller that starts git without
// procgroup.Detach shows up as the test's own session.
func fakeGit(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("reads the session id from /proc")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$$ $(cut -d' ' -f6 /proc/$$/stat)\" > \"$FAKE_GIT_LOG\"\n" +
		"for last; do :; done\ncase \" $* \" in *\" clone \"*) mkdir -p \"$last\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("FAKE_GIT_LOG", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// assertGitOwnSession: the recorded git leads its own session, and that
// session is not the test's, so the check cannot pass by accident.
func assertGitOwnSession(t *testing.T, log string) {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("fake git never ran: %v", err)
	}
	var pid, sid string
	if _, err := fmt.Sscan(string(b), &pid, &sid); err != nil {
		t.Fatalf("log %q: %v", b, err)
	}
	if pid != sid {
		t.Fatalf("git ran as pid %s in session %s, want its own session", pid, sid)
	}
	self, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	// Fields after the command name, which sits in parentheses: state,
	// ppid, pgrp, session.
	stat := string(self)
	fields := strings.Fields(stat[strings.LastIndex(stat, ")")+1:])
	if selfSID := fields[3]; selfSID == sid {
		t.Fatalf("git shares the test's session %s", sid)
	}
}

// Each git call the controller makes starts in its own session (see procgroup.Detach).
func TestGitOutputOwnSession(t *testing.T) {
	log := fakeGit(t)
	if _, err := gitOutput(context.Background(), t.TempDir(), "status"); err != nil {
		t.Fatal(err)
	}
	assertGitOwnSession(t, log)
}

func TestRunGitOwnSession(t *testing.T) {
	log := fakeGit(t)
	if _, err := run(context.Background(), os.Environ(), t.TempDir(), "git", "status"); err != nil {
		t.Fatal(err)
	}
	assertGitOwnSession(t, log)
}

// The first clone in ensureRepo has no checkout yet, so it takes the clone
// branch. gitEnv keeps os.Environ, so PATH reaches the fake git.
func TestCloneOwnSession(t *testing.T) {
	log := fakeGit(t)
	g := NewGit(t.TempDir())
	app := model.App{Name: "hello", Repo: "file://" + t.TempDir(), Path: "compose.yaml"}
	if _, _, err := g.ensureRepo(context.Background(), app, true); err != nil {
		t.Fatal(err)
	}
	assertGitOwnSession(t, log)
}

// unreachable reports whether err is a fetch that failed because of an outage.
func unreachable(err error) bool {
	var fe *FetchError
	return errors.As(err, &fe) && fe.Unreachable
}

// TestFetchErrorUnreachable: an outage (DNS, connection, TLS, 5xx, ssh
// dropped, missing local path) is Unreachable; an auth, ref or repo-not-found
// error the user must fix is not. Samples are real git messages.
func TestFetchErrorUnreachable(t *testing.T) {
	app := model.App{Name: "a", Repo: "https://git.example.com/o/r.git"}
	for msg, want := range map[string]bool{
		"fatal: unable to access 'https://git.example.com/o/r.git/': Could not resolve host: git.example.com":                                                 true,
		"fatal: unable to access 'https://git.example.com/o/r.git/': Failed to connect to git.example.com port 443 after 1234 ms: Couldn't connect to server": true,
		"fatal: unable to access 'https://git.example.com/o/r.git/': SSL certificate problem: certificate has expired":                                        true,
		"fatal: unable to access 'https://git.example.com/o/r.git/': The requested URL returned error: 502":                                                   true,
		"Connection closed by 10.0.0.5 port 22\nfatal: Could not read from remote repository.":                                                                true,
		"fatal: '/srv/r' does not appear to be a git repository\nfatal: Could not read from remote repository.":                                               true,
		"fatal: could not read Username for 'https://git.example.com': terminal prompts disabled":                                                             false,
		"remote: Invalid username or password.\nfatal: Authentication failed for 'https://git.example.com/o/r.git/'":                                          false,
		"fatal: unable to access 'https://git.example.com/o/r.git/': The requested URL returned error: 403":                                                   false,
		"fatal: couldn't find remote ref feat": false,
		"fatal: Unable to create '/c/.git/shallow.lock': File exists.\n\nAnother git process seems to be running in this repository": false,
		"ocess\nmay have crashed in this repository earlier:\nremove the file manually to continue.":                                 false,
		"warning: Could not find remote branch feat to clone.\nfatal: Remote branch feat not found in upstream origin":               false,
		"remote: Repository not found.\nfatal: repository 'https://git.example.com/o/r.git/' not found":                              false,
		"fatal: repository 'https://git.example.com/o/gone.git/' not found":                                                          false,
		"fatal: unable to access 'https://git.example.com/o/r.git/': The requested URL returned error: 404":                          false,
		"git@git.example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.":                         false,
		"Host key verification failed.\nfatal: Could not read from remote repository.":                                               false,
		"ERROR: Permission to o/r.git denied to bob.\nfatal: Could not read from remote repository.":                                 false,
		"remote: The project you were looking for could not be found or you don't have permission to view it.":                       false,
	} {
		err := error(fetchError(app, msg, gitcred.Cred{}, false))
		if got := unreachable(err); got != want {
			t.Errorf("unreachable(%q) = %v, want %v", msg, got, want)
		}
	}
	if unreachable(errors.New("compose parse error")) {
		t.Error("a non-fetch error is Unreachable")
	}
}
