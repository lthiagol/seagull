//go:build notui

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lthiagol/seagull/internal/setup"
)

// These run the daemon-only build (-tags notui): what the TUI commands and the
// wizard say there, and that the rest still works.

const (
	noTUISetup = "this seagull was built without the TUI: run this same file again with sudo and `setup -yes`, or with `setup -print` to see the steps\n"
	noTUINote  = "note: this build has no TUI and takes the place of /usr/local/bin/seagull; attach from a machine with the full build\n"
)

func TestNoTUIStubsRefuse(t *testing.T) {
	for name, err := range map[string]error{
		"run":           run("", "", false),
		"runAttachList": runAttachList(nil, "", "", false),
		"runWizard":     runWizard(context.Background(), &setup.Env{}),
	} {
		if err != errNoTUI {
			t.Errorf("%s: %v, want errNoTUI", name, err)
		}
	}
}

// Without -print or -yes, setup needs the wizard: refused as root and as a
// plain user alike, before any step runs.
func TestNoTUISetupNeedsPrintOrYes(t *testing.T) {
	for _, euid := range []int{1000, 0} {
		fr := &failRunner{}
		var out, errOut bytes.Buffer
		code := setupMain(nil, &out, &errOut, euid, &setup.Env{Runner: fr})
		if code != 2 || errOut.String() != noTUISetup || out.Len() != 0 || len(fr.calls) != 0 {
			t.Errorf("euid %d: exit %d stdout %q stderr %q calls %q", euid, code, out.String(), errOut.String(), fr.calls)
		}
	}
	// -yes without root gives the same hint, not a bare `sudo seagull setup`.
	var errOut bytes.Buffer
	if code := setupMain([]string{"-yes"}, &bytes.Buffer{}, &errOut, 1000, &setup.Env{Runner: &failRunner{}}); code != 2 || errOut.String() != noTUISetup {
		t.Errorf("-yes as a user: exit %d stderr %q", code, errOut.String())
	}
}

func TestNoTUISetupPrintStillWorks(t *testing.T) {
	env := &setup.Env{Exe: os.Args[0], Hostname: "box", Runner: &failRunner{},
		UID: func(string) (int, error) { return 0, nil }, GID: func(string) (int, error) { return 0, nil }}
	var out, errOut bytes.Buffer
	if code := setupMain([]string{"-print", "-root", t.TempDir()}, &out, &errOut, 1000, env); code != 0 || errOut.String() != noTUINote {
		t.Fatalf("print: exit %d stderr %q", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "· binary in /usr/local/bin\n") {
		t.Errorf("print:\n%s", out.String())
	}
}

func TestNoTUIVersionLine(t *testing.T) {
	want := "seagull " + version + " (no TUI)"
	var out bytes.Buffer
	if err := versionMain(nil, &out); err != nil || out.String() != want+"\n" {
		t.Errorf("versionMain: %q, %v", out.String(), err)
	}
	for _, args := range [][]string{{"version"}, {"-version"}} {
		stdout, stderr, code := runNoTUI(t, t.TempDir(), args...)
		if code != 0 || stdout != want+"\n" || stderr != "" {
			t.Errorf("seagull %s: exit %d, stdout %q, stderr %q", args[0], code, stdout, stderr)
		}
	}
}

// A bare run and --attach refuse before the config is read (here an unreadable
// one: a directory) and before any state dir is created.
func TestNoTUIRefusesBeforeConfigAndState(t *testing.T) {
	for _, args := range [][]string{{}, {"-attach", "/run/seagull.sock"}, {"-attach"}} {
		home := t.TempDir()
		stdout, stderr, code := runNoTUI(t, home, append([]string{"-config", home}, args...)...)
		if code != 1 || stdout != "" || stderr != errNoTUI.Error()+"\n" {
			t.Errorf("seagull %q: exit %d, stdout %q, stderr %q; want exit 1 and the message only", args, code, stdout, stderr)
		}
		if _, err := os.Stat(filepath.Join(home, "state")); !os.IsNotExist(err) {
			t.Errorf("seagull %q created the state dir (%v)", args, err)
		}
	}
}

// A usage error is still exit 2, not the TUI refusal.
func TestNoTUIUsageErrorStaysExitTwo(t *testing.T) {
	stdout, stderr, code := runNoTUI(t, t.TempDir(), "-bogus")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "flag provided but not defined: -bogus") {
		t.Errorf("seagull -bogus: exit %d, stdout %q, stderr %q; want exit 2 and the flag error", code, stdout, stderr)
	}
	if _, stderr, code := runNoTUI(t, t.TempDir(), "foo"); code != 2 || !strings.HasPrefix(stderr, "this build has no TUI: ") || !strings.Contains(stderr, "usage:\n") {
		t.Errorf("seagull foo: exit %d, stderr %q; want exit 2 and the usage", code, stderr)
	}
}

// ssh attach runs dial-stdio on the server, which has this build.
func TestNoTUIKeepsDialStdio(t *testing.T) {
	home := t.TempDir()
	_, stderr, code := runNoTUI(t, home, "dial-stdio", filepath.Join(home, "none.sock"))
	if code != 1 || !strings.Contains(stderr, "none.sock") {
		t.Errorf("dial-stdio on a missing socket: exit %d, stderr %q; want exit 1 and the socket named", code, stderr)
	}
}

var (
	notuiOnce sync.Once
	notuiPath string
	notuiErr  error
)

// notuiBinary builds the daemon-only binary once per test run (TestMain
// removes its dir, see skill_test.go).
func notuiBinary(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain to build the binary")
	}
	notuiOnce.Do(func() {
		notuiDir, notuiErr = os.MkdirTemp("", "seagull-notui-bin")
		if notuiErr != nil {
			return
		}
		notuiPath = filepath.Join(notuiDir, "seagull")
		if out, err := exec.Command("go", "build", "-tags", "notui", "-o", notuiPath, ".").CombinedOutput(); err != nil {
			notuiErr = fmt.Errorf("go build -tags notui: %v\n%s", err, out)
		}
	})
	if notuiErr != nil {
		t.Fatal(notuiErr)
	}
	return notuiPath
}

// runNoTUI runs the daemon-only binary with home as HOME and under it the
// config and state dir, as runSeagull does for the normal one. It returns the
// output and the exit code.
func runNoTUI(t *testing.T, home string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(notuiBinary(t), args...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"SEAGULL_CONFIG=" + filepath.Join(home, "config.yaml"),
		"SEAGULL_STATE_DIR=" + filepath.Join(home, "state"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errOut.String(), code
}
