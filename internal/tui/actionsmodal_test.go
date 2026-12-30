package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// actionsOn is m with the actions of app open.
func actionsOn(t *testing.T, m Model, app string) Model {
	t.Helper()
	if !m.selectApp(app) {
		t.Fatalf("no row for %s", app)
	}
	m.dash = false
	m.tab = tabDetail
	if m = pressKeys(t, onSidebar(m), "a"); !m.actionsOpen || m.actionsFor != app {
		t.Fatalf("a: open %v for %q, want %s", m.actionsOpen, m.actionsFor, app)
	}
	return m
}

// editApp changes the app's status and reads the snapshot again.
func editApp(t *testing.T, m Model, app string, edit func(*model.AppStatus)) Model {
	t.Helper()
	b := testBackend(m)
	b.Apps = slices.Clone(b.Apps)
	for i := range b.Apps {
		if b.Apps[i].App == app {
			edit(&b.Apps[i])
		}
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// TestActionsListWhatCanRun: a row for each action that can run by the state of the
// containers, with how many it concerns, and one line that says why not the others.
func TestActionsListWhatCanRun(t *testing.T) {
	const hold = " Auto-sync is on: stop and pause also hold it until you press P."
	for _, c := range []struct {
		states string
		want   []string
	}{
		{"running", []string{"The container runs now." + hold,
			"▸ r restart   stops and starts the container", "s stop      stops it, keeps the container", "p pause     freezes it in memory",
			"Not now: t start and u unpause (nothing is stopped or paused)"}},
		{"running running", []string{"2 containers run now." + hold,
			"▸ r restart   stops and starts both containers", "s stop      stops both, keeps the containers", "p pause     freezes both in memory",
			"Not now: t start and u unpause (nothing is stopped or paused)"}},
		{"running exited running", []string{"2 of 3 containers run now: 1 is stopped." + hold,
			"▸ r restart   stops and starts all 3 containers", "s stop      stops 2 of 3, keeps the containers", "p pause     freezes 2 of 3 in memory",
			"t start     starts 1 of 3", "Not now: u unpause (nothing is paused)"}},
		{"restarting paused", []string{"1 of 2 containers runs now: 1 is paused. Auto-sync is on: stop also holds it until you press P.",
			"▸ r restart   stops and starts both containers", "s stop      stops both, keeps the containers",
			"Not now: p pause (something is paused), t start (nothing is stopped), u unpause (something runs)"}},
		{"restarting", []string{"The container runs now. Auto-sync is on: stop also holds it until you press P.",
			"▸ r restart   stops and starts the container", "s stop      stops it, keeps the container",
			"Not now: p pause (something is restarting), t start and u unpause (nothing is stopped or paused)"}},
		{"running restarting exited", []string{"2 of 3 containers run now: 1 is stopped. Auto-sync is on: stop also holds it until you press P.",
			"▸ r restart   stops and starts all 3 containers", "s stop      stops 2 of 3, keeps the containers", "t start     starts 1 of 3",
			"Not now: p pause (something is restarting), u unpause (nothing is paused)"}},
		{"running exited paused", []string{"1 of 3 containers runs now: 1 is stopped, 1 is paused. Auto-sync is on: stop also holds it until you press P.",
			"▸ r restart   stops and starts all 3 containers", "s stop      stops 2 of 3, keeps the containers",
			"Not now: p pause and t start (something is paused), u unpause (something runs)"}},
		{"exited paused", []string{"No container runs now: 1 is stopped, 1 is paused.", "▸ u unpause   goes on with 1 of 2",
			"Not now: r restart, s stop and p pause (nothing runs), t start (something is paused)"}},
		{"exited", []string{"The container is stopped.", "▸ t start     starts the container",
			"Not now: r restart, s stop and p pause (nothing runs), u unpause (nothing is paused)"}},
		{"exited created dead", []string{"No container runs now: 3 are stopped.", "▸ t start     starts all 3 containers",
			"Not now: r restart, s stop and p pause (nothing runs), u unpause (nothing is paused)"}},
		{"paused paused", []string{"No container runs now: 2 are paused.", "▸ u unpause   goes on with both containers",
			"Not now: r restart, s stop and p pause (nothing runs), t start (nothing is stopped)"}},
		{"", []string{"No containers yet: s creates them on the app's page."}},
	} {
		m := actionsOn(t, withLive(t, goldenModel(t, 120, 32), "blog", strings.Fields(c.states)...), "blog")
		got := oneSpaced(strings.Join(boxLines(t, m), " "))
		keys := " ↑/↓ move enter run esc cancel"
		if c.states == "" {
			keys = " esc close"
		}
		if want := oneSpaced(strings.Join(c.want, " ")) + keys; got != want {
			t.Errorf("%q:\n%s\nwant\n%s", c.states, got, want)
		}
	}
}

// TestActionsNotKnown: where the snapshot does not say which containers there are every
// action is listed, and the text says why. An app that is gone, one on a host that is
// down and a draft that was never sealed have none.
func TestActionsNotKnown(t *testing.T) {
	five := []string{"restart", "stop", "pause", "start", "unpause"}
	check := func(what string, m Model, text string, want []string) {
		t.Helper()
		rows, got := m.actionRows()
		var names []string
		for _, a := range rows {
			names = append(names, a.action)
		}
		if !strings.HasPrefix(got, text) || !slices.Equal(names, want) {
			t.Errorf("%s: %q with %q, want %q with %q", what, got, names, text, want)
		}
	}
	m := goldenModel(t, 120, 32)
	m.actionsFor = "blog"
	check("failed", editApp(t, m, "blog", func(st *model.AppStatus) { st.Sync = model.SyncError }), "The containers are not known: the last pass failed.", five)
	check("never checked", editApp(t, m, "blog", func(st *model.AppStatus) { st.Sync, st.LastSync = model.SyncUnknown, time.Time{} }),
		"The containers are not known: the app was never checked.", five)
	m = editApp(t, withLive(t, m, "blog", "running"), "blog", func(st *model.AppStatus) { st.Sync = model.SyncOutOfSync })
	testBackend(m).Hosts = []model.HostPill{{Name: "demo", Unreachable: true}, {Name: "seashore"}}
	check("host down", mustUpdate(t, m, tickMsg(goldenNow)), "Nothing can run now: demo does not answer.", nil)

	m = goldenModel(t, 120, 32)
	m.actionsFor = "gone"
	check("gone", m, "seagull has no app of this name any more.", nil)
	goldenDraftFixture(testBackend(m), false)
	m.actionsFor = "ledger"
	draft := func(edit func(*model.DraftInfo)) Model {
		b := testBackend(m)
		for i := range b.Drafts {
			if b.Drafts[i].Name == "ledger" {
				edit(&b.Drafts[i])
			}
		}
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	check("not sealed", draft(func(d *model.DraftInfo) { d.Seals = 0 }), "No containers: the draft is not sealed yet.", nil)
	check("handed over with no seals", withLive(t, draft(func(d *model.DraftInfo) { d.Seals, d.HandedOver = 0, true }), "ledger", "exited"),
		"The container is stopped.", []string{"start"})
}

// TestActionsHeld: the text of an app whose auto-sync is held says what resumes it, and
// that s creates nothing before.
func TestActionsHeld(t *testing.T) {
	for _, c := range []struct {
		states []string
		want   string
	}{
		{[]string{"running"}, "The container runs now. Auto-sync is held: P resumes it."},
		{nil, "No containers yet, and s (sync) is refused until you press P: then it creates them on the app's page."},
	} {
		m := editApp(t, withLive(t, goldenModel(t, 120, 32), "blog", c.states...), "blog", func(st *model.AppStatus) { st.Paused = true })
		m.actionsFor = "blog"
		if _, got := m.actionRows(); got != c.want {
			t.Errorf("%q: %q, want %q", c.states, got, c.want)
		}
	}
}

// TestActionsWhileBusy: while a pass of the app runs the menu lists nothing and no key
// runs or moves; when it ends the cursor is on its action again, or on none when that is
// gone. The confirm of stop stays open and y does nothing.
func TestActionsWhileBusy(t *testing.T) {
	calls := func(m Model) []string { return testBackend(m).LifecycleCalls }
	busy := func(m Model, on bool) Model {
		return editApp(t, m, "blog", func(st *model.AppStatus) { st.InFlight = on })
	}
	m := pressKeys(t, actionsOn(t, withLive(t, goldenModel(t, 120, 32), "blog", "running"), "blog"), "j", "j")
	m = busy(m, true)
	want := []string{"Nothing can run now: a pass of the app is in progress. The actions", "are back when it ends.", "esc close"}
	if got := boxLines(t, m); !slices.Equal(got, want) {
		t.Errorf("busy: %q, want %q", got, want)
	}
	m = pressKeys(t, m, "r", "s", "enter", "k")
	if !m.actionsOpen || m.confirm != nil || len(calls(m)) != 0 {
		t.Errorf("keys while busy: open %v, confirm %+v, calls %v", m.actionsOpen, m.confirm, calls(m))
	}
	if got := busy(m, false); got.actionsCur != "pause" || !strings.Contains(boxText(t, got), "▸ p pause") {
		t.Errorf("after it: the cursor is on %q", got.actionsCur)
	}
	if got := busy(withLive(t, m, "blog", "exited"), false); got.actionsCur != "" || strings.Contains(boxText(t, got), "▸") {
		t.Errorf("after it stopped the container: the cursor is on %q", got.actionsCur)
	}

	m = busy(pressKeys(t, busy(withLive(t, m, "blog", "running"), false), "s"), true)
	want = []string{"Stops blog-web-1.", "Auto-sync is held until you press P.", "A pass of the app is in progress: y works when it ends.", "esc keep it running"}
	if got := boxLines(t, m); !slices.Equal(got, want) {
		t.Errorf("confirm while busy: %q, want %q", got, want)
	}
	if m = pressKeys(t, m, "y"); m.confirm == nil || len(calls(m)) != 0 {
		t.Errorf("y while busy: confirm %+v, calls %v", m.confirm, calls(m))
	}
	if m = pressKeys(t, busy(m, false), "y"); m.confirm != nil || !slices.Equal(calls(m), []string{"blog:stop"}) {
		t.Errorf("y after it: confirm %+v, calls %v", m.confirm, calls(m))
	}
}

// TestActionsReachReplicas: an extra replica is one to remove, but its service is in the
// file, so the actions reach it.
func TestActionsReachReplicas(t *testing.T) {
	replica := func(states ...string) Model {
		m := editApp(t, withLive(t, goldenModel(t, 120, 32), "blog", states...), "blog", func(st *model.AppStatus) {
			st.Live[1].Name, st.Live[1].Service = "blog-web-2", "web"
			st.Diff = &model.Diff{Items: []model.DiffItem{{Service: "web", Container: "blog-web-2", Type: model.DiffRemove, Reason: "extra replica"}}}
		})
		return actionsOn(t, m, "blog")
	}
	if got := boxLines(t, pressKeys(t, replica("running", "running"), "s"))[0]; got != "Stops blog-web-1 and blog-web-2." {
		t.Errorf("both run: confirm %q", got)
	}
	m := replica("exited", "running")
	if got := boxLines(t, m)[0]; !strings.HasPrefix(got, "1 of 2 containers runs now: 1 is stopped.") {
		t.Errorf("the replica runs: %q", got)
	}
	if got := boxLines(t, pressKeys(t, m, "s"))[0]; got != "Stops blog-web-2." {
		t.Errorf("the replica runs: confirm %q", got)
	}
}

// TestActionsLeaveOutRemoved: a container whose service left the compose file is not
// counted, as no action reaches it.
func TestActionsLeaveOutRemoved(t *testing.T) {
	m := editApp(t, withLive(t, goldenModel(t, 120, 32), "blog", "running", "running"), "blog", func(st *model.AppStatus) {
		st.Diff = &model.Diff{Items: []model.DiffItem{{Container: "blog-db-1", Type: model.DiffRemove}}}
	})
	m = actionsOn(t, m, "blog")
	if lines := boxLines(t, m); !strings.HasPrefix(lines[0], "The container runs now.") {
		t.Errorf("text %q", lines[0])
	}
	if lines := boxLines(t, pressKeys(t, m, "s")); lines[0] != "Stops blog-web-1." {
		t.Errorf("confirm %q", lines[0])
	}
}

// TestActionsLeaveOutInactive: the container of a service whose profile is inactive is
// not in the diff, but no action reaches it.
func TestActionsLeaveOutInactive(t *testing.T) {
	m := editApp(t, withLive(t, goldenModel(t, 120, 32), "blog", "running", "running"), "blog", func(st *model.AppStatus) {
		st.Diff = &model.Diff{}
		st.Desired = &model.ComposeProject{Name: "blog"} // as a snapshot has it
		st.Live[1].Undesired = true
	})
	m = actionsOn(t, m, "blog")
	if lines := boxLines(t, m); !strings.HasPrefix(lines[0], "The container runs now.") {
		t.Errorf("text %q", lines[0])
	}
	if lines := boxLines(t, pressKeys(t, m, "s")); lines[0] != "Stops blog-web-1." {
		t.Errorf("confirm %q", lines[0])
	}
}

// TestActionsCursor: j/k and the arrows move, enter runs the highlighted row and only
// that one: when its action goes the cursor is on none until a key moves it. The letter
// of an action that is not listed does nothing, and only the selected row has a
// background.
func TestActionsCursor(t *testing.T) {
	calls := func(m Model) []string { return testBackend(m).LifecycleCalls }
	open := func(states ...string) Model {
		return actionsOn(t, withLive(t, goldenModel(t, 120, 32), "blog", states...), "blog")
	}
	m := open("running", "running")
	if m.actionsCur != "restart" {
		t.Fatalf("opens on %q", m.actionsCur)
	}
	if m = pressKeys(t, m, "k"); m.actionsCur != "restart" {
		t.Errorf("k on the first row: %q", m.actionsCur)
	}
	if m = pressKeys(t, m, "j", "down", "j"); m.actionsCur != "pause" {
		t.Errorf("down past the last row: %q", m.actionsCur)
	}
	if got := pressKeys(t, m, "up", "enter"); got.confirm == nil || got.confirm.action != "stop" {
		t.Errorf("enter on stop: %+v", got.confirm)
	}
	if got := pressKeys(t, m, "t", "u", "x"); !got.actionsOpen || len(got.ops) != 0 {
		t.Errorf("letters with no row: open %v, operations %+v", got.actionsOpen, got.ops)
	}
	if got := pressKeys(t, m, "enter"); !slices.Equal(calls(got), []string{"blog:pause"}) || got.actionsOpen {
		t.Errorf("enter on pause: calls %v, open %v", calls(got), got.actionsOpen)
	}

	panel := sgrParams(lipgloss.NewStyle().Background(r("macchiato").Panel))
	m = open("running", "running")
	for _, ln := range openBox(t, m).lines {
		cells := cellSGR(t, ln)
		if got, want := strings.Contains(cells[40], "|"+panel+"|"), strings.Contains(stripANSI(ln), "restart"); got != want {
			t.Errorf("selected background %v on %q", got, stripANSI(ln))
		}
	}

	// The containers stop: only start is left, and it is not what was highlighted.
	m = withLive(t, m, "blog", "exited", "exited")
	if got := pressKeys(t, m, "enter"); !got.actionsOpen || len(got.ops) != 0 || strings.Contains(boxText(t, got), "▸") {
		t.Errorf("enter after its action went: open %v, operations %+v\n%s", got.actionsOpen, got.ops, boxText(t, got))
	}
	if got := pressKeys(t, m, "j", "enter"); !slices.Equal(calls(got), []string{"blog:start"}) {
		t.Errorf("j and enter: calls %v", calls(got))
	}
	// Also when the action is back.
	if m = withLive(t, m, "blog", "running"); m.actionsCur != "" {
		t.Errorf("back: the cursor is on %q", m.actionsCur)
	}
	// From none, k goes to the last row.
	if m = pressKeys(t, withLive(t, open("exited"), "blog", "running"), "k"); m.actionsCur != "pause" {
		t.Errorf("k with the cursor on none: %q", m.actionsCur)
	}
	// An action that moves keeps the cursor.
	m = withLive(t, pressKeys(t, open("running", "exited"), "j", "j", "j"), "blog", "exited")
	if m.actionsCur != "start" || !strings.Contains(boxText(t, m), "▸ t start") {
		t.Errorf("start as the first row: %q", m.actionsCur)
	}
}

// TestActionsActOnTheirApp: each key acts on the app of the title, with another app of
// the same name on another daemon selected behind it, and rows that moved.
func TestActionsActOnTheirApp(t *testing.T) {
	for _, c := range []struct{ keys, call, states string }{{"r", "restart", "running exited"}, {"p", "pause", "running exited"},
		{"t", "start", "running exited"}, {"u", "unpause", "paused exited"}, {"enter", "restart", "running paused"}, {"s y", "stop", "running paused"}} {
		m := multiModel(t, 120, 32, false)
		m = withLive(t, withLive(t, m, "seashore/blog", strings.Fields(c.states)...), "lakeside/blog", "running")
		m = actionsOn(t, m, "seashore/blog")
		if d, _ := m.dialog(); d.title != "Actions · seashore / blog" {
			t.Fatalf("title %q", d.title)
		}
		b := testBackend(m)
		b.Apps = append([]model.AppStatus{b.Apps[2], b.Apps[0], b.Apps[1]}, model.AppStatus{App: "lakeside/ledger", Host: "lakeside/demo"})
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.selectApp("lakeside/blog")
		m = pressKeys(t, m, strings.Fields(c.keys)...)
		if want := []string{"seashore/blog:" + c.call}; !slices.Equal(b.LifecycleCalls, want) {
			t.Errorf("%s: calls %v, want %v", c.keys, b.LifecycleCalls, want)
		}
	}
	// Its app leaves while the dialog is open: nothing runs, on no app.
	m := actionsOn(t, withLive(t, goldenModel(t, 120, 32), "blog", "running"), "blog")
	b := testBackend(m)
	b.Apps = b.Apps[1:]
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "r", "enter", "s")
	if !m.actionsOpen || len(m.ops) != 0 || m.confirm != nil {
		t.Errorf("gone: open %v, operations %+v, confirm %+v", m.actionsOpen, m.ops, m.confirm)
	}
}

// TestConfirmStopText: the confirm names the containers that stop, over four counts the
// rest, and says what is held. Its names are bold.
func TestConfirmStopText(t *testing.T) {
	run := func(n int) []string { return strings.Fields(strings.Repeat("running ", n)) }
	const held = "Auto-sync is held until you press P."
	for _, c := range []struct {
		states []string
		edit   func(*model.AppStatus)
		want   []string
	}{
		{run(1), nil, []string{"Stops blog-web-1.", held}},
		{run(3), nil, []string{"Stops blog-web-1, blog-db-1 and blog-job-1.", held}},
		{run(4), nil, []string{"Stops blog-web-1, blog-db-1, blog-job-1 and blog-x3-1.", held}},
		{run(7), nil, []string{"Stops blog-web-1, blog-db-1, blog-job-1, blog-x3-1 and 3 more.", held}},
		{[]string{"exited", "running", "paused"}, nil, []string{"Stops blog-db-1 and blog-job-1.", held}},
		{[]string{"exited"}, nil, []string{"None of its containers runs now.", held}},
		{run(1), func(st *model.AppStatus) { st.AutoSync = false }, []string{"Stops blog-web-1.", "s (sync) is refused until you press P."}},
		{run(1), func(st *model.AppStatus) { st.AutoSync, st.Paused = false, true }, []string{"Stops blog-web-1.", "s (sync) stays refused until you press P."}},
		{run(1), func(st *model.AppStatus) { st.Paused = true }, []string{"Stops blog-web-1.", "Auto-sync stays held until you press P."}},
		{nil, func(st *model.AppStatus) { st.Sync = model.SyncError }, []string{"Stops its containers. Which ones is not known now.", held}},
	} {
		m := withLive(t, goldenModel(t, 120, 32), "blog", c.states...)
		if c.edit != nil {
			m = editApp(t, m, "blog", c.edit)
		}
		m.confirm = &confirmState{app: "blog", action: "stop"}
		if got, want := boxLines(t, m), append(c.want, "y stop it   esc keep it running"); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", c.states, got, want)
		}
	}
	m := goldenCaseModel(t, "confirm", 120, 32)
	if got, want := markColors(t, strings.TrimSpace(openBoxRow(t, m, "Stops"))), "<soft>Stops <text+>blog-web-1 <soft>and <text+>blog-db-1<soft>."; got != want {
		t.Errorf("drawn %q, want %q", got, want)
	}
}

// openBoxRow is the body row of the open dialog that has s, styled, without its border.
func openBoxRow(t *testing.T, m Model, s string) string {
	t.Helper()
	d, _ := m.dialog()
	for _, ln := range d.body.b.lines {
		if strings.Contains(stripANSI(ln), s) {
			return ln
		}
	}
	t.Fatalf("no row has %q", s)
	return ""
}

// TestConfirmActsOnItsApp: y stops the app of the title, whatever is selected behind it
// and whatever the snapshot does; n stops nothing.
func TestConfirmActsOnItsApp(t *testing.T) {
	m := withLive(t, withLive(t, multiModel(t, 120, 32, false), "seashore/blog", "running"), "lakeside/blog", "running")
	m = pressKeys(t, actionsOn(t, m, "seashore/blog"), "s")
	b := testBackend(m)
	b.Apps = append([]model.AppStatus{{App: "lakeside/aaa", Host: "lakeside/demo"}}, b.Apps...)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.selectApp("lakeside/blog")
	if d, _ := m.dialog(); d.title != "Stop blog on demo · seashore?" || !d.danger {
		t.Fatalf("title %q, danger %v", d.title, d.danger)
	}
	if got := pressKeys(t, m, "n"); got.confirm != nil || len(b.LifecycleCalls) != 0 {
		t.Errorf("n: confirm %+v, calls %v", got.confirm, b.LifecycleCalls)
	}
	if mustClickHit(t, m, "confirm:yes"); !slices.Equal(b.LifecycleCalls, []string{"seashore/blog:stop"}) {
		t.Errorf("y: calls %v", b.LifecycleCalls)
	}
}

// TestAskDialogs: the other y/n dialogs are in the same form, and n still answers them.
func TestAskDialogs(t *testing.T) {
	for _, c := range []struct {
		ui   draftUI
		want []string
	}{
		{draftUI{kind: dkRollbackConfirm, draft: "ledger", seal: "4f1c2a9e"}, []string{"Roll back ledger on demo?",
			"Restores the folder to seal 4f1c2a9. Files only: nothing deploys", "until you seal again.", "What changed since the last seal is not known. Any such change is", "lost.", "y roll it back   esc keep the files"}},
		{draftUI{kind: dkAutoSyncOn, draft: "ledger"}, []string{"Turn on auto-sync for ledger on demo?",
			"Every seal of this draft then deploys on the next pass, with no", "person in the loop.", "y turn it on   esc leave it off"}},
		{draftUI{kind: dkAppAutoSyncOn, draft: "gitea"}, []string{"Turn on auto-sync for gitea on seashore?",
			"seagull then applies every push to seashore.", "y turn it on   esc leave it off"}},
	} {
		m := uiModel(t, 120, 32, c.ui)
		d, _ := m.dialog()
		if got := append([]string{d.title}, boxLines(t, m)...); !slices.Equal(got, c.want) {
			t.Errorf("%q\nwant %q", got, c.want)
		}
		if n := pressKeys(t, m, "n"); n.draftUI != nil || len(n.ops) != 0 {
			t.Errorf("%s: n: dialog %+v, operations %+v", d.title, n.draftUI, n.ops)
		}
		if y := pressKeys(t, m, "y"); y.draftUI != nil || len(y.ops) != 1 || y.ops[0].app != c.ui.draft {
			t.Errorf("%s: y: dialog %+v, operations %+v", d.title, y.draftUI, y.ops)
		}
		small := uiModel(t, 40, 16, c.ui)
		if box := boxText(t, small); !strings.Contains(box, c.want[len(c.want)-1][:9]) || !strings.Contains(box, "   esc cancel ") {
			t.Errorf("%s at 40x16 lost a key:\n%s", d.title, box)
		}
	}
}

// TestActionDialogsScroll: at every small size all of the actions, the confirm and an
// event can be read, with the key line on show.
func TestActionDialogsScroll(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {60, 24}, {40, 16}} {
		states := []string{"running", "exited", "paused", "running", "running", "running", "running"}
		live := func() Model { return withLive(t, goldenModel(t, size[0], size[1]), "blog", states...) }
		for name, c := range map[string]struct {
			m    Model
			want []string
		}{
			"actions": {actionsOn(t, live(), "blog"), []string{"containersrunnow", "rrestart", "sstop", "stops6of7", "tstart(somethingispaused)"}},
			"confirm": {pressKeys(t, actionsOn(t, live(), "blog"), "s"), []string{"Stopsblog-web-1", "and2more.", "untilyoupressP."}},
			"event":   {eventModalModel(t, size[0], size[1]), []string{"composeupfailed", "startingup"}},
		} {
			all, _ := scrollThrough(t, c.m, func(m Model) Model { return key(t, m, kPgDown) })
			for _, w := range c.want {
				if !strings.Contains(strings.ReplaceAll(squash(all), "┃", ""), w) {
					t.Errorf("%s at %s: %q is never shown:\n%s", name, fmt.Sprint(size), w, all)
				}
			}
		}
	}
}
