package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// passing makes blog's snapshot say that a pass runs since that many seconds.
func passing(action string, sec float64) func(*model.AppStatus) {
	return func(st *model.AppStatus) {
		st.InFlight, st.InFlightAction, st.InFlightSince = true, action, at(-sec)
	}
}

// TestPassOfTheDaemon: a pass that this TUI did not start says what it is and since
// when, on the status line and in ACTIVITY, as far as the daemon tells it and its clock
// makes sense.
func TestPassOfTheDaemon(t *testing.T) {
	for _, c := range []struct {
		name   string
		edit   func(*model.AppStatus)
		status string
		row    string // "" for none
	}{
		{"a sync", passing("sync", 6), "syncing, 6s", "sync ⠋ running 6.0s in progress"},
		{"a check", passing("check", 1), "checking, 1s", "check ⠋ running 1.0s in progress"},
		{"a restart", passing("restart", 90), "restarting, 1m", "restart ⠋ running 1m30s in progress"},
		{"a discard", passing("discard", 3), "discarding, 3s", "discard ⠋ running 3.0s in progress"},
		{"an expiry", passing("preview-expire", 3), "expiring, 3s", "preview-expire ⠋ running 3.0s in progress"},
		{"an action of a newer daemon", passing("polish", 3), "working, 3s", "polish ⠋ running 3.0s in progress"},
		{"a clock ahead", passing("sync", -30), "syncing, 0s", "sync ⠋ running 0ms in progress"},
		{"24 h", passing("sync", 24*3600), "syncing, 24h", "sync ⠋ running 1440m00s in progress"},
		{"a clock far behind", passing("sync", 24*3600+1), "syncing", "sync ⠋ running in progress"},
		{"an older daemon", func(st *model.AppStatus) { st.InFlight = true }, "working", ""},
		{"idle", func(st *model.AppStatus) { st.InFlightSince, st.InFlightAction = at(-6), "sync" }, "", ""},
	} {
		m := pageModel(t, 310, 87, c.edit)
		line := stripANSI(pageLines(m)[0])
		if c.status != "" && line != "⠋ "+c.status+"     s, r and a are off until it ends" {
			t.Errorf("%s: status %q, want %q", c.name, line, c.status)
		}
		if c.status == "" && strings.Contains(line, "syncing") {
			t.Errorf("%s: status %q", c.name, line)
		}
		row := ""
		for _, text := range activityTexts(m) {
			if strings.Contains(text, "running") {
				row = text
			}
		}
		if row != c.row {
			t.Errorf("%s: row %q, want %q", c.name, row, c.row)
		}
	}

	m := pageModel(t, 310, 87, passing("sync", 6))
	m.snap.Hosts[0].Unreachable = true
	if texts := activityTexts(m); strings.Contains(strings.Join(texts, "\n"), "running") {
		t.Errorf("host down: %q", texts)
	}
}

