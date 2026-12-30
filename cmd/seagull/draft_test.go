package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// draftSocket serves a controller with one mem host and a drafts dir on a
// socket of the test's own, and returns the socket path.
func draftSocket(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	ctrl, err := app.New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "dcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, sock, server.Handler(local.New(ctrl))) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return sock
}

// draftCmd runs one `seagull draft` command against sock.
func draftCmd(t *testing.T, sock, stdin string, args ...string) (string, string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	err := draftRun(append(args, "-socket", sock), strings.NewReader(stdin), &out, &errb)
	return out.String(), errb.String(), err
}

func TestDraftCLIRoundTrip(t *testing.T) {
	sock := draftSocket(t)
	out, _, err := draftCmd(t, sock, "", "new", "web", "-host", "mock", "-starter", "minimal")
	if err != nil || !strings.Contains(out, "created draft web") || !strings.Contains(out, "not sealed") {
		t.Fatalf("new: %q, %v", out, err)
	}
	out, _, err = draftCmd(t, sock, "", "ls")
	if err != nil || !strings.Contains(out, "web") || !strings.Contains(out, "mock") {
		t.Errorf("ls: %q, %v", out, err)
	}
	out, _, err = draftCmd(t, sock, "", "files", "web")
	if err != nil || !strings.Contains(out, "compose.yaml") {
		t.Errorf("files: %q, %v", out, err)
	}
	out, errOut, err := draftCmd(t, sock, "", "cat", "web", "compose.yaml")
	if err != nil || !strings.Contains(out, "services: {}") || !strings.HasPrefix(errOut, "version: ") {
		t.Fatalf("cat: out %q err %q %v", out, errOut, err)
	}
	version := strings.TrimSpace(strings.TrimPrefix(errOut, "version: "))

	// The version flag may come after the positionals.
	ver, _, err := draftCmd(t, sock, "services: {}\nname: web\n", "put", "web", "compose.yaml", "-version", version)
	if err != nil || strings.TrimSpace(ver) == "" || strings.TrimSpace(ver) == version {
		t.Fatalf("put: %q, %v", ver, err)
	}
	if _, _, err := draftCmd(t, sock, "x", "put", "web", "compose.yaml", "-version", version); err == nil {
		t.Error("put with the old version: want a conflict")
	}
	if _, _, err := draftCmd(t, sock, "x", "put", "web", "compose.yaml"); err == nil {
		t.Error("put without a version over an existing file: want a conflict")
	}
	if _, _, err := draftCmd(t, sock, "", "rm-file", "web", "compose.yaml"); err != nil {
		t.Errorf("rm-file: %v", err)
	}
	if _, _, err := draftCmd(t, sock, "", "cat", "web", "compose.yaml"); err == nil {
		t.Error("cat after rm-file: want an error")
	}
}

func TestDraftCLIHasNoSealRollbackDiscardOrSync(t *testing.T) {
	for _, cmd := range []string{"seal", "seal-preview", "rollback", "discard", "sync", "refresh"} {
		if err := draftRun([]string{cmd, "web"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("draft %s: want an unknown-command error", cmd)
		}
	}
	for _, line := range strings.Split(draftUsage, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && (fields[0] == "seal" || fields[0] == "rollback" || fields[0] == "discard" || fields[0] == "sync") {
			t.Errorf("usage lists a TUI-only action: %q", line)
		}
	}
}

func TestDraftCLINewNeedsHost(t *testing.T) {
	sock := draftSocket(t)
	if _, _, err := draftCmd(t, sock, "", "new", "web"); err == nil || !strings.Contains(err.Error(), "-host") {
		t.Errorf("new without -host: %v", err)
	}
	if _, _, err := draftCmd(t, sock, "", "new", "Bad_Name", "-host", "mock"); err == nil {
		t.Error("new with a bad name: want an error")
	}
}

func TestDraftCLINewFromApp(t *testing.T) {
	sock := draftSocket(t)
	if _, _, err := draftCmd(t, sock, "", "new", "web", "-from", "shop", "-starter", "minimal"); exitOf(err) != 2 || !strings.Contains(err.Error(), "-starter") {
		t.Errorf("new -from with -starter: %v", err)
	}
	if _, _, err := draftCmd(t, sock, "", "new", "web", "-from", "nope"); err == nil || !strings.Contains(err.Error(), "no such app") {
		t.Errorf("new -from an unknown app: %v", err)
	}
	// -host is not needed with -from (the app's host is the default).
	if _, _, err := draftCmd(t, sock, "", "new", "web", "-from", "nope", "-host", "mock"); err == nil || strings.Contains(err.Error(), "-host is required") {
		t.Errorf("new -from with -host: %v", err)
	}
}

// TestDraftCLICreatedSaysWhenClashesDidNotRun: a create whose clash check did
// not run says so, and does not list "no clashes".
func TestDraftCLICreatedSaysWhenClashesDidNotRun(t *testing.T) {
	var out bytes.Buffer
	printCreated(&out, model.DraftInfo{Name: "web-b", Folder: "/d/web-b",
		ClashNote: "clash check not run: read secretEnv: open /e/app.env: no such file"})
	got := out.String()
	if !strings.Contains(got, "clash check not run: read secretEnv") {
		t.Errorf("output %q does not say the check did not run", got)
	}
	if strings.Contains(got, "nothing clashes") || strings.Contains(got, "clash (") {
		t.Errorf("output %q lists clashes it did not check", got)
	}
}

func TestDraftCLIUnreachableSocket(t *testing.T) {
	_, _, err := draftCmd(t, filepath.Join(t.TempDir(), "none.sock"), "", "ls")
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("ls without a server: %v", err)
	}
}

// TestDraftCLIArgErrorsUsage: a wrong count or a missing -host is a usage
// error (exit 2), with the command's usage line after the message.
func TestDraftCLIArgErrorsUsage(t *testing.T) {
	var out, errb bytes.Buffer
	err := draftRun([]string{"cat", "web"}, strings.NewReader(""), &out, &errb)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "draft cat: want NAME PATH (got 1 arguments)") ||
		!strings.Contains(err.Error(), "usage: seagull draft cat NAME PATH") {
		t.Errorf("cat with one argument: %v (exit %d)", err, exitOf(err))
	}
	err = draftRun([]string{"ls", "x"}, strings.NewReader(""), &out, &errb)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "draft ls: want no arguments") {
		t.Errorf("ls with an argument: %v (exit %d)", err, exitOf(err))
	}
	err = draftRun([]string{"new", "web"}, strings.NewReader(""), &out, &errb)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "-host is required") ||
		!strings.Contains(err.Error(), "usage: seagull draft new NAME -host H") {
		t.Errorf("new without -host: %v (exit %d)", err, exitOf(err))
	}
}
