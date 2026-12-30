package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// mustClick clicks the center of the hit with the given id in a freshly
// drawn frame (spec §6: clicks by hit id, not coordinates).
func mustClickHit(t *testing.T, m Model, id string) Model {
	t.Helper()
	f := m.draw()
	for _, h := range f.hits {
		if h.id == id {
			return mustUpdate(t, m, tea.MouseClickMsg(tea.Mouse{
				Button: tea.MouseLeft, X: h.x + h.w/2, Y: h.y + h.h/2,
			}))
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return m
}

// mustClickAt clicks at raw coordinates.
func mustClickAt(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	return mustUpdate(t, m, tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: x, Y: y}))
}

// TestMouseClickSelectsApp: clicking an app row selects it; clicking the
// selected app again opens its detail tab.
func TestMouseClickSelectsApp(t *testing.T) {
	m := newTestModel(t)

	m = mustClickHit(t, m, "app:blog")
	if got := m.selectedApp(); got != "blog" {
		t.Fatalf("click blog: selection = %q, want blog", got)
	}

	m = mustClickHit(t, m, "app:shop")
	if got := m.selectedApp(); got != "shop" {
		t.Fatalf("click shop: selection = %q, want shop", got)
	}

	// Click the selected app again: opens the detail tab.
	m = mustClickHit(t, m, "app:shop")
	if m.tab != tabDetail || m.focus != focusMain {
		t.Errorf("second click: tab=%v focus=%v, want detail/main", m.tab, m.focus)
	}
}

// TestMouseWheelScrollsEvents: the wheel over the events tail pauses and
// scrolls it; scrolling to the newest event resumes the tail.
func TestMouseWheelScrollsEvents(t *testing.T) {
	m := newTestModel(t)
	for i := 0; i < 5; i++ {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: time.Now().Add(time.Duration(i) * time.Second), Summary: "e"})
	}
	m = mustUpdate(t, m, tickMsg(time.Now()))

	if !m.mouseOn {
		t.Fatal("mouse should be on by default")
	}
	// The events panel sits below the middle band; wheel over it.
	y := m.middleHeight() + 3
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: 60, Y: y}))
	if !m.evPaused {
		t.Fatal("wheel up should pause the events tail")
	}
	if m.evCursor == len(m.events)-1 {
		t.Fatal("wheel up did not move off the newest event")
	}
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 60, Y: y}))
	if m.evPaused {
		t.Error("wheel down to the newest event should resume the tail")
	}
}

// TestWheelOverModalKeepsSidebar: an open modal takes the wheel. Confirm and
// actions ignore it, so the sidebar selection underneath does not move; the
// keymap scrolls its own rows.
func TestWheelOverModalKeepsSidebar(t *testing.T) {
	wheel := func(m Model) Model {
		return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 50, Y: 15}))
	}

	m := pressKeys(t, withLive(t, goldenModel(t, 100, 30), "blog", "running"), "down", "enter", "a", "s")
	if m.confirm == nil {
		t.Fatal("confirm did not open")
	}
	cursor, app := m.cursor, m.selectedApp()
	m = wheel(m)
	if m.cursor != cursor || m.selectedApp() != app || m.confirm == nil {
		t.Errorf("confirm: wheel moved the sidebar (cursor %d→%d, app %q→%q) or closed the box",
			cursor, m.cursor, app, m.selectedApp())
	}

	m = pressKeys(t, withLive(t, goldenModel(t, 100, 30), "blog", "running"), "down", "enter", "a")
	if !m.actionsOpen {
		t.Fatal("actions did not open")
	}
	cursor, app = m.cursor, m.selectedApp()
	m = wheel(m)
	if m.cursor != cursor || m.selectedApp() != app || !m.actionsOpen {
		t.Errorf("actions: wheel moved the sidebar (cursor %d→%d, app %q→%q) or closed the box",
			cursor, m.cursor, app, m.selectedApp())
	}

	m = pressKeys(t, goldenModel(t, 80, 24), "?")
	cursor = m.cursor
	m = wheel(m)
	if m.cursor != cursor || m.dlg.off == 0 {
		t.Errorf("keymap: cursor %d→%d, scroll %d; want the cursor fixed and the keys scrolled",
			cursor, m.cursor, m.dlg.off)
	}
}

// TestConfirmOverlayForStop: the actions overlay routes stop through the
// y/n confirm; y dispatches and auto-pauses reconciliation.
func TestConfirmOverlayForStop(t *testing.T) {
	m := withLive(t, newTestModel(t), "blog", "running")
	m = mustUpdate(t, m, tickMsg(time.Now()))
	// Select blog and open the actions overlay.
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // blog row
	m = key(t, m, runeKey('a'))
	if !m.actionsOpen {
		t.Fatal("actions overlay did not open")
	}

	// s in the overlay means stop → confirm opens instead of dispatching.
	m = key(t, m, runeKey('s'))
	if m.confirm == nil || m.confirm.action != "stop" {
		t.Fatalf("stop: confirm = %+v, want a stop confirm", m.confirm)
	}
	if m.actionsOpen {
		t.Error("actions overlay should close when the confirm opens")
	}

	// n cancels: nothing paused, nothing dispatched.
	m = key(t, m, runeKey('n'))
	if m.confirm != nil {
		t.Fatal("n did not close the confirm")
	}
	if st, ok := m.statusOf("blog"); ok && st.Paused {
		t.Error("cancelled stop paused the app anyway")
	}
}

