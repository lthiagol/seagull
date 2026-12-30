package draft

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitIn runs git in dir for a test and returns its trimmed stdout.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), seagullIdentity...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// bareRemote is an empty bare repository on a file:// URL.
func bareRemote(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runGit("", "init", "--bare", "-q", "--initial-branch=main", dir); err != nil {
		t.Fatal(err)
	}
	return dir, "file://" + dir
}

func TestPublishFullHistoryToRoot(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first cut")
	writeFile(t, f, "compose.yaml", "services:\n  web: {}\n")
	sealed(t, s, f, "add web")

	bare, url := bareRemote(t)
	got, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main"}, "")
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if got.Unchanged || got.Commit == "" {
		t.Fatalf("publish = %+v", got)
	}
	if log := gitIn(t, bare, "log", "--format=%s", "main"); log != "add web\nfirst cut" {
		t.Errorf("remote history = %q", log)
	}
	if head := gitIn(t, bare, "rev-parse", "main"); head != got.Commit {
		t.Errorf("remote head %s, publish said %s", head, got.Commit)
	}
	if c := gitIn(t, bare, "show", "main:compose.yaml"); c != "services:\n  web: {}" {
		t.Errorf("remote compose = %q", c)
	}
}

func TestPublishIntoFolderKeepsUnsealedEditsOut(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first")
	writeFile(t, f, "compose.yaml", "services:\n  edited: {}\n")
	writeFile(t, f, "notes.txt", "unsealed\n")

	bare, url := bareRemote(t)
	if _, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main", Path: "stack"}, ""); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if c := gitIn(t, bare, "show", "main:stack/compose.yaml"); c != "services: {}" {
		t.Errorf("sealed compose under the folder = %q", c)
	}
	files := gitIn(t, bare, "ls-tree", "-r", "--name-only", "main")
	if files != "stack/compose.yaml" {
		t.Errorf("remote files = %q, want only the sealed compose under stack/", files)
	}
}

func TestPublishSquashIsOneCommitAndUpdatesOnItself(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first")
	writeFile(t, f, "compose.yaml", "services:\n  web: {}\n")
	sealed(t, s, f, "second")

	bare, url := bareRemote(t)
	opts := PublishOpts{URL: url, Branch: "main", Squash: true, Message: "release one"}
	first, err := s.Publish(context.Background(), opts, "")
	if err != nil {
		t.Fatalf("squash: %v", err)
	}
	if log := gitIn(t, bare, "log", "--format=%s", "main"); log != "release one" {
		t.Errorf("squash history = %q, want one commit", log)
	}

	again, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main", Squash: true, Message: "again"}, first.Commit)
	if err != nil || !again.Unchanged || again.Commit != first.Commit {
		t.Fatalf("publish with no new seal = %+v, %v; want unchanged", again, err)
	}

	writeFile(t, f, "compose.yaml", "services:\n  web: {}\n  db: {}\n")
	sealed(t, s, f, "third")
	next, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main", Squash: true, Message: "release two"}, first.Commit)
	if err != nil {
		t.Fatalf("second squash: %v", err)
	}
	if log := gitIn(t, bare, "log", "--format=%s", "main"); log != "release two\nrelease one" {
		t.Errorf("history after two squashes = %q", log)
	}
	if next.Commit != gitIn(t, bare, "rev-parse", "main") {
		t.Errorf("remote head is not the second squash")
	}
}

func TestPublishRefusesRemoteWithOtherHistory(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first")

	bare, url := bareRemote(t)
	other := filepath.Join(t.TempDir(), "other")
	gitIn(t, filepath.Dir(other), "init", "-q", "--initial-branch=main", other)
	writeFileRaw(t, filepath.Join(other, "README.md"), "someone else\n")
	gitIn(t, other, "add", "README.md")
	gitIn(t, other, "commit", "-q", "-m", "their history")
	gitIn(t, other, "push", "-q", url, "main")
	before := gitIn(t, bare, "rev-parse", "main")

	_, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main"}, "")
	if !errors.Is(err, ErrOtherHistory) {
		t.Fatalf("publish onto other history: %v, want ErrOtherHistory", err)
	}
	if after := gitIn(t, bare, "rev-parse", "main"); after != before {
		t.Errorf("refused publish moved the remote branch: %s -> %s", before, after)
	}
}

