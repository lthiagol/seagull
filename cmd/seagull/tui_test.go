//go:build !notui

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/setup"
)

func TestAttachOptionsWithoutConfig(t *testing.T) {
	isolateConfig(t)
	opts, err := attachOptions("", true)
	if err != nil {
		t.Fatalf("attach with no config: %v", err)
	}
	if !opts.Serious || opts.Theme != "" || opts.Icons != "" {
		t.Errorf("opts = %+v, want the defaults with serious set", opts)
	}
}

func TestAttachOptionsFromDefaultLookup(t *testing.T) {
	home := isolateConfig(t)
	dir := filepath.Join(home, ".config", "seagull")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// LoadUI reads only the UI keys: an invalid apps block does not matter to attach.
	body := "theme: dracula\nicons: unicode\ntui:\n  serious: true\napps:\n  - name: x\n    interval: nope\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := attachOptions("", false)
	if err != nil {
		t.Fatalf("attachOptions: %v", err)
	}
	if opts.Theme != "dracula" || opts.Icons != "unicode" || !opts.Serious {
		t.Errorf("opts = %+v, want the file's theme, icons and serious", opts)
	}
}

func TestAttachOptionsMissingEnvFails(t *testing.T) {
	isolateConfig(t)
	t.Setenv(config.EnvConfig, filepath.Join(t.TempDir(), "missing.yaml"))
	_, err := attachOptions("", false)
	if err == nil || errors.Is(err, config.ErrNoConfig) {
		t.Fatalf("err = %v, want a hard error for a missing %s", err, config.EnvConfig)
	}
}

func TestAttachOptionsUnreadableSystemConfig(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	home := isolateConfig(t)
	dir := filepath.Join(home, "etc", "seagull")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("theme: dracula\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	opts, err := attachOptions("", false)
	if err != nil {
		t.Fatalf("attach with an unreadable system config: %v", err)
	}
	if opts.Theme != "" {
		t.Errorf("opts = %+v, want UI defaults", opts)
	}
	if _, err := resolveConfig(""); err == nil || !errors.Is(err, config.ErrUnreadableDefault) {
		t.Errorf("resolveConfig err = %v, want ErrUnreadableDefault for non-attach commands", err)
	}
}

func TestRunAttachListRefusesABadTarget(t *testing.T) {
	if err := runAttachList([]config.Attach{{Name: "a", Target: "ssh://"}, {Name: "b", Target: "/run/b.sock"}}, "", "", false); err == nil {
		t.Error("an ssh target with no host: want an error, got none")
	}
}

// A start with no daemon answering is refused; one answering is enough.
func TestAnyConnectedNeedsOneAnswer(t *testing.T) {
	down := []client.DaemonStatus{{Name: "a", State: client.DaemonUnreachable}, {Name: "b", State: client.DaemonReconnecting}}
	if anyConnected(down) {
		t.Error("no daemon answered: want false")
	}
	if !anyConnected(append(down, client.DaemonStatus{Name: "c", State: client.DaemonConnected})) {
		t.Error("one daemon answered: want true")
	}
}

func TestSetupNeedsRoot(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := setupMain(nil, &out, &errOut, 1000, &setup.Env{Runner: &failRunner{}}); code != 2 || errOut.String() != "run it with sudo: sudo seagull setup\n" || out.Len() != 0 {
		t.Errorf("non-root: exit %d stdout %q stderr %q", code, out.String(), errOut.String())
	}
}

// TestOwnReloadIsByRequest: the reload after an app edit in the TUI was asked for.
func TestOwnReloadIsByRequest(t *testing.T) {
	path, ctrl := reloadFixture(t, oneHost)
	ownReload(&ctrl, path, false)()
	wantReloadBy(t, ctrl, model.ByRequest)
}

// quitModel is a TUI that ends at once and leaves the edits kept.
type quitModel struct{ kept []string }

func (quitModel) Init() tea.Cmd                         { return tea.Quit }
func (m quitModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return m, nil }
func (quitModel) View() tea.View                        { return tea.NewView("") }
func (m quitModel) KeptEdits() []string                 { return m.kept }

// TestPlayNamesTheKeptEdits: when the TUI has ended, the files it left are named, a line
// each, and nothing is written when there are none.
func TestPlayNamesTheKeptEdits(t *testing.T) {
	for want, kept := range map[string][]string{
		"": nil,
		"seagull: an edit of a draft may not be saved, it is still in /tmp/a\n" +
			"seagull: an edit of a draft may not be saved, it is still in /tmp/b\n": {"/tmp/a", "/tmp/b"},
	} {
		var out bytes.Buffer
		err := play(quitModel{kept}, &out, tea.WithInput(nil), tea.WithOutput(io.Discard))
		if err != nil || out.String() != want {
			t.Errorf("kept %q: wrote %q, %v; want %q", kept, out.String(), err, want)
		}
	}
}
