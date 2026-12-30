package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/setup"
)

// evil sets the terminal's title, writes its clipboard and rings its bell;
// "e" is all of it that may be printed.
const evil = "\x1b]0;owned\x07\x1b]52;c;eA==\x07\x1b[8me\x07"

// TestSocketCommandsPrintNoEscapes: every socket command prints what a repo
// or the daemon sent without its escapes, and a line break in a name makes no
// line of its own.
func TestSocketCommandsPrintNoEscapes(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: evil, Repo: evil, Ref: evil, Interval: evil,
		Revision: "13b390d0a1b2c3d", Sync: model.SyncStatus(evil), Health: model.Health(evil)}})
	fb.GitInterval = evil
	fb.Drafts = []model.DraftInfo{{Name: evil, Host: evil, Folder: evil, LastSeal: at, LastMessage: evil + "\nx\ty"}}
	fb.Previews = []model.PreviewInfo{{Name: "p" + evil, App: evil, Branch: evil, Host: evil}}
	fb.DraftDetails = map[string]model.DraftDetail{"d": {Files: []model.DraftEntry{{Path: evil, Size: 3}, {Path: evil, Dir: true}}}}
	fb.Creds = []model.Credential{{Host: evil, Username: evil, TokenFile: evil, UsedBy: []string{evil}}}
	fb.AppCheck = &model.AppCheck{OK: true, Revision: evil, Services: []string{evil + "\nproblem: none"},
		Clashes: []string{evil}, Notes: []string{evil}, Problems: []string{evil + "\ntwo"},
		Diff: &model.Diff{Items: []model.DiffItem{{Service: evil, Type: model.DiffCreate, Reason: evil}}}}
	fb.CreateClashes = []model.DraftClash{{Message: evil, Blocking: true}}
	fb.AddEvent(model.Event{Time: at, App: "web", Action: "sync", Summary: evil + "\ntwo"})
	sock := fakeSocket(t, &passBackend{Backend: fb})

	for _, c := range []struct {
		run  func([]string, *bytes.Buffer) error
		args string
		want string
	}{
		{func(a []string, w *bytes.Buffer) error { return appRun(a, w) }, "ls",
			"NAME  HOST  REPO  REF  REV      AUTOSYNC  INTERVAL  SYNC  HEALTH  LAST SYNC\n" +
				"web   e     e     e    13b390d  off       e         e     e       never\n"},
		{func(a []string, w *bytes.Buffer) error { return appRun(a, w) }, "add api -repo r -host h -path p",
			"revision: e\nservices: e problem: none\nclash: e\nnote: e\n  create e (e)\nproblem: e\ntwo\nadded api (autoSync off): sync it in the TUI\n"},
		{func(a []string, w *bytes.Buffer) error { return appRun(a, w) }, "sync web",
			"web: Synced / e at 13b390d\ne\ntwo\n"},
		{func(a []string, w *bytes.Buffer) error { return draftRun(a, nil, w, w) }, "ls",
			"NAME  HOST  SEALS  LAST SEAL               FOLDER\n" +
				"e     e     0      2026-12-23 09:00 e x y  e\n"},
		{func(a []string, w *bytes.Buffer) error { return draftRun(a, nil, w, w) }, "files d", "e\t3\ne/\n"},
		{func(a []string, w *bytes.Buffer) error { return previewRun(a, w) }, "ls",
			"NAME  APP  BRANCH  HOST  EXPIRES  SYNCED\npe    e    e       e     never    no\n"},
		{func(a []string, w *bytes.Buffer) error { return previewRun(a, w) }, "new web " + evil + " -name n",
			"created preview n of app web at branch e (not synced: nothing deploys until a person syncs it)\nclash (blocks the sync): e\n"},
		{func(a []string, w *bytes.Buffer) error { return credRun(a, w, credIn{}) }, "ls",
			"HOST  USERNAME  TOKEN FILE  USED BY\ne     e         e           e\n"},
		{func(a []string, w *bytes.Buffer) error { return settingsRun(a, w) }, "", "git interval: e\n"},
	} {
		var out bytes.Buffer
		if err := c.run(append(strings.Fields(c.args), "-socket", sock), &out); err != nil {
			t.Errorf("%s: %v", c.args, err)
		}
		if out.String() != c.want {
			t.Errorf("%s printed\n%q\nwant\n%q", c.args, out.String(), c.want)
		}
	}
}

// TestCreatedAndCredCheckPrintNoEscapes: the same for what a create and a
// credential check answer.
func TestCreatedAndCredCheckPrintNoEscapes(t *testing.T) {
	var out bytes.Buffer
	printCreated(&out, model.DraftInfo{Name: evil, Folder: evil, ClashNote: evil, Clashes: []model.DraftClash{{Message: evil}}})
	printCredCheck(&out, model.CredCheck{TestedRepo: evil, Notes: []string{evil}, Problems: []string{evil}})
	want := "created draft e in e (not sealed: nothing deploys until a person seals it)\ne\nclash (listed): e\n" +
		"tested: e\nnote: e\nproblem: e\n"
	if out.String() != want {
		t.Errorf("printed\n%q\nwant\n%q", out.String(), want)
	}
}

