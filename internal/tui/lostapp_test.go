package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// TestSelectionWaitsForAVanishedApp: an app that leaves the snapshot, as while
// its daemon restarts, takes the selection with it: no key may act on the app
// that got its row. The selection comes back with the app, but not once the
// user moved on.
func TestSelectionWaitsForAVanishedApp(t *testing.T) {
	for _, app := range []string{"blog", "shop", "gitea", "lakeside/blog"} { // first, middle, only one of its host, several daemons
		m := goldenModel(t, 120, 32)
		if strings.Contains(app, "/") {
			m = multiModel(t, 120, 32, false)
		}
		m.selectApp(app)
		b := testBackend(m)
		all := slices.Clone(b.Apps)
		b.Apps = slices.DeleteFunc(slices.Clone(all), func(a model.AppStatus) bool { return a.App == app })
		m = mustUpdate(t, m, tickMsg(time.Now()))
		if got := m.selectedApp(); got != "" {
			t.Fatalf("%s vanished: %q is selected, want no app", app, got)
		}
		m = pressKeys(t, m, "s", "r", "P")
		if b.Syncs != 0 || b.Refreshes != 0 || len(b.Paused) != 0 {
			t.Errorf("%s vanished: a key acted on another app (%d syncs, %d refreshes, paused %v)", app, b.Syncs, b.Refreshes, b.Paused)
		}
		_ = m.View()

		back := m
		b.Apps = all
		if back = mustUpdate(t, back, tickMsg(time.Now())); back.selectedApp() != app {
			t.Errorf("%s came back: %q is selected", app, back.selectedApp())
		}
	}

	m := goldenModel(t, 120, 32)
	m.selectApp("shop")
	b := testBackend(m)
	all := slices.Clone(b.Apps)
	b.Apps = slices.DeleteFunc(slices.Clone(all), func(a model.AppStatus) bool { return a.App == "shop" })
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m = pressKeys(t, m, "j")
	moved := m.selectedApp()
	if moved == "" {
		t.Fatal("j after the app vanished selects nothing")
	}
	b.Apps = all
	if m = mustUpdate(t, m, tickMsg(time.Now())); m.selectedApp() != moved {
		t.Errorf("shop came back and took the selection from %s: %q", moved, m.selectedApp())
	}
}

// TestEventResultLabels: events that are no sync end in ok or error, which are
// not an unknown sync state.
func TestEventResultLabels(t *testing.T) {
	m := goldenModel(t, 120, 32)
	for result, want := range map[string]string{"ok": "reloaded", "error": "reload failed", string(model.SyncError): "reload failed",
		string(model.SyncSynced): "synced", string(model.SyncOutOfSync): "out of sync", "": "unknown"} {
		m.eventModal = &eventModalState{ev: model.Event{Time: goldenNow, Action: "reload", Result: result, Summary: "x"}}
		if d, _ := m.dialog(); d.title != "config · "+want {
			t.Errorf("result %q is titled %q, want %q", result, d.title, want)
		}
		if got := m.eventModalFailed(); got != (want == "reload failed") {
			t.Errorf("result %q: failed = %v", result, got)
		}
	}
}
