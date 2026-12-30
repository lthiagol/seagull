package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// keysText is the open Keys dialog, stripped.
func keysText(t *testing.T, m Model) string {
	t.Helper()
	return stripANSI(strings.Join(openBox(t, m).lines, "\n"))
}

// wholeKeys is every row of the Keys dialog, those out of view too.
func wholeKeys(m Model) string {
	return stripANSI(strings.Join(m.keysDialog().body.b.lines, "\n"))
}

// TestKeysListTheWholeTable: every key of the table is written on a line of the dialog, with
// its text, and each line comes from the table.
func TestKeysListTheWholeTable(t *testing.T) {
	// Second keys of an entry, left out to keep the lines short.
	leftOut := map[string]string{"shift+tab": "tab the other way", "ctrl+c": "every terminal has it"}
	written := map[string]string{"up": "↑", "down": "↓", "left": "←", "right": "→", "pgdown": "pgdn", "ctrl+p": "^p"}
	m := pressKeys(t, goldenModel(t, 310, 87), "?")
	all := wholeKeys(m)
	from := map[*shortcut]bool{}
	for _, g := range keyGroups {
		if !strings.Contains(all, g) {
			t.Errorf("no group %s", g)
		}
		for _, l := range keyLines(g) {
			if !strings.Contains(all, l.shown()) || !strings.Contains(all, l.desc) {
				t.Errorf("the line %q %q is not in the dialog, or is cut", l.shown(), l.desc)
			}
			for _, s := range l.from {
				from[s] = true
				for _, k := range s.keys {
					name := k
					if w := written[k]; w != "" {
						name = w
					}
					if leftOut[k] == "" && !strings.Contains(l.shown(), name) {
						t.Errorf("%s: the key %s is not on its line %q", s.id, k, l.shown())
					}
				}
			}
		}
	}
	for i := range keymap {
		if !from[&keymap[i]] {
			t.Errorf("%s (%v) is in no group", keymap[i].id, keymap[i].keys)
		}
	}
}

// TestKeysOfTheDockerView: the table names the keys the Docker view reads itself, and no
// others.
func TestKeysOfTheDockerView(t *testing.T) {
	var table []string
	for i := range keymap {
		if s := &keymap[i]; s.run == nil && s.id != "back" {
			table = append(table, s.keys...)
		}
	}
	m := pressKeys(t, goldenModel(t, 120, 32), "d")
	keys := append([]string{}, table...)
	for r := '!'; r <= '~'; r++ {
		keys = append(keys, string(r))
	}
	for _, k := range keys {
		msg := runeKey([]rune(k)[0])
		if code, ok := map[string]rune{"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight, "enter": tea.KeyEnter, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown}[k]; ok {
			msg = tea.KeyPressMsg{Code: code}
		}
		at := m
		read, _ := at.handleDockerKey(msg.String())
		if read != slices.Contains(table, k) {
			t.Errorf("%s: read by the Docker view %v, in the table %v", k, read, slices.Contains(table, k))
		}
	}
}

// works is whether the line desc of group is bright on m.
func works(t *testing.T, m Model, group, desc string) bool {
	t.Helper()
	for _, l := range keyLines(group) {
		if l.desc == desc {
			return slices.ContainsFunc(l.from, m.keyWorks)
		}
	}
	t.Fatalf("no line %q in %s", desc, group)
	return false
}

