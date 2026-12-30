package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// ctrlP is the ctrl+p key press.
var ctrlP = tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl}

// typeText sends s one rune at a time, as typing does.
func typeText(t *testing.T, m Model, s string) Model {
	t.Helper()
	for _, r := range s {
		m = key(t, m, runeKey(r))
	}
	return m
}

// paletteLabels is the labels of the matched rows, in order.
func paletteLabels(m Model) []string {
	var out []string
	for _, r := range m.paletteRows() {
		out = append(out, r.item.label)
	}
	return out
}

// hasLabel reports whether labels holds want.
func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// TestPaletteOpensAndCloses: ctrl+p and : open the palette, esc closes it.
func TestPaletteOpensAndCloses(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	if m.palette == nil {
		t.Fatal("ctrl+p did not open the palette")
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.palette != nil {
		t.Fatal("esc did not close the palette")
	}
	m = key(t, m, runeKey(':'))
	if m.palette == nil {
		t.Fatal(": did not open the palette")
	}
}

// TestPaletteFiltersAndRunsJump: typing narrows the list, and enter runs the
// top row: the app jump selects the app and closes the palette.
func TestPaletteFiltersAndRunsJump(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "shop")
	if got := m.palette.query; got != "shop" {
		t.Fatalf("query = %q", got)
	}
	if labels := paletteLabels(m); len(labels) == 0 || labels[0] != "shop" {
		t.Fatalf("top row = %v, want shop first", labels)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.palette != nil {
		t.Error("enter did not close the palette")
	}
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("selected app = %q, want shop", got)
	}
}

// TestPaletteHostJump: a host's row opens the host's page.
func TestPaletteHostJump(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "demo")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.hostShown() || m.selectedHost() != "demo" {
		t.Errorf("host %q, tab %v, want demo's page", m.selectedHost(), m.tab)
	}
}

// TestPaletteOmitsDisabledActions: sync needs an app selected, so it is absent
// on the overview and listed once an app is selected.
func TestPaletteOmitsDisabledActions(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	if labels := paletteLabels(m); hasLabel(labels, "Sync: apply the changes") {
		t.Fatalf("disabled sync listed on the overview: %v", labels)
	}
	if labels := paletteLabels(m); !hasLabel(labels, "Use theme mocha") {
		t.Fatalf("theme entries missing: %v", labels)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // selects blog
	m = key(t, m, ctrlP)
	if labels := paletteLabels(m); !hasLabel(labels, "Sync: apply the changes") {
		t.Errorf("sync missing with an app selected: %v", labels)
	}
}

// TestPaletteThemeRunsFlavor: a theme entry sets that flavor directly.
func TestPaletteThemeRunsFlavor(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "theme mocha")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.opts.Theme != "mocha" {
		t.Errorf("theme = %q, want mocha", m.opts.Theme)
	}
}

// TestPaletteArrowsRunCursorRow: down and ctrl+n move the cursor over the
// matched rows; enter runs the row under it.
func TestPaletteArrowsRunCursorRow(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "use theme")
	for i := 0; i < 10 && paletteLabels(m)[m.palette.cur] != "Use theme mocha"; i++ {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if got := paletteLabels(m)[m.palette.cur]; got != "Use theme mocha" {
		t.Fatalf("cursor on %q, want theme mocha", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.opts.Theme != "mocha" {
		t.Errorf("theme = %q, want mocha", m.opts.Theme)
	}
}

// TestPaletteClickRunsRow: a click on a row runs it and closes the palette.
func TestPaletteClickRunsRow(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "shop")
	m = mustClickHit(t, m, "palette:0")
	if m.palette != nil {
		t.Error("click did not close the palette")
	}
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("selected app = %q, want shop", got)
	}
}

// TestPaletteNoMatch: a query that matches nothing runs nothing and keeps the
// palette open.
func TestPaletteNoMatch(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "zzqx")
	if n := len(m.paletteRows()); n != 0 {
		t.Fatalf("%d rows match zzqx", n)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.palette == nil {
		t.Error("enter with no match closed the palette")
	}
}

// TestPaletteBackspaceEditsQuery: backspace drops the last rune.
func TestPaletteBackspaceEditsQuery(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = typeText(t, m, "shx")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := m.palette.query; got != "sh" {
		t.Errorf("query = %q, want sh", got)
	}
}

