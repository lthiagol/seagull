package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// TestLayoutEdges: the layout, and the columns and panel height it gives, on
// both sides of every threshold.
func TestLayoutEdges(t *testing.T) {
	for _, c := range []struct {
		w, h           int
		want           layoutKind
		side, main, ev int
	}{
		{310, 87, layoutWide, 114, 168, 0},
		{220, 50, layoutWide, 81, 111, 0},
		{219, 50, layoutPage, 0, 191, 12},
		{220, 49, layoutTabs, 0, 192, 6},
		{154, 87, layoutPage, 0, 126, 21},
		{120, 50, layoutPage, 0, 92, 12},
		{119, 50, layoutTabs, 0, 91, 6},
		{120, 49, layoutTabs, 0, 92, 6},
		{100, 60, layoutTabs, 0, 72, 6},
		{120, 32, layoutTabs, 0, 92, 6},
		{120, 28, layoutTabs, 0, 92, 6},
		{120, 27, layoutTabs, 0, 92, 4},
		{80, 24, layoutTabs, 0, 52, 4},
		{80, 22, layoutTabs, 0, 52, 4},
		{80, 21, layoutTabs, 0, 52, 0},
		{79, 60, layoutNarrow, 0, 79, 0},
		{60, 24, layoutNarrow, 0, 60, 0},
	} {
		m := mustUpdate(t, newTestModel(t), tea.WindowSizeMsg{Width: c.w, Height: c.h})
		if got := m.layout(); got != c.want {
			t.Errorf("%dx%d: layout %d, want %d", c.w, c.h, got, c.want)
		}
		if side, main, ev := m.sideWidth(), m.mainWidth(), m.eventsHeight(); side != c.side || main != c.main || ev != c.ev {
			t.Errorf("%dx%d: right column %d, main %d, events below %d; want %d, %d, %d", c.w, c.h, side, main, ev, c.side, c.main, c.ev)
		}
		if got := m.bodyWidth(); got != c.main-4 {
			t.Errorf("%dx%d: main's body is %d wide, want %d", c.w, c.h, got, c.main-4)
		}
		if got, want := m.middleHeight(), c.h-2-c.ev; got != want {
			t.Errorf("%dx%d: middle height %d, want %d", c.w, c.h, got, want)
		}
	}
}

// TestLayoutGeometry: in every layout, in both views, each row is exactly the
// terminal's width and each panel a closed box in its place.
func TestLayoutGeometry(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {220, 50}, {219, 50}, {220, 49}, {154, 87}, {120, 50}, {119, 50}, {100, 60}, {120, 32}, {80, 24}, {60, 24}} {
		for _, c := range []struct {
			name string
			keys []string
		}{
			{"overview", nil},
			{"app-detail", []string{"down", "enter"}},
			{"docker", []string{"d"}},
			{"events", []string{"tab", "tab", "down"}},
			{"widest-sidebar", []string{strings.Repeat("]", sidebarMaxW)}},
		} {
			name := fmt.Sprintf("%dx%d-%s", size[0], size[1], c.name)
			m := pressKeys(t, goldenModel(t, size[0], size[1]), c.keys...)
			rows := cellGrid(m)
			if !m.narrow() {
				checkInvariants(t, name, m, rows, "screen")
				continue
			}
			if len(rows) != size[1] {
				t.Errorf("%s: %d rows", name, len(rows))
			}
			for y, row := range rows {
				if got := lipgloss.Width(strings.Join(row, "")); got != size[0] {
					t.Errorf("%s: row %d is %d cells", name, y, got)
				}
			}
		}
	}
}

// TestWideEventsColumnKeepsFocus: tab reaches the right column, and focus
// stays there across a tick and a resize to the page layout and back, even
// with the panel below stepped to hidden before.
func TestWideEventsColumnKeepsFocus(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 310, 87), "tab", "tab")
	if m.focus != focusEvents {
		t.Fatalf("after two tabs: focus = %v, want events", m.focus)
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m.focus != focusEvents {
		t.Fatalf("after a tick: focus = %v, want events", m.focus)
	}
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 154, Height: 87})
	if m.focus != focusEvents {
		t.Fatalf("after a resize to 154x87: focus = %v, want events", m.focus)
	}
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 310, Height: 87})
	m = pressKeys(t, m, "tab")
	if m.focus != focusSidebar {
		t.Errorf("tab from events: focus = %v, want the sidebar", m.focus)
	}

	// Hidden below on a page, the events are still on the wide screen.
	m = pressKeys(t, goldenModel(t, 154, 87), "-", "-")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 310, Height: 87})
	m = mustUpdate(t, pressKeys(t, m, "tab", "tab"), tickMsg(goldenNow))
	if m.focus != focusEvents {
		t.Errorf("hidden below, then wide: focus = %v, want events", m.focus)
	}
}