// TestModalButtonsRunTheKeys: a click on a row of the actions selects it, and one on
// the selected row does what its key does; the confirm's keys do what y and n do.
func TestModalButtonsRunTheKeys(t *testing.T) {
	state := "running" // of the first container; all but unpause need one that runs
	openActions := func() Model {
		m := withLive(t, newTestModel(t), "blog", state, "exited")
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // blog row
		return key(t, m, runeKey('a'))
	}
	click := func(id string) Model {
		m := openActions()
		if id != "action:"+m.actionsCur {
			if m = mustClickHit(t, m, id); !m.actionsOpen || "action:"+m.actionsCur != id || len(m.ops) != 0 {
				t.Fatalf("the first click on %s: open %v on %q, operations %+v", id, m.actionsOpen, m.actionsCur, m.ops)
			}
		}
		return mustClickHit(t, m, id)
	}
	for _, c := range []struct{ id, key string }{
		{"action:start", "t"}, {"action:pause", "p"}, {"action:unpause", "u"}, {"action:restart", "r"},
	} {
		if state = "running"; c.key == "u" {
			state = "paused"
		}
		byKey := key(t, openActions(), runeKey([]rune(c.key)[0]))
		byClick := click(c.id)
		state = "running"
		if want := []string{"blog:" + strings.TrimPrefix(c.id, "action:")}; !slices.Equal(testBackend(byClick).LifecycleCalls, want) {
			t.Errorf("%s: calls %v, want %v", c.id, testBackend(byClick).LifecycleCalls, want)
		}
		if byKey.actionsOpen != byClick.actionsOpen || byKey.isPaused("blog") != byClick.isPaused("blog") ||
			byKey.busy["blog"] != byClick.busy["blog"] || byKey.msg != byClick.msg {
			t.Errorf("%s: click state %v/%v/%v/%q differs from key %s state %v/%v/%v/%q",
				c.id, byClick.actionsOpen, byClick.isPaused("blog"), byClick.busy["blog"], byClick.msg,
				c.key, byKey.actionsOpen, byKey.isPaused("blog"), byKey.busy["blog"], byKey.msg)
		}
	}

	openStop := func() Model {
		return key(t, openActions(), runeKey('s'))
	}
	if m := click("action:stop"); m.confirm == nil || m.actionsOpen {
		t.Fatalf("stop click: confirm = %+v, actions open = %v; want a confirm only", m.confirm, m.actionsOpen)
	}

	m := mustClickHit(t, openStop(), "confirm:no")
	if m.confirm != nil || m.busy["blog"] {
		t.Error("No click: confirm stayed open or blog went busy")
	}

	byKey := key(t, openStop(), runeKey('y'))
	byClick := mustClickHit(t, openStop(), "confirm:yes")
	if byKey.confirm != byClick.confirm || byKey.busy["blog"] != byClick.busy["blog"] ||
		byKey.isPaused("blog") != byClick.isPaused("blog") {
		t.Errorf("Yes click state differs from y: confirm %v/%v busy %v/%v paused %v/%v",
			byClick.confirm, byKey.confirm, byClick.busy["blog"], byKey.busy["blog"],
			byClick.isPaused("blog"), byKey.isPaused("blog"))
	}
}

// TestClickTabs: a click on a tab opens the tab it names, from another one.
func TestClickTabs(t *testing.T) {
	for _, c := range []struct {
		id   string
		tab  mainTab
		from func(*Model) // what is on show before the click; Ops and Orphans have a tab only while open
	}{
		{"tab:detail", tabDetail, func(m *Model) { m.showTab(tabDiff) }}, {"tab:diff", tabDiff, nil}, {"tab:compose", tabCompose, nil},
		{"tab:activity", tabActivity, nil}, {"tab:logs", tabLogs, nil}, {"tab:host", tabHost, nil},
		{"tab:orphans", tabOrphans, func(m *Model) { m.openOrphans() }}, {"tab:ops", tabOps, func(m *Model) { m.openOps() }},
	} {
		m := pressKeys(t, goldenModel(t, 100, 30), "down", "enter")
		if c.from != nil {
			c.from(&m)
		}
		if m = mustClickHit(t, m, c.id); m.tab != c.tab {
			t.Errorf("a click on %s opens tab %q", c.id, tabName(m.tab))
		}
	}
}
