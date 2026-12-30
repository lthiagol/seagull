package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/gitcred"
	"github.com/lthiagol/seagull/internal/model"
)

// credToken is distinctive, so a leak anywhere is found by a substring test.
const credToken = "tok_Zq81xLeakCanary"

// credEnv is a controller loaded from a config file whose app "web" has its
// repo on git.example, with the ls-remote runner stubbed.
type credEnv struct {
	c     *Controller
	dir   string
	path  string
	log   bytes.Buffer
	runs  []string // repo of each ls-remote
	envs  [][]string
	fail  string // the runner's error text ("": ok)
	anon  int    // ls-remote runs without a credential
	pub   bool   // the repo is readable without a token
	token string // the token file content the runner saw
	calls []lsCall
}

// lsCall is one ls-remote run as the stub saw it.
type lsCall struct {
	env, args []string
}

const webApp = "  - name: web\n    repo: https://git.example/o/web.git\n    path: docker-compose.yml\n    host: mock\n"

func newCredEnv(t *testing.T, extra string) *credEnv {
	t.Helper()
	return newCredEnvFull(t, t.TempDir(), webApp, extra)
}

// newCredEnvAt is newCredEnv with the config in dir.
func newCredEnvAt(t *testing.T, dir, extra string) *credEnv {
	t.Helper()
	return newCredEnvFull(t, dir, webApp, extra)
}

// newCredEnvApps is newCredEnv with apps (YAML list items) instead of web.
func newCredEnvApps(t *testing.T, apps string) *credEnv {
	t.Helper()
	return newCredEnvFull(t, t.TempDir(), apps, "")
}

func newCredEnvFull(t *testing.T, dir, apps, extra string) *credEnv {
	t.Helper()
	e := &credEnv{dir: dir}
	e.path = filepath.Join(e.dir, "config.yaml")
	text := "# hosts\nhosts:\n  - name: mock\n    runtime: mem\napps:\n" + apps + extra
	if err := os.WriteFile(e.path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(e.path)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(&e.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.c, err = New(cfg, filepath.Join(e.dir, "repos"), WithLogger(log), WithConfigFile(e.path, func() {
		cfg, err := config.Load(e.path)
		if err != nil {
			e.c.ReloadFailed(err)
			return
		}
		e.c.Reload(cfg, false)
	}))
	if err != nil {
		t.Fatal(err)
	}
	e.c.lsRemote = func(_ context.Context, repo string, env, args []string) error {
		e.calls = append(e.calls, lsCall{env: slices.Clone(env), args: slices.Clone(args)})
		if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, gitcred.EnvTokenFile+"=") }) {
			e.anon++
			if e.pub {
				return nil
			}
			return errors.New("fatal: could not read Username for 'https://git.example': terminal prompts disabled")
		}
		e.runs = append(e.runs, repo)
		e.envs = append(e.envs, env)
		for _, kv := range env {
			if f, ok := strings.CutPrefix(kv, gitcred.EnvTokenFile+"="); ok {
				b, _ := os.ReadFile(f)
				e.token = string(b)
			}
		}
		if e.fail != "" {
			return errors.New(e.fail)
		}
		return nil
	}
	return e
}