// TestWideEventsColumnMouse: the wheel over the right column scrolls the events, there
// and nowhere else, and a click on one of its rows selects the event, then opens it.
func TestWideEventsColumnMouse(t *testing.T) {
	apps := goldenModel(t, 310, 87)
	wheel := func(x, y int) Model {
		return mustUpdate(t, apps, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: x, Y: y}))
	}
	// Row 2 is an event, row 80 the empty part of the column.
	for _, y := range []int{2, 80} {
		got := wheel(196, y)
		if !got.evPaused || got.evCursor != apps.evCursor-3 {
			t.Errorf("wheel on row %d: paused=%v cursor %d→%d, want paused and 3 up", y, got.evPaused, apps.evCursor, got.evCursor)
		}
		if got.cursor != apps.cursor {
			t.Error("wheel over events moved the sidebar")
		}
	}
	if got := wheel(195, 2); got.evPaused {
		t.Error("wheel on main's last column scrolled the events")
	}

	m := goldenModel(t, 310, 87)
	click := func(m Model) Model {
		return mustUpdate(t, m, tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: 200, Y: 3}))
	}
	m = click(m)
	if m.focus != focusEvents || m.evCursor != 1 {
		t.Fatalf("click on the second row: focus=%v cursor=%d, want events and 1", m.focus, m.evCursor)
	}
	want := m.visibleEvents()[len(m.visibleEvents())-2]
	if m = click(m); m.eventModal == nil || eventHitID(m.eventModal.ev) != eventHitID(want) {
		t.Errorf("a click on the selected row did not open its event: %+v", m.eventModal)
	}
}

// TestEventsHeightKeysNeedAPanelBelow: -/+ and their palette rows
// are on only where the events panel is below the others.
func TestEventsHeightKeysNeedAPanelBelow(t *testing.T) {
	for _, c := range []struct {
		w, h int
		on   bool
	}{{310, 87, false}, {154, 87, true}, {120, 32, true}, {60, 24, false}} {
		name := fmt.Sprintf("%dx%d", c.w, c.h)
		m := goldenModel(t, c.w, c.h)
		for _, k := range []struct {
			key  string
			step int
		}{{"-", -1}, {"+", 1}} {
			want := m.evHeightIdx
			if c.on {
				want += k.step
			}
			if got := pressKeys(t, m, k.key).evHeightIdx; got != want {
				t.Errorf("%s: %s gave step %d, want %d", name, k.key, got, want)
			}
		}
		for _, label := range []string{"Make the panels below shorter", "Make the panels below taller"} {
			if got := hasLabel(paletteLabels(pressKeys(t, m, "ctrl+p")), label); got != c.on {
				t.Errorf("%s: %q in the palette: %v, want %v", name, label, got, c.on)
			}
		}
	}
}

// TestPageEventsHeight: on a page the panel is a quarter of the height, -/+
// step it by an eighth from hidden to three eighths, focus leaves it as it
// hides, and a resize keeps the step.
func TestPageEventsHeight(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 154, 87), "tab", "tab")
	check := func(what string, want int, f focus) {
		t.Helper()
		if h := m.eventsHeight(); h != want || m.focus != f {
			t.Errorf("%s: %d rows with focus %v, want %d and %v", what, h, m.focus, want, f)
		}
		checkGeometry(t, what, m, cellGrid(m))
	}
	check("default", 21, focusEvents)
	m = pressKeys(t, m, "+")
	check("+", 32, focusEvents)
	m = pressKeys(t, m, "+")
	check("+ at the last step", 32, focusEvents)
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	check("the last step at 120x40", 12, focusEvents)
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 154, Height: 87})
	m = pressKeys(t, m, "-", "-")
	check("--", 10, focusEvents)
	m = pressKeys(t, m, "-")
	check("hidden", 0, focusMain)
	m = pressKeys(t, m, "tab", "tab")
	check("two tabs while hidden", 0, focusMain)
	m = pressKeys(t, m, "+")
	check("shown again", 10, focusMain)
}

// TestToastsStayInMain: a toast's box ends one cell inside main's right edge,
// above its border, and leaves the right column whole.
func TestToastsStayInMain(t *testing.T) {
	for _, c := range []struct{ w, h, x, y int }{
		{310, 87, 196 - 1 - toastW, 85 - toastH}, // main ends at column 195, its border is row 85
		{154, 87, 154 - 1 - toastW, 64 - toastH},
		{120, 32, 120 - 1 - toastW, 24 - toastH},
	} {
		name := fmt.Sprintf("%dx%d", c.w, c.h)
		m := pressKeys(t, goldenModel(t, c.w, c.h), "down", "enter", "s")
		if len(m.toasts) != 1 {
			t.Fatalf("%s: %d toasts, want 1", name, len(m.toasts))
		}
		var at []hit
		for _, h := range m.draw().hits {
			if strings.HasPrefix(h.id, "toast:") {
				at = append(at, h)
			}
		}
		if len(at) != 1 || at[0].x != c.x || at[0].y != c.y {
			t.Errorf("%s: toast hits %+v, want one at %d,%d", name, at, c.x, c.y)
		}
		rows := cellGrid(m)
		if got := cellAt(rows, c.y, c.x) + cellAt(rows, c.y, c.x+toastW-1); got != "╭╮" {
			t.Errorf("%s: toast corners %q at its hit", name, got)
		}
		checkGeometry(t, name, m, rows)
	}
}