// paletteTo presses down until the cursor is on the row labelled want.
func paletteTo(t *testing.T, m Model, want string) Model {
	t.Helper()
	for i := 0; i < 80; i++ {
		rows := m.paletteRows()
		if len(rows) > 0 && rows[max(0, m.paletteCursor(rows))].item.label == want {
			return m
		}
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	t.Fatalf("cursor never reached %q", want)
	return m
}

// TestPaletteListsOnlyTitledCommands: keys, navigation and the palette key
// itself are not rows; titled commands are.
func TestPaletteListsOnlyTitledCommands(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	labels := paletteLabels(m)
	for _, unwanted := range []string{"up and down", "a page up or down", "next panel", "fold, unfold a host", "go to an app or run a command"} {
		if hasLabel(labels, unwanted) {
			t.Errorf("navigation or key %q listed: %v", unwanted, labels)
		}
	}
	for _, wanted := range []string{"Quit", "Show the keys", "Switch to the next theme", "Turn the mouse on or off", "Make the sidebar narrower", "Make the sidebar wider"} {
		if !hasLabel(labels, wanted) {
			t.Errorf("command %q missing: %v", wanted, labels)
		}
	}
}

// TestPaletteDirectionalEntriesRunTheirDirection: each sidebar and events
// height entry steps the size in its own direction.
func TestPaletteDirectionalEntriesRunTheirDirection(t *testing.T) {
	cases := []struct {
		label string
		size  func(Model) int
		dir   int
	}{
		{"Make the sidebar wider", func(m Model) int { return m.sidebarW }, 1},
		{"Make the sidebar narrower", func(m Model) int { return m.sidebarW }, -1},
		{"Make the panels below taller", func(m Model) int { return m.evHeightIdx }, 1},
		{"Make the panels below shorter", func(m Model) int { return m.evHeightIdx }, -1},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			m := newTestModel(t)
			before := c.size(m)
			m = key(t, m, ctrlP)
			m = typeText(t, m, c.label)
			if labels := paletteLabels(m); len(labels) == 0 || labels[0] != c.label {
				t.Fatalf("top row = %v, want %s first", labels, c.label)
			}
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if got := c.size(m) - before; got != c.dir {
				t.Errorf("size changed by %d, want %d", got, c.dir)
			}
		})
	}
}

// TestPaletteCursorFollowsItsCommand: when a reconcile starts and the busy
// app's sync, refresh, actions and pause drop out, the cursor stays on its
// command, so enter runs the command the cursor was on.
func TestPaletteCursorFollowsItsCommand(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // selects blog
	m = key(t, m, ctrlP)
	m = paletteTo(t, m, "shop")
	b := testBackend(m)
	for i := range b.Apps {
		if b.Apps[i].App == "blog" {
			b.Apps[i].InFlight = true
		}
	}
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if labels := paletteLabels(m); hasLabel(labels, "Sync: apply the changes") {
		t.Fatalf("busy app still offers sync: %v", labels)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("selected app = %q, want shop (the cursor's command)", got)
	}
}

// TestPaletteRunsNothingWhenRowGone: when the cursor's row leaves the list, enter
// runs no other row: the palette closes and a message says so.
func TestPaletteRunsNothingWhenRowGone(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = paletteTo(t, m, "shop")
	b := testBackend(m)
	kept := b.Apps[:0:0]
	for _, a := range b.Apps {
		if a.App != "shop" {
			kept = append(kept, a)
		}
	}
	b.Apps = kept
	m = mustUpdate(t, m, tickMsg(time.Now()))
	rows := m.paletteRows()
	if hasLabel(paletteLabels(m), "shop") {
		t.Fatal("shop still listed after it left the snapshot")
	}
	if c := m.paletteCursor(rows); c != -1 {
		t.Fatalf("the cursor went to row %d", c)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.palette != nil || m.selectedApp() == "shop" || stripANSI(m.msg) != "✗ shop cannot run now: nothing was run" {
		t.Errorf("enter: palette open %v, app %q, message %q", m.palette != nil, m.selectedApp(), stripANSI(m.msg))
	}
}

// TestPaletteBoxHeightSteadyWithNoMatch: a query that matches nothing keeps
// the box as tall as a full list, so it does not jump while typing.
func TestPaletteBoxHeightSteadyWithNoMatch(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	full := len(openBox(t, m).lines)
	m = typeText(t, m, "zzqx")
	if got := len(openBox(t, m).lines); got != full {
		t.Errorf("box is %d rows with no match, %d with a full list", got, full)
	}
}

// TestFooterAdvertisesPalette: the footer lists the palette key on the overview.
func TestFooterAdvertisesPalette(t *testing.T) {
	m := newTestModel(t)
	if !strings.Contains(stripANSI(m.View().Content), "^p palette") {
		t.Error("footer has no ^p palette hint")
	}
}

// paletteOn is the palette opened at w×h with the sidebar on app ("" the Overview).
func paletteOn(t *testing.T, w, h int, app string) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	if app != "" {
		m.selectApp(app)
		m.focus = focusSidebar
	}
	return key(t, m, ctrlP)
}

