package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// cellBgs is the background of each cell of a drawn line, as its SGR
// parameters ("48;2;1;2;3"; empty for none). A wide character is two cells.
func cellBgs(t *testing.T, line string) []string {
	t.Helper()
	var out []string
	bg := ""
	var state byte
	for len(line) > 0 {
		seq, w, n, next := ansi.DecodeSequence(line, state, nil)
		line, state = line[n:], next
		for range w {
			out = append(out, bg)
		}
		if w > 0 || !strings.HasPrefix(seq, "\x1b[") || !strings.HasSuffix(seq, "m") {
			continue
		}
		p := strings.Split(seq[2:len(seq)-1], ";")
		for i := 0; i < len(p); i++ {
			switch p[i] {
			case "", "0", "49":
				bg = ""
			case "38", "48":
				if i+4 >= len(p) || p[i+1] != "2" {
					t.Fatalf("not a true colour: %q", seq)
				}
				if p[i] == "48" {
					bg = strings.Join(p[i:i+5], ";")
				}
				i += 4
			}
		}
	}
	return out
}

// bgOf is the background a style draws, in cellBgs' form.
func bgOf(s lipgloss.Style) string {
	return sgrParams(lipgloss.NewStyle().Background(s.GetBackground()))
}

// wantBgs fails unless the line is one cell per letter of want, each with the
// background its letter names in bgs.
func wantBgs(t *testing.T, what, line, want string, bgs map[rune]string) {
	t.Helper()
	got := cellBgs(t, line)
	if len(got) != len(want) {
		t.Fatalf("%s: %d cells, want %d: %q", what, len(got), len(want), line)
	}
	for i, c := range want {
		if got[i] != bgs[c] {
			t.Errorf("%s: cell %d has background %q, want %q (%c): %q", what, i, got[i], bgs[c], c, line)
			return
		}
	}
}

// chipRuns lists the text of each run of cells drawn on the given background.
func chipRuns(t *testing.T, line, bg string) []string {
	t.Helper()
	var out []string
	cells := cellBgs(t, line)
	for i := 0; i < len(cells); i++ {
		start := i
		for i < len(cells) && cells[i] == bg {
			i++
		}
		if i > start {
			out = append(out, stripANSI(ansi.Cut(line, start, i)))
		}
	}
	return out
}

// TestOneLineBarFillsEveryCell: the bar's background goes on after a styled
// span, a span with its own background keeps it, and the cells after a cut are
// filled too.
func TestOneLineBarFillsEveryCell(t *testing.T) {
	rl := r("macchiato")
	bar := rl.styles().bar
	bgs := map[rune]string{'b': bgOf(bar), 'c': bgOf(lipgloss.NewStyle().Background(rl.Brand)), '.': ""}
	chip := solidChip(rl, "chip", rl.Brand)
	key := lipgloss.NewStyle().Foreground(rl.Accent).Render("key")

	wantBgs(t, "gap", oneLineBar(14, chip+" "+key, key, bar).lines[0], "ccccbbbbbbbbbb", bgs)
	wantBgs(t, "long reset", oneLineBar(8, strings.ReplaceAll(chip, "\x1b[m", "\x1b[0m")+"ab", "", bar).lines[0], "ccccbbbb", bgs)
	wantBgs(t, "too long", oneLineBar(9, chip+" "+key, key, bar).lines[0], "ccccbbbbb", bgs)
	wantBgs(t, "cut", oneLineBar(6, chip+" "+key, key, bar).lines[0], "ccccbb", bgs)

	// The text after a span is in the bar's own colour, not the terminal's.
	open, _, _ := strings.Cut(bar.Render("x"), "x")
	if line := oneLineBar(8, key+"ab", "", bar).lines[0]; !strings.Contains(line, "\x1b[m"+open+"ab   ") {
		t.Errorf("text after a span is not in the bar's style: %q", line)
	}
	if got := oneLineBar(9, "left", "right", lipgloss.NewStyle()).lines[0]; got != "leftright" {
		t.Errorf("a style that draws nothing gave %q, want plain text", got)
	}
	if got := oneLineBar(6, "left", "right", lipgloss.NewStyle()).lines[0]; got != "left  " {
		t.Errorf("a style that draws nothing gave %q in the too-long bar, want plain text", got)
	}
	// A line break counts as one cell, so the right part stays whole.
	if got := oneLineBar(12, "a\nb", "right", lipgloss.NewStyle()).lines[0]; got != "a b    right" {
		t.Errorf("a multi-line left gave %q, want one line with the right part whole", got)
	}
}

