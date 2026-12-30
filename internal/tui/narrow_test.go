package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// narrowSizes are the narrow terminals the layout is checked at: the minimum
// (40×16 is the floor, 40×20 the golden) and the mid and top of the range.
var narrowSizes = []struct {
	name string
	w, h int
}{{"40x20", 40, 20}, {"60x24", 60, 24}, {"79x24", 79, 24}}

// narrowCases are the narrow screens the goldens keep.
var narrowCases = []struct {
	name string
	keys []string
}{
	{"list", nil},
	{"detail", []string{"down", "enter"}},
	{"events", []string{"e"}},
	{"log", []string{"down", "down", "enter", "5"}},
	{"ops", []string{"5"}},
}

// viewLines is the stripped render of m, one entry per row.
func viewLines(m Model) []string {
	return strings.Split(strings.TrimRight(stripANSI(m.View().Content), "\n"), "\n")
}

// TestNarrowTooSmall: the floor for the narrow layout is 40×16, and the wide
// layout keeps its 80×20.
func TestNarrowTooSmall(t *testing.T) {
	cases := []struct {
		w, h     int
		tooSmall bool
	}{
		{39, 20, true},
		{40, 15, true},
		{100, 18, true},
		{40, 16, false},
		{79, 16, false},
		{80, 20, false},
	}
	for _, c := range cases {
		m := goldenModel(t, c.w, c.h)
		got := strings.Contains(stripANSI(m.View().Content), "terminal too small")
		if got != c.tooSmall {
			t.Errorf("%dx%d: too small = %v, want %v", c.w, c.h, got, c.tooSmall)
		}
	}
}

// TestNarrowGeometry: at every narrow size each screen's rows are exactly the
// terminal width, the body panel's rows start and end with its border, and the
// hits a click needs are drawn (the list's apps, the main panel's buttons and
// tabs, the events rows).
func TestNarrowGeometry(t *testing.T) {
	for _, size := range narrowSizes {
		for _, c := range narrowCases {
			t.Run(size.name+"-"+c.name, func(t *testing.T) {
				m := pressKeys(t, goldenModel(t, size.w, size.h), c.keys...)
				lines := viewLines(m)
				if len(lines) != size.h {
					t.Fatalf("%d rows, want %d", len(lines), size.h)
				}
				for i, ln := range lines {
					if w := ansi.StringWidth(ln); w != size.w {
						t.Errorf("row %d is %d cells, want %d: %q", i, w, size.w, ln)
					}
				}
				for i := 1; i < len(lines)-1; i++ {
					first, last := []rune(lines[i])[0], []rune(lines[i])[len([]rune(lines[i]))-1]
					if !strings.ContainsRune("│╭├╰", first) || !strings.ContainsRune("│╮┤╯", last) {
						t.Errorf("row %d has no panel border at its edges: %q", i, lines[i])
					}
				}
				hits := map[string]bool{}
				for _, h := range m.draw().hits {
					hits[h.id] = true
				}
				switch c.name {
				case "list":
					for _, id := range []string{"host:demo", "app:blog", "app:shop"} {
						if !hits[id] {
							t.Errorf("list: no hit %s", id)
						}
					}
				case "detail", "log", "ops":
					for _, id := range []string{"tab:detail", "tab:logs", "tab:ops"} {
						if want := strings.HasPrefix(id, "tab:"+c.name); want && !hits[id] {
							t.Errorf("%s: no tab hit %s", c.name, id)
						}
					}
				case "events":
					if !hits["pane:events"] {
						t.Error("events: no pane hit")
					}
				}
			})
		}
	}
}

// TestNarrowOnePanel: the body shows one panel at a time.
func TestNarrowOnePanel(t *testing.T) {
	for _, size := range narrowSizes {
		t.Run(size.name, func(t *testing.T) {
			list := strings.Join(viewLines(goldenModel(t, size.w, size.h)), "\n")
			detail := strings.Join(viewLines(pressKeys(t, goldenModel(t, size.w, size.h), "down", "enter")), "\n")
			events := strings.Join(viewLines(pressKeys(t, goldenModel(t, size.w, size.h), "e")), "\n")

			if !strings.Contains(list, "APPS") || strings.Contains(list, "EVENTS ·") || strings.Contains(list, "Detail") {
				t.Errorf("list screen shows other panels:\n%s", list)
			}
			if !strings.Contains(detail, "Detail") || strings.Contains(detail, "APPS") || strings.Contains(detail, "EVENTS ·") {
				t.Errorf("detail screen shows other panels:\n%s", detail)
			}
			if !strings.Contains(events, "EVENTS ·") || strings.Contains(events, "APPS") || strings.Contains(events, "Detail") {
				t.Errorf("events screen shows other panels:\n%s", events)
			}
			for _, screen := range []string{list, detail, events} {
				if top := strings.SplitN(screen, "\n", 2)[0]; !strings.Contains(top, "seagull") || strings.Contains(top, "live") {
					t.Errorf("top bar is not logo and screen chip only: %q", top)
				}
			}
		})
	}
}