// paletteText is the palette's lines without the frame.
func paletteText(t *testing.T, m Model) []string {
	t.Helper()
	var out []string
	for _, ln := range openBox(t, m).lines {
		out = append(out, strings.TrimSpace(strings.Trim(stripANSI(ln), "│ ")))
	}
	return out
}

// TestPaletteGroups: the groups have names in a fixed order with no query, the selected
// app's commands first; without a selected app its group is left out.
func TestPaletteGroups(t *testing.T) {
	heads := func(m Model) (out []string) {
		for _, l := range m.paletteLines(m.paletteRows()) {
			if l.head != "" {
				out = append(out, l.head)
			}
		}
		return out
	}
	if got, want := heads(paletteOn(t, 154, 87, "blog")), []string{"ON blog, THE SELECTED APP", "GO TO", "NEW", "SEAGULL", "SCREEN"}; !slices.Equal(got, want) {
		t.Errorf("on blog: %q, want %q", got, want)
	}
	if got, want := heads(paletteOn(t, 154, 87, "")), []string{"GO TO", "NEW", "SEAGULL", "SCREEN"}; !slices.Equal(got, want) {
		t.Errorf("on the Overview: %q, want %q", got, want)
	}
	// The group of the best match is first, though SCREEN is the last by itself.
	m := typeText(t, paletteOn(t, 154, 87, "blog"), "quit")
	if got := heads(m); got[0] != "SCREEN" || paletteLabels(m)[0] != "Quit" {
		t.Errorf("quit: groups %q, first row %q", got, paletteLabels(m)[0])
	}
}

// TestPaletteMatchesState: a word of the state column matches too, below every name.
func TestPaletteMatchesState(t *testing.T) {
	named := paletteItem{label: "seashore", state: "host · connected"}
	onHost := paletteItem{label: "ledger", state: "seashore · synced"}
	a, okA := paletteMatch("seashore", named)
	b, okB := paletteMatch("seashore", onHost)
	if !okA || !okB || a.score <= b.score {
		t.Errorf("name %d %v, state %d %v; want both, the name higher", a.score, okA, b.score, okB)
	}
	if _, ok := paletteMatch("ledger sync", onHost); !ok {
		t.Error("words of the name and the state do not match together")
	}
	if _, ok := paletteMatch("ledger paused", onHost); ok {
		t.Error("a word that is nowhere matches")
	}
}

// TestPaletteKeepsItsApp: the commands are for the app that was selected when the palette
// opened. When the selection moves, enter on one runs nothing, on no app.
func TestPaletteKeepsItsApp(t *testing.T) {
	for name, change := range map[string]func(Model) Model{
		"another is selected": func(m Model) Model { m.selectApp("shop"); return m },
		"it left the config": func(m Model) Model {
			b := testBackend(m)
			b.Apps = slices.DeleteFunc(slices.Clone(b.Apps), func(a model.AppStatus) bool { return a.App == "blog" })
			return m
		},
	} {
		m := paletteTo(t, paletteOn(t, 120, 32, "blog"), "Sync: apply the changes")
		m = mustUpdate(t, change(m), tickMsg(time.Now()))
		for _, it := range m.paletteItems() {
			if it.onApp {
				t.Errorf("%s: %q is still listed", name, it.label)
			}
		}
		m = pressKeys(t, m, "enter")
		if got, want := stripANSI(m.msg), "✗ blog is not the selected app any more: nothing was run"; m.palette != nil || got != want {
			t.Errorf("%s: open %v, message %q, want %q", name, m.palette != nil, got, want)
		}
		if len(m.busy) != 0 || len(m.ops) != 0 {
			t.Errorf("%s: something ran: busy %v, ops %v", name, m.busy, m.ops)
		}
	}
}