func TestPublishRefusesUnsealedDraftAndBadInput(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	bare, url := bareRemote(t)
	cases := map[string]PublishOpts{
		"unsealed":        {URL: url, Branch: "main"},
		"option url":      {URL: "--upload-pack=evil", Branch: "main"},
		"bad branch":      {URL: url, Branch: "bad..branch"},
		"dotdot path":     {URL: url, Branch: "main", Path: "../x"},
		"absolute path":   {URL: url, Branch: "main", Path: "/x"},
		"empty squash":    {URL: url, Branch: "main", Squash: true, Message: " "},
		"two-line squash": {URL: url, Branch: "main", Squash: true, Message: "a\nb"},
	}
	for name, opts := range cases {
		if _, err := s.Publish(context.Background(), opts, ""); err == nil {
			t.Errorf("%s: want refusal", name)
		}
	}
	if out := gitIn(t, bare, "branch", "--list"); out != "" {
		t.Errorf("refused publishes created a branch: %q", out)
	}
	sealed(t, s, f, "first")
	if _, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main"}, ""); err != nil {
		t.Fatalf("publish after the seal: %v", err)
	}
}

// writeFile writes rel in the folder, over its current version.
func writeFile(t *testing.T, f Folder, rel, content string) {
	t.Helper()
	ver := ""
	if _, v, err := f.Read(rel); err == nil {
		ver = v
	}
	if _, err := f.Write(rel, []byte(content), ver); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// writeFileRaw writes a plain file, outside any folder.
func writeFileRaw(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sealed seals the folder as it is now.
func sealed(t *testing.T, s *Store, f Folder, message string) {
	t.Helper()
	files, err := f.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := s.Seal(files, message); err != nil {
		t.Fatalf("seal: %v", err)
	}
}

// A file a later seal dropped is not in the published head: the head's tree is
// the sealed head's tree, exactly.
func TestPublishDropsFilesDeletedBetweenSeals(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	writeFile(t, f, "old.txt", "secret\n")
	sealed(t, s, f, "first")
	if err := f.Remove("old.txt"); err != nil {
		t.Fatal(err)
	}
	sealed(t, s, f, "second")

	bare, url := bareRemote(t)
	if _, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main"}, ""); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if files := gitIn(t, bare, "ls-tree", "-r", "--name-only", "main"); files != "compose.yaml" {
		t.Errorf("remote files = %q, want compose.yaml only", files)
	}
	if got, want := gitIn(t, bare, "rev-parse", "main^{tree}"), gitIn(t, s.Dir, "rev-parse", Branch+"^{tree}"); got != want {
		t.Errorf("remote tree %s, sealed head tree %s", got, want)
	}

	// Under a folder the same holds: the subtree is the sealed head's tree.
	shared, surl := bareRemote(t)
	if _, err := s.Publish(context.Background(), PublishOpts{URL: surl, Branch: "main", Path: "stack"}, ""); err != nil {
		t.Fatalf("publish under a folder: %v", err)
	}
	if got, want := gitIn(t, shared, "rev-parse", "main:stack"), gitIn(t, s.Dir, "rev-parse", Branch+"^{tree}"); got != want {
		t.Errorf("remote folder tree %s, sealed head tree %s", got, want)
	}
}

// A remote that never answers fails the publish within PublishTimeout, and the
// draft's files stay writable meanwhile (the publish holds no draft lock).
func TestPublishGivesUpOnASilentRemote(t *testing.T) {
	s, f := newStore(t)
	writeFile(t, f, "compose.yaml", "services: {}\n")
	sealed(t, s, f, "first")

	dir := t.TempDir()
	ssh := filepath.Join(dir, "silent-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", ssh)
	old := PublishTimeout
	PublishTimeout = 300 * time.Millisecond
	t.Cleanup(func() { PublishTimeout = old })

	start := time.Now()
	_, err := s.Publish(context.Background(), PublishOpts{URL: "ssh://example.invalid/x.git", Branch: "main"}, "")
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("publish to a silent remote: %v, want a no-answer error", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("publish took %s with a 300ms timeout", took)
	}
}

// TestGitNetOwnSession: a remote git call runs in its own session, so it has
// no controlling tty to prompt on, and its process group is its pid (the
// group the timeout kills).
func TestGitNetOwnSession(t *testing.T) {
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\necho \"$$ $(cut -d' ' -f6 /proc/$$/stat)\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := gitNet(context.Background(), dir, PublishOpts{}, "ls-remote")
	if err != nil {
		t.Fatal(err)
	}
	var pid, sid string
	if _, err := fmt.Sscan(out, &pid, &sid); err != nil || pid != sid {
		t.Fatalf("git ran as pid %q in session %q, want its own session", pid, sid)
	}
}

func TestBranchRefusesOptionsAndHEAD(t *testing.T) {
	for _, b := range []string{"-x", "HEAD", "", "a..b", "x y", "refs/heads/x", "refs/x", "@"} {
		if err := CheckBranch(b); err == nil {
			t.Errorf("branch %q: want refusal", b)
		}
	}
	if err := CheckBranch("prod/ledger"); err != nil {
		t.Errorf("branch prod/ledger: %v", err)
	}
	if err := CheckBranch("refsnap"); err != nil {
		t.Errorf("branch refsnap: %v", err)
	}
}

// fakeNetGit puts a git on PATH that records the argv and the credential env
// of every remote call (ls-remote, fetch, push) to the returned log, answers
// ls-remote with lsRemote, and runs the real git for everything else.
func fakeNetGit(t *testing.T, lsRemote string) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
	case "$a" in
	ls-remote|fetch|push)
		{ echo "argv: $*"; echo "env: GIT_ASKPASS=$GIT_ASKPASS SEAGULL_GIT_HOST=$SEAGULL_GIT_HOST"; } >> %q
		[ "$a" = ls-remote ] && printf '%%s\n' %q
		exit 0;;
	esac