// TestPassOfThisSession: a pass that this TUI started is its operation: one row, with
// the operation's own start, also while the snapshot is older than its end.
func TestPassOfThisSession(t *testing.T) {
	running := func(m Model) (out []string) {
		for _, text := range activityTexts(m) {
			if strings.Contains(text, "running") {
				out = append(out, text)
			}
		}
		return out
	}
	for _, c := range []struct {
		name string
		op   opEntry
		want []string
	}{
		{"ours", opEntry{verb: "sync", start: at(-9)}, []string{"sync ⠋ running 9.0s in progress"}},
		{"ours has ended", opEntry{verb: "sync", start: at(-9), dur: 8 * time.Second, state: opOK}, nil},
		{"after ours", opEntry{verb: "sync", start: at(-60), dur: 8 * time.Second, state: opOK}, []string{"sync ⠋ running 6.0s in progress"}},
		{"ours waits for a check", opEntry{verb: "restart", start: at(-2)},
			[]string{"restart ⠋ running 2.0s in progress", "sync ⠋ running 6.0s in progress"}},
	} {
		m := pageModel(t, 310, 87, passing("sync", 6))
		c.op.id, c.op.app = 1, "blog"
		m.ops = []opEntry{c.op}
		if got := running(m); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	m := pageModel(t, 310, 87, passing("sync", 6))
	m.ops = []opEntry{{id: 1, app: "blog", verb: "sync", start: at(-9)}}
	if line := stripANSI(pageLines(m)[0]); !strings.HasPrefix(line, "⠋ syncing, 9s ") {
		t.Errorf("status of ours: %q", line)
	}
	// What runs for another app, or for a git host of the name, is not this app's.
	for _, op := range []opEntry{{app: "shop"}, {app: "blog", noApp: true}} {
		op.id, op.verb, op.start = 1, "sync", at(-9)
		m = pageModel(t, 310, 87, passing("sync", 6))
		m.ops = []opEntry{op}
		if got := running(m); !slices.Contains(got, "sync ⠋ running 6.0s in progress") {
			t.Errorf("with an operation on %s (no app: %v): %q", op.app, op.noApp, got)
		}
	}
	// A refresh is the daemon's check.
	m = pageModel(t, 310, 87, passing("check", 6))
	m.ops = []opEntry{{id: 1, app: "blog", verb: "refresh", start: at(-9)}}
	if got := running(m); !slices.Equal(got, []string{"check ⠋ running 9.0s in progress"}) {
		t.Errorf("a refresh: %q", got)
	}
}

// TestHostPagePasses: a host's ACTIVITY has the passes of its apps, each a row of its own.
func TestHostPagePasses(t *testing.T) {
	m := hostModel(t, 310, 87)
	b := testBackend(m)
	for i := range b.Apps { // blog and shop on demo, gitea on seashore
		b.Apps[i].InFlight, b.Apps[i].InFlightAction, b.Apps[i].InFlightSince = true, "check", at(float64(-1-i))
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	var got []string
	for _, a := range m.activityRows() {
		if a.ev == nil {
			got = append(got, a.id())
		}
	}
	slices.Sort(got)
	if want := []string{"run:blog", "run:shop"}; !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// TestActivityTook: an event says how long it took; without that its operation does,
// and with neither nothing does.
func TestActivityTook(t *testing.T) {
	m := olderEvents(pageModel(t, 310, 87, nil))
	m.events = []model.Event{
		{App: "blog", Action: "check", Time: at(-60)}, {App: "blog", Action: "sync", Time: at(-90), TookMs: 14200},
		{App: "blog", Action: "check", Time: at(-120)},
	}
	m.ops = []opEntry{{id: 1, verb: "refresh", app: "blog", start: at(-121), dur: 1300 * time.Millisecond, state: opOK}}
	var took []string
	for _, a := range m.activities(m.currentApp()) {
		took = append(took, m.activityCells(a)[3])
	}
	if want := []string{"", "14.2s", "1.3s"}; !slices.Equal(took, want) {
		t.Errorf("took %q, want %q", took, want)
	}
	// The event's own time wins over the operation's.
	for i := range m.events {
		m.events[i].TookMs = 900
	}
	for _, a := range m.activities(m.currentApp()) {
		if got := m.activityCells(a)[3]; got != "900ms" {
			t.Errorf("%v: took %q, want the event's 900ms", a.at(), got)
		}
	}
}

// TestEventDialogTookAndBy: the facts of an event's dialog, with and without what the
// daemon tells.
func TestEventDialogTookAndBy(t *testing.T) {
	for _, c := range []struct {
		took int64
		by   string
		want string
	}{
		{14200, model.ByRequest, "Dec 18 18:41:00 · sync · took 14.2s · commit 4e1c0d2 · by hand"},
		{400, model.ByDaemon, "Dec 18 18:41:00 · sync · took 400ms · commit 4e1c0d2 · by seagull"},
		{0, "", "Dec 18 18:41:00 · sync · commit 4e1c0d2"},
		{0, "robot", "Dec 18 18:41:00 · sync · commit 4e1c0d2"},
	} {
		m := goldenModel(t, 154, 87)
		m.eventModal = &eventModalState{ev: model.Event{App: "blog", Time: goldenNow, Action: "sync", Result: "Synced",
			Revision: "4e1c0d2a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e", TookMs: c.took, By: c.by}}
		if got := boxLines(t, m)[0]; got != c.want {
			t.Errorf("%d by %q: %q, want %q", c.took, c.by, got, c.want)
		}
	}
	m := goldenModel(t, 154, 87)
	m.eventModal = &eventModalState{took: "3.0s", ev: model.Event{App: "blog", Time: goldenNow, Action: "sync", TookMs: 14200}}
	if got := boxLines(t, m)[0]; !strings.HasSuffix(got, "took 14.2s") {
		t.Errorf("with an operation's time too: %q", got)
	}
}

// passDialog is blog's page with the dialog open on its pass of the daemon.
func passDialog(t *testing.T, edit func(*model.AppStatus)) Model {
	t.Helper()
	m := pressKeys(t, pageModel(t, 310, 87, edit), "2", "enter")
	if m.eventModal == nil || m.eventModal.op == nil || m.eventModal.eventID() != "run:blog" {
		t.Fatalf("the pass did not open: %+v", m.eventModal)
	}
	return m
}

// passEnded reads a snapshot in which blog's pass is over, 2 s after the golden clock,
// with the status that edit makes and those events.
func passEnded(t *testing.T, m Model, edit func(*model.AppStatus), evs ...model.Event) Model {
	t.Helper()
	b := testBackend(m)
	b.Apps = slices.Clone(b.Apps)
	st := &b.Apps[0]
	st.InFlight, st.InFlightAction, st.InFlightSince, st.LastSync = false, "", time.Time{}, at(1)
	if edit != nil {
		edit(st)
	}
	for _, ev := range evs {
		b.AddEvent(ev)
	}
	return mustUpdate(t, m, tickMsg(at(2)))
}

func wantBox(t *testing.T, what string, m Model, facts, outcome string) {
	t.Helper()
	if got := boxLines(t, m); got[0] != facts || !strings.HasSuffix(got[1], outcome) {
		t.Errorf("%s: %q, want %q and %q", what, got[:2], facts, outcome)
	}
}

// TestDialogOfAPass: a dialog on a pass of the daemon runs with it, then goes on with
// the event that this pass left.
func TestDialogOfAPass(t *testing.T) {
	m := passDialog(t, passing("sync", 6))
	m.now = func() time.Time { return at(2) }
	m = mustUpdate(t, m, tickMsg(at(2)))
	wantBox(t, "running", m, "Dec 18 18:40:54 · sync · took 8.0s", "sync running  in progress")

	left := model.Event{App: "blog", Time: at(1), Action: "sync", Result: "Synced", Summary: "1 change applied", TookMs: 7000, By: model.ByDaemon}
	other := model.Event{App: "blog", Time: at(1.5), Action: "sync", Result: "Error", Summary: "a later one", TookMs: 500}
	const facts, outcome = "Dec 18 18:41:01 · sync · took 7.0s · by seagull", "synced  1 change applied"
	wantBox(t, "ended", passEnded(t, m, nil, left, other), facts, outcome)

	// A queued sync has the slot already.
	m = passDialog(t, passing("sync", 6))
	m = passEnded(t, m, func(st *model.AppStatus) {
		st.InFlight, st.InFlightAction, st.InFlightSince = true, "sync", at(1)
	}, left)
	wantBox(t, "replaced", m, facts, outcome)
}

// TestDialogOfAPassTakesNoOther: the event of another pass is not this one's, whether it
// comes with the end of this one or later: what the dialog says at the end stays.
func TestDialogOfAPassTakesNoOther(t *testing.T) {
	const facts = "Dec 18 18:40:54 · sync"
	synced := func(st *model.AppStatus) { st.Sync, st.Diff = model.SyncSynced, nil }
	event := func(edit func(*model.Event)) model.Event {
		ev := model.Event{App: "blog", Time: at(1), Action: "sync", Result: "Synced", Summary: "another", TookMs: 7000}
		edit(&ev)
		return ev
	}
	for _, c := range []struct {
		name string
		ev   model.Event
	}{
		{"a sync that began later", event(func(e *model.Event) { e.TookMs = 500 })},
		{"one that began before", event(func(e *model.Event) { e.TookMs = 8000 })},
		{"another action", event(func(e *model.Event) { e.Action = "check" })},
		{"another app", event(func(e *model.Event) { e.App = "shop" })},
		{"one that does not tell its time", event(func(e *model.Event) { e.TookMs, e.Time = 0, at(-6) })},
	} {
		m := passEnded(t, passDialog(t, passing("sync", 6)), synced, c.ev)
		if got := boxLines(t, m); got[0] != facts || strings.Contains(got[1], "another") {
			t.Errorf("%s: %q", c.name, got[:2])
		}
	}

	m := passEnded(t, passDialog(t, passing("sync", 6)), synced)
	wantBox(t, "ended", m, facts, "synced  nothing new")
	// Not even one that has this pass's start, nor another state of the app.
	m = passEnded(t, m, func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "boom" },
		event(func(e *model.Event) { e.By = model.ByRequest }),
		event(func(e *model.Event) { e.Time, e.TookMs, e.By = at(300), 3000, model.ByRequest }))
	wantBox(t, "5 minutes later", m, facts, "synced  nothing new")
}

// TestDialogOfAPassWaitsForItsEvents: a snapshot that came without events (a refused
// preview's) does not settle the dialog, nor does what follows it, until they are read.
func TestDialogOfAPassWaitsForItsEvents(t *testing.T) {
	m := passDialog(t, passing("sync", 6))
	snap := m.snap
	snap.Apps = slices.Clone(snap.Apps)
	for i := range snap.Apps {
		if snap.Apps[i].App == "blog" {
			snap.Apps[i].InFlight, snap.Apps[i].Sync, snap.Apps[i].Diff = false, model.SyncSynced, nil
		}
	}
	m = mustUpdate(t, m, previewRefusedMsg{app: "blog-x", err: errors.New("refused"), snap: snap})
	m = mustUpdate(t, m, tea.FocusMsg{})
	if m.eventModal == nil || m.eventModal.op == nil {
		t.Fatalf("the dialog settled without its events: %+v", m.eventModal)
	}
	ev := model.Event{App: "blog", Time: at(1), Action: "sync", Result: "Synced", Summary: "3 changes", TookMs: 7000}
	m = mustUpdate(t, m, refreshMsg{snap: snap, events: []model.Event{ev}})
	if got := boxLines(t, m); !strings.Contains(strings.Join(got, " "), "3 changes") {
		t.Errorf("with its events: %q", got)
	}
}

// TestDialogOfAQuietPass: a pass that left no event ends as the app's status says, where
// that is the pass's.
func TestDialogOfAQuietPass(t *testing.T) {
	const unknown = "unknown  its result is not known"
	state := func(s model.SyncStatus, items int) func(*model.AppStatus) {
		return func(st *model.AppStatus) {
			st.Sync, st.Diff = s, &model.Diff{Items: make([]model.DiffItem, items)}
		}
	}
	for _, c := range []struct {
		name, action string
		edit         func(*model.AppStatus)
		evs          []model.Event
		title, want  string
	}{
		{"synced", "check", state(model.SyncSynced, 0), nil, "synced", "synced  nothing new"},
		{"synced, with news since", "sync", state(model.SyncSynced, 0),
			[]model.Event{{App: "blog", Time: at(1.5), Action: "sync", Result: "Synced", TookMs: 400}}, "synced", "synced"},
		{"1 change", "sync", state(model.SyncOutOfSync, 1), nil, "out of sync", "out of sync  1 change is still pending"},
		{"3 changes", "sync", state(model.SyncOutOfSync, 3), nil, "out of sync", "out of sync  3 changes are still pending"},
		{"failed again", "sync", func(st *model.AppStatus) { st.Sync, st.Error = model.SyncError, "apply: boom" }, nil,
			"sync failed", "apply: boom"},
		{"no seal", "sync", state(model.SyncUnknown, 0), nil, "unknown", unknown},
		{"cut short", "sync", func(st *model.AppStatus) { st.Sync, st.LastSync = model.SyncSynced, at(-7) }, nil, "unknown", unknown},
		{"no pass", "restart", state(model.SyncSynced, 0), nil, "unknown", unknown},
		{"gone", "discard", func(st *model.AppStatus) { st.App = "other" }, nil, "unknown", unknown},
	} {
		m := passEnded(t, passDialog(t, passing(c.action, 6)), c.edit, c.evs...)
		if m.eventModal == nil {
			t.Errorf("%s: the dialog closed", c.name)
			continue
		}
		wantBox(t, c.name, m, "Dec 18 18:40:54 · "+c.action, c.want)
		if top := strings.Split(boxText(t, m), "\n")[0]; !strings.Contains(top, "· "+c.title+" ") {
			t.Errorf("%s: title %q, want %q", c.name, top, c.title)
		}
		if got := m.eventModalFailed(); got != (c.title == "sync failed") {
			t.Errorf("%s: failed %v", c.name, got)
		}
	}

	// A draft's error may quote its files.
	m := passDialog(t, passing("sync", 6))
	testBackend(m).Drafts = []model.DraftInfo{{Name: "blog", Host: "demo"}}
	m = passEnded(t, m, func(st *model.AppStatus) {
		st.Sync, st.Error = model.SyncError, "invalid variable expression ${PW:-hunter2"
	})
	if got := boxText(t, m); strings.Contains(got, "hunter2") || !strings.Contains(got, "${PW:") {
		t.Errorf("a draft's error: %s", got)
	}
}

// TestLastSyncColumn: the APPS table has the last real sync, not the last check, and no
// such column when no app has one: an older daemon does not tell it.
func TestLastSyncColumn(t *testing.T) {
	m := goldenModel(t, 310, 87)
	heads := func(m Model) []string { return ovTables(t, m, m.bodyWidth())[1].heads }
	m.focus = focusMain
	if got := heads(m); !slices.Contains(got, "last sync") || slices.Contains(got, "checked") {
		t.Errorf("columns %q", got)
	}
	for i := range m.snap.Apps {
		m.snap.Apps[i].LastDeploy = time.Time{}
	}
	if got, want := heads(m), []string{"host", "app", "sync", "health", "containers", "auto-sync"}; !slices.Equal(got, want) {
		t.Errorf("older daemon: columns %q, want %q", got, want)
	}
}
