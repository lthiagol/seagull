package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// newTestModel builds a TUI model over a fake backend with two apps
// (blog, shop) on one host (demo). The sidebar rows are:
// [host demo, blog, shop].
func newTestModel(t *testing.T) Model {
	t.Helper()
	hosts := []model.HostPill{{Name: "demo", Transport: "mem"}}
	apps := []model.AppStatus{
		{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy},
		{App: "shop", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy},
	}
	backend := fake.New(hosts, apps)
	m := New(backend, context.Background(), Options{Theme: "macchiato"})
	// Size the terminal first (coerceFocus needs a real width), then
	// populate the snapshot the way the tick loop does.
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	return onSidebar(mustUpdate(t, m, tickMsg(time.Now())))
}

// onSidebar is m with APPS focused, where the tests that press keys start. A
// session starts on the first problem instead (TestStartFocus).
func onSidebar(m Model) Model {
	m.focus = focusSidebar
	return m
}

// onMain is m with main focused.
func onMain(m Model) Model {
	m.focus = focusMain
	return m
}

func key(t *testing.T, m Model, k tea.KeyPressMsg) Model {
	t.Helper()
	return mustUpdate(t, m, k)
}

func runeKey(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func mustUpdate(t *testing.T, m Model, msg tea.Msg) Model {
	t.Helper()
	upd, cmd := m.Update(msg)
	m = upd.(Model)
	return drainCmd(t, m, cmd)
}

// drainCmd runs a returned command and feeds its message (unpacking
// tea.BatchMsg) back through Update, so tests see the full effect. The
// 500ms tick loop is driven explicitly by the tests; feeding it back here
// would recurse forever.
func drainCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	msg := cmd()
	switch m2 := msg.(type) {
	case tea.BatchMsg:
		for _, c := range m2 {
			m = drainCmd(t, m, c)
		}
		return m
	case tickMsg, spinMsg, toastExpiredMsg, dockTickMsg, hostInvTickMsg, ctrStatsTickMsg:
		// Re-arming timers: running them would loop forever. A changedMsg's
		// batch holds a watch that blocks until the next change, so tests
		// run its refresh member alone.
		return m
	default:
		return mustUpdate(t, m, msg)
	}
}

// lineWith is the first line of text that has s, "" when none does.
func lineWith(text, s string) string {
	for _, ln := range strings.Split(text, "\n") {
		if strings.Contains(ln, s) {
			return ln
		}
	}
	return ""
}

// actionMsg runs a command and returns the message of its own work. Update
// batches the spinner's timer with a command, so the timer is run and its
// message skipped.
func actionMsg(cmd tea.Cmd) tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out tea.Msg
		for _, c := range batch {
			if m := actionMsg(c); m != nil {
				out = m
			}
		}
		return out
	}
	if _, timer := msg.(spinMsg); timer {
		return nil
	}
	return msg
}

// mustClick clicks at x, y.
func mustClick(t *testing.T, m Model, x, y int) Model {
	t.Helper()
	return mustUpdate(t, m, tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: x, Y: y}))
}

