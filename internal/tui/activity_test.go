package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// at is a time that many seconds after goldenNow.
func at(sec float64) time.Time {
	return goldenNow.Add(time.Duration(sec * float64(time.Second)))
}

// logLines are n lines of a log, "<name> 001" and on.
func logLines(name string, n int) []model.LogLine {
	out := make([]model.LogLine, n)
	for i := range out {
		out[i] = model.LogLine{Time: at(float64(i - n)), Stream: "stdout", Text: fmt.Sprintf("%s %03d", name, i+1)}
	}
	return out
}

// logsModel is shop's page with two containers, the first with a log longer than any
// screen.
func logsModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	testBackend(m).LogLines = map[string][]model.LogLine{"shop-web-1": logLines("web", 150), "shop-db-1": logLines("db", 3)}
	return pressKeys(t, shopWithTwoContainers(t, m), "down", "down", "enter")
}

// logsFocusedModel is logsModel with LOGS focused: its panel, or the Log tab.
func logsFocusedModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := logsModel(t, w, h)
	if m.onePage() {
		m = pressKeys(t, m, "tab", "tab")
	} else {
		m = pressKeys(t, m, "5")
	}
	if !m.logsFocused() {
		t.Fatalf("%dx%d: focus %v, tab %v; want LOGS", w, h, m.focus, m.tab)
	}
	return m
}

// logsText is what LOGS draws, without its styles.
func logsText(m Model) string {
	w, h := m.logsRoom()
	return stripANSI(strings.Join(m.logsBlock(w, h).lines, "\n"))
}

// activityTexts are the rows of ACTIVITY as "action result took what", newest first.
func activityTexts(m Model) []string {
	var out []string
	for _, a := range m.activities(m.currentApp()) {
		c := m.activityCells(a)
		out = append(out, strings.Join(strings.Fields(strings.Join(c[1:], " ")), " "))
	}
	return out
}

// olderEvents makes the events those of an older daemon: no duration and no By.
func olderEvents(m Model) Model {
	b := testBackend(m)
	for i := range b.EventLog {
		b.EventLog[i].TookMs, b.EventLog[i].By = 0, ""
	}
	m.events = slices.Clone(m.events)
	for i := range m.events {
		m.events[i].TookMs, m.events[i].By = 0, ""
	}
	return m
}