func (e *credEnv) file(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func spec(user string) model.CredSpec {
	return model.CredSpec{Host: "git.example", Username: user, Token: credToken}
}

func TestCheckCredentialOK(t *testing.T) {
	e := newCredEnv(t, "")
	chk, err := e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK || chk.Replaces || chk.TestedRepo != "https://git.example/o/web.git" {
		t.Fatalf("check: %+v %v", chk, err)
	}
	if len(e.runs) != 1 || e.runs[0] != "https://git.example/o/web.git" || e.token != credToken+"\n" {
		t.Errorf("runner: %v token %q", e.runs, e.token)
	}
	// The temp token file is gone, and nothing else is left in secrets/.
	left, _ := os.ReadDir(filepath.Join(e.dir, "secrets"))
	if len(left) != 0 {
		t.Errorf("check left files: %v", left)
	}
}

func TestCheckCredentialAuthFailure(t *testing.T) {
	e := newCredEnv(t, "")
	e.fail = "remote: denied\nfatal: Authentication failed for 'https://git.example/o/web.git/'"
	chk, err := e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || chk.OK || len(chk.Problems) != 1 {
		t.Fatalf("check: %+v %v", chk, err)
	}
	if want := "authentication failed for git.example as bot: the token was refused"; chk.Problems[0] != want {
		t.Errorf("problem %q, want %q", chk.Problems[0], want)
	}
}

func TestCheckCredentialProblems(t *testing.T) {
	e := newCredEnv(t, "")
	ctx := context.Background()
	for _, tc := range []struct {
		s    model.CredSpec
		want string
	}{
		{model.CredSpec{Host: "other.example", Username: "u", Token: "t"}, "give a repo URL on other.example to test the token"},
		{model.CredSpec{Host: "https://x", Username: "u", Token: "t"}, `host "https://x": no scheme (want host[:port])`},
		{model.CredSpec{Host: "git.example", Username: "u", Token: "a b"}, "the token must be one line without spaces"},
		{model.CredSpec{Host: "git.example", Username: "u", Token: strings.Repeat("x", 4097)}, "the token is longer than 4096 bytes"},
		{model.CredSpec{Host: "git.example", Username: "u", Token: "t", TestRepo: "https://elsewhere/r.git"}, "test repo https://elsewhere/r.git is not an https URL on git.example"},
	} {
		chk, err := e.c.CheckCredential(ctx, tc.s)
		if err != nil || chk.OK || len(chk.Problems) == 0 || chk.Problems[0] != tc.want {
			t.Errorf("%+v: got %+v %v, want %q", tc.s.Host, chk, err, tc.want)
		}
	}
	if len(e.runs) != 0 {
		t.Errorf("a refused spec ran git: %v", e.runs)
	}
}

func TestSaveCredentialAddsEntry(t *testing.T) {
	e := newCredEnv(t, "")
	before := e.file(t)
	chk, err := e.c.SaveCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK {
		t.Fatalf("save: %+v %v", chk, err)
	}
	tok := filepath.Join(e.dir, "secrets", "git.example.token")
	fi, err := os.Stat(tok)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(tok); string(b) != credToken+"\n" {
		t.Errorf("token file holds %q", b)
	}
	want := before + "git:\n  credentials:\n    - host: git.example\n      username: bot\n      token_file: " + tok + "\n"
	if got := e.file(t); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
	got := e.c.Credentials()
	if len(got) != 1 || got[0].Host != "git.example" || got[0].Username != "bot" || got[0].TokenFile != tok ||
		len(got[0].UsedBy) != 1 || got[0].UsedBy[0] != "web" {
		t.Errorf("list: %+v", got)
	}
	evs, _ := e.c.Store.EventsQuery(nil, 0)
	if len(evs) == 0 || evs[0].Action != "credential" || evs[0].Summary != "saved credential for git.example (user bot)" {
		t.Errorf("event: %+v", evs)
	}
}

func TestSaveCredentialReplaceKeepsTokenFile(t *testing.T) {
	d := t.TempDir()
	own := filepath.Join(d, "gitea.token")
	if err := os.WriteFile(own, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newCredEnv(t, "git:\n  credentials:\n    - host: git.example\n      username: me\n      token_file: "+own+"\n")
	before := e.file(t)
	chk, err := e.c.SaveCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK || !chk.Replaces {
		t.Fatalf("save: %+v %v", chk, err)
	}
	if b, _ := os.ReadFile(own); string(b) != credToken+"\n" {
		t.Errorf("token file holds %q", b)
	}
	if got, want := e.file(t), strings.Replace(before, "username: me", "username: bot", 1); got != want {
		t.Errorf("config:\n%s\nwant:\n%s", got, want)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "secrets", "git.example.token")); !os.IsNotExist(err) {
		t.Errorf("a replace wrote a new token file: %v", err)
	}
	// Same user, new token: the config is not rewritten.
	fi, _ := os.Stat(e.path)
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if fi2, _ := os.Stat(e.path); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Error("an unchanged entry rewrote the config")
	}
}