// TestNarrowNavigation: enter opens the selected app's panel, esc goes back to
// the APPS list, e toggles EVENTS, and ←/→ still cycle the screen from the
// main panel.
func TestNarrowNavigation(t *testing.T) {
	m := goldenModel(t, 60, 24)
	if m.focus != focusSidebar {
		t.Fatalf("focus = %v at start, want the sidebar", m.focus)
	}
	m = pressKeys(t, m, "down", "enter")
	if m.focus != focusMain || m.selectedApp() != "blog" {
		t.Fatalf("enter: focus = %v, app %q; want main on blog", m.focus, m.selectedApp())
	}
	m = pressKeys(t, m, "esc")
	if m.focus != focusSidebar {
		t.Errorf("esc: focus = %v, want the sidebar", m.focus)
	}
	m = pressKeys(t, m, "e")
	if m.focus != focusEvents {
		t.Errorf("e: focus = %v, want events", m.focus)
	}
	m = pressKeys(t, m, "e")
	if m.focus != focusSidebar {
		t.Errorf("second e: focus = %v, want the sidebar", m.focus)
	}
	m = pressKeys(t, m, "enter", "right")
	if m.screen != "demo" {
		t.Errorf("right from the main panel: screen = %q, want demo", m.screen)
	}
}

// TestNarrowResizeKeepsSelection: crossing the 80-column line in either
// direction keeps the selected app and its panel's data.
func TestNarrowResizeKeepsSelection(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down")
	if got := m.selectedApp(); got != "blog" {
		t.Fatalf("selection = %q, want blog", got)
	}
	for _, size := range []struct{ w, h int }{{60, 24}, {79, 24}, {80, 24}, {120, 32}} {
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: size.w, Height: size.h})
		if got := m.selectedApp(); got != "blog" {
			t.Errorf("at %dx%d: selection = %q, want blog", size.w, size.h, got)
		}
	}
}

// TestNarrowTabRowScrolls: the tab row keeps icon and label and scrolls to
// the active tab, with ‹ and › where tabs are cut off.
func TestNarrowTabRowScrolls(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 40, 20), "down", "enter")
	hits := map[string]bool{}
	for _, h := range m.draw().hits {
		hits[h.id] = true
	}
	if !hits["tab:detail"] || !hits["tab:compose"] || hits["tab:host"] {
		t.Errorf("detail tab: hits %v, want the first tabs and not tab:host", hits)
	}
	if row := viewLines(m)[2]; !strings.Contains(row, "›") || strings.Contains(row, "‹") {
		t.Errorf("detail tab row: %q, want › only", row)
	}

	m = pressKeys(t, m, "5")
	hits = map[string]bool{}
	for _, h := range m.draw().hits {
		hits[h.id] = true
	}
	if !hits["tab:logs"] || hits["tab:detail"] {
		t.Errorf("log tab: hits %v, want tab:logs and not tab:detail", hits)
	}
	if row := viewLines(m)[2]; !strings.Contains(row, "‹") {
		t.Errorf("log tab row: %q, want ‹", row)
	}
}

// modalCases are the golden cases that open an overlay.
var modalCases = map[string]bool{"confirm": true, "actions": true, "keymap": true, "palette": true, "draft-seal": true, "draft-new": true, "draft-from": true, "draft-clashes": true, "draft-clashes-many": true, "draft-seal-clashes": true, "draft-seal-clashes-list": true,
	"preview-new": true, "preview-clashes": true, "preview-expiry": true, "preview-discard": true, "preview-sync-refused": true,
	"add-form": true, "add-checked": true, "add-refused": true, "add-adopts": true, "add-early-refusal": true, "remove-confirm": true,
	"git-interval": true}