// TestKeysBrightness: a line is bright where its key does something on the page behind,
// from any panel of it, and names the selected app.
func TestKeysBrightness(t *testing.T) {
	app := goldenModel(t, 120, 32)
	app.selectApp("shop")
	app.focus = focusEvents
	page := goldenModel(t, 154, 87)
	page.openApp("blog", tabDetail)
	page.focus = focusLogs
	paused := goldenModel(t, 120, 32)
	paused.selectApp("blog")
	for i := range paused.snap.Apps {
		if paused.snap.Apps[i].App == "blog" {
			paused.snap.Apps[i].Paused = true
		}
	}
	docker := pressKeys(t, goldenModel(t, 120, 32), "d")
	for _, c := range []struct {
		what        string
		m           Model
		group, desc string
		want        bool
	}{
		{"overview", goldenModel(t, 120, 32), groupApp, "sync: apply the changes", false},
		{"overview", goldenModel(t, 120, 32), groupSeagull, "git credentials", true},
		{"overview", goldenModel(t, 120, 32), groupDraft, "discard", false},
		{"an app, events focused", app, groupNew, "new draft", true},
		{"an app's page, log focused", page, groupApp, "sync: apply the changes", true},
		{"an app's page, log focused", page, groupApp, "remove from seagull", true},
		{"an app's page, log focused", page, groupDraft, "edit a file", false},
		{"a paused app", paused, groupApp, "sync: apply the changes", false},
		{"a paused app", paused, groupApp, "hold or resume reconciling", true},
		{"docker", docker, groupDocker, "hide what seagull runs", true},
		{"docker", docker, groupApp, "remove from seagull", false},
		{"docker", docker, groupSeagull, "git credentials", false},
		{"overview", goldenModel(t, 120, 32), groupDocker, "hide what seagull runs", false},
	} {
		if got := works(t, c.m, c.group, c.desc); got != c.want {
			t.Errorf("%s: %q bright %v, want %v", c.what, c.desc, got, c.want)
		}
	}
	if got := strings.Join(strings.Fields(wholeKeys(page)), " "); !strings.Contains(got, "What works on the selected app, demo / blog, is bright. The rest is dimmed.") {
		t.Errorf("the first line does not name the app:\n%s", got)
	}
	if got := wholeKeys(goldenModel(t, 120, 32)); !strings.Contains(got, "What works here is bright. The rest is dimmed.") {
		t.Errorf("the first line with no app:\n%s", got)
	}
	// The colours on the screen are the ones judged.
	rl := r(page.opts.Theme)
	raw := strings.Join(page.keysDialog().body.b.lines, "\n")
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	for _, want := range []string{dim.Foreground(rl.Text).Render("sync: apply the changes"), dim.Render("edit a file")} {
		if !strings.Contains(raw, want) {
			t.Errorf("the dialog has no %q", want)
		}
	}
}

// TestKeysColumns: as many columns as the terminal has room for, and no line cut.
func TestKeysColumns(t *testing.T) {
	for _, c := range []struct{ w, h, cols int }{{310, 87, 4}, {180, 50, 4}, {154, 87, 3}, {120, 32, 2}, {80, 24, 1}, {60, 24, 1}, {40, 16, 1}} {
		m := pressKeys(t, goldenModel(t, c.w, c.h), "?")
		n, _ := m.keysColumns()
		box := openBox(t, m)
		if n != c.cols || box.w > c.w-dialogMargin || len(box.lines) > c.h-2 {
			t.Errorf("%dx%d: %d columns in a box of %dx%d, want %d", c.w, c.h, n, box.w, len(box.lines), c.cols)
		}
		if all := wholeKeys(m); c.w > 40 && strings.Contains(strings.ReplaceAll(all, "pause …", ""), "…") {
			t.Errorf("%dx%d: a line is cut:\n%s", c.w, c.h, all)
		}
	}
}

// TestKeysScroll: j/k, the arrows, the pages and the wheel scroll it, with a count on the
// border when not all shows.
func TestKeysScroll(t *testing.T) {
	for _, size := range []struct{ w, h int }{{80, 24}, {60, 24}, {40, 16}} {
		open := pressKeys(t, goldenModel(t, size.w, size.h), "?")
		if box := openBox(t, open); !strings.Contains(stripANSI(box.lines[len(box.lines)-1]), "/") {
			t.Errorf("%v: no count on the border", size)
		}
		for what, step := range map[string]func(Model) Model{
			"j":     func(m Model) Model { return pressKeys(t, m, "j") },
			"down":  func(m Model) Model { return pressKeys(t, m, "down") },
			"wheel": func(m Model) Model { return wheel(t, m, tea.MouseWheelDown) },
		} {
			want := 1
			if what == "wheel" {
				want = 3 // rows a notch
			}
			if m := step(open); m.dlg.off != want {
				t.Errorf("%v: %s scrolled to %d, want %d", size, what, m.dlg.off, want)
			}
		}
		m := key(t, open, kPgDown)
		if m.dlg.off < 3 {
			t.Errorf("%v: pgdown scrolled to %d", size, m.dlg.off)
		}
		for range 20 {
			m = key(t, m, kPgDown)
		}
		if !strings.Contains(keysText(t, m), "quit") {
			t.Errorf("%v: the last line is out of reach:\n%s", size, keysText(t, m))
		}
	}
}