// TestPaletteTellsAppsApart: two apps of one name are told apart by the host column, and
// next to the name where that column has no room.
func TestPaletteTellsAppsApart(t *testing.T) {
	for _, w := range []int{120, 60, 40} {
		m := multiModel(t, w, 32, false)
		names := map[string][]string{}
		for i := range m.snap.Apps {
			a := m.snap.Apps[i]
			names[m.label(a.App)] = append(names[m.label(a.App)], m.hostName(a.Host))
		}
		tested := false
		for name, hosts := range names {
			if len(hosts) < 2 || hosts[0] == hosts[1] {
				continue
			}
			tested = true
			text := strings.Join(paletteText(t, typeText(t, key(t, m, ctrlP), name)), "\n")
			for _, host := range hosts {
				if !strings.Contains(text, host) {
					t.Errorf("%d cells: no row of %s says %s:\n%s", w, name, host, text)
				}
			}
		}
		if !tested {
			t.Fatal("the fixture has no two apps of one name")
		}
	}
}

// TestPaletteHeight: the list is as tall as what it opened with, at most paletteList
// lines and the screen's room, and keeps that while typing.
func TestPaletteHeight(t *testing.T) {
	for _, size := range []struct{ w, h int }{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}, {40, 16}} {
		m := paletteOn(t, size.w, size.h, "blog")
		box := openBox(t, m)
		if m.paletteShown() > paletteList || len(box.lines) > size.h-2 || box.w > min(paletteW, size.w-dialogMargin) {
			t.Errorf("%v: %d lines in a box of %dx%d", size, m.paletteShown(), box.w, len(box.lines))
		}
		if size.h == 87 && m.paletteShown() != paletteList {
			t.Errorf("%v: %d lines, want %d", size, m.paletteShown(), paletteList)
		}
		for _, q := range []string{"b", "l", "zzz"} {
			if m = typeText(t, m, q); len(openBox(t, m).lines) != len(box.lines) {
				t.Errorf("%v: typing %q changed the height %d to %d", size, m.palette.query, len(box.lines), len(openBox(t, m).lines))
			}
		}
	}
}

// TestPaletteNarrowDropsState: with no room for it the state column goes, not the names.
func TestPaletteNarrowDropsState(t *testing.T) {
	state := func(w int) bool {
		return strings.Contains(strings.Join(paletteText(t, typeText(t, paletteOn(t, w, 24, ""), "shop")), "\n"), "demo ·")
	}
	if !state(80) || state(60) || state(40) {
		t.Errorf("state shown: 80 %v, 60 %v, 40 %v; want only at 80", state(80), state(60), state(40))
	}
}

// TestPaletteHasEveryCommand: each command that the sidebar's menu had, and the screens
// that H and L stepped over, is a row.
func TestPaletteHasEveryCommand(t *testing.T) {
	ids := func(m Model) (out []string) {
		for _, it := range m.paletteItems() {
			out = append(out, it.id)
		}
		return out
	}
	app := ids(paletteOn(t, 120, 32, "blog"))
	for _, id := range []string{"sync:s", "refresh:r", "actions:a", "pause:P", "autosync:A", "git-interval:i", "app-remove:X",
		"tab-activity:2", "tab-diff:3", "tab-logs:5", "tab-compose:6", "draft-new:n", "draft-from-app:F", "preview-new:W", "app-add:I",
		"overview:0", "view-docker:d", "updates:U", "orphans:o", "tab-ops:5", "creds:C", "setup:,", "filter:/", "status-filter:f",
		"theme:T", "mouse:m", "keymap:?", "quit:q", "sidebar-narrower:[", "sidebar-wider:]", "events-shorter:-", "events-taller:+"} {
		if !slices.Contains(app, "cmd:"+id) {
			t.Errorf("on an app: no row %s", id)
		}
	}
	for _, id := range []string{"screen:demo", "screen:seashore", "serious"} {
		if !slices.Contains(app, id) {
			t.Errorf("no row %s", id)
		}
	}
	draft := ids(key(t, barStates["draft"](t, 120, 32), ctrlP))
	for _, id := range []string{"draft-edit:e", "draft-seal:S", "draft-autosync:A", "draft-discard:D"} {
		if !slices.Contains(draft, "cmd:"+id) {
			t.Errorf("on a draft: no row %s: %v", id, draft)
		}
	}
}