func TestSaveCredentialRefusedWritesNothing(t *testing.T) {
	e := newCredEnv(t, "")
	before := e.file(t)
	e.fail = "fatal: Authentication failed"
	chk, err := e.c.SaveCredential(context.Background(), spec("bot"))
	if !errors.Is(err, model.ErrCredRefused) || chk.OK || len(chk.Problems) != 1 {
		t.Fatalf("save: %+v %v", chk, err)
	}
	if e.file(t) != before {
		t.Error("a refused save changed the config")
	}
	if left, _ := os.ReadDir(filepath.Join(e.dir, "secrets")); len(left) != 0 {
		t.Errorf("a refused save left files: %v", left)
	}
	if n := e.c.Store.EventCount(); n != 0 {
		t.Errorf("a refused save left %d events", n)
	}
}

func TestRemoveCredential(t *testing.T) {
	e := newCredEnv(t, "")
	ctx := context.Background()
	if _, err := e.c.SaveCredential(ctx, spec("bot")); err != nil {
		t.Fatal(err)
	}
	err := e.c.RemoveCredential("git.example", "git.example")
	if err == nil || !strings.Contains(err.Error(), "used by web") {
		t.Fatalf("remove while used: %v", err)
	}
	if err := e.c.RemoveCredential("git.example", "nope"); err == nil {
		t.Error("a wrong confirm removed")
	}
	if err := e.c.RemoveApp("web", "web"); err != nil {
		t.Fatal(err)
	}
	if err := e.c.RemoveCredential("git.example", "git.example"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.file(t), "  credentials: []\n") || len(e.c.Credentials()) != 0 {
		t.Errorf("config after remove:\n%s", e.file(t))
	}
	if _, err := os.Stat(filepath.Join(e.dir, "secrets", "git.example.token")); !os.IsNotExist(err) {
		t.Errorf("token file in secrets/ kept: %v", err)
	}
	evs, _ := e.c.Store.EventsQuery(nil, 0)
	if len(evs) == 0 || evs[0].Summary != "removed credential for git.example" {
		t.Errorf("event: %+v", evs)
	}
}