done
exec %q "$@"
`, log, lsRemote, real)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// The credential plumbing of PublishOpts reaches every remote call: the env,
// and -c credential.helper= before the subcommand. Without it, argv and env
// are as before.
func TestPublishPassesCredentialsToEveryRemoteCall(t *testing.T) {
	for _, withCred := range []bool{true, false} {
		t.Run(fmt.Sprintf("cred=%v", withCred), func(t *testing.T) { publishWithCred(t, withCred) })
	}
}

func publishWithCred(t *testing.T, withCred bool) {
	// gitNet passes the caller's environment on: an inherited askpass (VS
	// Code's terminal sets GIT_ASKPASS) must not leak into the expectations.
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SEAGULL_GIT_HOST", "")
	{
		s, f := newStore(t)
		writeFile(t, f, "compose.yaml", "services: {}\n")
		sealed(t, s, f, "first")
		_, url := bareRemote(t)
		first, err := s.Publish(context.Background(), PublishOpts{URL: url, Branch: "main"}, "")
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, f, "compose.yaml", "services:\n  web: {}\n")
		sealed(t, s, f, "second")

		log := fakeNetGit(t, first.Commit+" refs/heads/main")
		opts := PublishOpts{URL: "https://git.example.test/x/y.git", Branch: "main"}
		if withCred {
			opts.Env = []string{"GIT_ASKPASS=/usr/bin/seagull", "SEAGULL_GIT_HOST=git.example.test"}
			opts.GitArgs = []string{"-c", "credential.helper="}
		}
		if _, err := s.Publish(context.Background(), opts, first.Commit); err != nil {
			t.Fatalf("publish (cred %v): %v", withCred, err)
		}
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		var subs []string
		for i := 0; i+1 < len(lines); i += 2 {
			argv, env := strings.TrimPrefix(lines[i], "argv: "), lines[i+1]
			fields := strings.Fields(argv)
			if withCred {
				if len(fields) < 3 || fields[0] != "-c" || fields[1] != "credential.helper=" {
					t.Errorf("argv %q: want -c credential.helper= before the subcommand", argv)
				} else {
					fields = fields[2:]
				}
				if env != "env: GIT_ASKPASS=/usr/bin/seagull SEAGULL_GIT_HOST=git.example.test" {
					t.Errorf("%s: credential env missing: %s", argv, env)
				}
			} else if strings.Contains(argv, "credential") || env != "env: GIT_ASKPASS= SEAGULL_GIT_HOST=" {
				t.Errorf("without a credential: argv %q, %s", argv, env)
			}
			subs = append(subs, fields[0])
		}
		if got := strings.Join(subs, ","); got != "ls-remote,fetch,push" {
			t.Errorf("remote calls = %s, want ls-remote,fetch,push", got)
		}
		if cfg := gitIn(t, s.Dir, "config", "--list", "--local"); strings.Contains(cfg, "credential") {
			t.Errorf("store config has a credential entry:\n%s", cfg)
		}
	}
}