// TestPaletteScreenRow: a screen's row shows that host's screen.
func TestPaletteScreenRow(t *testing.T) {
	m := pressKeys(t, paletteTo(t, paletteOn(t, 120, 32, ""), "Show only seashore"), "enter")
	if m.screen != "seashore" {
		t.Errorf("screen %q, want seashore", m.screen)
	}
}

// TestPaletteFromTheKeyBar: a click on ^p opens the palette and one on ? the keys, on a
// narrow screen too, where the bar has room for few keys.
func TestPaletteFromTheKeyBar(t *testing.T) {
	for _, size := range []struct{ w, h int }{{120, 32}, {80, 24}, {60, 24}, {40, 16}} {
		for _, name := range []string{"overview", "app", "draft"} {
			if name == "draft" && size.w == 80 {
				continue // the draft's own keys take the room
			}
			t.Run(fmt.Sprintf("%dx%d-%s", size.w, size.h, name), func(t *testing.T) {
				m := barStates[name](t, size.w, size.h)
				if got := mustClickHit(t, m, "bar:palette"); got.palette == nil {
					t.Error("^p did not open the palette")
				}
				if got := mustClickHit(t, m, "bar:keys"); !got.keymap {
					t.Error("? did not open the keys")
				}
			})
		}
	}
}

// TestMenuAndScreenKeysAreGone: M and H do nothing, L only follows a log, m still turns
// the mouse on and off.
func TestMenuAndScreenKeysAreGone(t *testing.T) {
	m := goldenModel(t, 120, 32)
	for _, k := range []string{"M", "H", "L"} {
		if s := m.shortcutFor(k); s != nil {
			t.Errorf("%s runs %s", k, s.id)
		}
		if got := pressKeys(t, m, k); got.screen != m.screen || got.View().Content != m.View().Content {
			t.Errorf("%s changed the screen", k)
		}
	}
	if got := pressKeys(t, m, "m"); got.mouseOn == m.mouseOn {
		t.Error("m did not toggle the mouse")
	}
}

// enterOpens is a palette row that opens a dialog where enter acts, on an app where it is
// listed.
var enterOpens = []struct{ app, row string }{
	{"shop", "Restart, stop or pause …"},
	{"gitea", "Turn auto-sync on or off"},
	{"blog", "Draft a copy of this app"},
}

// TestPaletteDropsTheNextEnter: an enter that comes right after the one that ran a row does
// nothing in what the row opened, and starts the pause again; after a pause it acts.
func TestPaletteDropsTheNextEnter(t *testing.T) {
	for _, c := range enterOpens {
		t.Run(c.row, func(t *testing.T) {
			open := pressKeys(t, paletteTo(t, paletteOn(t, 120, 32, c.app), c.row), "enter")
			was := open.dialogStep()
			if was.overlay == ovNone || was.overlay == ovPalette {
				t.Fatalf("the row opened %+v", was)
			}
			m := open
			for range 3 { // each is within the pause from the one before it, not from the first
				m = pressKeys(t, waited(m, settlePause-time.Millisecond), "enter")
				if m.dialogStep() != was || len(m.ops) != 0 {
					t.Fatalf("a held enter acted: %+v, ops %+v", m.dialogStep(), m.ops)
				}
			}
			if m = pressKeys(t, waited(m, settlePause), "enter"); len(m.ops) != 1 {
				t.Errorf("after the pause enter ran %d operations, want 1", len(m.ops))
			}
		})
	}
}

// TestPaletteEnterPauseEnds: another key works at once, and ends the pause.
func TestPaletteEnterPauseEnds(t *testing.T) {
	open := pressKeys(t, paletteTo(t, paletteOn(t, 120, 32, "shop"), enterOpens[0].row), "enter")
	moved := pressKeys(t, open, "j")
	if moved.actionsCur == open.actionsCur {
		t.Fatal("j did not move the cursor")
	}
	if m := pressKeys(t, moved, "k", "enter"); len(m.ops) != 1 || m.ops[0].verb != "restart" {
		t.Errorf("enter after another key: ops %+v, want a restart", m.ops)
	}
}