// TestMatchOps: an event is its operation's when the action is the same and the
// event is dated from 2 s before the start to 2 s after the end, the operation is
// done and did not fail where the event did not. Each has one of the other.
func TestMatchOps(t *testing.T) {
	op := func(verb string, start, dur float64) opEntry {
		return opEntry{verb: verb, start: at(start), dur: time.Duration(dur * float64(time.Second)), state: opOK}
	}
	running := opEntry{verb: "sync", start: at(0)}
	failed := func(start, dur float64) opEntry { o := op("sync", start, dur); o.state = opFailed; return o }
	auto := func(action string, sec float64) model.Event {
		return model.Event{Action: action, Time: at(sec), By: model.ByDaemon}
	}
	asked := model.Event{Action: "check", Time: at(1.5), By: model.ByRequest}
	bad := func(sec float64) model.Event { return model.Event{Action: "sync", Time: at(sec), Result: "Error"} }
	ev := func(action string, sec float64) model.Event { return model.Event{Action: action, Time: at(sec)} }
	for _, c := range []struct {
		name string
		ops  []opEntry
		evs  []model.Event
		want []int
	}{
		{"at the start", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", 0)}, []int{0}},
		{"a daemon's clock behind", []opEntry{op("sync", 0, 0.5)}, []model.Event{ev("sync", -2)}, []int{0}},
		{"earlier than that", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", -2.001)}, []int{-1}},
		{"two on a clock behind", []opEntry{op("sync", 0, 0.5), op("sync", 3, 0.5)}, []model.Event{ev("sync", -1), ev("sync", 2)}, []int{0, 1}},
		{"the nearest to the end", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", 3), ev("sync", 5.5), ev("sync", 7)}, []int{1}},
		{"failed, and another's success", []opEntry{failed(0, 20)}, []model.Event{ev("sync", 12)}, []int{-1}},
		{"failed, with both", []opEntry{failed(0, 12)}, []model.Event{bad(9), ev("sync", 12)}, []int{0}},
		{"a draft and previews", []opEntry{op("create", 0, 1), op("expiry", 10, 1), op("discard", 15, 1)},
			[]model.Event{ev("draft-create", 1), ev("preview-expiry", 11), ev("preview-discard", 16)}, []int{0, 1, 2}},
		{"2 s after the end", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", 7)}, []int{0}},
		{"later than that", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", 7.001)}, []int{-1}},
		{"another action", []opEntry{op("sync", 0, 5)}, []model.Event{ev("check", 1)}, []int{-1}},
		{"a refresh is a check", []opEntry{op("refresh", 0, 1)}, []model.Event{ev("check", 1)}, []int{0}},
		{"a check of a new app has none", []opEntry{op("check", 0, 1)}, []model.Event{ev("check", 1)}, []int{-1}},
		{"reconciling paused", []opEntry{op("pause-reconcile", 0, 1), op("resume-reconcile", 9, 1)},
			[]model.Event{ev("pause-reconcile", 1), ev("resume-reconcile", 9)}, []int{0, 1}},
		{"the containers paused", []opEntry{op("pause", 0, 1)}, []model.Event{ev("pause-reconcile", 1), ev("pause", 1)}, []int{1}},
		{"two syncs in a row", []opEntry{op("sync", 0, 1), op("sync", 1.5, 1)}, []model.Event{ev("sync", 1), ev("sync", 2.5)}, []int{0, 1}},
		{"the second's event only", []opEntry{op("sync", 0, 1), op("sync", 1.5, 1)}, []model.Event{ev("sync", 2.5)}, []int{-1, 0}},
		{"both late, in order", []opEntry{op("sync", 0, 1), op("sync", 1.5, 1)}, []model.Event{ev("sync", 2.6), ev("sync", 4.4)}, []int{0, 1}},
		{"one event of two", []opEntry{op("sync", 0, 5)}, []model.Event{ev("sync", 1), ev("sync", 5)}, []int{1}},
		{"far apart", []opEntry{op("sync", 0, 1), op("sync", 60, 1)}, []model.Event{ev("sync", 1), ev("sync", 30), ev("sync", 61)}, []int{0, 2}},
		{"seagull's own", []opEntry{op("sync", 0, 5)}, []model.Event{auto("sync", 5)}, []int{-1}},
		{"seagull's own is nearer", []opEntry{op("refresh", 0, 1)}, []model.Event{auto("check", 1), asked}, []int{1}},
		{"running: another pass's", []opEntry{running}, []model.Event{ev("sync", 3)}, []int{-1}},
	} {
		if got := matchOps(c.ops, c.evs, at(20)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestActivityRows: an operation and its event are one row, with the event's result
// and text and the operation's time taken; one without an event has a row of its own.
// Other apps' and no app's operations are not here.
func TestActivityRows(t *testing.T) {
	m := olderEvents(pageModel(t, 310, 87, nil))
	m.ops = []opEntry{
		{id: 1, verb: "refresh", app: "blog", start: at(-61), dur: 1200 * time.Millisecond, state: opOK, text: "its own text"},
		{id: 2, verb: "sync", app: "shop", start: at(-20), state: opOK},
		{id: 3, verb: "restart", app: "blog", start: at(-10), dur: 3 * time.Second, state: opFailed, text: "no such\ncontainer"},
		{id: 4, verb: "check", app: "blog", start: at(-9), state: opOK, noApp: true},
		{id: 5, verb: "sync", app: "blog", start: at(-6)},
	}
	w, _ := m.activityRoom()
	wantDrawn(t, "blog", activityTexts(m), []string{
		"sync ⠋ running 6.0s in progress",
		"restart Error 3.0s no such container",
		"check OutOfSync 1.2s 2 pending change(s)",
		"check OutOfSync 2 pending change(s)",
		"check OutOfSync 2 pending change(s)",
		"sync Synced no changes",
	})
	// took goes first when there is no room, and with no operation there is none.
	head := func(w int) string {
		return strings.Join(strings.Fields(stripANSI(m.activityBlock(w, 9).lines[0])), " ")
	}
	if got := head(w); got != "time action result took what" {
		t.Errorf("head %q", got)
	}
	if got := head(43); got != "time action result what" {
		t.Errorf("head in 43 cells %q", got)
	}
	m.ops = m.ops[1:2]
	if got := head(w); got != "time action result what" {
		t.Errorf("head without operations %q", got)
	}
}

// TestActivityColours: the result has its status' colour.
func TestActivityColours(t *testing.T) {
	m := pageModel(t, 310, 87, nil)
	m.events = nil
	for i, res := range []string{"OutOfSync", "Synced", "Error", "ok"} {
		m.events = append(m.events, model.Event{App: "blog", Time: at(float64(-i)), Action: "sync", Result: res})
	}
	rl := r(m.opts.Theme)
	lines := m.activityBlock(100, 9).lines
	for i, want := range []string{
		lipgloss.NewStyle().Foreground(rl.Warn).Render("OutOfSync"), lipgloss.NewStyle().Foreground(rl.OK).Render("Synced"),
		lipgloss.NewStyle().Foreground(rl.Danger).Render("Error"), lipgloss.NewStyle().Foreground(rl.OK).Render("OK"),
	} {
		if !strings.Contains(lines[tableHead+i], want) {
			t.Errorf("row %d: %q, want %q", i, lines[tableHead+i], want)
		}
	}
}

// TestActivityKeepsItsRow: the selected row stays selected as others come: a running
// operation until it is done and becomes its event's row, and an event under new
// ones. enter opens the row, and so does a click on a row drawn before that.
func TestActivityKeepsItsRow(t *testing.T) {
	m := pressKeys(t, pageModel(t, 310, 87, nil), "2")
	now := goldenNow
	m.now = func() time.Time { return now }
	id := m.startOp("sync", "blog")
	m = pressKeys(t, m, "k")
	if got := m.actSel; got != "op:1" {
		t.Fatalf("selected %q, want the running sync", got)
	}
	if open := pressKeys(t, m, "enter"); open.modalOp() == nil || open.modalOp().id != id {
		t.Errorf("enter on the running sync: %+v", open.eventModal)
	}

	now = at(5)
	m.finishOp(id, "Synced", nil)
	m.startOp("refresh", "blog")
	m = mustUpdate(t, m, toastExpiredMsg{})
	if row := activityTexts(m)[activityRow(m)]; row != "sync OK 5.0s Synced" {
		t.Fatalf("done: on %q", row)
	}
	testBackend(m).AddEvent(model.Event{App: "blog", Time: at(6), Action: "sync", Result: "Synced", Summary: "1 change applied"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	texts := activityTexts(m)
	if len(texts) != 6 || texts[activityRow(m)] != "sync Synced 5.0s 1 change applied" {
		t.Fatalf("with its event: on row %d of %q", activityRow(m), texts)
	}
	m, _ = m.clickHit("act:op:1") // drawn before the event came
	if m.eventModal == nil || m.eventModal.ev.Summary != "1 change applied" {
		t.Errorf("a click on the old row opens %+v", m.eventModal)
	}
	m = pressKeys(t, m, "esc")
	want := m.actSel
	testBackend(m).AddEvent(model.Event{App: "blog", Time: at(9), Action: "stop", Result: "ok"})
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.actSel != want || activityRow(m) != 1 {
		t.Errorf("a new event: on %q, row %d; want %q on row 1", m.actSel, activityRow(m), want)
	}
	// Another app starts at its newest row.
	if m = pressKeys(t, onSidebar(m), "down", "2"); m.selectedApp() != "shop" || activityRow(m) != 0 {
		t.Errorf("on %s: row %d", m.selectedApp(), activityRow(m))
	}
}

// TestActivityScrolls: the wheel and paging scroll a long ACTIVITY under its head,
// with the selected row on show.
func TestActivityScrolls(t *testing.T) {
	for _, size := range pageSizes[:5] {
		m := pageModel(t, size[0], size[1], nil)
		for i := range 60 {
			testBackend(m).AddEvent(model.Event{App: "blog", Time: at(float64(i)), Action: "check", Result: "ok", Summary: fmt.Sprintf("pass %d", i)})
		}
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "2")
		rows, n := m.activityWindow()
		first := func(m Model) string {
			w, h := m.activityRoom()
			return m.activityBlock(w, h).hits[0].id
		}
		place := ""
		for _, h := range m.draw().hits {
			if h.id == "act:"+rows[1].id() {
				place = h.id
				m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: h.x, Y: h.y}))
			}
		}
		if place == "" || first(m) != "act:"+rows[3].id() || activityRow(m) != 3 {
			t.Errorf("%v: after the wheel the first row is %s, the cursor on %d", size, first(m), activityRow(m))
		}
		for range 60 {
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		if got := first(m); got != "act:"+rows[len(rows)-n].id() {
			t.Errorf("%v: pgdown ends at %s", size, got)
		}
		for range n {
			m = pressKeys(t, m, "j")
		}
		if activityRow(m) != len(rows)-1 {
			t.Errorf("%v: j ends on row %d of %d", size, activityRow(m), len(rows))
		}
	}
}

// TestSidePanels: what stands beside a page, or below it, at each layout, and where
// tab goes. The Overview has EVENTS, a host's page its ACTIVITY where an app's has one.
func TestSidePanels(t *testing.T) {
	for _, c := range []struct {
		size  [2]int
		page  string
		host  string
		dock  string
		focus []focus
	}{
		{pageSizes[0], "activity 196,1 114x26 logs 196,27 114x59", "activity 196,1 114x85", "logs 196,19 114x67", []focus{focusActivity, focusLogs, focusSidebar, focusMain}},
		{pageSizes[1], "activity 0,65 77x21 logs 77,65 77x21", "activity 0,65 154x21", "logs 77,65 77x21", []focus{focusActivity, focusLogs, focusSidebar, focusMain}},
		{pageSizes[2], "activity 0,37 60x12 logs 60,37 60x12", "activity 0,37 120x12", "logs 60,37 60x12", []focus{focusActivity, focusLogs, focusSidebar, focusMain}},
		{pageSizes[3], "events", "events", "events", []focus{focusEvents, focusSidebar, focusMain}},
		{pageSizes[4], "events", "events", "events", []focus{focusEvents, focusSidebar, focusMain}},
	} {
		panes := func(m Model) string {
			var out []string
			for _, h := range m.draw().hits {
				switch h.id {
				case "pane:events":
					out = append(out, "events")
				case "pane:activity", "pane:logs":
					out = append(out, fmt.Sprintf("%s %d,%d %dx%d", h.id[len("pane:"):], h.x, h.y, h.w, h.h))
				}
			}
			return strings.Join(out, " ")
		}
		m := logsModel(t, c.size[0], c.size[1])
		if got := panes(m); got != c.page {
			t.Errorf("%v: %q, want %q", c.size, got, c.page)
		}
		for k, want := range map[string]string{"0": "events", "4": c.host, "d": c.dock} {
			if got := panes(pressKeys(t, m, k)); got != want {
				t.Errorf("%v: after %s: %q, want %q", c.size, k, got, want)
			}
		}
		for i, want := range c.focus {
			if m = pressKeys(t, m, "tab"); m.focus != want {
				t.Errorf("%v: tab %d: focus %v, want %v", c.size, i+1, m.focus, want)
			}
		}
	}
}

// TestActivityAndLogKeys: 2 and 5 on each layout, with hidden panels too; without an
// app open 5 lists every operation, those of no app among them.
func TestActivityAndLogKeys(t *testing.T) {
	for _, size := range pageSizes {
		m := logsModel(t, size[0], size[1])
		act, logs := pressKeys(t, m, "2"), pressKeys(t, m, "5")
		if m.onePage() {
			if act.focus != focusActivity || logs.focus != focusLogs || !act.pageShown() || !logs.pageShown() {
				t.Errorf("%v: 2 focuses %v, 5 %v", size, act.focus, logs.focus)
			}
		} else if act.tab != tabActivity || logs.tab != tabLogs || !act.activityFocused() || !logs.logsFocused() {
			t.Errorf("%v: 2 opens %v, 5 %v", size, act.tab, logs.tab)
		}
		m.finishOp(m.startHostOp("updates", "all hosts"), "done", nil)
		m.finishOp(m.startOp("sync", "blog"), "done", nil)
		ops := pressKeys(t, m, "esc", "esc", "0", "5")
		if ops.tab != tabOps || ops.selectedApp() != "" {
			t.Errorf("%v: 5 on the Overview: tab %v, app %q", size, ops.tab, ops.selectedApp())
		}
		text := stripANSI(ops.View().Content)
		for _, want := range []string{"Operations", "updates", "sync"} {
			if !strings.Contains(text, want) {
				t.Errorf("%v: 5 on the Overview lacks %q:\n%s", size, want, text)
			}
		}
		if got := activityTexts(m); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "updates") }) {
			t.Errorf("%v: ACTIVITY has a host-wide operation: %q", size, got)
		}
	}
	m := pressKeys(t, logsModel(t, 154, 87), "-", "-", "-")
	if m.eventsShown() || m.focus != focusMain {
		t.Fatalf("-: %d rows below, focus %v", m.eventsHeight(), m.focus)
	}
	if m = pressKeys(t, m, "2"); m.focus != focusActivity || m.eventsHeight() != 21 {
		t.Errorf("2 with hidden panels: focus %v, %d rows", m.focus, m.eventsHeight())
	}
	if m = pressKeys(t, m, "-", "-"); m.focus != focusMain {
		t.Errorf("hidden under the focus: focus %v, want main", m.focus)
	}
}

// TestPanelsAcrossResize: a focused ACTIVITY or LOGS is its tab where there are tabs,
// and the reverse.
func TestPanelsAcrossResize(t *testing.T) {
	for _, c := range []struct {
		keys  []string
		tab   mainTab
		focus focus
	}{{[]string{"tab"}, tabActivity, focusActivity}, {[]string{"tab", "tab"}, tabLogs, focusLogs}} {
		m := pressKeys(t, logsModel(t, 154, 87), c.keys...)
		for _, size := range [][2]int{{120, 32}, {310, 87}, {60, 24}, {154, 87}} {
			m = mustUpdate(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			tab, focus := c.tab, focusMain
			if m.onePage() {
				tab, focus = tabDetail, c.focus
			}
			if m.tab != tab || m.focus != focus || m.selectedApp() != "shop" {
				t.Errorf("%v: tab %v, focus %v; want %v, %v", size, m.tab, m.focus, tab, focus)
			}
		}
	}
}

// TestLogsFollowTheContainerRow: LOGS has the log of the container row under the
// cursor, and names it; on the error's row it keeps the one it had.
func TestLogsFollowTheContainerRow(t *testing.T) {
	for _, size := range pageSizes[:3] {
		m := logsModel(t, size[0], size[1])
		if text := stripANSI(m.View().Content); !strings.Contains(text, "LOGS · shop-web-1 ") || !strings.Contains(logsText(m), "web 150") {
			t.Fatalf("%v: the first container:\n%s", size, text)
		}
		m = pressKeys(t, m, "j")
		if text := stripANSI(m.View().Content); !strings.Contains(text, "LOGS · shop-db-1 ") || !strings.Contains(logsText(m), "db 003") || strings.Contains(logsText(m), "web") {
			t.Fatalf("%v: the second container:\n%s", size, text)
		}
		b := testBackend(m)
		b.Apps[1].Error = strings.Repeat("a long error that does not fit its two lines ", 40)
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "k", "k")
		if m.pageRowID() != errRowID {
			t.Fatalf("%v: on %q, want the error", size, m.pageRowID())
		}
		if _, name := m.logTarget(); name != "shop-web-1" {
			t.Errorf("%v: on the error the log is %q's, want the one it had", size, name)
		}
	}
}

// TestLogsWithoutContainer: LOGS says why it has nothing to read, and reads nothing.
func TestLogsWithoutContainer(t *testing.T) {
	for want, edit := range map[string]func(*model.AppStatus){
		"no container to read from":                  func(st *model.AppStatus) { st.Live = nil },
		"containers not known: the last sync failed": func(st *model.AppStatus) { st.Live, st.Sync = nil, model.SyncError },
		"containers not known: not checked yet":      func(st *model.AppStatus) { *st = model.AppStatus{App: st.App, Host: st.Host, Sync: model.SyncUnknown} },
	} {
		m := pageModel(t, 154, 87, edit)
		if got := strings.TrimSpace(logsText(m)); got != want || len(testBackend(m).LogReads) != 0 || m.logsTag() != "" {
			t.Errorf("%q, tag %q, reads %v; want %q", got, stripANSI(m.logsTag()), testBackend(m).LogReads, want)
		}
	}
}

// manyApps is an Overview of ten apps on one host, one container each.
func manyApps(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	b.Apps = nil
	for i := range 10 {
		name := fmt.Sprintf("app%d", i)
		b.Apps = append(b.Apps, model.AppStatus{App: name, Host: "demo", Sync: model.SyncSynced, Health: model.HealthHealthy,
			LastSync: goldenNow, Live: []model.Container{{ID: name, Name: name + "-web-1", State: "running"}}})
		b.LogLines[name+"-web-1"] = logLines(name, 5)
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// TestLogReadsRest: walking the apps reads no log, resting on one for a tick reads
// that one, once. Until the reply the panel has no other app's lines.
func TestLogReadsRest(t *testing.T) {
	m := manyApps(t, 310, 87)
	b := testBackend(m)
	var waits []tea.Cmd
	for i := range 10 {
		waits = append(waits, step(t, &m, kDown))
		if _, name := m.logTarget(); name != fmt.Sprintf("app%d-web-1", i) || !strings.Contains(logsText(m), "loading logs…") {
			t.Errorf("on app%d: log of %q:\n%s", i, name, logsText(m))
		}
	}
	for _, w := range waits[:9] {
		m = drainCmd(t, m, w)
	}
	if len(b.LogReads) != 0 {
		t.Fatalf("walking read %v", b.LogReads)
	}
	m = drainCmd(t, m, waits[9])
	if !slices.Equal(b.LogReads, []string{"app9/app9-web-1"}) || !strings.Contains(logsText(m), "app9 005") {
		t.Errorf("resting read %v:\n%s", b.LogReads, logsText(m))
	}
	step(t, &m, tea.KeyPressMsg{Code: tea.KeyUp})
	if strings.Contains(logsText(m), "app9") {
		t.Errorf("on app8, app9's log:\n%s", logsText(m))
	}
}

// TestLogReadsOnShow: the log is read on every tick while it is on show, and not at
// all under the Docker view, a dialog, the Overview, another tab, hidden panels or in
// a terminal that is too small. Coming back reads it at once.
func TestLogReadsOnShow(t *testing.T) {
	resize := func(w, h int) func(*testing.T, Model) Model {
		return func(t *testing.T, m Model) Model { return mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h}) }
	}
	press := func(keys ...string) func(*testing.T, Model) Model {
		return func(t *testing.T, m Model) Model { return pressKeys(t, m, keys...) }
	}
	for _, c := range []struct {
		name       string
		leave, rec func(*testing.T, Model) Model
	}{
		{"docker", press("d"), press("d")},
		{"dialog", press("a"), press("esc")},
		{"overview", press("0"), func(t *testing.T, m Model) Model { return pressKeys(t, onSidebar(m), "1") }},
		{"host", press("4"), press("1")},
		{"hidden", press("-", "-", "-"), press("+")},
		{"too small", resize(154, 15), resize(154, 87)},
		{"tabs", resize(120, 32), resize(154, 87)},
	} {
		m := logsModel(t, 154, 87)
		b := testBackend(m)
		reads := func() int { return len(b.LogReads) }
		if reads() != 1 {
			t.Fatalf("opening the page read %v", b.LogReads)
		}
		for range 3 {
			m = mustUpdate(t, m, tickMsg(goldenNow))
		}
		if reads() != 4 {
			t.Fatalf("three ticks: %d reads, want 4", reads())
		}
		m = c.leave(t, m)
		m = mustUpdate(t, mustUpdate(t, m, tickMsg(goldenNow)), tickMsg(goldenNow))
		if reads() != 4 {
			t.Errorf("%s: read %d times while off show", c.name, reads()-4)
		}
		if m = c.rec(t, m); reads() != 5 || !strings.Contains(logsText(m), "web 150") {
			t.Errorf("%s: back: %d reads, want 5:\n%s", c.name, reads(), logsText(m))
		}
	}
}

// TestLogTabReads: on the tabs the log is read on its tab only.
func TestLogTabReads(t *testing.T) {
	for _, size := range pageSizes[3:] {
		m := logsModel(t, size[0], size[1])
		b := testBackend(m)
		if m = mustUpdate(t, m, tickMsg(goldenNow)); len(b.LogReads) != 0 {
			t.Errorf("%v: Detail read %v", size, b.LogReads)
		}
		if m = pressKeys(t, m, "5"); len(b.LogReads) != 1 || !strings.Contains(stripANSI(m.View().Content), "web 150") {
			t.Errorf("%v: the Log tab: reads %v", size, b.LogReads)
		}
		if m = mustUpdate(t, pressKeys(t, m, "2"), tickMsg(goldenNow)); len(b.LogReads) != 1 {
			t.Errorf("%v: Activity read %v", size, b.LogReads)
		}
	}
}

// TestLogStaleReplies: one read runs at a time. A reply for a container that is no
// longer selected is dropped and the selected one is read then; one that lands off
// show leaves nothing behind that stays at "loading".
func TestLogStaleReplies(t *testing.T) {
	m := goldenModel(t, 154, 87)
	b := testBackend(m)
	b.LogLines = map[string][]model.LogLine{"shop-web-1": logLines("web", 5), "shop-db-1": logLines("db", 5)}
	m = pressKeys(t, shopWithTwoContainers(t, m), "down", "down")
	b.LogReads = nil
	m.ctrApp, m.ctrName, m.ctrLoaded = "", "", false
	read := step(t, &m, kEnter)
	step(t, &m, tickMsg(goldenNow)) // one at a time
	rest := step(t, &m, runeKey('j'))
	reply, ok := actionMsg(read).(ctrLogsMsg)
	if !ok || reply.container != "shop-web-1" {
		t.Fatalf("enter read %+v", reply)
	}
	step(t, &m, reply)
	if strings.Contains(logsText(m), "web") || !strings.Contains(logsText(m), "loading") {
		t.Errorf("web's reply on db's row:\n%s", logsText(m))
	}
	m = drainCmd(t, m, rest)
	if !slices.Equal(b.LogReads, []string{"shop/shop-web-1", "shop/shop-db-1"}) || !strings.Contains(logsText(m), "db 005") {
		t.Errorf("reads %v:\n%s", b.LogReads, logsText(m))
	}
	step(t, &m, ctrLogsMsg{seq: m.ctrSeq - 1, app: "shop", container: "shop-db-1", lines: logLines("old", 1)})
	if strings.Contains(logsText(m), "old") {
		t.Error("an older read's reply landed")
	}

	m = drainCmd(t, m, step(t, &m, runeKey('k'))) // rests on web
	m.ctrLoaded, m.ctrLogs = false, nil
	off := m.requestLogs()
	step(t, &m, runeKey('0'))
	m = drainCmd(t, m, off)
	if m = pressKeys(t, onSidebar(m), "1"); !strings.Contains(logsText(m), "web 005") {
		t.Errorf("after a reply off show:\n%s", logsText(m))
	}
}

// TestLogsFollowAndScroll: LOGS follows the newest lines until it is scrolled up or L
// is pressed; then it keeps its lines and is not read, until L.
func TestLogsFollowAndScroll(t *testing.T) {
	for _, size := range pageSizes {
		m := logsFocusedModel(t, size[0], size[1])
		b := testBackend(m)
		_, h := m.logsRoom()
		more := func() {
			b.LogLines["shop-web-1"] = append(b.LogLines["shop-web-1"], model.LogLine{Time: goldenNow, Stream: "stderr", Text: fmt.Sprintf("newest %d", len(b.LogReads))})
		}
		newest := func(m Model) string {
			lines := strings.Split(strings.TrimRight(logsText(m), "\n "), "\n")
			return strings.TrimSpace(lines[len(lines)-1])
		}
		more()
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if !strings.Contains(newest(m), "newest") || stripANSI(m.logsTag()) != "following" {
			t.Errorf("%v: following shows %q, tag %q", size, newest(m), stripANSI(m.logsTag()))
		}
		danger := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Danger).Render("┃")
		w, _ := m.logsRoom()
		if got := m.logsBlock(w, h).lines[h-1]; !strings.Contains(got, danger) {
			t.Errorf("%v: stderr's line %q lacks its mark", size, got)
		}

		up := key(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
		reads := len(b.LogReads)
		was := logsText(up)
		more()
		up = mustUpdate(t, up, tickMsg(goldenNow))
		if up.logFollow || logsText(up) != was || len(b.LogReads) != reads || stripANSI(up.logsTag()) != "paused" || was == logsText(m) {
			t.Errorf("%v: scrolled up: follow %v, %d reads, tag %q", size, up.logFollow, len(b.LogReads)-reads, stripANSI(up.logsTag()))
		}
		if up = pressKeys(t, up, "L"); !up.logFollow || !strings.Contains(newest(up), fmt.Sprintf("newest %d", reads)) {
			t.Errorf("%v: L shows %q", size, newest(up))
		}
		still := pressKeys(t, up, "L")
		if still.logFollow || logsText(still) != logsText(up) || still.screen != "" {
			t.Errorf("%v: a second L: follow %v, screen %q", size, still.logFollow, still.screen)
		}
	}
}

// TestLogsWheel: the wheel scrolls the panel under the pointer, whatever has the
// focus.
func TestLogsWheel(t *testing.T) {
	m := onSidebar(logsModel(t, 310, 87))
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: 250, Y: 60}))
	_, h := m.logsRoom()
	if m.logFollow || m.logOff != 150-h-3 || m.selectedApp() != "shop" {
		t.Errorf("follow %v, line %d, app %q; want line %d", m.logFollow, m.logOff, m.selectedApp(), 150-h-3)
	}
}

// TestLogsUnchangedReply: a reply with the same lines leaves the screen as it is.
func TestLogsUnchangedReply(t *testing.T) {
	m := logsModel(t, 310, 87)
	before := m.View().Content
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.View().Content != before || len(testBackend(m).LogReads) != 2 {
		t.Errorf("reads %v, or the screen changed", testBackend(m).LogReads)
	}
}

// TestLogsError: a runtime without logs shows its message, and is asked again on a
// tick, no sooner.
func TestLogsError(t *testing.T) {
	m := goldenModel(t, 154, 87)
	b := testBackend(m)
	step(t, &m, kDown)
	step(t, &m, kDown)
	read := step(t, &m, kEnter)
	b.Err = errors.New("logs are not supported")
	reply := actionMsg(read)
	b.Err = nil
	if cmd := step(t, &m, reply); cmd != nil {
		t.Error("a failed read asks for another at once")
	}
	if got := strings.Count(logsText(m), "logs are not supported"); got != 1 {
		t.Errorf("the message shows %d times:\n%s", got, logsText(m))
	}
}

// TestPanelTextIsScrubbed: escape codes in a log or an event do not reach the
// terminal.
func TestPanelTextIsScrubbed(t *testing.T) {
	m := logsModel(t, 310, 87)
	b := testBackend(m)
	b.LogLines["shop-web-1"] = []model.LogLine{{Time: goldenNow, Text: "one\x1b]0;title\x07\x1b[2Jtwo"}}
	b.AddEvent(model.Event{App: "shop", Time: goldenNow, Action: "sync", Result: "Error", Summary: "bad\x1b[2J\x1b]0;x\x07 end"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if out := m.View().Content; strings.Contains(out, "\x1b[2J") || strings.Contains(out, "\x1b]0") || !strings.Contains(stripANSI(out), "onetwo") {
		t.Errorf("an escape code is drawn:\n%q", logsText(m))
	}
}

// TestContainerKeepsTheLines: a container opened from the page has the lines that
// LOGS had.
func TestContainerKeepsTheLines(t *testing.T) {
	m := logsModel(t, 154, 87)
	step(t, &m, kEnter)
	if m.tab != tabContainer || !m.ctrLoaded || len(m.ctrLogs) != 150 {
		t.Errorf("tab %v, loaded %v, %d lines", m.tab, m.ctrLoaded, len(m.ctrLogs))
	}
}

// TestActivityFailedAmongOthers: the user's sync runs while another pass ends well,
// then fails: its row stays, stays selected, and shows and opens its error.
func TestActivityFailedAmongOthers(t *testing.T) {
	m := pressKeys(t, pageModel(t, 310, 87, nil), "2")
	now := goldenNow
	m.now = func() time.Time { return now }
	id := m.startOp("sync", "blog")
	m = pressKeys(t, m, "k")
	now = at(4)
	testBackend(m).AddEvent(model.Event{App: "blog", Time: at(3), Action: "sync", Result: "Synced", Summary: "another pass"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if row := activityTexts(m)[activityRow(m)]; row != "sync "+spinGlyph(m.spinFrame)+" running 4.0s in progress" {
		t.Errorf("while it runs: on %q", row)
	}
	now = at(10)
	m.finishOp(id, "", errors.New("daemon does not answer"))
	m = mustUpdate(t, m, toastExpiredMsg{})
	if row := activityTexts(m)[activityRow(m)]; row != "sync Error 10.0s daemon does not answer" {
		t.Errorf("failed: on %q", row)
	}
	testBackend(m).AddEvent(model.Event{App: "blog", Time: at(10), Action: "sync", Result: "Error", Summary: "compose up: exit 1"})
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "enter")
	if m.eventModal == nil || m.eventModal.ev.Summary != "compose up: exit 1" {
		t.Errorf("enter opens %+v, want the sync's own event", m.eventModal)
	}
}

// TestActivityPairedAnew: a finished sync paired with another pass's event, as its own
// was not there yet, keeps the selection when its own comes.
func TestActivityPairedAnew(t *testing.T) {
	m := pressKeys(t, pageModel(t, 310, 87, nil), "2")
	now := goldenNow
	m.now = func() time.Time { return now }
	id := m.startOp("sync", "blog")
	now = at(5)
	m.finishOp(id, "done", nil)
	add := func(sec float64, text string) {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: at(sec), Action: "sync", Result: "Synced", Summary: text})
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	add(3, "another pass")
	m = pressKeys(t, m, "k")
	if row := activityTexts(m)[activityRow(m)]; row != "sync Synced 5.0s another pass" {
		t.Fatalf("on %q", row)
	}
	add(5, "its own")
	if row := activityTexts(m)[activityRow(m)]; row != "sync Synced 5.0s its own" {
		t.Errorf("its own event came: on %q", row)
	}
}

// TestActivityRowGone: when the selected row leaves the list the cursor stays at its
// place.
func TestActivityRowGone(t *testing.T) {
	m := pressKeys(t, pageModel(t, 310, 87, nil), "2", "j", "j")
	rows, _ := m.activityWindow()
	m.events = slices.DeleteFunc(slices.Clone(m.events), func(ev model.Event) bool { return eventHitID(ev) == rows[2].id() })
	if got := activityRow(m); got != 2 {
		t.Errorf("the cursor is on row %d, want 2", got)
	}
}

// TestOpsListKeepsItsRow: in the list of every operation a new one does not move the
// selection, and moving in APPS leaves the list.
func TestOpsListKeepsItsRow(t *testing.T) {
	m := goldenModel(t, 120, 40)
	for _, app := range []string{"blog", "shop"} {
		m.finishOp(m.startOp("sync", app), "done", nil)
	}
	m = pressKeys(t, m, "0", "5")
	if m.focus != focusMain {
		m = pressKeys(t, m, "tab")
	}
	was := opUnderCursor(m) // no key has moved the cursor yet
	m.startOp("sync", "gitea")
	if m = mustUpdate(t, m, toastExpiredMsg{}); opUnderCursor(m) != was {
		t.Errorf("a new operation moved the selection from %s to %s", was, opUnderCursor(m))
	}
	if m = pressKeys(t, onSidebar(m), "j", "j"); m.tab == tabOps || m.selectedApp() == "" {
		t.Errorf("after moving in APPS: tab %v, app %q", m.tab, m.selectedApp())
	}
}

// opUnderCursor is the operation under the cursor of the list of every operation.
func opUnderCursor(m Model) string {
	return m.ops[len(m.ops)-1-m.opsTabCursor()].app
}

// TestLogPauseIsTheContainers: a paused log's place does not pass to a container
// opened before the page's log followed the cursor.
func TestLogPauseIsTheContainers(t *testing.T) {
	m := pressKeys(t, logsFocusedModel(t, 154, 87), "L", "esc")
	if m.logFollow {
		t.Fatal("L did not pause")
	}
	step(t, &m, runeKey('j')) // no rest: enter comes within the tick
	m = pressKeys(t, m, "enter", "esc")
	reads := len(testBackend(m).LogReads)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if _, name := m.logTarget(); name != "shop-db-1" || !m.logFollow || len(testBackend(m).LogReads) != reads+1 {
		t.Errorf("%s: follow %v, %d reads on a tick", name, m.logFollow, len(testBackend(m).LogReads)-reads)
	}
}

// TestLogsPausedKeepsLines: a reply on its way when LOGS is paused leaves the lines;
// half a page is a page key's step, and a wheel down at the end keeps following.
func TestLogsPausedKeepsLines(t *testing.T) {
	m := logsFocusedModel(t, 154, 87)
	_, h := m.logsRoom()
	m.scrollLogs(3)
	if !m.logFollow {
		t.Error("a scroll down at the end stopped the follow")
	}
	read := step(t, &m, tickMsg(goldenNow))
	step(t, &m, runeKey('L'))
	was := logsText(m)
	testBackend(m).LogLines["shop-web-1"] = logLines("late", 150)
	if m = drainCmd(t, m, read); logsText(m) != was {
		t.Error("a reply changed the paused log")
	}
	off := m.logOff
	if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp}); off-m.logOff != h/2 {
		t.Errorf("pgup moves %d lines, want %d", off-m.logOff, h/2)
	}
}

// TestLogQueuedReadWaitsForTheScreen: a read asked for while another ran does not
// start under a dialog or the Docker view.
func TestLogQueuedReadWaitsForTheScreen(t *testing.T) {
	for _, k := range []string{"d", "?"} {
		m := logsModel(t, 154, 87)
		m.ctrBusy = false
		read := m.requestLogs()
		m.requestLogs() // queued
		step(t, &m, runeKey(rune(k[0])))
		reply := actionMsg(read)
		reads := len(testBackend(m).LogReads)
		_, cmd := m.Update(reply)
		drainCmd(t, m, cmd)
		if n := len(testBackend(m).LogReads) - reads; n != 0 {
			t.Errorf("%s: %d reads under it", k, n)
		}
	}
}

// TestActivityOutlivesItsOperation: once the operation log has dropped the operation of
// the selected row, the cursor stays on its event.
func TestActivityOutlivesItsOperation(t *testing.T) {
	m := olderEvents(pageModel(t, 310, 87, nil))
	m.ops = []opEntry{{id: 1, verb: "refresh", app: "blog", start: at(-61), dur: time.Second, state: opOK}}
	m = pressKeys(t, m, "2")
	rows, _ := m.activityWindow()
	i := activityRow(m)
	if i != slices.IndexFunc(rows, func(a activity) bool { return a.op != nil }) || rows[i].ev == nil {
		t.Fatalf("on row %d of %q, want the refresh", i, activityTexts(m))
	}
	id := eventHitID(*rows[i].ev)
	m.ops = []opEntry{{id: 201, verb: "sync", app: "blog", start: at(-1)}}
	m = mustUpdate(t, m, toastExpiredMsg{})
	if rows, _ = m.activityWindow(); rows[activityRow(m)].id() != id {
		t.Errorf("on row %d of %q", activityRow(m), activityTexts(m))
	}
}