// TestNarrowFooterMargin: every screen golden case keeps the footer's two-cell
// margin at the narrow sizes too.
func TestNarrowFooterMargin(t *testing.T) {
	for _, size := range narrowSizes {
		for _, c := range goldenCases {
			if modalCases[c.name] {
				continue // the dialogs' key lines: dialog_test.go
			}
			t.Run(fmt.Sprintf("%s-%s", size.name, c.name), func(t *testing.T) {
				m := pressKeys(t, goldenModel(t, size.w, size.h), c.keys...)
				lines := viewLines(m)
				foot := lines[len(lines)-1]
				lead := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimLeft(foot, " "))
				trail := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimRight(foot, " "))
				if lead < 2 || trail < 2 {
					t.Errorf("footer has %d leading and %d trailing blank cells, want at least 2: %q", lead, trail, foot)
				}
				checkFooterKeys(t, c.name, m, foot)
			})
		}
	}
}

// TestGoldenNarrow compares the narrow screens with their goldens (narrow-*).
func TestGoldenNarrow(t *testing.T) {
	for _, size := range narrowSizes[:2] {
		for _, c := range narrowCases {
			t.Run(size.name+"-"+c.name, func(t *testing.T) {
				m := pressKeys(t, goldenModel(t, size.w, size.h), c.keys...)
				goldenCompare(t, "narrow-"+size.name+"-"+c.name, size.w, stripANSI(m.View().Content)+"\n")
			})
		}
	}
}

// TestNarrowWidths: over every golden case, the narrow screens keep each row
// exactly the terminal width, overlays included.
func TestNarrowWidths(t *testing.T) {
	for _, size := range narrowSizes {
		for _, c := range goldenCases {
			t.Run(fmt.Sprintf("%s-%s", size.name, c.name), func(t *testing.T) {
				m := pressKeys(t, goldenModel(t, size.w, size.h), c.keys...)
				for i, ln := range viewLines(m) {
					if w := ansi.StringWidth(ln); w != size.w {
						t.Errorf("row %d is %d cells, want %d: %q", i, w, size.w, ln)
					}
				}
			})
		}
	}
}

// TestNarrowClickOpensPanel: a click on an app row opens its panel, since the
// APPS list is the whole screen there.
func TestNarrowClickOpensPanel(t *testing.T) {
	m := mustClickHit(t, goldenModel(t, 40, 20), "app:shop")
	if m.focus != focusMain || m.selectedApp() != "shop" {
		t.Errorf("click on shop: focus = %v, app %q; want main on shop", m.focus, m.selectedApp())
	}
}

// overlayNames are the overlays the footer and box tests open: the golden
// cases, and the event modal (eventModalModel).
var overlayNames = []string{"confirm", "actions", "keymap", "palette", "event"}

// overlayHints are the key hints each overlay shows, as "key label".
var overlayHints = map[string][]string{
	"confirm": {"y stop it", "esc keep it running", "esc cancel"},
	"actions": {"↑/↓ move", "enter run", "esc cancel"},
	"keymap":  {"/ search", "esc close"},
	"palette": {"↑/↓ move", "enter run", "esc close"},
	"event":   {"s sync again", "p previous", "p previous event", "enter open", "enter open the app", "j/k scroll", "esc close"},
}

// overlayText are text rows that must draw inside each overlay's box.
var overlayText = map[string][]string{
	"confirm": {"─ Stop blog on demo? ─", "y stop it   esc "},
	"actions": {"─ Actions · demo / blog ─", "r restart", "esc cancel"},
	"keymap":  {"─ Keys ─", "MOVE", "esc close"},
	"palette": {"─ Go to or run ─", "›", "esc close"},
	"event":   {"─ blog on demo · sync failed ─", "esc close"},
}

// overlayModel is the model with the named overlay open at w×h.
func overlayModel(t *testing.T, name string, w, h int) Model {
	t.Helper()
	if name == "event" {
		return eventModalModel(t, w, h)
	}
	for _, c := range goldenCases {
		if c.name == name {
			return goldenCaseModel(t, name, w, h)
		}
	}
	t.Fatalf("no golden case %q", name)
	return Model{}
}