// TestPaletteClickHoldsEnter: a click on a row holds the next enter as enter on it does.
func TestPaletteClickHoldsEnter(t *testing.T) {
	m := typeText(t, paletteOn(t, 120, 32, "shop"), enterOpens[0].row)
	m = pressKeys(t, mustClickHit(t, m, "palette:0"), "enter")
	if !m.actionsOpen || len(m.ops) != 0 {
		t.Errorf("actions open %v, ops %+v; want the enter dropped", m.actionsOpen, m.ops)
	}
}

// TestPaletteDoubleClick: the second of a double click on a row does nothing, wherever it
// lands; after the pause a click works.
func TestPaletteDoubleClick(t *testing.T) {
	m := typeText(t, paletteOn(t, 120, 32, "shop"), enterOpens[0].row)
	m = mustClickHit(t, m, "palette:0")
	if !m.actionsOpen {
		t.Fatal("the click did not open the actions")
	}
	var row string
	for _, h := range m.draw().hits {
		if strings.HasPrefix(h.id, "action:") {
			row = h.id
			break
		}
	}
	if got := mustClickHit(t, m, row); len(got.ops) != 0 || !got.actionsOpen {
		t.Errorf("the second click ran %+v", got.ops)
	}
	if got := mustClickHit(t, waited(m, settlePause), row); got.actionsOpen {
		t.Error("a click after the pause did nothing")
	}
	m = mustClickHit(t, typeText(t, paletteOn(t, 120, 32, "shop"), enterOpens[0].row), "dlgkey:enter")
	if got := mustClickHit(t, m, row); !m.actionsOpen || !got.actionsOpen {
		t.Error("the second click on \"enter run\" ran an action")
	}
}

// TestPasteEndsTheEnterPause: a pasted value is input as typed text is, so the enter after it works.
func TestPasteEndsTheEnterPause(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.holdEnter()
	m = mustUpdate(t, m, tea.PasteMsg{Content: "x"})
	if m.now().Before(m.enterUntil) {
		t.Error("a paste did not end the pause")
	}
}

// TestPaletteHoldsEnterOnAPage: the pause holds on a page that a row opened, and after a row
// that could not run.
func TestPaletteHoldsEnterOnAPage(t *testing.T) {
	m := pressKeys(t, typeText(t, paletteOn(t, 120, 32, ""), "shop"), "enter")
	if m.currentApp() == nil || m.currentApp().App != "shop" {
		t.Fatal("enter did not open shop")
	}
	if got := pressKeys(t, m, "enter"); inContainer(got) {
		t.Error("the second enter opened the container")
	}
	if got := pressKeys(t, waited(m, settlePause), "enter"); !inContainer(got) {
		t.Error("after the pause enter did not open the container")
	}

	gone := paletteTo(t, paletteOn(t, 120, 32, "blog"), "Sync: apply the changes")
	gone.selectApp("shop")
	gone.focus = focusMain
	gone = pressKeys(t, gone, "enter", "enter")
	if gone.palette != nil || inContainer(gone) {
		t.Errorf("palette open %v, container open %v; want the second enter dropped", gone.palette != nil, inContainer(gone))
	}
}

// TestEnterHoldsTheNextInADialog: an enter that opens a dialog, or takes one to another
// step, holds the next. One opened by another key takes enter at once.
func TestEnterHoldsTheNextInADialog(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "tab", "tab", "enter", "enter")
	if m.eventModal == nil {
		t.Error("a doubled enter on an event went on to its app")
	}
	list := goldenCaseModel(t, "draft-seal-clashes-list", 120, 32)
	list.draftUI.text, list.draftUI.preview.Token, list.draftUI.preview.Error = "first", "tok", "" // nothing stops the seal
	seal := pressKeys(t, list, "enter")
	if seal.draftUI == nil || seal.draftUI.kind != dkSealPreview {
		t.Fatalf("enter on the clashes went to %+v", seal.draftUI)
	}
	if got := pressKeys(t, seal, "enter"); got.draftUI == nil || len(got.ops) != len(list.ops) {
		t.Error("a doubled enter on the clashes sealed the draft")
	}
	if got := pressKeys(t, waited(seal, settlePause), "enter"); len(got.ops) == len(list.ops) && !got.draftUI.loading {
		t.Error("enter after the pause did not seal")
	}
	// A dialog that waited for the keys opens on the enter that frees them.
	held := typeText(t, pressKeys(t, goldenModel(t, 120, 32), "/"), "blog")
	held.openDraftUI(&draftUI{kind: dkClashes, draft: "ledger", clashes: goldenCreateClashes()})
	if held = pressKeys(t, held, "enter"); held.draftUI == nil {
		t.Fatal("the waiting list did not open")
	}
	if pressKeys(t, held, "enter").draftUI == nil {
		t.Error("a doubled enter closed a list that nobody read")
	}
	app := goldenModel(t, 120, 32)
	app.selectApp("shop")
	if m = pressKeys(t, app, "a", "enter"); len(m.ops) != 1 {
		t.Errorf("a, enter ran %d operations, want 1", len(m.ops))
	}
}

