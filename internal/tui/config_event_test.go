package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// configEventModel is the golden fixture with the two events a config edit
// records: a reload that applied and one that failed (app-less).
func configEventModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	b.AddEvent(model.Event{Time: goldenNow.Add(-2 * time.Minute), Action: "reload", Result: "ok",
		Summary: "config reloaded: 1 app(s) added, 0 removed, 0 changed; 0 host(s) changed"})
	b.AddEvent(model.Event{Time: goldenNow.Add(-time.Minute), Action: "reload", Result: string(model.SyncError),
		Summary: "config reload failed: yaml: line 3: did not find expected node content"})
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// TestGoldenConfigEvents: app-less config events in the events tail show the
// app column as "config", at both wide sizes and the narrow events screen.
func TestGoldenConfigEvents(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(size.name, func(t *testing.T) {
			m := pressKeys(t, configEventModel(t, size.w, size.h), "tab", "tab")
			goldenCompare(t, size.name+"-config-events", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
	size := narrowSizes[1]
	t.Run("narrow-"+size.name, func(t *testing.T) {
		m := pressKeys(t, configEventModel(t, size.w, size.h), "e")
		goldenCompare(t, "narrow-"+size.name+"-config-events", size.w, stripANSI(m.View().Content)+"\n")
	})
}

// TestGoldenConfigEventModal: enter on the failed config reload opens its
// modal titled "config".
func TestGoldenConfigEventModal(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(size.name, func(t *testing.T) {
			m := pressKeys(t, configEventModel(t, size.w, size.h), "tab", "tab", "enter")
			if m.eventModal == nil {
				t.Fatal("enter on the focused config event did not open the modal")
			}
			frame := frameText(m)
			if !strings.Contains(frame, "╭─ config · reload failed ─") {
				t.Fatalf("modal is not titled config:\n%s", frame)
			}
			goldenCompare(t, size.name+"-config-event-modal", size.w, frame+"\n")
		})
	}
}

// A HOSTS row's last event is the last one of an app on that host; an app-less
// config event is on no host, so it never shows there.
func TestConfigEventNotOnHostRow(t *testing.T) {
	m := configEventModel(t, 120, 32)
	for id, cells := range ovCells(t, m, 200) {
		if got := cells["last event"]; strings.Contains(got, "reload") {
			t.Fatalf("a config event shows on the row %s: %q", id, got)
		}
	}
}