func TestRemoveCredentialKeepsOutsideTokenFile(t *testing.T) {
	own := filepath.Join(t.TempDir(), "hand.token")
	if err := os.WriteFile(own, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newCredEnv(t, "git:\n  credentials:\n    - host: other.example\n      username: me\n      token_file: "+own+"\n")
	if err := e.c.RemoveCredential("other.example", "other.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(own); err != nil {
		t.Errorf("a hand-placed token file was deleted: %v", err)
	}
}

// The token never shows: not in a check, an error, an event, a log line, the
// list or the config file.
func TestCredentialTokenNeverLeaks(t *testing.T) {
	e := newCredEnv(t, "")
	ctx := context.Background()
	var seen []string
	add := func(v any) {
		b, _ := json.Marshal(v)
		seen = append(seen, string(b))
	}
	// A runner that echoes the token in its message must still not leak it.
	e.fail = "fatal: unexpected " + credToken
	chk, err := e.c.SaveCredential(ctx, spec("bot"))
	add(chk)
	seen = append(seen, err.Error())
	e.fail = ""
	chk, err = e.c.SaveCredential(ctx, spec("bot"))
	if err != nil {
		t.Fatal(err)
	}
	add(chk)
	chk, _ = e.c.CheckCredential(ctx, spec("bot"))
	add(chk)
	add(e.c.Credentials())
	all, _ := e.c.Store.EventsQuery(nil, 0)
	add(all)
	seen = append(seen, e.log.String(), e.file(t))
	if err := e.c.RemoveCredential("git.example", "git.example"); err != nil {
		seen = append(seen, err.Error())
	}
	for _, s := range seen {
		if strings.Contains(s, credToken) {
			t.Errorf("token leaked: %s", s)
		}
	}
	if !strings.Contains(e.log.String(), "saved credential for git.example") {
		t.Error("the save logged no event line (the log was not captured)")
	}
}

// D1: a save never writes a file another entry names, and a remove never
// deletes one: the config would no longer load.
func TestSaveCredentialRefusesSharedTokenFile(t *testing.T) {
	d := t.TempDir()
	shared := filepath.Join(d, "secrets", "git.example.token")
	os.MkdirAll(filepath.Dir(shared), 0o700)
	if err := os.WriteFile(shared, []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newCredEnv(t, "git:\n  credentials:\n    - host: other.example\n      username: me\n      token_file: "+filepath.Join(d, "secrets", "..", "secrets", "git.example.token")+"\n")
	// The new entry's file is the same one, reached through a symlinked dir.
	os.Remove(filepath.Join(e.dir, "secrets"))
	if err := os.Symlink(filepath.Join(d, "secrets"), filepath.Join(e.dir, "secrets")); err != nil {
		t.Fatal(err)
	}
	before := e.file(t)
	chk, err := e.c.SaveCredential(context.Background(), spec("bot"))
	if !errors.Is(err, model.ErrCredRefused) || chk.OK || len(chk.Problems) != 1 ||
		chk.Problems[0] != "token file "+shared+" is also the token_file of other.example" {
		t.Fatalf("save: %+v %v", chk, err)
	}
	if b, _ := os.ReadFile(shared); string(b) != "other\n" || e.file(t) != before || len(e.runs) != 0 {
		t.Errorf("a refused save wrote: token %q runs %v", b, e.runs)
	}
}

func TestRemoveCredentialKeepsSharedTokenFile(t *testing.T) {
	e := newCredEnv(t, "")
	shared := filepath.Join(e.dir, "secrets", "shared.token")
	os.MkdirAll(filepath.Dir(shared), 0o700)
	if err := os.WriteFile(shared, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := e.file(t) + "git:\n  credentials:\n    - host: gitea.lan\n      username: me\n      token_file: " + shared +
		"\n    - host: gitea.lan:443\n      username: me\n      token_file: " + shared + "\n"
	if err := os.WriteFile(e.path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	e.c.cfgReload()
	if err := e.c.RemoveCredential("gitea.lan", "gitea.lan"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("a token file another entry names was deleted: %v", err)
	}
	if _, err := config.Load(e.path); err != nil {
		t.Errorf("config no longer loads: %v", err)
	}
	// The last entry naming it takes it along.
	if err := e.c.RemoveCredential("gitea.lan:443", "gitea.lan:443"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shared); !os.IsNotExist(err) {
		t.Errorf("token file kept after its last entry: %v", err)
	}
}

// D2: a relative config path still writes an absolute token_file.
func TestSaveCredentialRelativeConfigPath(t *testing.T) {
	e := newCredEnv(t, "")
	t.Chdir(e.dir)
	WithConfigFile("config.yaml", e.c.cfgReload)(e.c)
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	tok := filepath.Join(e.dir, "secrets", "git.example.token")
	if !strings.Contains(e.file(t), "token_file: "+tok+"\n") {
		t.Errorf("config:\n%s", e.file(t))
	}
}

// D3: a replace through a symlinked token_file writes the target.
func TestSaveCredentialReplaceFollowsSymlink(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real.token")
	link := filepath.Join(t.TempDir(), "link.token")
	if err := os.WriteFile(real, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	e := newCredEnv(t, "git:\n  credentials:\n    - host: git.example\n      username: bot\n      token_file: "+link+"\n")
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link replaced: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(real); string(b) != credToken+"\n" {
		t.Errorf("target holds %q", b)
	}
	if left, _ := os.ReadDir(filepath.Dir(link)); len(left) != 1 {
		t.Errorf("link dir: %v", left)
	}
}

// D4a: git would use a URL's userinfo instead of the token.
func TestCheckCredentialRefusesUserinfo(t *testing.T) {
	e := newCredEnv(t, "")
	for _, r := range []string{"https://u@git.example/o/r.git", "https://u:pw@git.example/o/r.git"} {
		s := spec("bot")
		s.TestRepo = r
		chk, err := e.c.CheckCredential(context.Background(), s)
		if err != nil || chk.OK || len(chk.Problems) != 1 || chk.Problems[0] != "test repo must not carry a user name or password" {
			t.Errorf("%s: %+v %v", r, chk, err)
		}
	}
	if len(e.runs)+e.anon != 0 {
		t.Errorf("a refused repo ran git")
	}
}

// D4b: a repo readable without a token proves nothing about it: a note.
func TestCheckCredentialPublicRepoNote(t *testing.T) {
	e := newCredEnv(t, "")
	e.pub = true
	chk, err := e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK || len(chk.Notes) != 1 ||
		chk.Notes[0] != "https://git.example/o/web.git is readable without a token, so the token was not tested" {
		t.Fatalf("public: %+v %v", chk, err)
	}
	if e.anon != 1 || len(e.runs) != 1 {
		t.Errorf("runs: anon %d cred %v", e.anon, e.runs)
	}
	e.pub = false
	chk, err = e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK || len(chk.Notes) != 0 || e.anon != 2 {
		t.Errorf("private: %+v %v anon %d", chk, err, e.anon)
	}
}

// D5: a replace keeps the token file's owner and group; a refused owner
// change keeps the group.
func TestSaveCredentialReplaceKeepsOwner(t *testing.T) {
	own := filepath.Join(t.TempDir(), "gitea.token")
	if err := os.WriteFile(own, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(own)
	uid, gid := int(st.Sys().(*syscall.Stat_t).Uid), int(st.Sys().(*syscall.Stat_t).Gid)
	var calls [][2]int
	orig := chownToken
	t.Cleanup(func() { chownToken = orig })
	chownToken = func(name string, u, g int) error {
		calls = append(calls, [2]int{u, g})
		if u != -1 {
			return &os.PathError{Op: "chown", Path: name, Err: syscall.EPERM}
		}
		return nil
	}
	e := newCredEnv(t, "git:\n  credentials:\n    - host: git.example\n      username: bot\n      token_file: "+own+"\n")
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if want := [][2]int{{uid, gid}, {-1, gid}}; !slices.Equal(calls, want) {
		t.Errorf("chown calls %v, want %v", calls, want)
	}
	// A new entry has no owner to keep.
	calls = nil
	e2 := newCredEnv(t, "")
	if _, err := e2.c.SaveCredential(context.Background(), spec("bot")); err != nil || len(calls) != 0 {
		t.Errorf("new entry: %v calls %v", err, calls)
	}
}

// D6: a new entry never writes through what sits at its default path.
func TestSaveCredentialRefusesLinkAtDefaultPath(t *testing.T) {
	e := newCredEnv(t, "")
	before := e.file(t)
	link := filepath.Join(e.dir, "secrets", "git.example.token")
	os.MkdirAll(filepath.Dir(link), 0o700)
	if err := os.Symlink(e.path, link); err != nil {
		t.Fatal(err)
	}
	want := link + " exists and is not a regular file: remove it first"
	chk, err := e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || chk.OK || len(chk.Problems) != 1 || chk.Problems[0] != want {
		t.Fatalf("check: %+v %v", chk, err)
	}
	chk, err = e.c.SaveCredential(context.Background(), spec("bot"))
	if !errors.Is(err, model.ErrCredRefused) || chk.OK {
		t.Fatalf("save: %+v %v", chk, err)
	}
	if got := e.file(t); got != before {
		t.Errorf("config.yaml changed:\n%s", got)
	}
	if dst, err := os.Readlink(link); err != nil || dst != e.path {
		t.Errorf("link: %q %v", dst, err)
	}
	left, _ := os.ReadDir(filepath.Dir(link))
	if len(left) != 1 {
		t.Errorf("secrets/: %v", left)
	}
	if len(e.calls) != 0 {
		t.Errorf("git ran: %d", len(e.calls))
	}
}

// D6: the config records the literal default path, and a regular orphan
// file there is overwritten.
func TestSaveCredentialRecordsLiteralPath(t *testing.T) {
	e := newCredEnv(t, "")
	tok := filepath.Join(e.dir, "secrets", "git.example.token")
	os.MkdirAll(filepath.Dir(tok), 0o700)
	os.WriteFile(tok, []byte("stale\n"), 0o600)
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tok); string(b) != credToken+"\n" {
		t.Errorf("token file %q", b)
	}
	if !strings.Contains(e.file(t), "token_file: "+tok+"\n") {
		t.Errorf("config:\n%s", e.file(t))
	}
}

// D7: with the config dir reached through a symlink, remove still deletes
// the token file it wrote.
func TestRemoveCredentialSymlinkedConfigDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "cfg")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	e := newCredEnvAt(t, link, "")
	if _, err := e.c.SaveCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if err := e.c.RemoveApp("web", "web"); err != nil {
		t.Fatal(err)
	}
	// A hand-written entry names the real path while the config is read
	// through the link: the file still lies inside secrets/.
	raw, err := os.ReadFile(e.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.path, []byte(strings.ReplaceAll(string(raw), link, real)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.c.cfgReload()
	if err := e.c.RemoveCredential("git.example", "git.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(real, "secrets", "git.example.token")); !os.IsNotExist(err) {
		t.Errorf("token file kept: %v", err)
	}
}

// E1: an error from below that quotes the token is scrubbed at the boundary.
func TestSaveCredentialScrubsConfigError(t *testing.T) {
	e := newCredEnv(t, "")
	// The config breaks after the env loaded it: AddCredential's error
	// quotes the file, which now holds the token.
	os.WriteFile(e.path, []byte(credToken+"\n"), 0o644)
	chk, err := e.c.SaveCredential(context.Background(), spec("bot"))
	if err == nil {
		t.Fatalf("save of a broken config passed: %+v", chk)
	}
	b, _ := json.Marshal(chk)
	for _, s := range []string{err.Error(), string(b)} {
		for i := 0; i+6 <= len(credToken); i++ {
			if strings.Contains(s, credToken[i:i+6]) {
				t.Fatalf("token piece %q in %s", credToken[i:i+6], s)
			}
		}
	}
	if !strings.Contains(err.Error(), redacted) {
		t.Errorf("error did not quote the masked token (the case tests nothing): %v", err)
	}
}

// E2: a config app whose repo URL carries userinfo is not the test repo.
func TestCheckCredentialSkipsUserinfoRepo(t *testing.T) {
	apps := "  - name: aa\n    repo: https://u:p@git.example/o/aa.git\n    path: docker-compose.yml\n    host: mock\n"
	e := newCredEnvApps(t, apps+"  - name: bb\n    repo: https://git.example/o/bb.git\n    path: docker-compose.yml\n    host: mock\n")
	chk, err := e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || !chk.OK || chk.TestedRepo != "https://git.example/o/bb.git" {
		t.Fatalf("check: %+v %v", chk, err)
	}
	e = newCredEnvApps(t, apps)
	chk, err = e.c.CheckCredential(context.Background(), spec("bot"))
	if err != nil || chk.OK || len(chk.Problems) != 1 || chk.Problems[0] != "give a repo URL on git.example to test the token" {
		t.Fatalf("only userinfo: %+v %v", chk, err)
	}
}

// E3: the anonymous run gives git no credential and nothing to prompt with.
func TestCheckCredentialAnonymousRunIsBare(t *testing.T) {
	e := newCredEnv(t, "")
	if _, err := e.c.CheckCredential(context.Background(), spec("bot")); err != nil {
		t.Fatal(err)
	}
	if len(e.calls) != 2 {
		t.Fatalf("calls: %+v", e.calls)
	}
	a := e.calls[0]
	for _, kv := range []string{"GIT_ASKPASS=", "GIT_TERMINAL_PROMPT=0"} {
		if !slices.Contains(a.env, kv) {
			t.Errorf("anonymous env lacks %s: %v", kv, a.env)
		}
	}
	if slices.ContainsFunc(a.env, func(kv string) bool { return strings.HasPrefix(kv, gitcred.EnvTokenFile+"=") }) {
		t.Errorf("anonymous env has a token file: %v", a.env)
	}
	if want := []string{"-c", "credential.helper=", "-c", "core.askPass="}; !slices.Equal(a.args, want) {
		t.Errorf("anonymous args %v, want %v", a.args, want)
	}
}

// D8: a token with a public prefix masks only itself and yaml's cut-off
// form, never ordinary text that shares the prefix.
func TestMaskTokenKeepsSharedPrefix(t *testing.T) {
	tok := "github_pat_11ABCDEFG0123456789abcdef"
	in := "authentication failed for github.com as bot on https://github.com/o/w.git; token " + tok + "; yaml: " + tok[:7] + "..."
	got := maskToken(in, tok)
	want := "authentication failed for github.com as bot on https://github.com/o/w.git; token " + redacted + "; yaml: " + redacted
	if got != want {
		t.Fatalf("maskToken:\n got %q\nwant %q", got, want)
	}
}

// A scrubbed refusal still is ErrCredRefused, so the server answers 409.
func TestScrubCredKeepsRefusal(t *testing.T) {
	tok := "tok_secret_value_123"
	_, err := scrubCred(model.CredCheck{}, fmt.Errorf("%w: quoted %s", model.ErrCredRefused, tok), tok)
	if !errors.Is(err, model.ErrCredRefused) || strings.Contains(err.Error(), tok) {
		t.Fatalf("scrubbed error = %v, want ErrCredRefused without the token", err)
	}
}
