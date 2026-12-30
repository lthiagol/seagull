package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The tests in this file pin behaviour the text goldens cannot see: a paused
// tail that follows its event, focus that leaves a panel that was hidden, a
// click that a modal swallows, and the states drawn only in colour.

// TestPausedTailKeepsSelectedEventWhenWindowShifts: with the events window
// full, a new event drops the oldest one and shifts every position. A paused
// cursor has to stay on the event it selected, not on the slot it sat in.
func TestPausedTailKeepsSelectedEventWhenWindowShifts(t *testing.T) {
	m := newTestModel(t)
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for i := 0; i < evFetch; i++ {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: base.Add(time.Duration(i) * time.Second), Summary: "e"})
	}
	m = mustUpdate(t, m, tickMsg(base))
	if n := len(m.visibleEvents()); n != evFetch {
		t.Fatalf("window holds %d events, want a full %d", n, evFetch)
	}

	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: 60, Y: m.middleHeight() + 3}))
	if !m.evPaused {
		t.Fatal("wheel up should pause the events tail")
	}
	selected := func() model.Event {
		evs := m.visibleEvents()
		return evs[len(evs)-1-m.evCursor]
	}
	before := selected()

	testBackend(m).AddEvent(model.Event{App: "blog", Time: base.Add(evFetch * time.Second), Summary: "new"})
	m = mustUpdate(t, m, tickMsg(base))
	if n := len(m.visibleEvents()); n != evFetch {
		t.Fatalf("window holds %d events after one more, want the cap %d", n, evFetch)
	}
	if got := selected(); !got.Time.Equal(before.Time) {
		t.Errorf("selected event moved from %v to %v: the paused cursor followed its slot", before.Time, got.Time)
	}
	if !m.evPaused {
		t.Error("a new event should not resume a paused tail")
	}
}

// TestResizeMovesFocusOffHiddenEventsPanel: a resize that hides the events
// panel moves focus to main, so keys do not go to a panel nobody can see.
func TestResizeMovesFocusOffHiddenEventsPanel(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusEvents {
		t.Fatalf("after two tabs: focus = %v, want events", m.focus)
	}

	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 18})
	if h := m.eventsHeight(); h != 0 {
		t.Fatalf("events height at 18 rows = %d, want 0", h)
	}
	if m.focus != focusMain {
		t.Errorf("after shrinking to 18 rows: focus = %v, want main", m.focus)
	}
}

// TestTopBarClickIgnoredUnderModal: a modal takes the screen, so a top-bar
// chip drawn before it opened takes no click while it is up.
func TestTopBarClickIgnoredUnderModal(t *testing.T) {
	m := goldenModel(t, 100, 30)
	m = mustClickHit(t, m, "chip:host:seashore")
	if m.screen != "seashore" {
		t.Fatalf("chip click: screen = %q, want seashore", m.screen)
	}
	x, y := hitCenter(t, m, "chip:overview")

	m = pressKeys(t, m, "?")
	if !m.keymap {
		t.Fatal("? did not open the keymap")
	}
	m = mustClickAt(t, m, x, y)
	if m.screen != "seashore" {
		t.Errorf("click on a top-bar chip under the keymap: screen = %q, want seashore unchanged", m.screen)
	}
	if !m.keymap {
		t.Error("the click closed the keymap")
	}
}

// hitCenter is the centre of the hit with the given id in a freshly drawn frame.
func hitCenter(t *testing.T, m Model, id string) (int, int) {
	t.Helper()
	for _, h := range m.draw().hits {
		if h.id == id {
			return h.x + h.w/2, h.y + h.h/2
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return 0, 0
}

// paramsOf is the SGR parameters a style sets, e.g. "38;2;1;2;3" for a
// foreground colour: what the terminal reads for text drawn in the style.
func paramsOf(s lipgloss.Style) string {
	out := s.Render("▌")
	return out[strings.Index(out, "\x1b[")+2 : strings.Index(out, "m")]
}

// segment is the cells [x, x+w) of the frame row y, with their escapes.
func segment(m Model, x, y, w int) string {
	lines := strings.Split(m.draw().text, "\n")
	return ansi.Cut(lines[y], x, x+w)
}

// hitSegment is the drawn cells of the hit with the given id, with escapes.
func hitSegment(t *testing.T, m Model, id string) string {
	t.Helper()
	for _, h := range m.draw().hits {
		if h.id == id {
			return segment(m, h.x, h.y, h.w)
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return ""
}

// TestFocusedPanelBorderIsAccent: the focused panel draws its border in the
// Accent colour, an unfocused one in Border. Stripped goldens show neither.
func TestFocusedPanelBorderIsAccent(t *testing.T) {
	rl := r(newTestModel(t).opts.Theme)
	accent, border := paramsOf(lipgloss.NewStyle().Foreground(rl.Accent)), paramsOf(lipgloss.NewStyle().Foreground(rl.Border))
	if accent == border {
		t.Fatal("Accent and Border are the same colour: the check cannot tell them apart")
	}
	// The escapes that open the sidebar's top-left corner: the border colour
	// the corner is drawn in. The corner is the first row that begins with ╭.
	corner := func(m Model) string {
		for y, line := range strings.Split(m.draw().text, "\n") {
			if strings.HasPrefix(ansi.Strip(line), "╭") {
				c := segment(m, 0, y, 1)
				return c[:strings.Index(c, "╭")]
			}
		}
		t.Fatal("no panel border at column 0")
		return ""
	}

	m := newTestModel(t)
	if m.focus != focusSidebar {
		t.Fatalf("focus = %v, want sidebar", m.focus)
	}
	if c := corner(m); !strings.Contains(c, accent) {
		t.Errorf("focused sidebar corner %q: want the Accent colour %s", c, accent)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusMain {
		t.Fatalf("after tab: focus = %v, want main", m.focus)
	}
	if c := corner(m); strings.Contains(c, accent) || !strings.Contains(c, border) {
		t.Errorf("unfocused sidebar corner %q: want the Border colour %s, not Accent", c, border)
	}
}

// TestSelectedEventRowHasPanelBackground: with the events panel focused, the
// selected row is drawn on the Panel background and the other rows are not.
func TestSelectedEventRowHasPanelBackground(t *testing.T) {
	rl := r(newTestModel(t).opts.Theme)
	panelBg := paramsOf(lipgloss.NewStyle().Background(rl.Panel))

	m := newTestModel(t)
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: base.Add(time.Duration(i) * time.Minute), Action: "check", Result: "synced", Summary: "e"})
	}
	m = mustUpdate(t, m, tickMsg(base))
	m = pressKeys(t, m, "tab", "tab")
	if m.focus != focusEvents {
		t.Fatalf("after two tabs: focus = %v, want events", m.focus)
	}

	selected := func() model.Event {
		evs := m.visibleEvents()
		return evs[len(evs)-1-m.evCursor]
	}
	rowOf := func(ev model.Event) string { return hitSegment(t, m, eventHitID(ev)) }
	sel := selected()
	if row := rowOf(sel); !strings.Contains(row, panelBg) {
		t.Errorf("selected event row %q: want the Panel background %s", row, panelBg)
	}
	for _, ev := range m.visibleEvents() {
		if ev.Time.Equal(sel.Time) {
			continue
		}
		if row := rowOf(ev); strings.Contains(row, panelBg) {
			t.Errorf("unselected event row %q carries the Panel background", row)
		}
	}
}
