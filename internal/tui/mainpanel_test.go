package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// mainTabCases reach each main tab on the golden model with blog selected.
var mainTabCases = []struct {
	name string
	keys []string
}{
	{"detail", []string{"down", "enter"}},
	{"diff", []string{"down", "enter", "3"}},
	{"events", []string{"down", "enter", "2"}},
	{"host", []string{"down", "enter", "4"}},
	{"orphans", []string{"down", "enter", "o"}},
}

// TestNoButtons: main has no buttons on any tab, and its body reaches the last
// row above the border.
func TestNoButtons(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}} {
		for _, tab := range mainTabCases {
			name := fmt.Sprintf("%dx%d-%s", size[0], size[1], tab.name)
			m := pressKeys(t, goldenModel(t, size[0], size[1]), tab.keys...)
			for _, h := range m.draw().hits {
				if strings.HasPrefix(h.id, "btn:") {
					t.Errorf("%s: button %s", name, h.id)
				}
			}
			if got, want := m.bodyRows(m.middleHeight()), m.middleHeight()-3; got != want && !(m.tabsShown() && got == want-1) {
				t.Errorf("%s: %d body rows in a panel of %d", name, got, m.middleHeight())
			}
		}
	}
}

// TestTabHitsFromDrawnRow: each tab chip's hit covers its drawn label.
func TestTabHitsFromDrawnRow(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "o")
	rows := cellGrid(m)
	labels := map[string]string{"tab:detail": "Detail", "tab:diff": "Diff", "tab:activity": "Activity", "tab:logs": "Log", "tab:host": "Host", "tab:orphans": "Orphans"}
	for _, h := range m.draw().hits {
		want, ok := labels[h.id]
		if !ok {
			continue
		}
		if h.y != 2 {
			t.Errorf("%s on row %d, want the tab row 2 (top bar, panel border)", h.id, h.y)
		}
		if span := strings.Join(rows[h.y][h.x:h.x+h.w], ""); !strings.Contains(span, want) {
			t.Errorf("%s covers %q, not %q", h.id, span, want)
		}
	}
}

// TestTabChipsNameTheTabs: Diff carries its pending count when it has one,
// and the Orphans chip appears only while the orphan tab is open.
func TestTabChipsNameTheTabs(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter")
	top := strings.Join(cellGrid(m)[2], "")
	for _, want := range []string{"Detail", "Diff 2", "Activity", "Log", "Host"} {
		if !strings.Contains(top, want) {
			t.Errorf("tab row lacks %q: %q", want, top)
		}
	}
	if strings.Contains(stripANSI(m.View().Content), "Orphans") {
		t.Error("Orphans chip drawn while the orphan tab is closed")
	}
	m = pressKeys(t, m, "o")
	if !strings.Contains(stripANSI(m.View().Content), "Orphans") {
		t.Error("Orphans chip missing while the orphan tab is open")
	}
}

// TestBusyAppDisablesActions: while a command runs for an app its keys
// are off until the result arrives.
func TestBusyAppDisablesActions(t *testing.T) {
	m := selectedBlog(t)
	m.markBusy("blog")
	if _, cmd := m.Update(runeKey('r')); actionMsg(cmd) != nil {
		t.Error("r on a busy app should run nothing")
	}
	if got := key(t, m, runeKey('r')).msg; !strings.Contains(got, "wait for it to end") {
		t.Errorf("r on a busy app says %q", got)
	}
}

// TestCommandClearsBusy: a command marks its app busy until its result (or
// its error) comes back.
func TestCommandClearsBusy(t *testing.T) {
	m := selectedBlog(t)
	upd, cmd := m.Update(runeKey('s'))
	m = upd.(Model)
	if !m.busy["blog"] || cmd == nil {
		t.Fatalf("s did not mark blog busy: busy=%v cmd=%v", m.busy, cmd)
	}
	upd, _ = m.Update(actionMsg(cmd))
	if upd.(Model).busy["blog"] {
		t.Error("busy not cleared when the sync result came back")
	}

	m = selectedBlog(t)
	m.markBusy("blog")
	upd, _ = m.Update(errMsg{err: errors.New("boom"), app: "blog"})
	if upd.(Model).busy["blog"] {
		t.Error("busy not cleared by a command error")
	}
}

