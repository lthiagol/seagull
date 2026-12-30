package tui

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// TestViewFrameProperties: every View path must declare altscreen and mouse
// mode — a frame that forgets silently disables the mouse (v2 semantics).
func TestViewFrameProperties(t *testing.T) {
	base := newTestModel(t)
	states := map[string]func(m Model) Model{
		"loading": func(m Model) Model { m.width, m.height = 1, 1; return m },
		"keymap":  func(m Model) Model { m.keymap = true; m.width, m.height = 120, 40; return m },
		"actions": func(m Model) Model {
			m.actionsOpen = true
			m.actionsFor = "blog"
			m.width, m.height = 120, 40
			return m
		},
		"confirm": func(m Model) Model {
			m.confirm = &confirmState{app: "blog", action: "stop"}
			m.width, m.height = 120, 40
			return m
		},
		"normal":    func(m Model) Model { m.width, m.height = 120, 40; return m },
		"mouse-off": func(m Model) Model { m.mouseOn = false; m.width, m.height = 120, 40; return m },
		"too-small": func(m Model) Model { m.width, m.height = 30, 10; return m },
	}
	for name, prep := range states {
		m := prep(base)
		v := m.View()
		if !v.AltScreen {
			t.Errorf("%s: AltScreen not set", name)
		}
		if name == "mouse-off" {
			if v.MouseMode == tea.MouseModeCellMotion {
				t.Errorf("%s: mouse should be off", name)
			}
		} else if v.MouseMode != tea.MouseModeCellMotion {
			t.Errorf("%s: MouseMode = %v, want cell motion", name, v.MouseMode)
		}
	}
}

// checkFooterKeys: the footer names the key for the full list, on every page but
// a text prompt, which takes every key itself.
func checkFooterKeys(t *testing.T, name string, m Model, foot string) {
	t.Helper()
	want := "? all keys"
	if m.filter.Focused() || m.cmpSearching {
		want = "esc "
	}
	if !strings.Contains(foot, want) {
		t.Errorf("%s: footer lacks %q: %q", name, want, foot)
	}
}

// checkGeometry: every row is exactly the terminal width, and the panels'
// border glyphs sit in the same columns on every row they span
// (checkPanelEdges), with the footer last.
func checkGeometry(t *testing.T, name string, m Model, rows [][]string) {
	t.Helper()
	W, H := m.width, m.height
	if len(rows) != H {
		t.Fatalf("%s: %d rows, want %d", name, len(rows), H)
	}
	for y, row := range rows {
		if got := lipgloss.Width(strings.Join(row, "")); got != W {
			t.Errorf("%s: row %d is %d cells, want %d: %q", name, y, got, W, strings.Join(row, ""))
		}
	}
	checkPanelEdges(t, name, m, rows)
	// Footer: the last row, centred to within one cell, and its fixed hint.
	foot := strings.Join(rows[H-1], "")
	checkFooterKeys(t, name, m, foot)
	lead := lipgloss.Width(foot) - lipgloss.Width(strings.TrimLeft(foot, " "))
	trail := lipgloss.Width(foot) - lipgloss.Width(strings.TrimRight(foot, " "))
	if d := lead - trail; d < -1 || d > 1 {
		t.Errorf("%s: footer not centred: %d left, %d right: %q", name, lead, trail, foot)
	}
}

// checkPanelEdges: every panel is a closed box in its place: APPS, main and,
// on a wide terminal, the right column side by side, each ending where the next
// starts and the last at the terminal's edge; the events panel, where it is
// below them, over the full width. On an app's page ACTIVITY and LOGS share that
// place: one over the other in the column, half each below. So do the facts and the log
// of a container in the Docker view.
func checkPanelEdges(t *testing.T, name string, m Model, rows [][]string) {
	t.Helper()
	box := func(top, bottom, left, right int) {
		t.Helper()
		expect := func(y, x int, set string) {
			t.Helper()
			if c := cellAt(rows, y, x); c == "" || !strings.Contains(set, c) {
				t.Errorf("%s: row %d col %d = %q, want one of %q: %q", name, y, x, c, set, strings.Join(rows[y], ""))
			}
		}
		expect(top, left, "╭")
		expect(top, right, "╮")
		expect(bottom, left, "╰")
		expect(bottom, right, "╯")
		for y := top + 1; y < bottom; y++ {
			expect(y, left, "│")
			expect(y, right, "│")
		}
	}
	W, midH := m.width, m.middleHeight()
	appsW, sideW := m.appsWidth(), m.sideWidth()
	box(1, midH, 0, appsW-1)
	box(1, midH, appsW, W-sideW-1)
	evH, top := m.eventsHeight(), activityHeight(midH)
	_, dockCtr := m.dockContainer()
	dockCtr = dockCtr && m.dockSide()
	switch {
	case sideW > 0 && dockCtr:
		top = m.dockFactsHeight(len(m.dockFacts(sideW - 4)))
		box(1, top, W-sideW, W-1)
		box(top+1, midH, W-sideW, W-1)
	case sideW > 0 && m.appSide():
		box(1, top, W-sideW, W-1)
		box(top+1, midH, W-sideW, W-1)
	case sideW > 0:
		box(1, midH, W-sideW, W-1)
	case evH > 0 && (m.appSide() || dockCtr):
		box(midH+1, midH+evH, 0, W/2-1)
		box(midH+1, midH+evH, W/2, W-1)
	case evH > 0:
		box(midH+1, midH+evH, 0, W-1)
	}
}