// hitCenterX returns the center x of a hit id in the drawn frame.
func hitCenterX(t *testing.T, m Model, id string) int {
	t.Helper()
	f := m.draw()
	for _, h := range f.hits {
		if h.id == id {
			return h.x + h.w/2
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return 0
}

// hitCenterY returns the center y of a hit id in the drawn frame.
func hitCenterY(t *testing.T, m Model, id string) int {
	t.Helper()
	f := m.draw()
	for _, h := range f.hits {
		if h.id == id {
			return h.y + h.h/2
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return 0
}

// TestSidebarNavigation walks the sidebar rows: host header → blog → shop
// and back.
func TestSidebarNavigation(t *testing.T) {
	m := newTestModel(t)

	if got := m.selectedApp(); got != "blog" {
		t.Fatalf("initial selection = %q, want blog", got)
	}
	if r := m.rowAt(m.clampedCursor()); r.kind != rowHost {
		t.Fatalf("initial row = %v, want host row", r.kind)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // blog row
	if got := m.selectedApp(); got != "blog" {
		t.Fatalf("after down 1: %q, want blog", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // shop row
	if got := m.selectedApp(); got != "shop" {
		t.Fatalf("after down 2: %q, want shop", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.selectedApp(); got != "blog" {
		t.Fatalf("after up: %q, want blog", got)
	}
}

// TestDetailNavigationUpDown: up/down navigate the app selection while the
// detail view is open (regression: down did nothing there once).
func TestDetailNavigationUpDown(t *testing.T) {
	m := newTestModel(t)

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.tab != tabDetail || m.focus != focusMain {
		t.Fatalf("after enter: tab=%v focus=%v, want detail/main", m.tab, m.focus)
	}

	// With main focused on Detail, up/down select CONTAINERS rows, not apps.
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("detail up: selection = %q, want shop (containers move, not apps)", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("detail down: selection = %q, want shop (containers move, not apps)", got)
	}

	// The APPS list still moves with its own focus.
	m.focus = focusSidebar
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.selectedApp(); got != "blog" {
		t.Errorf("sidebar up: selection = %q, want blog", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("sidebar down: selection = %q, want shop", got)
	}
}

// TestFilterOwnsSelection: a filter hides apps from selection; clearing it
// brings them back.
func TestFilterOwnsSelection(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // cursor on shop
	m.filter.SetValue("blog")                         // filter hides shop

	if got := m.selectedApp(); got == "shop" {
		t.Errorf("filtered selection = %q, want anything but the hidden app", got)
	}
	for _, r := range m.sidebarRows() {
		if r.kind == rowApp && r.app == "shop" {
			t.Errorf("hidden app still listed in sidebar rows: %+v", r)
		}
	}
	if r := m.rowAt(m.clampedCursor()); r == nil {
		t.Error("cursor out of range after filter")
	}

	m.filter.Reset()
	for _, r := range m.sidebarRows() {
		if r.kind == rowApp && r.app == "shop" {
			return
		}
	}
	t.Error("shop missing after filter cleared")
}

// TestFocusCycleAndTabs: tab cycles the focus ring; 1-4 switch main tabs.
func TestFocusCycleAndTabs(t *testing.T) {
	m := newTestModel(t)

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusMain {
		t.Errorf("after tab: focus = %v, want main", m.focus)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusEvents {
		t.Errorf("after 2 tabs: focus = %v, want events", m.focus)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusSidebar {
		t.Errorf("after 3 tabs: focus = %v, want sidebar", m.focus)
	}

	m = key(t, m, tea.KeyPressMsg{Code: '2', Text: "2"})
	if m.tab != tabActivity {
		t.Errorf("after 2: tab = %v, want events", m.tab)
	}
	m = key(t, m, tea.KeyPressMsg{Code: '4', Text: "4"})
	if m.tab != tabHost {
		t.Errorf("after 4: tab = %v, want host", m.tab)
	}
}

// TestShiftTabGoesBack: shift+tab goes round the panels the other way.
func TestShiftTabGoesBack(t *testing.T) {
	m := newTestModel(t)
	for i, want := range []focus{focusEvents, focusMain, focusSidebar} {
		if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); m.focus != want {
			t.Errorf("shift+tab %d: focus = %v, want %v", i+1, m.focus, want)
		}
	}
}

// TestEventsPanelHeightToggle: -/+ cycle the events panel height.
func TestEventsPanelHeightToggle(t *testing.T) {
	m := newTestModel(t)
	if h := evHeights[m.evHeightIdx]; h != 6 {
		t.Fatalf("default events height = %d, want 6", h)
	}
	m = key(t, m, runeKey('-'))
	if h := evHeights[m.evHeightIdx]; h != 4 {
		t.Errorf("after -: height = %d, want 4", h)
	}
	m = key(t, m, runeKey('+'))
	m = key(t, m, runeKey('+'))
	if h := evHeights[m.evHeightIdx]; h != 12 {
		t.Errorf("after ++: height = %d, want 12", h)
	}
}

// TestResponsiveNarrow: below 80 cols the screen is one panel at a time, and
// tab cycles APPS, main, events in every height. Below 22 rows the events
// panel hides on a wide screen.
func TestResponsiveNarrow(t *testing.T) {
	m := newTestModel(t)

	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	if m.narrow() {
		t.Fatal("120 cols should not be narrow")
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusMain {
		t.Errorf("wide: after tab focus = %v, want main", m.focus)
	}

	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 60, Height: 18})
	if !m.narrow() {
		t.Error("60 cols should be narrow")
	}
	if h := m.eventsHeight(); h != 0 {
		t.Errorf("events height at 18 rows = %d, want 0", h)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusEvents {
		t.Errorf("narrow 18 rows: after tab focus = %v, want events", m.focus)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusSidebar {
		t.Errorf("narrow: after tab focus = %v, want sidebar", m.focus)
	}
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 60, Height: 26})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusMain {
		t.Errorf("narrow 26 rows: after tab focus = %v, want main", m.focus)
	}
}

// TestResponsiveShortCapsEvents: short terminals cap the events panel.
func TestResponsiveShortCapsEvents(t *testing.T) {
	m := newTestModel(t)
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 26})
	if h := m.eventsHeight(); h > 4 {
		t.Errorf("events height at 26 rows = %d, want <= 4", h)
	}
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	if h := m.eventsHeight(); h != 6 {
		t.Errorf("events height at 40 rows = %d, want 6", h)
	}
}

// TestMessagesPersistAcrossRender: the toast a finished operation raises
// survives the render (regression: value-receiver updates mutated a copy).
func TestMessagesPersistAcrossRender(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	m = key(t, m, runeKey('s'))                                      // sync on blog
	if len(m.toasts) == 0 {
		t.Fatal("sync raised no toast (value-receiver update mutated a copy)")
	}
	m.draw()
	if len(m.toasts) == 0 {
		t.Fatal("toast lost after render")
	}
}

// TestPauseViaBackend: P pauses/resumes reconciliation through the backend
// and the snapshot status mirrors it.
func TestPauseViaBackend(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog

	m = key(t, m, runeKey('P'))
	if !m.isPaused("blog") {
		t.Fatal("P did not pause blog")
	}
	if st, ok := m.statusOf("blog"); !ok || !st.Paused {
		t.Fatalf("snapshot status paused = %+v", st)
	}

	m = key(t, m, runeKey('P'))
	if m.isPaused("blog") {
		t.Fatal("second P did not resume blog")
	}
}

// testBackend recovers the fake backend behind a test model.
func testBackend(m Model) *fake.Backend { return m.backend.(*fake.Backend) }