// TestBarsHaveBackgroundOnEveryCell: the footer and both top bars, in both
// views, disconnected or not, and with a flash.
func TestBarsHaveBackgroundOnEveryCell(t *testing.T) {
	rl := r("macchiato")
	barBg := bgOf(rl.styles().bar)
	chip := map[string]bool{
		bgOf(lipgloss.NewStyle().Background(rl.Brand)):  true,
		bgOf(lipgloss.NewStyle().Background(rl.Accent)): true,
		bgOf(lipgloss.NewStyle().Background(rl.Danger)): true,
	}
	check := func(what, line string, w int, chips bool) {
		t.Helper()
		cells := cellBgs(t, line)
		if len(cells) != w {
			t.Errorf("%s: %d cells, want %d", what, len(cells), w)
		}
		for i, bg := range cells {
			if bg != barBg && (!chips || !chip[bg]) {
				t.Errorf("%s: cell %d has background %q, want the bar's %q: %q", what, i, bg, barBg, line)
				return
			}
		}
	}
	for _, w := range []int{40, 60, 80, 120, 154} {
		for _, docker := range []bool{false, true} {
			for _, down := range []bool{false, true} {
				for _, msg := range []string{"", "synced blog"} {
					m := goldenModel(t, w, 32)
					if docker {
						m = pressKeys(t, m, "d")
					}
					m.disconnected = down
					m.msg, m.msgAt = msg, time.Now()
					what := fmt.Sprintf("%d docker=%v down=%v msg=%q", w, docker, down, msg)
					check("top bar "+what, m.topBarBlock(w).lines[0], w, true)
					check("narrow top bar "+what, m.narrowTopBar().lines[0], w, true)
					check("footer "+what, m.footerBlock(w).lines[0], w, false)
				}
			}
		}
	}
	// Too narrow for its content: the hints that always stay overflow.
	m := goldenModel(t, 80, 24)
	check("cut footer", m.hintBar(12, []footerHint{{key: "esc", label: "a long label", prio: prioAlways}}).lines[0], 12, false)
	check("cut top bar", m.topBarBlock(24).lines[0], 24, true)
}

// TestHeaderLightsOneView: the Docker view lights the Docker chip alone, wide
// and narrow, whatever screen the Apps view was on. The Apps view lights Apps
// and the screen on show.
func TestHeaderLightsOneView(t *testing.T) {
	accent := bgOf(lipgloss.NewStyle().Background(r("macchiato").Accent))
	lit := func(m Model) string {
		return strings.Join(chipRuns(t, m.topBar().lines[0], accent), "|")
	}
	for _, c := range []struct {
		name         string
		w            int
		keys         []string
		apps, docker string
	}{
		{"wide overview", 120, nil, " Apps | \uf009 Overview ", " Docker "},
		{"wide host", 120, []string{"right"}, " Apps | HOST demo·mem 2 ", " Docker "},
		{"wide app", 120, []string{"down", "enter"}, " Apps ", " Docker "},
		{"narrow list", 60, nil, " \uf009 Overview ", " DOCK Docker "},
		{"narrow host", 60, []string{"right"}, " APP blog 2 ", " DOCK Docker "},
	} {
		m := pressKeys(t, goldenModel(t, c.w, 32), c.keys...)
		icons := strings.NewReplacer("HOST", m.icons.Host, "APP", m.icons.App, "DOCK", m.icons.Docker)
		if got, want := lit(m), icons.Replace(c.apps); got != want {
			t.Errorf("%s: Apps view lights %q, want %q", c.name, got, want)
		}
		m = pressKeys(t, m, "d")
		if got, want := lit(m), icons.Replace(c.docker); got != want {
			t.Errorf("%s: Docker view lights %q, want %q", c.name, got, want)
		}
		if m.narrow() {
			bar := m.narrowTopBar()
			if len(bar.hits) != 1 || bar.hits[0].id != "view:docker" {
				t.Fatalf("%s: hits = %+v, want the Docker chip only", c.name, bar.hits)
			}
			h := bar.hits[0]
			if got, want := stripANSI(ansi.Cut(bar.lines[0], h.x, h.x+h.w)), icons.Replace(" DOCK Docker "); got != want {
				t.Errorf("%s: the hit covers %q, want %q", c.name, got, want)
			}
			continue
		}
		// No scope chip either: Accent text would mark a screen as current.
		rl := r(m.opts.Theme)
		if got, want := m.screenChips(rl, 0)[0].s, screenChip(rl, m.icons.Overview+" Overview", 0, false, chipIdle); got != want {
			t.Errorf("%s: Overview chip is %q in the Docker view, want it idle", c.name, got)
		}
	}
}

// TestDockSelectedRowFilled: a selected row of every kind has the highlight on each cell
// of the table, at a width that fits the row and at ones that cut it.
func TestDockSelectedRowFilled(t *testing.T) {
	want := bgOf(lipgloss.NewStyle().Background(r("macchiato").Panel))
	seen := map[string]bool{}
	for _, w := range []int{200, 70, 40} {
		m := pressKeys(t, goldenModel(t, 310, 87), "d")
		for k := range dockKinds {
			m.dockShow(k)
			l := m.dockList(k)
			for i, row := range l.rows {
				m.dockSetCursor(i)
				seen[fmt.Sprintf("%d %v", k, row.unused)] = true
				at, _ := m.dockLine(l, i)
				for y, line := range m.dockWindow(w, m.dockLen(l)).lines {
					cells := cellBgs(t, line)
					if len(cells) != w {
						t.Fatalf("line %d is %d cells, want %d", y, len(cells), w)
					}
					for x, bg := range cells {
						if (bg == want) != (y == at) {
							t.Errorf("kind %d row %d, width %d: line %d cell %d has background %q: %q", k, i, w, y, x, bg, line)
							break
						}
					}
				}
			}
		}
	}
	for _, k := range []string{"0 false", "0 true", "1 false", "2 false", "3 false"} {
		if !seen[k] {
			t.Errorf("no row of %q was checked", k)
		}
	}
}

// Clicking the narrow Docker chip stays in the Docker view.
func TestNarrowDockerChipClick(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 60, 24), "d")
	if m = mustClickHit(t, m, "view:docker"); !m.docker {
		t.Error("a click on the Docker chip left the Docker view")
	}
	if m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 32}); !m.docker {
		t.Error("the resize left the Docker view")
	}
}