// TestKeysRunNothing: esc, q and ? close it; every other key leaves it open and runs nothing.
func TestKeysRunNothing(t *testing.T) {
	page := goldenModel(t, 120, 32)
	page.selectApp("blog")
	open := pressKeys(t, page, "?")
	for r := '!'; r <= '~'; r++ {
		if r == 'q' || r == '?' || r == '/' {
			continue
		}
		m := key(t, open, runeKey(r))
		if !m.keymap || m.draftUI != nil || m.confirm != nil || m.palette != nil || len(m.ops) != 0 || m.msg != open.msg || m.screen != open.screen || m.opts.Theme != open.opts.Theme {
			t.Errorf("%c did something in the Keys dialog", r)
		}
	}
	for _, k := range []string{"esc", "q", "?"} {
		if m := pressKeys(t, open, k); m.keymap {
			t.Errorf("%s did not close it", k)
		}
	}
}

// TestKeysSearch: / keeps the lines whose key or text matches and drops the empty groups;
// enter keeps the search; esc clears it, then closes.
func TestKeysSearch(t *testing.T) {
	for _, size := range []struct{ w, h int }{{120, 32}, {60, 24}, {40, 16}} {
		t.Run(fmt.Sprintf("%dx%d", size.w, size.h), func(t *testing.T) {
			m := typeText(t, pressKeys(t, goldenModel(t, size.w, size.h), "?", "/"), "seal")
			text := keysText(t, m)
			for _, want := range []string{"DRAFT OR PREVIEW", "seal: keep a version", "go back to a seal", "/ seal"} {
				if !strings.Contains(text, want) {
					t.Errorf("no %q:\n%s", want, text)
				}
			}
			for _, not := range []string{"MOVE", "SEAGULL", "discard"} {
				if strings.Contains(text, not) {
					t.Errorf("%q is still there:\n%s", not, text)
				}
			}
			m = pressKeys(t, m, "enter")
			if m.keysTyping || m.keysQuery != "seal" {
				t.Errorf("enter: typing %v, search %q", m.keysTyping, m.keysQuery)
			}
			if m = pressKeys(t, m, "esc"); !m.keymap || m.keysQuery != "" {
				t.Errorf("esc: open %v, search %q; want it cleared", m.keymap, m.keysQuery)
			}
			if m = pressKeys(t, m, "esc"); m.keymap {
				t.Error("the second esc did not close it")
			}
		})
	}
	m := typeText(t, pressKeys(t, goldenModel(t, 120, 32), "?", "/"), "q?zz")
	if !m.keymap || !strings.Contains(keysText(t, m), "no key matches") {
		t.Errorf("a search with no match:\n%s", keysText(t, m))
	}
	m = mustUpdate(t, pressKeys(t, goldenModel(t, 120, 32), "?", "/"), tea.PasteMsg{Content: "seal"})
	if m.keysQuery != "seal" {
		t.Errorf("a paste made the search %q", m.keysQuery)
	}
}

// messageRow is the top bar with msg on it.
func messageRow(t *testing.T, w, h int, screen, msg string) (Model, string) {
	t.Helper()
	m := goldenModel(t, w, h)
	m.screen = screen
	m.setMsg(msg, true)
	m = mustUpdate(t, m, spinMsg{})
	return m, viewLines(m)[0]
}