// TestPaletteSelectsTheFirstMatch: a row that comes after "nothing matches" gets the cursor,
// so enter runs it.
func TestPaletteSelectsTheFirstMatch(t *testing.T) {
	m := typeText(t, paletteOn(t, 120, 32, ""), "zebra")
	if n := len(m.paletteRows()); n != 0 {
		t.Fatalf("%d rows match zebra", n)
	}
	b := testBackend(m)
	b.Apps = append(slices.Clone(b.Apps), model.AppStatus{App: "zebra", Host: "demo", Sync: model.SyncSynced})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := m.paletteCursor(m.paletteRows()); got != 0 {
		t.Fatalf("the cursor is on row %d, want 0", got)
	}
	if m = pressKeys(t, m, "enter"); m.palette != nil || m.selectedApp() != "zebra" {
		t.Errorf("enter: palette open %v, app %q, want zebra", m.palette != nil, m.selectedApp())
	}
}

// TestPaletteWheel: a notch of the wheel moves the cursor by a row.
func TestPaletteWheel(t *testing.T) {
	m := paletteOn(t, 120, 32, "blog")
	if m = wheel(t, wheel(t, m, tea.MouseWheelDown), tea.MouseWheelDown); m.palette.cur != 2 {
		t.Errorf("two notches down: row %d, want 2", m.palette.cur)
	}
	if m = wheel(t, m, tea.MouseWheelUp); m.palette.cur != 1 {
		t.Errorf("a notch up: row %d, want 1", m.palette.cur)
	}
}

// TestPalettePages: pgdown and pgup move the cursor by the lines shown.
func TestPalettePages(t *testing.T) {
	m := paletteOn(t, 80, 24, "blog")
	shown := m.paletteShown()
	if m = key(t, m, kPgDown); m.palette.cur != shown {
		t.Errorf("pgdown: row %d, want %d", m.palette.cur, shown)
	}
	if m = pressKeys(t, m, "down"); m.palette.cur != shown+1 {
		t.Fatalf("down: row %d", m.palette.cur)
	}
	if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp}); m.palette.cur != 1 {
		t.Errorf("pgup: row %d, want 1", m.palette.cur)
	}
}

// TestPaletteShowsTheGroupsName: back up on the first row of a group its name shows too.
func TestPaletteShowsTheGroupsName(t *testing.T) {
	m := paletteOn(t, 80, 24, "blog")
	for range 3 {
		m = key(t, m, kPgDown)
	}
	if text := strings.Join(paletteText(t, m), "\n"); strings.Contains(text, "THE SELECTED APP") {
		t.Fatalf("the first group is still in view:\n%s", text)
	}
	for m.palette.cur > 0 {
		m = pressKeys(t, m, "up")
	}
	if text := strings.Join(paletteText(t, m), "\n"); !strings.Contains(text, "ON blog, THE SELECTED APP") {
		t.Errorf("the group's name is out of view:\n%s", text)
	}
}

