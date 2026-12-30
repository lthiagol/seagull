package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// eventsOf is an event per summary, a minute apart, oldest first, of app.
func eventsOf(app string, from time.Time, summaries ...string) []model.Event {
	var out []model.Event
	for i, s := range summaries {
		out = append(out, model.Event{App: app, Time: from.Add(time.Duration(i) * time.Minute), Action: "sync", Result: "Synced", Summary: s})
	}
	return out
}

// navModel is multiModel with the events e1 to e4, of the two apps called blog in turn
// (e1 and e3 are lakeside's).
func navModel(t *testing.T) Model {
	t.Helper()
	m := multiModel(t, 160, 50, false)
	b := testBackend(m)
	b.EventLog = nil
	for i := range 4 {
		app := []string{"lakeside/blog", "seashore/blog"}[i%2]
		b.AddEvent(eventsOf(app, goldenNow.Add(time.Duration(i)*time.Minute), fmt.Sprintf("e%d", i+1))[0])
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// shown is the summary of the open event, or the verb and app of the open operation.
func shown(m Model) string {
	if m.eventModal == nil {
		return "closed"
	}
	if op := m.modalOp(); op != nil {
		return op.verb + " " + op.app
	}
	return m.eventModal.ev.Summary
}

// walkEvents are what n or p shows from the open one to the end, where the key is no
// longer offered.
func walkEvents(t *testing.T, m Model, k string) []string {
	t.Helper()
	out := []string{shown(m)}
	for range 20 {
		var rest string
		for _, kv := range m.eventKeys(openBody(m)) {
			rest += kv[0] + "|"
		}
		offered := strings.Contains(rest, nextPrev+"|") || strings.HasPrefix(rest, k+"|") || strings.Contains(rest, "|"+k+"|")
		next := pressKeys(t, m, k)
		if moved := next.eventModal.eventID() != m.eventModal.eventID(); moved != offered {
			t.Fatalf("on %s: %s moves %v, offered %v (%s)", shown(m), k, moved, offered, rest)
		} else if !moved {
			return out
		}
		m = next
		out = append(out, shown(m))
	}
	t.Fatal("no end")
	return nil
}

// openBody is the body of the open dialog.
func openBody(m Model) *modalBody { d, _ := m.dialog(); return d.body }

// TestEventNextPrevious: n and p go through the list the dialog came from, in its order
// and as it is filtered.
func TestEventNextPrevious(t *testing.T) {
	want := func(what string, m Model, k string, list ...string) {
		t.Helper()
		if got := walkEvents(t, m, k); !slices.Equal(got, list) {
			t.Errorf("%s, %s: %q, want %q", what, k, got, list)
		}
	}
	// EVENTS has the newest at the bottom.
	m := navModel(t)
	m.focus = focusEvents
	m.openEventAt(0)
	want("EVENTS", m, "n", "e1", "e2", "e3", "e4")
	m.openEventAt(3)
	want("EVENTS", m, "p", "e4", "e3", "e2", "e1")
	// One daemon's screen has its events alone.
	m.eventModal = nil
	m.setScreen("seashore")
	m.openEventAt(0)
	want("EVENTS of seashore", m, "n", "e2", "e4")

	// ACTIVITY has the newest first, and its own app's alone, whatever is selected.
	m = navModel(t)
	m.openApp("lakeside/blog", tabActivity)
	m.openActivity(m.activityRows(), 0)
	m.selectApp("seashore/blog")
	want("ACTIVITY", m, "n", "e3", "e1")
	// On a host's page it is of all apps of that host.
	m = navModel(t)
	m.openHostPage("seashore/demo")
	m.openActivity(m.activityRows(), 1)
	want("a host's ACTIVITY", m, "p", "e2", "e4")

	// The Ops tab, newest first.
	m = navModel(t)
	for _, app := range []string{"lakeside/blog", "seashore/blog", "lakeside/shop"} {
		m.finishOp(m.startOp("sync", app), "Synced / Healthy", nil)
	}
	m.openOp(0)
	want("Ops", m, "n", "sync lakeside/shop", "sync seashore/blog", "sync lakeside/blog")

	// The error of a page is in no list.
	m = editApp(t, navModel(t), "seashore/blog", func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "pull denied" })
	m.openApp("seashore/blog", tabDetail)
	m.openError()
	want("an error", m, "n", "pull denied")
	want("an error", m, "p", "pull denied")
}

// TestEventStaysOpen: events that arrive, or that leave the list, neither change the
// open one nor make n or p skip one. Events with one name are told apart.
func TestEventStaysOpen(t *testing.T) {
	m := navModel(t)
	m.focus = focusEvents
	m.openEventAt(3)
	b := testBackend(m)
	for i, s := range []string{"e5", "e6"} {
		b.AddEvent(eventsOf("lakeside/blog", goldenNow.Add(time.Duration(10+i)*time.Minute), s)[0])
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := walkEvents(t, m, "n"); !slices.Equal(got, []string{"e4", "e5", "e6"}) {
		t.Errorf("after two more: %q", got)
	}
	b.EventLog = slices.DeleteFunc(slices.Clone(b.EventLog), func(ev model.Event) bool { return ev.Summary == "e4" })
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if n, p := walkEvents(t, m, "n"), walkEvents(t, m, "p"); !slices.Equal(n, []string{"e4", "e5", "e6"}) || !slices.Equal(p, []string{"e4", "e3", "e2", "e1"}) {
		t.Errorf("after it left: %q and %q", n, p)
	}
	b.EventLog = b.EventLog[:1]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if n, p := walkEvents(t, m, "n"), walkEvents(t, m, "p"); !slices.Equal(n, []string{"e4", "e6"}) || !slices.Equal(p, []string{"e4"}) {
		t.Errorf("after all but the newest left: %q and %q", n, p)
	}

	m = navModel(t)
	b = testBackend(m)
	b.EventLog = nil
	for _, s := range []string{"one", "two", "three"} {
		b.AddEvent(eventsOf("lakeside/blog", goldenNow, s)[0])
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openEventAt(0)
	var got []string
	for range 3 {
		got = append(got, shown(m))
		m = pressKeys(t, m, "n")
	}
	if !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Errorf("three of one name: %q", got)
	}
}

// TestEventOpFollowsItsRow: a running operation opened from ACTIVITY keeps its place when
// its event takes the row, and an event there says how long its operation took.
func TestEventOpFollowsItsRow(t *testing.T) {
	m := navModel(t)
	m.openApp("lakeside/blog", tabActivity)
	now := goldenNow.Add(20 * time.Minute)
	m.now = func() time.Time { return now }
	id := m.startOp("sync", "lakeside/blog")
	m.openActivity(m.activityRows(), 0)
	if got := boxLines(t, m); !strings.HasPrefix(openTitle(m), "blog on demo · lakeside · sync running") || !strings.Contains(got[1], "in progress") {
		t.Errorf("running: %q %q", openTitle(m), got)
	}
	now = now.Add(14200 * time.Millisecond)
	m.finishOp(id, "Synced / Healthy", nil)
	testBackend(m).AddEvent(model.Event{App: "lakeside/blog", Time: now, Action: "sync", Result: "Synced", Summary: "1 change applied", Revision: "71c3e0b9aa"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := walkEvents(t, m, "n"); !slices.Equal(got, []string{"sync lakeside/blog", "e3", "e1"}) {
		t.Errorf("from the operation: %q", got)
	}
	m = pressKeys(t, m, "n", "p")
	if got, want := boxLines(t, m)[:2], []string{now.Local().Format("Jan 02 15:04:05") + " · sync · took 14.2s · commit 71c3e0b", m.icons.Check + " synced  1 change applied"}; !slices.Equal(got, want) {
		t.Errorf("its event has %q, want %q", got, want)
	}
	m.eventModal = nil
	m.openEventAt(len(m.visibleEvents()) - 1)
	if got := boxLines(t, m)[0]; strings.Contains(got, "took") {
		t.Errorf("an event of EVENTS has a duration: %q", got)
	}
}

func openTitle(m Model) string { d, _ := m.dialog(); return d.title }

// TestEventKeysClick: n and p of the key line are clicked apart, by key and by word.
func TestEventKeysClick(t *testing.T) {
	for _, w := range []int{160, 40} {
		m := navModel(t)
		m.focus = focusEvents
		m.openEventAt(1)
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: 24})
		d, _ := m.dialog()
		line := m.keyLine(d.keys, d.body.w)
		text := stripANSI(line.lines[0])
		label := map[int]string{160: "n/p next, previous event   enter open the app   esc close", 40: "n/p next, previous   esc close"}[w]
		if strings.TrimRight(text, " ") != label {
			t.Fatalf("%d cells: key line %q, want %q", w, text, label)
		}
		for at, want := range map[string]string{"n/": "e3", "/p": "e2", "next": "e3", "previous": "e1", "p next": "e1", ", ": "e2"} {
			x := strings.Index(text, at)
			id := ""
			for _, h := range line.hits {
				if x >= h.x && x < h.x+h.w {
					id = h.id
				}
			}
			got := m
			if id != "" {
				got = mustClickHit(t, m, id)
			}
			if shown(got) != want {
				t.Errorf("%d cells: a click on %q (%s) shows %s, want %s", w, at, id, shown(got), want)
			}
		}
	}
}

// TestEventOpensItsApp: enter opens the page of the event's app, not of the one selected
// behind or of the other daemon's, and from the Docker view too. It is not offered for
// an app that is gone, nor for an event of no app.
func TestEventOpensItsApp(t *testing.T) {
	for _, docker := range []bool{false, true} {
		m := navModel(t)
		m.selectApp("lakeside/blog")
		if docker {
			m = pressKeys(t, onSidebar(m), "d")
		}
		m.focus = focusEvents
		m.openEventAt(1)
		if openTitle(m) != "blog on demo · seashore · synced" {
			t.Fatalf("title %q", openTitle(m))
		}
		b := testBackend(m)
		b.Apps = append([]model.AppStatus{b.Apps[2], b.Apps[0]}, b.Apps[1])
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "enter")
		if st := m.currentApp(); m.eventModal != nil || m.docker || m.dashboardShown() || m.focus != focusMain || st == nil || st.App != "seashore/blog" {
			t.Errorf("docker %v: enter: dialog %v, docker %v, app %q", docker, m.eventModal != nil, m.docker, m.selectedApp())
		}
	}

	m := navModel(t)
	m.selectApp("lakeside/blog")
	m.openEventAt(1)
	b := testBackend(m)
	b.Apps = b.Apps[:2]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := pressKeys(t, m, "enter"); got.eventModal == nil || frameHas(m, "dlgkey:enter") || openTitle(m) != "blog · seashore · synced" {
		t.Errorf("gone: open %v, offered %v, title %q", got.eventModal != nil, frameHas(m, "dlgkey:enter"), openTitle(m))
	}
	m.eventModal = &eventModalState{ev: model.Event{Time: goldenNow, Action: "reload", Result: "ok"}}
	if frameHas(m, "dlgkey:enter") || pressKeys(t, m, "enter").eventModal == nil {
		t.Error("a config event opens an app")
	}
}

// TestEventSyncsAgain: s on a failed sync closes the dialog and syncs its app, by the
// guards of the page; it is on no other event.
func TestEventSyncsAgain(t *testing.T) {
	failed := model.Event{App: "seashore/blog", Time: goldenNow, Action: "sync", Result: "Error", Summary: "pull denied"}
	open := func(ev model.Event, edit func(*model.AppStatus)) Model {
		m := navModel(t)
		if edit != nil {
			m = editApp(t, m, "seashore/blog", edit)
		}
		m.selectApp("lakeside/blog")
		m.eventModal = &eventModalState{ev: ev}
		return m
	}
	m := open(failed, nil)
	if m = mustClickHit(t, m, "dlgkey:s"); m.selectedApp() != "seashore/blog" || m.eventModal != nil || len(m.ops) != 1 || m.ops[0].app != "seashore/blog" || m.ops[0].verb != "sync" || testBackend(m).Syncs != 1 {
		t.Errorf("s: dialog %v, operations %+v", m.eventModal != nil, m.ops)
	}
	down := multiModel(t, 160, 50, true)
	down.eventModal = &eventModalState{ev: failed}
	check, synced, gone := failed, failed, failed
	check.Action, synced.Result, gone.App = "check", "Synced", "seashore/gone"
	for what, m := range map[string]Model{
		"paused":    open(failed, func(st *model.AppStatus) { st.Paused = true }),
		"busy":      open(failed, func(st *model.AppStatus) { st.InFlight = true }),
		"host down": down,
		"a check":   open(check, nil),
		"synced":    open(synced, nil),
		"gone":      open(gone, nil),
	} {
		if got := pressKeys(t, m, "s"); got.eventModal == nil || len(got.ops) != 0 || frameHas(m, "dlgkey:s") {
			t.Errorf("%s: s: dialog %v, operations %+v, offered %v", what, got.eventModal != nil, got.ops, frameHas(m, "dlgkey:s"))
		}
	}
	// A failed operation too.
	m = navModel(t)
	m.finishOp(m.startOp("sync", "seashore/blog"), "", fmt.Errorf("pull denied"))
	m.openOp(0)
	if m = pressKeys(t, m, "s"); m.eventModal != nil || len(m.ops) != 2 || m.ops[1].app != "seashore/blog" {
		t.Errorf("s on an operation: dialog %v, operations %+v", m.eventModal != nil, m.ops)
	}
}

// TestEventSyncTwice: s pressed twice syncs the app of the event alone, from each list,
// with another app selected behind it. An app with no page to open is not synced.
func TestEventSyncTwice(t *testing.T) {
	failed := model.Event{App: "seashore/blog", Time: goldenNow.Add(time.Hour), Action: "sync", Result: "Error", Summary: "pull denied"}
	for name, open := range map[string]func(*Model){
		"EVENTS": func(m *Model) {
			m.openApp("lakeside/shop", tabDetail)
			m.focus = focusEvents
			m.openEventAt(len(m.visibleEvents()) - 1)
		},
		"ACTIVITY": func(m *Model) {
			m.openApp("seashore/blog", tabActivity)
			m.openActivity(m.activityRows(), 0)
			m.selectApp("lakeside/shop")
		},
		"Ops": func(m *Model) {
			m.finishOp(m.startOp("sync", "seashore/blog"), "", fmt.Errorf("pull denied"))
			m.ops[0].start = goldenNow.Add(-time.Hour)
			m.selectApp("lakeside/shop")
			m.openOps()
			m.openOp(0)
		},
	} {
		m := navModel(t)
		testBackend(m).AddEvent(failed)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		open(&m)
		if !m.canSyncAgain() {
			t.Fatalf("%s: s is not offered on %q", name, openTitle(m))
		}
		before := len(m.ops)
		for range 2 { // the second comes before the first one's sync ends
			next, _ := m.Update(runeKey('s'))
			m = next.(Model)
		}
		if got := m.ops[before:]; len(got) != 1 || got[0].verb != "sync" || got[0].app != "seashore/blog" || m.eventModal != nil || m.selectedApp() != "seashore/blog" {
			t.Errorf("%s: operations %+v, dialog %v, on %q", name, got, m.eventModal != nil, m.selectedApp())
		}
	}
}

// TestEventOfNoApp: an operation on no app opens none, also where an app has its name.
func TestEventOfNoApp(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.finishOp(m.startHostOp("credential", "blog"), "", fmt.Errorf("refused ${PW:-text"))
	m.openOp(0)
	if got := pressKeys(t, m, "enter"); got.eventModal == nil || frameHas(m, "dlgkey:enter") || openTitle(m) != "blog · credential failed" {
		t.Errorf("open %v, offered %v, title %q", got.eventModal != nil, frameHas(m, "dlgkey:enter"), openTitle(m))
	}
}

// TestEventPlaceOfOneThatLeft: in ACTIVITY and Ops, which have the newest first, n and p
// go on from the time of an entry that has left the list.
func TestEventPlaceOfOneThatLeft(t *testing.T) {
	want := func(what string, m Model, n, p []string) {
		t.Helper()
		if gotN, gotP := walkEvents(t, m, "n"), walkEvents(t, m, "p"); !slices.Equal(gotN, n) || !slices.Equal(gotP, p) {
			t.Errorf("%s: %q and %q, want %q and %q", what, gotN, gotP, n, p)
		}
	}
	m := navModel(t)
	b := testBackend(m)
	b.AddEvent(eventsOf("lakeside/blog", goldenNow.Add(10*time.Minute), "e5")[0])
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openApp("lakeside/blog", tabActivity)
	m.openActivity(m.activityRows(), 1)
	b.EventLog = slices.DeleteFunc(slices.Clone(b.EventLog), func(ev model.Event) bool { return ev.Summary == "e3" })
	want("ACTIVITY", mustUpdate(t, m, tickMsg(goldenNow)), []string{"e3", "e1"}, []string{"e3", "e5"})

	m = navModel(t)
	for i, app := range []string{"lakeside/blog", "seashore/blog", "lakeside/shop"} {
		m.finishOp(m.startOp("sync", app), "Synced / Healthy", nil)
		m.ops[i].start = goldenNow.Add(time.Duration(i) * time.Minute)
	}
	m.openOp(1)
	m.ops = slices.Delete(slices.Clone(m.ops), 1, 2)
	want("Ops", m, []string{"sync seashore/blog", "sync lakeside/blog"}, []string{"sync seashore/blog", "sync lakeside/shop"})
}

// TestOpOutcome: what the dialog of a finished operation says: a sync's or a check's
// state, else what was done and how the app is now. An app that is gone has no state, and
// the hold of auto-sync is no pause of the containers.
func TestOpOutcome(t *testing.T) {
	for _, c := range []struct{ verb, text, title, line string }{
		{"refresh", "OutOfSync / Degraded", "out of sync", "out of sync  degraded"},
		{"sync", "Synced / Healthy", "synced", "synced  healthy"},
		{"pause-reconcile", "Error / Missing", "auto-sync held", "auto-sync held  the app is now: sync failed, missing"},
		{"resume-reconcile", "Synced / Healthy", "auto-sync resumed", "auto-sync resumed  the app is now: synced, healthy"},
		{"pause", "OutOfSync / Degraded", "paused", "paused  the app is now: out of sync, degraded"},
		{"discard", noStatus, "discarded", "discarded"},
	} {
		m := goldenModel(t, 120, 32)
		m.finishOp(m.startOp(c.verb, "blog"), c.text, nil)
		m.openOp(0)
		_, line, _ := strings.Cut(boxLines(t, m)[1], " ")
		if openTitle(m) != "blog on demo · "+c.title || line != c.line {
			t.Errorf("%s: title %q, line %q, want %q and %q", c.verb, openTitle(m), line, c.title, c.line)
		}
	}
	m := goldenModel(t, 120, 32)
	m.openApp("blog", tabDetail)
	if m = pressKeys(t, m, "P", "P"); len(m.ops) != 2 || m.ops[0].verb != "pause-reconcile" || m.ops[1].verb != "resume-reconcile" {
		t.Errorf("P twice: operations %+v", m.ops)
	}
	// A table names them in a word, which leaves the other columns their room.
	for _, keys := range [][]string{{"2"}, {"0", "5"}} {
		if got := viewText(pressKeys(t, m, keys...)); strings.Contains(got, "e-reconcile") || !strings.Contains(got, " hold ") || !strings.Contains(got, " resume ") {
			t.Errorf("%v: a long verb in a table:\n%s", keys, got)
		}
	}

}

// TestEventTexts: the title says what came of it, and the texts of the daemon show their
// control characters. Of a draft, a preview or an app that is gone an error has no value.
func TestEventTexts(t *testing.T) {
	for _, c := range []struct{ action, result, want string }{
		{"sync", "OutOfSync", "out of sync"}, {"check", "Synced", "synced"}, {"check", "Error", "check failed"}, {"refresh", "error", "check failed"},
		{"restart", "ok", "restarted"}, {"stop", "error", "stop failed"}, {"pause-reconcile", "ok", "auto-sync held"}, {"new-thing", "ok", "new thing done"},
		{"sync", "", "unknown"}, {"sync", "Odd\x1b", `Odd\x1b`},
	} {
		if got := eventState(c.action, c.result); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.action, c.result, got, c.want)
		}
	}

	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	text := "bad\x1b[2J line ${PW:-hunter2end\nsecond\tline"
	for app, masked := range map[string]bool{"blog": false, "ledger": true, "gone": true} {
		m.eventModal = &eventModalState{ev: model.Event{App: app, Time: goldenNow, Action: "sync", Result: "Error", Summary: text}}
		want := []string{`┃ bad\x1b[2J line ${PW:-hunter2end`, "┃ second line"}
		if masked {
			want[0] = `┃ bad\x1b[2J line ${PW:***`
		}
		if got := boxLines(t, m)[1:3]; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", app, got, want)
		}
		op := m // a failed operation too
		op.finishOp(op.startOp("sync", app), "", fmt.Errorf("%s", text))
		op.openOp(0)
		want[0] = strings.Replace(want[0], `\x1b[2J`, "", 1) // wireErr took it out
		if got := boxLines(t, op)[1:3]; !slices.Equal(got, want) {
			t.Errorf("operation on %s: %q, want %q", app, got, want)
		}
	}
	if bar := markColors(t, openBoxRow(t, m, "second")); !strings.HasPrefix(bar, "<danger>┃ <text>second") {
		t.Errorf("an error is drawn %q", bar)
	}
	m.eventModal = &eventModalState{ev: model.Event{App: "blog", Time: goldenNow, Action: "sync", Result: "Synced",
		Changes: []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "image", Old: "a\x07", New: "b\x07"}}}}}
	if box := boxText(t, m); !strings.Contains(box, `a\x07`) || !strings.Contains(box, `b\x07`) {
		t.Errorf("control characters of a change:\n%s", box)
	}
}

// TestEventsOldest: g in EVENTS goes to the oldest event and pauses the tail, which the
// screen says; enter opens that event.
func TestEventsOldest(t *testing.T) {
	m := goldenModel(t, 100, 30)
	for i := range 30 {
		testBackend(m).AddEvent(model.Event{App: "blog", Time: goldenNow.Add(time.Duration(i) * time.Minute),
			Action: "check", Result: string(model.SyncSynced), Summary: fmt.Sprintf("event %d", i)})
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.focus = focusEvents
	if m.evPaused || strings.Contains(frameText(m), "paused") {
		t.Fatal("the tail starts paused")
	}
	oldest := slices.MinFunc(m.visibleEvents(), func(a, b model.Event) int { return a.Time.Compare(b.Time) })
	m = pressKeys(t, m, "g")
	if !m.evPaused || !strings.Contains(frameText(m), "paused") {
		t.Errorf("paused %v, and the screen:\n%s", m.evPaused, frameText(m))
	}
	if m = pressKeys(t, m, "enter"); m.eventModal == nil || !m.eventModal.ev.Time.Equal(oldest.Time) {
		t.Errorf("enter opens %+v, want %+v", m.eventModal, oldest)
	}
}