// TestTopBarShowsTheMessage: a message shows at every size, cut where it has no room, before
// the chips of the other screens; the current one stays.
func TestTopBarShowsTheMessage(t *testing.T) {
	long := "blog: the check failed because " + strings.Repeat("a very long reason ", 12) + "END"
	for _, size := range []struct{ w, h int }{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}, {40, 16}} {
		for _, screen := range []string{"", "seashore"} {
			m, top := messageRow(t, size.w, size.h, screen, long)
			if !strings.Contains(top, "✗ blog") || !strings.Contains(top, "…") && size.w < 310 {
				t.Errorf("%v on %q: %q", size, screen, top)
			}
			if size.w >= 80 && screen != "" && !strings.Contains(top, screen) {
				t.Errorf("%v: the current screen's chip went: %q", size, top)
			}
			if size.w == 310 {
				continue
			}
			got := mustClickHit(t, m, "msg")
			if got.draftUI == nil || got.draftUI.kind != dkMessage || got.draftUI.text != "✗ "+long {
				t.Fatalf("%v: a click opened %+v", size, got.draftUI)
			}
		}
	}
	m, _ := messageRow(t, 120, 32, "", long)
	if box := boxText(t, mustClickHit(t, m, "msg")); !strings.Contains(box, "END") {
		t.Errorf("the dialog does not show the end:\n%s", box)
	}
	m = pressKeys(t, paletteTo(t, key(t, m, ctrlP), "Read the last message"), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkMessage {
		t.Errorf("the palette's row opened %+v", m.draftUI)
	}
	if m = pressKeys(t, m, "esc"); m.draftUI != nil {
		t.Error("esc did not close the message")
	}
}

// TestErrorMessageColour: all of an error is in the error colour, and its control
// characters are out.
func TestErrorMessageColour(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.setMsg("bad\x1b[2J\nthing", true)
	if want := m.sty().err.Render("✗ " + visible(oneSpaced("bad\x1b[2J\nthing"))); m.msg != want || strings.Contains(m.msg, "\x1b[2J") {
		t.Errorf("message %q, want %q", m.msg, want)
	}
}

// TestTopBarMessageTakesTheChipsRoom: with more hosts than the bar has room for, the chips
// of the other screens give way to the message, all of it; the current screen's stays.
func TestTopBarMessageTakesTheChipsRoom(t *testing.T) {
	var hosts []model.HostPill
	for i := 1; i <= 9; i++ {
		hosts = append(hosts, model.HostPill{Name: fmt.Sprintf("node%d", i), Transport: "ssh"})
	}
	m := New(fake.New(hosts, nil), context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 32})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m.setScreen("node5")
	if top := viewLines(m)[0]; !strings.Contains(top, "node4") {
		t.Fatalf("with no message the other chips show: %q", top)
	}
	m.setMsg("sync blog: the host refused the connection", true)
	if top := viewLines(m)[0]; !strings.Contains(top, "✗ sync blog: the host refused the connection") || !strings.Contains(top, "node5") {
		t.Errorf("the message or the current chip is not on the bar: %q", top)
	}
}

// TestKeysFirstMatch: a line is dim where another entry takes its key: with an app open 5
// is that app's log, from every panel.
func TestKeysFirstMatch(t *testing.T) {
	page := goldenModel(t, 154, 87)
	page.openApp("blog", tabDetail)
	const ops = "all operations (no app open)"
	if works(t, page, groupSeagull, ops) || !works(t, page, groupPage, "log") {
		t.Error("with an app open 5 is not the app's log alone")
	}
	if !works(t, goldenModel(t, 154, 87), groupSeagull, ops) {
		t.Error("on the Overview 5 does not list the operations")
	}
}