// TestPaletteCountsItsRows: the border says which rows show, when not all do.
func TestPaletteCountsItsRows(t *testing.T) {
	border := func(m Model) string {
		lines := openBox(t, m).lines
		return stripANSI(lines[len(lines)-1])
	}
	m := paletteOn(t, 80, 24, "")
	rows := 0 // in the window, whose first line is a group's name
	for _, l := range m.paletteLines(m.paletteRows())[:m.paletteShown()] {
		rows += btoi(l.row >= 0)
	}
	if want := fmt.Sprintf("1-%d/%d", rows, len(m.paletteRows())); !strings.Contains(strings.ReplaceAll(border(m), "–", "-"), want) {
		t.Errorf("border %q, want %s", border(m), want)
	}
	if m = typeText(t, m, "quit"); strings.Contains(border(m), "/") {
		t.Errorf("all rows show, and the border counts them: %q", border(m))
	}
}

// TestPaletteFromAPanelOfThePage: with EVENTS focused over an app's page the palette has the
// app's commands.
func TestPaletteFromAPanelOfThePage(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter")
	m.focus = focusEvents
	m = key(t, m, ctrlP)
	for _, want := range []string{"Sync: apply the changes", "Remove from seagull"} {
		if !hasLabel(paletteLabels(m), want) {
			t.Errorf("%q is not listed", want)
		}
	}
}

// TestPaletteKeyColumn: a row shows its key only where that key does the same from here.
func TestPaletteKeyColumn(t *testing.T) {
	keyOf := func(m Model, id string) string {
		for _, it := range m.paletteItems() {
			if it.id == id {
				return it.key
			}
		}
		t.Fatalf("no row %s", id)
		return ""
	}
	app := key(t, pressKeys(t, goldenModel(t, 120, 32), "down", "enter"), ctrlP)
	if log, ops := keyOf(app, "cmd:tab-logs:5"), keyOf(app, "cmd:tab-ops:5"); log != "5" || ops != "" {
		t.Errorf("on an app: its log has key %q, all operations %q; want 5 and none", log, ops)
	}
	if ops := keyOf(paletteOn(t, 120, 32, ""), "cmd:tab-ops:5"); ops != "5" {
		t.Errorf("on the Overview all operations has key %q, want 5", ops)
	}
}

// TestPaletteMarksTheMatch: the letters that match are bold in the accent colour, the others
// in the text's.
func TestPaletteMarksTheMatch(t *testing.T) {
	m := typeText(t, paletteOn(t, 120, 32, ""), "sho")
	rl, seg := r(m.opts.Theme), lipgloss.NewStyle()
	line := m.paletteRowLine(m.paletteRows()[0], false, false, 80)
	hit, rest := seg.Foreground(rl.Accent).Bold(true), seg.Foreground(rl.Text).Bold(false)
	if want := hit.Render("s") + hit.Render("h") + hit.Render("o") + rest.Render("p"); !strings.Contains(line, want) {
		t.Errorf("row %q, want %q in it", line, want)
	}
}

// TestPaletteStateWords: what the state column says.
func TestPaletteStateWords(t *testing.T) {
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	b.Hosts[1].Unreachable = true
	b.Apps[0].Health = model.HealthDegraded
	b.Apps[1].Updates = []model.ServiceUpdate{{}}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.orphansRead, m.orphans = true, make([]model.Orphan, 2)
	m.screen = "demo"
	state := map[string]string{}
	for _, it := range key(t, m, ctrlP).paletteItems() {
		state[it.id] = it.state
	}
	for id, want := range map[string]string{
		"app:blog":              "degraded",
		"app:shop":              "newer image",
		"host:demo":             "host · connected",
		"host:seashore":         "host · unreachable",
		"cmd:orphans:o":         "2 found",
		"cmd:updates:U":         "1 newer image",
		"screen:demo":           "on now",
		"screen:seashore":       "",
		"theme:" + m.opts.Theme: "on now",
	} {
		if got := state[id]; got != want && (want == "" || !strings.Contains(got, want)) {
			t.Errorf("%s: state %q, want %q", id, got, want)
		}
	}
}

// TestPaletteNoTallerThanItsRows: with room for more the list ends at its last row.
func TestPaletteNoTallerThanItsRows(t *testing.T) {
	m := pressKeys(t, bareModel(t, 0), "d")
	m = key(t, mustUpdate(t, m, tea.WindowSizeMsg{Width: 154, Height: 87}), ctrlP)
	n := len(m.paletteLines(m.paletteRows()))
	if n >= paletteList {
		t.Fatalf("%d lines: the fixture has no short list", n)
	}
	if got := m.paletteShown(); got != n {
		t.Errorf("%d lines shown, want %d", got, n)
	}
}