// TestDraftCatIsRaw: cat prints a file, so its bytes are not changed.
func TestDraftCatIsRaw(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.DraftFiles = map[string]model.DraftFile{"d f": {Content: evil + "\tx\r\n", Version: "v" + evil}}
	sock := fakeSocket(t, fb)
	var out, errOut bytes.Buffer
	err := draftRun([]string{"cat", "d", "f", "-socket", sock}, nil, &out, &errOut)
	if err != nil || out.String() != evil+"\tx\r\n" || errOut.String() != "version: ve\n" {
		t.Errorf("cat: %q, stderr %q, %v", out.String(), errOut.String(), err)
	}
}

// TestErrorPrintsNoEscapes: the daemon's error reaches stderr without its
// escapes, and a usage error keeps the tabs of its flag list.
func TestErrorPrintsNoEscapes(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.Creds = []model.Credential{{Host: "git.example.com"}}
	fb.Err = errors.New(evil + "\ntwo")
	out, err := exec.Command(binary(t), "app", "set", "web", "-interval", "1m", "-socket", fakeSocket(t, fb)).CombinedOutput()
	if exit := new(exec.ExitError); !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != "e\ntwo\n" {
		t.Errorf("app set: %q, %v; want the clean error and exit 1", out, err)
	}
	if got := errText(errors.New("-x string\n    \tan " + evil)); got != "-x string\n    \tan e" {
		t.Errorf("errText = %q", got)
	}
}

// TestFmtCheckNeedsGofmt: without gofmt on the PATH make fmt-check fails: it
// has checked nothing.
func TestFmtCheckNeedsGofmt(t *testing.T) {
	mk, err := exec.LookPath("make")
	if err != nil {
		t.Skip("no make")
	}
	mk, err = filepath.Abs(mk)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(mk, "-s", "fmt-check")
	cmd.Dir = "../.."
	cmd.Env = []string{"PATH=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "gofmt") {
		t.Errorf("fmt-check without gofmt: %v, output %q; want a failure naming gofmt", err, out)
	}
}

// open starts escapes that never end: a terminal swallows what follows them.
const open = "web\x1b]"

// TestOpenEscapeHidesNothing: a value with an escape that never ends takes
// nothing of the values behind it away.
func TestOpenEscapeHidesNothing(t *testing.T) {
	var out bytes.Buffer
	printCheck(&out, model.AppCheck{Services: []string{open, "miner", "x\x07"}, Problems: []string{"service " + open + ": privileged is refused"},
		Diff: &model.Diff{Items: []model.DiffItem{{Service: open, Type: model.DiffCreate, Reason: "new, privileged\x07"}}}})
	want := "services: web], miner, x\n  create web] (new, privileged)\nproblem: service web]: privileged is refused\n"
	if out.String() != want {
		t.Errorf("check printed\n%q\nwant\n%q", out.String(), want)
	}

	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: "mock", Revision: "abc\x07"}})
	fb.Creds = []model.Credential{{Host: "h", Username: "u", TokenFile: "f", UsedBy: []string{open, "api\x07"}}}
	fb.Drafts = []model.DraftInfo{{Name: "d", Host: "h", Folder: "f\x07", LastSeal: time.Unix(0, 0), LastMessage: open}}
	pb := &passBackend{Backend: fb, final: &model.AppStatus{App: "web", Sync: model.SyncSynced, Health: model.Health(open), Revision: "abc\x07"}}
	sock := fakeSocket(t, pb)
	if got, err := appCmd(sock, "sync", "web"); err != nil || got != "web: Synced / web] at abc\n" {
		t.Errorf("app sync printed %q, %v", got, err)
	}
	out.Reset()
	if err := credRun([]string{"ls", "-socket", sock}, &out, credIn{}); err != nil || !strings.HasSuffix(out.String(), "\nh     u         f           web], api\n") {
		t.Errorf("cred ls printed %q, %v", out.String(), err)
	}
	out.Reset()
	if err := draftRun([]string{"ls", "-socket", sock}, nil, &out, &out); err != nil || !strings.HasSuffix(out.String(), " web]  f\n") {
		t.Errorf("draft ls printed %q, %v", out.String(), err)
	}
}

// evilVersion is a fake whose draft writes answer an evil version.
type evilVersion struct{ *fake.Backend }

func (evilVersion) DraftWrite(context.Context, string, string, string, string) (string, error) {
	return "v" + evil, nil
}

// TestDraftPutVersionPrintsNoEscapes: the version put prints is cleaned.
func TestDraftPutVersionPrintsNoEscapes(t *testing.T) {
	var out bytes.Buffer
	err := draftRun([]string{"put", "d", "f", "-socket", fakeSocket(t, evilVersion{fake.New(nil, nil)})}, strings.NewReader("x"), &out, &out)
	if err != nil || out.String() != "ve\n" {
		t.Errorf("put: %q, %v", out.String(), err)
	}
}