// TestNarrowOverlayFooters: every overlay's keys (the last row inside a
// dialog) hold only whole hints, never a cut one, and keep esc.
func TestNarrowOverlayFooters(t *testing.T) {
	for _, size := range narrowSizes {
		for _, name := range overlayNames {
			t.Run(size.name+"-"+name, func(t *testing.T) {
				m := overlayModel(t, name, size.w, size.h)
				rows := cellGrid(m)
				x0, _, x1, y1 := findBox(t, name, m, rows)
				foot := strings.Join(rows[y1-1][x0+1:x1], "")
				lead := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimLeft(foot, " "))
				trail := ansi.StringWidth(foot) - ansi.StringWidth(strings.TrimRight(foot, " "))
				if lead < 2 || trail < 2 {
					t.Errorf("key line has %d leading and %d trailing blank cells, want at least 2: %q", lead, trail, foot)
				}
				want := map[string]bool{}
				for _, h := range overlayHints[name] {
					want[h] = true
				}
				for _, part := range strings.Split(strings.TrimSpace(foot), "   ") {
					if !want[part] {
						t.Errorf("hint %q is not a whole hint of %s: %q", part, name, foot)
					}
				}
				esc := func(h string) bool { return strings.HasPrefix(h, "esc ") && strings.Contains(foot, h) }
				if name != "keymap" && !slices.ContainsFunc(overlayHints[name], esc) {
					t.Errorf("key line lost esc: %q", foot)
				}
			})
		}
	}
}

// TestNarrowModalBoxes: at the narrow floor and the narrow sizes, every
// overlay's box is closed (╭ above ╰), sits between the top bar and the
// footer centred, and draws its title and keys.
func TestNarrowModalBoxes(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{{"40x16", 40, 16}, {"40x20", 40, 20}, {"60x24", 60, 24}}
	for _, size := range sizes {
		for _, name := range overlayNames {
			t.Run(size.name+"-"+name, func(t *testing.T) {
				m := overlayModel(t, name, size.w, size.h)
				rows := cellGrid(m)
				x0, top, x1, bottom := findBox(t, name, m, rows)
				above, below := top-1, (size.h-2)-bottom
				if d := above - below; d < -1 || d > 1 {
					t.Errorf("box not centred: %d rows above, %d below", above, below)
				}
				var box string
				for y := top; y <= bottom; y++ {
					box += strings.Join(rows[y][x0:x1+1], "") + "\n"
				}
				for _, text := range overlayText[name] {
					if !strings.Contains(box, text) {
						t.Errorf("box lost %q:\n%s", text, box)
					}
				}
			})
		}
	}
}

// TestNarrowFlash: a fresh message takes the screen chip's place in the
// narrow top bar, and the chip comes back when the message expires.
func TestNarrowFlash(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 40, 20), "T")
	if row := viewLines(m)[0]; !strings.Contains(row, "theme") || ansi.StringWidth(row) != 40 {
		t.Errorf("after T: top bar %q, want the theme message in 40 cells", row)
	}
	m.msgAt = time.Now().Add(-time.Minute)
	if row := viewLines(m)[0]; !strings.Contains(row, "Overview") || strings.Contains(row, "theme") {
		t.Errorf("after the message expired: top bar %q, want the Overview chip", row)
	}
}

// TestNarrowTopBarNamesOpenApp: with an app open and the dashboard hidden, the
// narrow top bar's screen chip shows the app; the Overview chip is back on the
// dashboard.
func TestNarrowTopBarNamesOpenApp(t *testing.T) {
	m := goldenModel(t, 40, 20)
	m = mustClickHit(t, m, "app:shop")
	row := viewLines(m)[0]
	if want := m.icons.App + " shop"; !strings.Contains(row, want) || strings.Contains(row, "Overview") {
		t.Errorf("app open: top bar %q, want %q and no Overview", row, want)
	}
	if ansi.StringWidth(row) != 40 {
		t.Errorf("app open: top bar is %d cells, want 40", ansi.StringWidth(row))
	}
	m = mustClickHit(t, m, "chip:overview")
	if row := viewLines(m)[0]; !strings.Contains(row, "Overview") {
		t.Errorf("dashboard: top bar %q, want the Overview chip", row)
	}
}

