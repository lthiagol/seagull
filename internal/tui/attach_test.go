package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// serveFake serves b on a unix socket in a temp dir; stop shuts it down.
func serveFake(t *testing.T, b server.Backend) (path string, stop func()) {
	t.Helper()
	d, err := os.MkdirTemp("", "orc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	path = filepath.Join(d, "seagull.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, path, server.Handler(b)) }()
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			break
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var stopped bool
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	return path, stop
}

// TestAttachSmoke: the TUI over the remote client against an in-process
// server renders the same snapshot, runs a command through it, and shows
// the backend as disconnected (keeping the last snapshot) once the server
// is gone.
func TestAttachSmoke(t *testing.T) {
	fb := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, []model.AppStatus{
		{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy},
		{App: "shop", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy},
	})
	path, stop := serveFake(t, fb)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := New(remote.New(path), ctx, Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))

	if len(m.snap.Apps) != 2 || m.disconnected {
		t.Fatalf("attached snapshot: %d apps, disconnected %v", len(m.snap.Apps), m.disconnected)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "blog") || !strings.Contains(view, "shop") || strings.Contains(view, "disconnected") {
		t.Fatalf("attached view:\n%s", view)
	}

	// A command goes through the server to the fake.
	m.selectApp("blog")
	if err := m.backend.Sync(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if fb.Syncs != 1 {
		t.Fatalf("sync did not reach the server's backend: %d", fb.Syncs)
	}

	stop()
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if !m.disconnected || len(m.snap.Apps) != 2 {
		t.Fatalf("after server stop: disconnected %v, %d apps kept", m.disconnected, len(m.snap.Apps))
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(strings.SplitN(view, "\n", 2)[0], "disconnected") {
		t.Fatalf("top bar has no disconnected chip:\n%s", view)
	}
	// Narrow layout shows it too.
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 60, Height: 30})
	if view := ansi.Strip(m.View().Content); !strings.Contains(strings.SplitN(view, "\n", 2)[0], "disconnected") {
		t.Fatalf("narrow top bar has no disconnected chip:\n%s", view)
	}
}

// TestDisconnectedClearsOnRead: an unreachable read sets the chip, a
// command-style error does not, and the next good read clears it.
func TestDisconnectedClearsOnRead(t *testing.T) {
	m := newTestModel(t)
	m = mustUpdate(t, m, readErrMsg{err: errors.New("boom")})
	if m.disconnected {
		t.Fatal("a plain read error marked the backend disconnected")
	}
	m = mustUpdate(t, m, readErrMsg{err: fmt.Errorf("%w: dial", client.ErrUnreachable)})
	if !m.disconnected {
		t.Fatal("an unreachable read did not mark the backend disconnected")
	}
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.disconnected {
		t.Fatal("a good read left the backend disconnected")
	}
}

// TestHostGoneResetsToOverview: when the host screen on view leaves the
// snapshot, the TUI goes back to Overview.
func TestHostGoneResetsToOverview(t *testing.T) {
	m := newTestModel(t)
	b := testBackend(m)
	m.setScreen("demo")
	if m.screen != "demo" {
		t.Fatal("setup: screen not set")
	}
	b.Hosts = nil
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.screen != "" || !m.dash {
		t.Fatalf("screen %q after its host left, want Overview", m.screen)
	}
}

// TestWireStringsScrubbed: strings from the backend lose escape sequences
// and control characters before they are drawn: names, errors, events,
// orphans, command errors and log errors.
func TestWireStringsScrubbed(t *testing.T) {
	const evil = "x\x1b[31mred\x1b]0;title\x07\u202e\r\ny"
	m := newTestModel(t)
	b := testBackend(m)
	b.Hosts = []model.HostPill{{Name: "demo" + evil, Transport: "mem"}}
	b.Apps[0].Host = "demo" + evil
	b.Apps[0].Error = "err" + evil
	b.Apps[0].Diff = &model.Diff{App: "blog", Items: []model.DiffItem{{Service: "web" + evil, Reason: evil}}}
	b.AddEvent(model.Event{Time: time.Now(), App: "blog", Summary: evil})
	m = mustUpdate(t, m, tickMsg(time.Now()))

	clean := func(where, s string) {
		t.Helper()
		if strings.ContainsAny(s, "\x1b\x07\r\u202e") {
			t.Errorf("%s not scrubbed: %q", where, s)
		}
	}
	clean("host pill", m.snap.Hosts[0].Name)
	clean("app host", m.snap.Apps[0].Host)
	clean("app error", m.snap.Apps[0].Error)
	clean("diff item", m.snap.Apps[0].Diff.Items[0].Service+m.snap.Apps[0].Diff.Items[0].Reason)
	clean("event", m.events[0].Summary)
	if m.snap.Apps[0].Error != "errxred\ny" {
		t.Errorf("app error = %q, want %q", m.snap.Apps[0].Error, "errxred\ny")
	}
	// The backend's own copy is untouched (scrubbing copies).
	if b.Apps[0].Diff.Items[0].Reason != evil {
		t.Error("scrubbing mutated the backend's data")
	}

	m = mustUpdate(t, m, orphansMsg{items: []model.Orphan{{Name: evil}}})
	clean("orphan", m.orphans[0].Name)

	m = mustUpdate(t, m, errMsg{err: errors.New(evil)})
	clean("error flash", ansi.Strip(m.msg))

	id := m.startOp("sync", "blog")
	m.finishOp(id, "", errors.New(evil))
	clean("op text", m.opByID(id).text)

	lm := goldenModel(t, 120, 32)
	lm.backend = evilLogsBackend{Backend: lm.backend, text: evil}
	lm = pressKeys(t, lm, "down", "down", "enter", "enter")
	if lm.tab != tabContainer || lm.ctrLogsErr == "" {
		t.Fatalf("setup: tab %v, log error %q", lm.tab, lm.ctrLogsErr)
	}
	clean("log error", lm.ctrLogsErr)
	if got := wireText(evil); got != "xred\ny" {
		t.Errorf("wireText = %q, want %q", got, "xred\ny")
	}
}

// evilLogsBackend fails log reads with a hostile error text.
type evilLogsBackend struct {
	client.Backend
	text string
}

func (b evilLogsBackend) Logs(context.Context, string, string, int) ([]model.LogLine, error) {
	return nil, errors.New(b.text)
}