// TestMainBodyScrolls: pgdn and the wheel scroll the tab body over pane:main,
// stop at its end and go back to the top on another tab.
func TestMainBodyScrolls(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for i := 1; i <= 12; i++ {
		m.snap.Apps[0].Live = append(m.snap.Apps[0].Live,
			model.Container{Name: fmt.Sprintf("c-%02d", i), Image: "img", State: "running"})
	}
	m = pressKeys(t, m, "down", "enter")
	bodyH := m.bodyRows(m.middleHeight())
	n := len(m.mainBody(m.currentApp(), m.width-m.appsWidth()-4).lines)
	if n <= bodyH {
		t.Fatalf("body of %d lines fits %d rows: nothing to scroll", n, bodyH)
	}

	pgdn := tea.KeyPressMsg{Code: tea.KeyPgDown}
	m = key(t, m, pgdn)
	if m.mainOffset() == 0 {
		t.Fatal("pgdn did not scroll the tab body")
	}
	for i := 0; i < 20; i++ {
		m = key(t, m, pgdn)
	}
	if got := m.mainOffset(); got != n-bodyH {
		t.Errorf("scroll clamped to %d, want the end %d", got, n-bodyH)
	}
	if !strings.Contains(stripANSI(m.View().Content), "c-12") {
		t.Error("the end of the body is not drawn")
	}

	m = pressKeys(t, m, "3")
	if m.mainOffset() != 0 {
		t.Errorf("switching tab kept the scroll at %d", m.mainOffset())
	}

	m = pressKeys(t, m, "1")
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: m.width - 10, Y: m.middleHeight() / 2}))
	if m.mainOffset() == 0 {
		t.Error("wheel over the main panel did not scroll the tab body")
	}
}

// TestBusyClearsWhenReadFails: a sync that succeeds but whose snapshot
// re-read fails still frees the app, so its actions come back.
func TestBusyClearsWhenReadFails(t *testing.T) {
	m := selectedBlog(t)
	m.backend = snapshotFails{m.backend}
	upd, cmd := m.Update(runeKey('s'))
	m = upd.(Model)
	if cmd == nil {
		t.Fatal("s returned no command")
	}
	upd, _ = m.Update(actionMsg(cmd))
	m = upd.(Model)
	if !m.canAct() {
		t.Errorf("blog still busy after the re-read failed: busy=%v", m.busy)
	}
}

// snapshotFails is a backend whose commands succeed but whose re-read fails.
type snapshotFails struct{ client.Backend }

func (snapshotFails) Snapshot(context.Context) (client.Snapshot, error) {
	return client.Snapshot{}, errors.New("read timed out")
}