// TestSizeKeysNeedAPanel: the keys of a size are off, in Keys, in the palette and when
// pressed, where nothing on the screen has that size.
func TestSizeKeysNeedAPanel(t *testing.T) {
	for _, c := range []struct {
		w, h          int
		width, height bool
	}{{154, 87, true, true}, {310, 87, true, false}, {80, 24, true, true}, {80, 21, true, false}, {60, 24, false, false}, {40, 16, false, false}} {
		m := pressKeys(t, goldenModel(t, c.w, c.h), "down", "enter")
		labels := paletteLabels(key(t, m, ctrlP))
		for _, k := range []struct {
			keys, line string
			titles     []string
			want       bool
		}{
			{"[]", "sidebar width", []string{"Make the sidebar narrower", "Make the sidebar wider"}, c.width},
			{"-+", descBelow, []string{"Make the panels below shorter", "Make the panels below taller"}, c.height},
		} {
			if got := works(t, m, groupScreen, k.line); got != k.want {
				t.Errorf("%dx%d: %q bright %v, want %v", c.w, c.h, k.line, got, k.want)
			}
			for i, title := range k.titles {
				if got := hasLabel(labels, title); got != k.want {
					t.Errorf("%dx%d: %q listed %v, want %v", c.w, c.h, title, got, k.want)
				}
				got := key(t, m, runeKey(rune(k.keys[i])))
				if moved := got.sidebarW != m.sidebarW || got.evHeightIdx != m.evHeightIdx; moved != k.want {
					t.Errorf("%dx%d: %c changed a size %v, want %v", c.w, c.h, k.keys[i], moved, k.want)
				}
			}
		}
	}
}

// TestFoldNeedsTheHeader: h folds the host whose header is on the screen: not one behind a
// page on a narrow screen, nor while a filter shows every row.
func TestFoldNeedsTheHeader(t *testing.T) {
	at := func(w int, f focus, filter string) Model {
		m := goldenModel(t, w, 24)
		m.cursor = 0
		m.anchorCursor()
		m.focus = f
		m.filter.SetValue(filter)
		return m
	}
	for _, c := range []struct {
		what string
		m    Model
		want bool
	}{
		{"APPS", at(120, focusSidebar, ""), true},
		{"narrow APPS", at(60, focusSidebar, ""), true},
		{"narrow, APPS not on show", at(60, focusMain, ""), false},
		{"filtered", at(120, focusSidebar, "blog"), false},
		{"EVENTS focused", at(120, focusEvents, ""), false},
	} {
		if r := c.m.rowAt(c.m.clampedCursor()); r == nil || r.kind != rowHost {
			t.Fatalf("%s: the cursor is not on a host", c.what)
		}
		if got := pressKeys(t, c.m, "h"); len(got.collapsed) > 0 != c.want {
			t.Errorf("%s: h folded %v, want %v", c.what, got.collapsed, c.want)
		}
	}
	if works(t, at(120, focusSidebar, "blog"), groupMove, descFold) {
		t.Error("the fold keys are bright while a filter is set")
	}
}

// TestKeysNewSearch: / over a kept search starts an empty one, from the top.
func TestKeysNewSearch(t *testing.T) {
	m := pressKeys(t, typeText(t, pressKeys(t, goldenModel(t, 80, 24), "?", "/"), "e"), "enter", "j", "j")
	if m.dlg.off != 2 {
		t.Fatalf("scrolled to %d, want 2", m.dlg.off)
	}
	if m = pressKeys(t, m, "/"); !m.keysTyping || m.keysQuery != "" || m.dlg.off != 0 {
		t.Errorf("typing %v, search %q, scrolled to %d; want a new search at the top", m.keysTyping, m.keysQuery, m.dlg.off)
	}
}

// TestKeysArrowsWhileTyping: the arrows scroll while a search is typed, and stay out of it.
func TestKeysArrowsWhileTyping(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 80, 24), "?", "/", "down", "down")
	if m.dlg.off != 2 || !m.keysTyping || m.keysQuery != "" {
		t.Errorf("down, down: scrolled to %d, typing %v, search %q", m.dlg.off, m.keysTyping, m.keysQuery)
	}
	if m = pressKeys(t, m, "up"); m.dlg.off != 1 {
		t.Errorf("up: scrolled to %d, want 1", m.dlg.off)
	}
}

// TestKeysHeadWraps: the first line goes on in the next one when it has no room.
func TestKeysHeadWraps(t *testing.T) {
	m := goldenModel(t, 40, 24)
	m.selectApp("blog")
	m = pressKeys(t, m, "?")
	if got := boxWords(t, m); !strings.Contains(got, "What works on the selected app, demo / blog, is bright. The rest is dimmed.") {
		t.Errorf("the first line is cut: %s", got)
	}
}