// TestNarrowTopBarFitsLongAppName: a long app name is cut with an ellipsis to
// the room the logo and the right-hand chip leave, so the bar stays w cells,
// the disconnected chip is still drawn and the chip's hit stays on screen.
func TestNarrowTopBarFitsLongAppName(t *testing.T) {
	const app = "a-really-long-compose-project-name-for-testing-truncation"
	backend := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}},
		[]model.AppStatus{{App: app, Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}})
	base := New(backend, context.Background(), Options{Theme: "macchiato"})
	cases := []struct {
		w            int
		disconnected bool
		cut          bool
	}{
		{40, false, true},
		{40, true, true},
		{60, false, true},
		{60, true, true},
		{79, false, false},
		{79, true, true},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%dx-disconnected-%v", c.w, c.disconnected), func(t *testing.T) {
			m := mustUpdate(t, base, tea.WindowSizeMsg{Width: c.w, Height: 20})
			m = mustUpdate(t, m, tickMsg(time.Now()))
			m = pressKeys(t, m, "down", "enter")
			m.disconnected = c.disconnected
			bar := m.narrowTopBar()
			row := stripANSI(bar.lines[0])
			if got := ansi.StringWidth(row); got != c.w {
				t.Errorf("top bar is %d cells, want %d: %q", got, c.w, row)
			}
			if has := strings.Contains(row, "disconnected"); has != c.disconnected {
				t.Errorf("disconnected chip shown = %v, want %v: %q", has, c.disconnected, row)
			}
			if has := strings.Contains(row, "…"); has != c.cut {
				t.Errorf("ellipsis shown = %v, want %v: %q", has, c.cut, row)
			}
			if !strings.Contains(row, "a-really") {
				t.Errorf("app name not shown at all: %q", row)
			}
			if len(bar.hits) != 1 || bar.hits[0].id != "chip:overview" {
				t.Fatalf("hits = %+v, want the screen chip only", bar.hits)
			}
			if h := bar.hits[0]; h.x < 0 || h.x+h.w > c.w {
				t.Errorf("chip hit [%d, %d) is off the %d-cell screen", h.x, h.x+h.w, c.w)
			}
		})
	}
}

// TestNarrowTopBarFitsLongHostName: on a host scope with no app open, a long
// host name is cut the same way: the bar stays w cells, the disconnected chip
// is drawn and the chip's hit is the drawn width.
func TestNarrowTopBarFitsLongHostName(t *testing.T) {
	const host = "a-really-long-host-name-for-testing-truncation-of-the-narrow"
	backend := fake.New([]model.HostPill{{Name: host, Transport: "mem"}}, nil)
	base := New(backend, context.Background(), Options{Theme: "macchiato"})
	cases := []struct {
		w            int
		disconnected bool
		cut          bool
	}{
		{40, false, true},
		{40, true, true},
		{60, false, true},
		{60, true, true},
		{79, false, false},
		{79, true, true},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%dx-disconnected-%v", c.w, c.disconnected), func(t *testing.T) {
			m := mustUpdate(t, base, tea.WindowSizeMsg{Width: c.w, Height: 20})
			m = mustUpdate(t, m, tickMsg(time.Now()))
			m.screen = host
			m.disconnected = c.disconnected
			bar := m.narrowTopBar()
			row := stripANSI(bar.lines[0])
			if got := ansi.StringWidth(row); got != c.w {
				t.Errorf("top bar is %d cells, want %d: %q", got, c.w, row)
			}
			if has := strings.Contains(row, "disconnected"); has != c.disconnected {
				t.Errorf("disconnected chip shown = %v, want %v: %q", has, c.disconnected, row)
			}
			if has := strings.Contains(row, "…"); has != c.cut {
				t.Errorf("ellipsis shown = %v, want %v: %q", has, c.cut, row)
			}
			if !strings.Contains(row, "a-really") {
				t.Errorf("host name not shown at all: %q", row)
			}
			if len(bar.hits) != 1 || bar.hits[0].id != "chip:host:"+host {
				t.Fatalf("hits = %+v, want the host chip only", bar.hits)
			}
			h := bar.hits[0]
			if h.x < 0 || h.x+h.w > c.w {
				t.Errorf("chip hit [%d, %d) is off the %d-cell screen", h.x, h.x+h.w, c.w)
			}
			if cut := stripANSI(ansi.Cut(bar.lines[0], h.x, h.x+h.w)); !strings.Contains(cut, "a-really") || strings.Contains(cut, "disconnected") {
				t.Errorf("hit covers %q, want the host chip only", cut)
			}
		})
	}
}

// TestKeymapListsNarrowEvents: the keymap names the e key that shows EVENTS
// on narrow screens.
func TestKeymapListsNarrowEvents(t *testing.T) {
	m := goldenModel(t, 60, 24)
	if rows := wholeKeys(m); !strings.Contains(rows, "e         events, on a narrow screen") {
		t.Errorf("no line for the narrow events key:\n%s", rows)
	}
}