// TestMainBodyClampedAfterShrink: a scroll past the end of a body that a
// refresh made shorter still shows the body, not a blank window.
func TestMainBodyClampedAfterShrink(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for i := 1; i <= 20; i++ {
		m.snap.Apps[0].Diff.Items = append(m.snap.Apps[0].Diff.Items,
			model.DiffItem{Service: fmt.Sprintf("svc-%02d", i), Type: model.DiffUpdate, Reason: "image changed"})
	}
	m = pressKeys(t, m, "down", "enter", "3")
	if n := len(m.mainBody(m.currentApp(), m.width-m.appsWidth()-4).lines); n <= m.bodyRows(m.middleHeight()) {
		t.Fatalf("diff body of %d lines fits the panel: nothing to scroll", n)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.mainOffset() == 0 {
		t.Fatal("pgdn did not scroll the diff")
	}
	m = pressKeys(t, m, "s")
	if !strings.Contains(stripANSI(m.View().Content), "nothing to apply") {
		t.Error("diff body is blank after the refresh left nothing to apply")
	}
}

// TestDetailProjectIsComposeName: the compose project (its name: key) is a fact
// when it is not the app's name.
func TestDetailProjectIsComposeName(t *testing.T) {
	for _, tc := range []struct{ name, want string }{{"", ""}, {"blog", ""}, {"myblog", "myblog"}} {
		m := goldenModel(t, 120, 32)
		m.snap.Apps[0].Desired = &model.ComposeProject{Name: tc.name}
		m = pressKeys(t, m, "down", "enter")
		got := ""
		if ln := lineWith(stripANSI(m.View().Content), "project "); ln != "" {
			got = strings.Fields(ln[strings.Index(ln, "project ")+len("project"):])[0]
		}
		if got != tc.want {
			t.Errorf("compose name %q: the project fact is %q, want %q", tc.name, got, tc.want)
		}
	}
}

// selectedBlog is the test model at 120x40 with blog selected (detail tab).
func selectedBlog(t *testing.T) Model {
	t.Helper()
	m := mustUpdate(t, newTestModel(t), tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	return key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
}

// clickAt is a left click on the centre of a hit id in the drawn frame.
func clickAt(t *testing.T, m Model, id string) tea.Msg {
	t.Helper()
	for _, h := range m.draw().hits {
		if h.id == id {
			return tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: h.x + h.w/2, Y: h.y + h.h/2})
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return nil
}

// activityRow is the index of ACTIVITY's selected row.
func activityRow(m Model) int { return m.activityCursor(m.activities(m.currentApp())) }

// TestActivityTabCursorOpensSelectedRow: with main focused on the Activity tab, j/k
// move a row cursor and the sidebar stays put; the cursor row is marked, enter
// opens the row under it, and a click on a row selects and opens it.
func TestActivityTabCursorOpensSelectedRow(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "2")
	if m.focus != focusMain || m.tab != tabActivity || m.selectedApp() != "blog" {
		t.Fatalf("focus %v, tab %v, app %q; want main, activity, blog", m.focus, m.tab, m.selectedApp())
	}
	evs := m.appEvents(m.currentApp())
	if len(evs) != 3 {
		t.Fatalf("blog has %d events, want 3", len(evs))
	}

	m = pressKeys(t, m, "j", "j", "j", "k") // the cursor stops at the last row
	if got := activityRow(m); got != 1 || m.selectedApp() != "blog" {
		t.Fatalf("after j j j k: cursor %d, app %q; want 1, blog", got, m.selectedApp())
	}

	w, h := m.activityRoom()
	bg := bgOf(lipgloss.NewStyle().Background(r(m.opts.Theme).Panel))
	for i, want := range []string{"", bg, ""} {
		if got := cellBgs(t, m.activityBlock(w, h).lines[tableHead+i])[0]; got != want {
			t.Errorf("row %d: background %q, want %q", i, got, want)
		}
	}

	m = pressKeys(t, m, "enter")
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(evs[1].Time) {
		t.Fatalf("enter: modal %+v, want the cursor row at %v", m.eventModal, evs[1].Time)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	m = mustClickHit(t, m, actHit(m, 2))
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(evs[2].Time) || activityRow(m) != 2 {
		t.Fatalf("click on row 2: modal %+v, cursor %d; want the row at %v and cursor 2",
			m.eventModal, activityRow(m), evs[2].Time)
	}
}

// TestActivityTabCursorFollowsItsEvent: a new event for the app shifts the
// selected row's index, not its event: the cursor still marks that event and
// enter opens it.
func TestActivityTabCursorFollowsItsEvent(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "2", "j", "j")
	want := m.appEvents(m.currentApp())[2].Time // blog's oldest event
	testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-30 * time.Second),
		Action: "check", Result: string(model.SyncOutOfSync), Summary: "newer pass"})
	m = mustUpdate(t, m, tickMsg(goldenNow))

	evs := m.appEvents(m.currentApp())
	if got := activityRow(m); got != 3 || !evs[got].Time.Equal(want) {
		t.Fatalf("after a new event: cursor %d at %v, want 3 at %v", got, evs[got].Time, want)
	}
	m = pressKeys(t, m, "enter")
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(want) {
		t.Fatalf("enter: modal %+v, want the selected event at %v", m.eventModal, want)
	}
}