// TestPanelGeometry: at both golden sizes every panel is a closed rounded box
// in fixed columns, the title is not cut, and the events and footer rows are
// the ones the layout promises.
func TestPanelGeometry(t *testing.T) {
	cases := []struct {
		name string
		keys []string
	}{
		{"overview", nil},
		{"host-screen", []string{"right"}},
		{"app-detail", []string{"down", "enter"}},
		{"events-focused", []string{"tab", "tab", "down"}},
	}
	for _, size := range goldenSizes {
		for _, c := range cases {
			name := size.name + "-" + c.name
			m := pressKeys(t, goldenModel(t, size.w, size.h), c.keys...)
			rows := cellGrid(m)
			checkGeometry(t, name, m, rows)

			for _, dead := range []string{"ENVIRONMENTS", "EVENTS · all environments"} {
				if strings.Contains(stripANSI(m.View().Content), dead) {
					t.Errorf("%s: v1 leftover %q in the frame", name, dead)
				}
			}
			if c.name == "app-detail" {
				title := "─ demo / blog ─"
				if !strings.Contains(strings.Join(rows[1], ""), title) {
					t.Errorf("%s: main title %q not drawn whole: %q", name, title, strings.Join(rows[1], ""))
				}
			}
			midH := m.middleHeight()
			if m.eventsHeight() > 0 && !strings.HasSuffix(strings.Join(rows[midH+1], ""), " tail ─╮") {
				t.Errorf("%s: events top border lacks the tail tag: %q", name, strings.Join(rows[midH+1], ""))
			}
		}
	}
}

// TestGeometryCountsCells: a wide-glyph app name keeps every row exactly the
// terminal width and the panel borders in their columns. The checks count
// cells, so this frame passes them; a rune count would see 3 cells short.
func TestGeometryCountsCells(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for i := range m.snap.Apps {
		if m.snap.Apps[i].App == "blog" {
			m.snap.Apps[i].App = "日本語-app"
		}
	}
	m.snapGen++ // an in-place edit: the row cache keys on snapGen
	rows := cellGrid(m)
	checkGeometry(t, "80x24-wide-name", m, rows)

	drawn := false
	for _, row := range rows {
		drawn = drawn || strings.Contains(strings.Join(row, ""), "日本語-app")
	}
	if !drawn {
		t.Error("wide-glyph app name not drawn whole in the sidebar")
	}
}

// cellsOf splits a line into terminal cells: one entry per cell, a wide glyph
// followed by an empty entry for its second cell.
func cellsOf(line string) []string {
	var out []string
	for _, r := range line {
		s := string(r)
		out = append(out, s)
		if lipgloss.Width(s) == 2 {
			out = append(out, "")
		}
	}
	return out
}

// cellGrid renders m (ANSI stripped) as rows of cells.
func cellGrid(m Model) [][]string {
	lines := strings.Split(stripANSI(m.View().Content), "\n")
	out := make([][]string, len(lines))
	for i, l := range lines {
		out[i] = cellsOf(l)
	}
	return out
}

// cellAt is the cell at (y, x), or a space past the end of a short row.
func cellAt(rows [][]string, y, x int) string {
	if y < 0 || y >= len(rows) || x < 0 || x >= len(rows[y]) {
		return " "
	}
	return rows[y][x]
}

// looseTruncation is a "…" with room left before a border.
var looseTruncation = regexp.MustCompile("…  +[│╮┤╯]")

