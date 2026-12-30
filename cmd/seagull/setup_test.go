package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/user"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/setup"
)

// failRunner answers every command with a failure and records it.
type failRunner struct{ calls []string }

func (f *failRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	return "", errors.New("exit status 1")
}

func TestSetupPrintWithoutRoot(t *testing.T) {
	root := t.TempDir()
	fr := &failRunner{}
	env := &setup.Env{Exe: os.Args[0], Hostname: "box", Runner: fr,
		UID: func(string) (int, error) { return 0, nil }, GID: func(string) (int, error) { return 0, nil }}
	var out, errOut bytes.Buffer
	code := setupMain([]string{"-print", "-root", root}, &out, &errOut, 1000, env)
	if code != 0 || strings.TrimPrefix(errOut.String(), noTUINoteFor()) != "" {
		t.Fatalf("exit %d stderr %q", code, errOut.String())
	}
	if !strings.HasPrefix(out.String(), "· binary in /usr/local/bin\n    install -m 0755 "+os.Args[0]+" "+root+"/usr/local/bin/seagull\n") {
		t.Errorf("print:\n%s", out.String())
	}
	for _, c := range fr.calls {
		if !strings.HasPrefix(c, "getent ") && !strings.HasPrefix(c, "id ") && c != "systemctl is-active seagull" {
			t.Errorf("-print ran %q", c)
		}
	}
}

func TestSetupRootOnlyForPrint(t *testing.T) {
	for _, args := range [][]string{{"-root", "/tmp/x"}, {"-yes", "-root", "/tmp/x"}} {
		fr := &failRunner{}
		var out, errOut bytes.Buffer
		if code := setupMain(args, &out, &errOut, 0, &setup.Env{Runner: fr}); code != 2 || errOut.String() != "-root is only for -print\n" || len(fr.calls) != 0 {
			t.Errorf("%q: exit %d stderr %q calls %q", args, code, errOut.String(), fr.calls)
		}
	}
}

// -yes runs the pending steps and stops at the first failure (exit 1).
func TestSetupYesStopsAtFailure(t *testing.T) {
	root := t.TempDir()
	fr := &failRunner{}
	env := &setup.Env{Root: root, Exe: os.Args[0], Hostname: "box", Runner: fr,
		UID: func(string) (int, error) { return 0, nil }, GID: func(string) (int, error) { return 0, nil }}
	var out, errOut bytes.Buffer
	code := setupMain([]string{"-yes"}, &out, &errOut, 0, env)
	want := "install -m 0755 " + os.Args[0] + " " + root + "/usr/local/bin/seagull"
	if code != 1 || out.String() != "✗ binary in /usr/local/bin\n" || len(fr.calls) != 1 || fr.calls[0] != want {
		t.Errorf("exit %d stdout %q stderr %q calls %q", code, out.String(), errOut.String(), fr.calls)
	}
}

// A print by a plain user without sudo checks that user's groups.
func TestSetupPrintOperatorIsCurrentUser(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	env := &setup.Env{Exe: os.Args[0], Hostname: "box", Runner: &failRunner{},
		UID: func(string) (int, error) { return 0, nil }, GID: func(string) (int, error) { return 0, nil }}
	var out, errOut bytes.Buffer
	if code := setupMain([]string{"-print", "-root", t.TempDir()}, &out, &errOut, 1000, env); code != 0 {
		t.Fatalf("exit %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "· operator in group seagull: "+me.Username+" must log in again\n    usermod -aG seagull "+me.Username+"\n") {
		t.Errorf("print:\n%s", out.String())
	}
}

// noTUINoteFor is the note setup prints first in the build without the TUI.
func noTUINoteFor() string {
	if hasTUI {
		return ""
	}
	return "note: this build has no TUI and takes the place of /usr/local/bin/seagull; attach from a machine with the full build\n"
}