// TestActivityTabHitIsStableAcrossArrivals: a main Activity tab hit names its
// event. A hit drawn before a new event arrived still opens that event, and
// one whose event has left the list does nothing.
func TestActivityTabHitIsStableAcrossArrivals(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "2")
	stale := actHit(m, 2) // blog's oldest event
	want := m.appEvents(m.currentApp())[2].Time
	testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-30 * time.Second),
		Action: "check", Result: string(model.SyncOutOfSync), Summary: "newer pass"})
	m = mustUpdate(t, m, tickMsg(goldenNow))

	m, _ = m.clickHit(stale)
	if m.eventModal == nil || m.eventModal.ev.App != "blog" || !m.eventModal.ev.Time.Equal(want) {
		t.Fatalf("stale hit opened %+v, want the blog event at %v", m.eventModal, want)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})

	var kept []model.Event // the oldest blog event leaves the list
	for _, ev := range m.events {
		if !ev.Time.Equal(want) {
			kept = append(kept, ev)
		}
	}
	m.events = kept
	m, _ = m.clickHit(stale)
	if m.eventModal != nil {
		t.Fatalf("a hit whose event left the list opened %+v", m.eventModal)
	}
}

// TestActivityTabCursorFollowsBody: the wheel over the Activity tab moves the body
// window, and the cursor stays inside it, so enter opens a visible row.
func TestActivityTabCursorFollowsBody(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for i := 1; i <= 15; i++ {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-time.Duration(i+3) * time.Minute),
			Action: "check", Result: string(model.SyncOutOfSync), Summary: fmt.Sprintf("pass %d", i)})
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "enter", "2")
	bodyH := m.bodyRows(m.middleHeight()) - tableHead
	evs := m.appEvents(m.currentApp())
	if len(evs) <= bodyH {
		t.Fatalf("%d events fit %d rows: nothing to scroll", len(evs), bodyH)
	}

	for i := 0; i < len(evs); i++ {
		m = key(t, m, runeKey('j'))
	}
	if got := activityRow(m); got != len(evs)-1 {
		t.Fatalf("j to the end: cursor %d, want %d", got, len(evs)-1)
	}

	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: m.width - 10, Y: m.middleHeight() / 2}))
	off := m.actOff
	if want := len(evs) - bodyH - 3; off != want {
		t.Fatalf("wheel up: body offset %d, want %d", off, want)
	}
	if got := activityRow(m); got != off+bodyH-1 {
		t.Fatalf("wheel up: cursor %d, want the window's last row %d", got, off+bodyH-1)
	}

	m = pressKeys(t, m, "enter")
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(evs[off+bodyH-1].Time) {
		t.Errorf("enter after the wheel: modal %+v, want the row at the window's end", m.eventModal)
	}
}

// TestActivityTabCursorStaysDrawn: the cursor on the window's last row stays in
// the drawn window when a newer event pushes its row one line down.
func TestActivityTabCursorStaysDrawn(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for i := 1; i <= 15; i++ {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-time.Duration(i+3) * time.Minute),
			Action: "check", Result: string(model.SyncOutOfSync), Summary: fmt.Sprintf("pass %d", i)})
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "enter", "2")
	bodyH := m.bodyRows(m.middleHeight()) - tableHead
	for i := 0; i < bodyH-1; i++ {
		m = key(t, m, runeKey('j'))
	}
	if got := activityRow(m); got != bodyH-1 || m.actOff != 0 {
		t.Fatalf("cursor %d at offset %d; want row %d at offset 0", got, m.actOff, bodyH-1)
	}

	testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-30 * time.Second),
		Action: "check", Result: string(model.SyncOutOfSync), Summary: "newer pass"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := activityRow(m); got != bodyH {
		t.Fatalf("after a newer event: cursor %d, want %d", got, bodyH)
	}
	drawn := false
	for _, h := range m.draw().hits {
		drawn = drawn || h.id == actHit(m, bodyH)
	}
	if !drawn {
		t.Errorf("the selected row %d is not in the drawn body window", bodyH)
	}
}