// checkInvariants: the render invariants of one frame. Every row is exactly W
// cells; no truncation leaves room before a border; the footer is centred.
// kind "screen" checks the panel columns, "centred" a modal box centred in the
// body.
func checkInvariants(t *testing.T, name string, m Model, rows [][]string, kind string) {
	t.Helper()
	W, H := m.width, m.height
	if len(rows) != H {
		t.Fatalf("%s: %d rows, want %d", name, len(rows), H)
	}
	for y, row := range rows {
		if got := lipgloss.Width(strings.Join(row, "")); got != W {
			t.Errorf("%s: row %d is %d cells, want %d: %q", name, y, got, W, strings.Join(row, ""))
		}
		if loose := looseTruncation.FindStringIndex(strings.Join(row, "")); loose != nil {
			t.Errorf("%s: row %d truncates with room before a border: %q", name, y, strings.Join(row, ""))
		}
	}

	// Footer: the last row, centred to within one cell.
	foot := strings.Join(rows[H-1], "")
	lead := lipgloss.Width(foot) - lipgloss.Width(strings.TrimLeft(foot, " "))
	trail := lipgloss.Width(foot) - lipgloss.Width(strings.TrimRight(foot, " "))
	if d := lead - trail; d < -1 || d > 1 {
		t.Errorf("%s: footer not centred: %d left, %d right: %q", name, lead, trail, foot)
	}

	switch kind {
	case "screen":
		checkScreenColumns(t, name, m, rows)
	case "centred":
		checkModalBox(t, name, m, rows)
	}
}

// checkScreenColumns: the panels keep their border glyphs in fixed columns
// (checkPanelEdges), and the footer lists its fixed hint.
func checkScreenColumns(t *testing.T, name string, m Model, rows [][]string) {
	t.Helper()
	checkPanelEdges(t, name, m, rows)
	foot := strings.Join(rows[m.height-1], "")
	checkFooterKeys(t, name, m, foot)
}

// findBox is the dialog in the body (rows 1 to H-2), the box whose corners are as far from one edge of the screen as from the
// other. The page behind a dialog has boxes of its own, none of them centred.
func findBox(t *testing.T, name string, m Model, rows [][]string) (x0, y0, x1, y1 int) {
	t.Helper()
	W, H := m.width, m.height
	for y := 1; y <= H-2; y++ {
		for x, c := range rows[y] {
			if c != "╭" || x == 0 {
				continue
			}
			r := x + 1
			for r < W && rows[y][r] != "╮" {
				r++
			}
			if d := x - (W - 1 - r); r == W || d < -1 || d > 1 {
				continue
			}
			for b := y + 1; b <= H-2; b++ {
				if cellAt(rows, b, x) == "╰" && cellAt(rows, b, r) == "╯" {
					return x, y, r, b
				}
			}
			t.Fatalf("%s: box at row %d col %d is not closed", name, y, x)
		}
	}
	t.Fatalf("%s: no box in the body:\n%s", name, frameText(m))
	return
}

// checkModalBox checks the sides of the box in the body and its position.
func checkModalBox(t *testing.T, name string, m Model, rows [][]string) {
	t.Helper()
	W, H := m.width, m.height
	x0, y0, x1, y1 := findBox(t, name, m, rows)
	for y := y0 + 1; y < y1; y++ {
		if cellAt(rows, y, x0) != "│" || cellAt(rows, y, x1) != "│" {
			t.Errorf("%s: row %d: box sides not in columns %d and %d: %q", name, y, x0, x1, strings.Join(rows[y], ""))
		}
	}
	if d := (x0+x1)/2 - (W-1)/2; d < -1 || d > 1 {
		t.Errorf("%s: box not centred horizontally: cols %d–%d of %d", name, x0, x1, W)
	}
	if d := (y0+y1)/2 - (H-1)/2; d < -1 || d > 1 {
		t.Errorf("%s: box not centred vertically: rows %d–%d", name, y0, y1)
	}
}

// TestRenderInvariants: every screen and modal, at each size and icon set,
// keeps the render invariants checkInvariants names.
func TestRenderInvariants(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{{"80x24", 80, 24}, {"100x30", 100, 30}, {"120x32", 120, 32}}
	cases := []struct {
		name string
		keys []string
		kind string
	}{
		{"overview", nil, "screen"},
		{"host-screen", []string{"right"}, "screen"},
		{"app-detail", []string{"down", "enter"}, "screen"},
		{"diff", []string{"3"}, "screen"},
		{"activity-tab", []string{"down", "enter", "2"}, "screen"},
		{"host-tab", []string{"down", "enter", "4"}, "screen"},
		{"orphans", []string{"o"}, "screen"},
		{"events-focused", []string{"tab", "tab", "down"}, "screen"},
		{"filter-active", []string{"/", "b"}, "screen"},
		{"filter-status", []string{"f"}, "screen"},
		{"confirm", []string{"down", "enter", "a", "s"}, "centred"},
		{"actions", []string{"down", "enter", "a"}, "centred"},
		{"keymap", []string{"?"}, "centred"},
	}
	for _, size := range sizes {
		for _, set := range []string{"nerd", "unicode"} {
			for _, c := range cases {
				name := size.name + "-" + set + "-" + c.name
				t.Run(name, func(t *testing.T) {
					m := goldenModel(t, size.w, size.h)
					m.opts.Icons = set
					m.icons = PickIcons(set)
					m = pressKeys(t, m, c.keys...)
					checkInvariants(t, name, m, cellGrid(m), c.kind)
				})
			}
		}
	}
}