// topBarModel is a w cells wide screen on host screen ("" the Overview), one of n hosts.
func topBarModel(t *testing.T, w, n int, screen, icons string) Model {
	t.Helper()
	hosts := []model.HostPill{{Name: "seashore-node-with-a-long-name-012", Transport: "ssh"}}
	for i := 1; i < n; i++ {
		hosts = append(hosts, model.HostPill{Name: fmt.Sprintf("node%d", i), Transport: "ssh"})
	}
	m := New(fake.New(hosts, nil), context.Background(), Options{Theme: "macchiato", Icons: icons})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: 32})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m.setScreen(screen)
	return m
}

// TestTopBarMessageAtEveryWidth: from 40 cells a message has at least messageLeast of them,
// or all it needs, and its click; "disconnected" stays with it. Under 48 the logo
// and "disconnected" leave it less, but never under 10.
func TestTopBarMessageAtEveryWidth(t *testing.T) {
	const long, short = "sync blog: the host refused the connection", "busy"
	for w := 40; w <= 160; w++ {
		for state := range 64 {
			on := func(bit int) bool { return state&bit != 0 }
			hosts, screen, icons, msg := 2, "", "nerd", long
			if on(1) {
				hosts = 9
			}
			if on(2) {
				screen = "seashore-node-with-a-long-name-012"
			}
			if on(4) {
				icons = "unicode"
			}
			if on(8) {
				msg = short
			}
			m := topBarModel(t, w, hosts, screen, icons)
			m.disconnected, m.evPaused = on(16), on(16)
			if on(32) {
				m.filter.SetValue("a filter with a long text in it")
			}
			m.setMsg(msg, true)
			bar := m.topBar()
			top := stripANSI(bar.lines[0])
			what := fmt.Sprintf("%d cells, state %06b: %q", w, state, top)
			if lipgloss.Width(top) != w || on(16) && !strings.Contains(top, " disconnected ") {
				t.Fatalf("%s: too wide, or no disconnected", what)
			}
			at := strings.Index(top, "✗ ")
			if at < 0 {
				t.Fatalf("%s: no message", what)
			}
			if strings.Contains(top, "✗ "+msg) {
				continue
			}
			cells := lipgloss.Width(top[at : at+strings.Index(top[at:], "…")+len("…")])
			least := messageLeast
			if w < 48 && on(16) {
				least = 10
			}
			i := slices.IndexFunc(bar.hits, func(h hit) bool { return h.id == "msg" })
			if cells < least || i < 0 || bar.hits[i].x != lipgloss.Width(top[:at]) || bar.hits[i].w != cells {
				t.Fatalf("%s: %d cells, want %d, and a click on them: %+v", what, cells, least, bar.hits)
			}
			for j, h := range bar.hits {
				if j != i && h.x+h.w > bar.hits[i].x {
					t.Fatalf("%s: %s is under the message", what, h.id)
				}
			}
		}
	}
}

// TestTopBarGivesWayInOrder: for a message go the other chips, the marks, the clock, and
// then the end of the current chip's name.
func TestTopBarGivesWayInOrder(t *testing.T) {
	const name = "seashore-node-with-a-long-name-012"
	type shown struct{ others, marks, clock, whole bool }
	last := shown{true, true, true, true}
	seen := map[shown]bool{}
	for w := 220; w >= 80; w-- {
		m := topBarModel(t, w, 9, name, "nerd")
		m.disconnected = true
		m.setMsg("sync blog: the host refused the connection", true)
		top := stripANSI(m.topBar().lines[0])
		now := shown{strings.Contains(top, "node1"), strings.ContainsAny(top, "‹›"), strings.Contains(top, "live"), strings.Contains(top, name)}
		if now.marks && !now.clock || now.clock && !now.whole {
			t.Errorf("%d cells: out of order %+v: %q", w, now, top)
		}
		seen[now], last = true, now
	}
	if last != (shown{}) || !seen[shown{false, true, true, true}] || !seen[shown{false, false, true, true}] || !seen[shown{false, false, false, true}] {
		t.Errorf("not every step was seen, or the last is %+v: %+v", last, seen)
	}
}