// TestNarrowMoveStaysOnMain: k in main with a header selected and no app above it leaves main
// on the screen: APPS is not beside it to take the focus.
func TestNarrowMoveStaysOnMain(t *testing.T) {
	m := goldenModel(t, 60, 24)
	m.openApp(m.sidebarRows()[1].app, tabDiff)
	m = onMain(m)
	m.cursor = 0
	m.anchorCursor()
	if row := m.rowAt(0); !m.narrow() || row.app != "" || m.currentApp() == nil {
		t.Fatalf("narrow %v, on %+v", m.narrow(), row)
	}
	m.move(-1)
	if m.focus != focusMain || m.cursor != 0 {
		t.Errorf("focus %v, row %d", m.focus, m.cursor)
	}
}

// TestTooSmallTakesNoInput: with nothing but "too small" on the screen, keys, pastes and the
// wheel reach neither the app nor the dialog behind it. q and ctrl+c quit.
func TestTooSmallTakesNoInput(t *testing.T) {
	small := tea.WindowSizeMsg{Width: 38, Height: 12}
	big := tea.WindowSizeMsg{Width: 120, Height: 32}

	m := mustUpdate(t, pressKeys(t, goldenModel(t, 120, 32), "down"), small)
	if app := m.actionable(); app != "blog" || !m.tooSmall() {
		t.Fatalf("the cursor is on %q, too small %v; want blog on a screen that is", app, m.tooSmall())
	}
	m = pressKeys(t, m, "s", "down", "?", "ctrl+p")
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 5, Y: 5}))
	if n := testBackend(m).Syncs; n != 0 || len(m.ops) != 0 {
		t.Errorf("s ran %d syncs, operations %+v", n, m.ops)
	}
	if m.activeOverlay() != ovNone || m.actionable() != "blog" {
		t.Errorf("overlay %v, cursor on %q; want none, and blog", m.activeOverlay(), m.actionable())
	}
	for _, k := range []tea.KeyPressMsg{runeKey('q'), {Code: 'c', Mod: tea.ModCtrl}} {
		_, cmd := m.dispatchKey(k)
		if cmd == nil {
			t.Errorf("%s does not quit", k)
		} else if _, quit := cmd().(tea.QuitMsg); !quit {
			t.Errorf("%s does not quit", k)
		}
	}

	m = goldenCaseModel(t, "confirm", 120, 32)
	m = pressKeys(t, mustUpdate(t, m, small), "y")
	if m.confirm == nil || len(m.ops) != 0 {
		t.Errorf("y answered the hidden question: confirm %+v, operations %+v", m.confirm, m.ops)
	}
	if m = pressKeys(t, mustUpdate(t, m, big), "y"); m.confirm != nil || len(m.ops) != 1 {
		t.Errorf("y on a screen with room: confirm %+v, operations %+v", m.confirm, m.ops)
	}

	m = mustUpdate(t, uiModel(t, 120, 32, draftUI{kind: dkNew, host: "demo"}), small)
	if m = mustUpdate(t, m, tea.PasteMsg{Content: "pasted"}); m.draftUI.text != "" {
		t.Errorf("the hidden form took the paste: %q", m.draftUI.text)
	}
}

// TestTooSmallHoldsEnter: an enter held while the screen is too small does nothing on the
// first frame after it grows: nobody has read what the check found. Pressed anew it saves.
func TestTooSmallHoldsEnter(t *testing.T) {
	m := goldenModel(t, 120, 32)
	rec := &credRecorder{Backend: testBackend(m)}
	m.backend = rec
	m = pressKeys(t, credFormFill(t, m, credCanary), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkCredChecked {
		t.Fatalf("the check did not land: %+v", m.draftUI)
	}
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 38, Height: 12})
	m = pressKeys(t, waited(m, 2*settlePause), "enter")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	if m = pressKeys(t, m, "enter", "enter"); len(rec.saves) != 0 {
		t.Fatalf("the held enter saved %d times", len(rec.saves))
	}
	if pressKeys(t, waited(m, 2*settlePause), "enter"); len(rec.saves) != 1 {
		t.Errorf("a new enter saved %d times, want once", len(rec.saves))
	}
}

// TestTooSmallKeepsTypingStray: what is typed on for a prompt that closed by itself stays
// typing when the screen is too small for a while.
func TestTooSmallKeepsTypingStray(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down")
	m.strayUntil = m.now().Add(strayPause)
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 38, Height: 12})
	m = pressKeys(t, waited(m, strayPause*2/3), "x")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	if m = pressKeys(t, waited(m, strayPause*2/3), "s"); testBackend(m).Syncs != 0 {
		t.Error("a letter of the typing started a sync")
	}
}