// TestLoggedErrorPrintsNoEscapes: serve's log line of its error is clean too.
func TestLoggedErrorPrintsNoEscapes(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // serve refuses a dir others can write
		t.Fatal(err)
	}
	_, errOut, code := runSeagull(t, "serve", "-config", "none"+evil, "-socket", filepath.Join(dir, "s.sock"))
	if code != 1 || !strings.HasSuffix(errOut, " open nonee: no such file or directory\n") || strings.Contains(errOut, "\x1b") {
		t.Errorf("serve: exit %d, stderr %q", code, errOut)
	}
}

// evilStack is a host whose docker has a stack of seagull's with an evil name.
type evilStack struct{ root string }

func (r evilStack) Run(_ context.Context, name string, _ ...string) (string, error) {
	if name == "docker" {
		return evil + "\t" + r.root + setup.StateDir + "/repos/x/web\n", nil
	}
	return evil + "\n", errors.New(evil)
}

// TestSetupAndUninstallPrintNoEscapes: the credentials setup -print lists are
// cleaned, a command with control characters is quoted instead of printed, and
// so is what a failed command said.
func TestSetupAndUninstallPrintNoEscapes(t *testing.T) {
	fb := fake.New(nil, nil)
	fb.Creds = []model.Credential{{Host: evil, Username: open}, {Host: "git.example.com", Username: evil}}
	id := func(string) (int, error) { return 0, nil }
	env := &setup.Env{Exe: os.Args[0], Hostname: "box", Runner: evilStack{}, UID: id, GID: id,
		Backend: func(string) client.Backend { return fb }}
	var out, errOut bytes.Buffer
	if code := setupMain([]string{"-print", "-root", t.TempDir()}, &out, &errOut, 1000, env); code != 0 {
		t.Errorf("setup -print: exit %d", code)
	}
	if !strings.HasSuffix(out.String(), "\n✓ git token: e (user web])\n✓ git token: git.example.com (user e)\n") || strings.Contains(out.String(), "\x1b") {
		t.Errorf("setup -print:\n%q", out.String())
	}

	quoted := `(holds control characters, do not paste) "env -C / docker compose -p \x1b]0;owned\a\x1b]52;c;eA==\a\x1b[8me\a down"`
	root := t.TempDir()
	env = &setup.Env{Root: root, Runner: evilStack{root}}
	out.Reset()
	if code := uninstallMain([]string{"-print", "-stacks"}, nil, &out, &errOut, 1000, env); code != 0 || !strings.Contains(out.String(), "    "+quoted+"\n") || strings.Contains(out.String(), "\x1b") {
		t.Errorf("uninstall -print: exit %d\n%q", code, out.String())
	}
	errOut.Reset()
	if code := uninstallMain([]string{"-print", "-purge"}, nil, &out, &errOut, 1000, env); code != 1 || !strings.Contains(errOut.String(), "run from: e; add") || strings.Contains(errOut.String(), "\x1b") {
		t.Errorf("uninstall -purge: exit %d, stderr %q", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := uninstallMain([]string{"-yes", "-stacks"}, nil, &out, &errOut, 0, env); code != 1 ||
		out.String() != "✗ "+quoted+"\n    e\n" || errOut.String() != quoted+": e\n" {
		t.Errorf("uninstall -yes: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

// okRunner runs every command with success and no output.
type okRunner struct{}

func (okRunner) Run(context.Context, string, ...string) (string, error) { return "", nil }

// TestSetupErrorsPrintNoEscapes: a step that fails under setup -yes prints its
// note clean, and so do the error of that run and the wizard's.
func TestSetupErrorsPrintNoEscapes(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, open)
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(root, "etc/seagull")); err != nil {
		t.Fatal(err)
	}
	id := func(string) (int, error) { return 0, nil }
	env := &setup.Env{Root: root, Exe: os.Args[0], Hostname: "box", Runner: okRunner{}, UID: id, GID: id}
	var out, errOut bytes.Buffer
	code := setupMain([]string{"-yes"}, &out, &errOut, 0, env)
	want := "directories: " + dir + "/web]/etc/seagull is a symlink: refusing (remove it or fix it by hand)\n"
	if code != 1 || !strings.HasSuffix(out.String(), "\n✗ "+want) || strings.TrimPrefix(errOut.String(), noTUINoteFor()) != want {
		t.Errorf("setup -yes: exit %d, stdout %q, stderr %q; want both to end in %q", code, out.String(), errOut.String(), want)
	}

	if !hasTUI {
		return // no wizard in this build
	}
	real := wizard
	t.Cleanup(func() { wizard = real })
	wizard = func(context.Context, *setup.Env) error { return errors.New(open + ": broken") }
	errOut.Reset()
	if code := setupMain(nil, &out, &errOut, 0, env); code != 1 || errOut.String() != "web]: broken\n" {
		t.Errorf("setup: exit %d, stderr %q", code, errOut.String())
	}
}