// TestEventsWindowStays: with more events than rows, a click selects the row
// under the pointer without moving it and the next click opens it. The keys
// move the cursor inside the window first; the wheel and paging scroll.
func TestEventsWindowStays(t *testing.T) {
	for _, c := range []struct{ w, h, top int }{{310, 87, 2}, {154, 87, 66}, {120, 32, 26}} {
		name := fmt.Sprintf("%dx%d", c.w, c.h)
		m := goldenModel(t, c.w, c.h)
		b := testBackend(m)
		for i := 0; i < 300; i++ {
			b.AddEvent(model.Event{App: "blog", Time: goldenNow.Add(time.Duration(i) * time.Second), Action: "check",
				Result: string(model.SyncSynced), Summary: fmt.Sprintf("event %d", i)})
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		// rowID is the event drawn on the panel's row i.
		rowID := func(m Model, i int) string { return m.draw().hitAt(c.w-10, c.top+i) }
		rows, n := m.eventRows(), len(m.visibleEvents())
		if last := eventHitID(m.visibleEvents()[0]); rowID(m, rows-1) != last {
			t.Fatalf("%s: the last row is %q, want the newest event %q", name, rowID(m, rows-1), last)
		}

		want := rowID(m, 1)
		click := tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: c.w - 10, Y: c.top + 1})
		sel := mustUpdate(t, m, click)
		if got := rowID(sel, 1); got != want || sel.focus != focusEvents || sel.eventModal != nil {
			t.Errorf("%s: after a click the row holds %q, want %q still there and selected", name, got, want)
		}
		if got := mustUpdate(t, sel, click); got.eventModal == nil || eventHitID(got.eventModal.ev) != want {
			t.Errorf("%s: a second click did not open the event under the pointer", name)
		}
		// The window's first row is one up: the next key scrolls by one, no more.
		first := rowID(sel, 0)
		if up := pressKeys(t, sel, "k"); rowID(up, 0) != first {
			t.Errorf("%s: k inside the window scrolled it", name)
		} else if up = pressKeys(t, up, "k"); rowID(up, 1) != first {
			t.Errorf("%s: k on the first row did not scroll by one", name)
		}

		down := mustUpdate(t, sel, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: c.w - 10, Y: c.top}))
		if got := rowID(down, 3); got != first {
			t.Errorf("%s: the wheel did not scroll the window by 3", name)
		}
		if got := mustUpdate(t, sel, tea.KeyPressMsg{Code: tea.KeyPgUp}).evCursor; got != sel.evCursor-max(5, rows/2) {
			t.Errorf("%s: pgup moved from %d to %d in a %d-row panel", name, sel.evCursor, got, rows)
		}
		if end := pressKeys(t, sel, "G"); end.evCursor != n-1 || rowID(end, rows-1) != rowID(m, rows-1) {
			t.Errorf("%s: G did not go back to the newest event on the last row", name)
		}
		// Away from the tail, where the window has room to scroll down.
		if dn := pressKeys(t, down, "j"); rowID(dn, 0) != rowID(down, 0) || dn.evCursor != down.evCursor+1 {
			t.Errorf("%s: j inside the window scrolled it", name)
		}

		// The wheel scrolls at once from what is drawn, also when the window was
		// last moved before a jump to the tail or a change of screen.
		wheelUp := tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: c.w - 10, Y: c.top})
		wheelDown := tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: c.w - 10, Y: c.top})
		screen := sel
		screen.setScreen("demo")
		screens := map[string]Model{"G": pressKeys(t, sel, "G"), "a change of screen": screen}
		if screen.appSide() {
			delete(screens, "a change of screen") // it opens an app's page, which has no EVENTS
		}
		for what, at := range screens {
			if top := rowID(at, 0); rowID(mustUpdate(t, at, wheelUp), 3) != top {
				t.Errorf("%s: after %s the wheel did not scroll the window by 3", name, what)
			}
		}
		// New events leave a paused window on its rows. In a 4-row panel two
		// notches down reach the newest event, which resumes the tail.
		paused := mustUpdate(t, mustUpdate(t, sel, wheelDown), wheelDown)
		if paused.evPaused != (rows > 4) {
			t.Fatalf("%s: paused=%v after two notches down in a %d-row panel", name, paused.evPaused, rows)
		}
		if !paused.evPaused {
			continue
		}
		top := rowID(paused, 0)
		for i := 0; i < 5; i++ {
			b.AddEvent(model.Event{App: "shop", Time: goldenNow.Add(time.Duration(1000+i) * time.Second), Action: "check",
				Result: string(model.SyncSynced), Summary: "late"})
		}
		if got := mustUpdate(t, paused, tickMsg(goldenNow)); len(got.visibleEvents()) != n+5 || rowID(got, 0) != top {
			t.Errorf("%s: 5 new events moved a paused window from %q to %q", name, top, rowID(got, 0))
		}
	}
}
