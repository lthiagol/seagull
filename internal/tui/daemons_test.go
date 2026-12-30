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
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// multiModel is the Overview of two daemons, lakeside and seashore, which
// both have a host "demo" and an app "blog". With down, seashore did not
// answer its last read: its last snapshot stays, marked with its age.
func multiModel(t *testing.T, w, h int, down bool) Model {
	t.Helper()
	hosts := []model.HostPill{
		{Name: "lakeside/demo", Transport: "mem"},
		{Name: "seashore/demo", Transport: "ssh", Unreachable: down},
	}
	apps := []model.AppStatus{
		{App: "lakeside/blog", Host: "lakeside/demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthMissing,
			Diff:     &model.Diff{App: "blog", Items: []model.DiffItem{{Service: "web", Type: model.DiffCreate, Reason: "service not running"}}},
			LastSync: goldenNow.Add(-12 * time.Second)},
		{App: "lakeside/shop", Host: "lakeside/demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy,
			LastSync: goldenNow, Live: []model.Container{
				{ID: "abc123", Name: "shop-web-1", Image: "nginx:1.27-alpine", State: "running", Health: "healthy"},
			}},
		{App: "seashore/blog", Host: "seashore/demo", AutoSync: false, Sync: model.SyncSynced, Health: model.HealthHealthy,
			LastSync: goldenNow.Add(-2 * time.Minute)},
	}
	backend := fake.New(hosts, apps)
	lakeside := client.DaemonStatus{Name: "lakeside", Transport: "ssh", State: client.DaemonConnected, API: client.APIVersion, Since: goldenNow}
	seashore := client.DaemonStatus{Name: "seashore", Transport: "ssh", State: client.DaemonConnected, API: client.APIVersion, Since: goldenNow}
	if down {
		seashore.State = client.DaemonUnreachable
		seashore.Since = goldenNow.Add(-2 * time.Minute)
		seashore.Err = "ssh: connect to host seashore: connection refused"
	}
	backend.Daemons = []client.DaemonStatus{lakeside, seashore}
	backend.AddEvent(model.Event{App: "lakeside/blog", Time: goldenNow.Add(-time.Minute), Action: "check",
		Result: string(model.SyncOutOfSync), Summary: "1 pending change(s)"})
	backend.AddEvent(model.Event{App: "seashore/blog", Time: goldenNow.Add(-2 * time.Minute), Action: "sync",
		Result: string(model.SyncSynced), Summary: "no changes"})

	m := New(backend, context.Background(), Options{Theme: "macchiato"})
	m.now = func() time.Time { return goldenNow }
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	return onSidebar(mustUpdate(t, m, tickMsg(goldenNow)))
}

// TestGoldenMulti keeps the two-daemon screens at their sizes: both daemons
// healthy, then seashore unreachable.
func TestGoldenMulti(t *testing.T) {
	for _, c := range []struct {
		name string
		down bool
	}{{"multi-healthy", false}, {"multi-unreachable", true}} {
		for _, size := range goldenSizesOf(c.name) {
			t.Run(size.name+"-"+c.name, func(t *testing.T) {
				m := multiModel(t, size.w, size.h, c.down)
				goldenCompare(t, size.name+"-"+c.name, size.w, stripANSI(m.View().Content)+"\n")
			})
		}
	}
}

// sideRowsText is each sidebar row as the tests name it: daemon:, host: or
// app: with the key it carries.
func sideRowsText(m Model) []string {
	var out []string
	for _, r := range m.sidebarRows() {
		switch r.kind {
		case rowDaemon:
			out = append(out, "daemon:"+r.daemon)
		case rowHost:
			out = append(out, "host:"+r.host)
		case rowApp:
			out = append(out, "app:"+r.app)
		}
	}
	return out
}

func TestSidebarNestsHostsUnderTheirDaemon(t *testing.T) {
	m := daemonsModel(t)
	want := []string{"daemon:lakeside", "host:lakeside/demo", "app:lakeside/blog", "host:lakeside/edge",
		"host:seashore/demo", "app:seashore/blog", "host:hill/demo"} // one host: one row
	if got := sideRowsText(m); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("rows = %v\nwant %v", got, want)
	}
}

func TestCollapsedDaemonHidesItsHosts(t *testing.T) {
	m := daemonsModel(t)
	m.collapsed["lakeside"] = true
	got := sideRowsText(m)
	for _, r := range got {
		if strings.Contains(r, "lakeside/") {
			t.Errorf("collapsed daemon still lists %s", r)
		}
	}
	if len(got) != 4 {
		t.Errorf("rows = %v, want the lakeside header and the other daemons' rows", got)
	}
}

func TestScopedDaemonShowsOnlyItsApps(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m.setScreen("seashore")
	got := sideRowsText(m)
	if want := "app:seashore/blog"; len(got) != 1 || got[0] != want {
		t.Errorf("rows on the seashore screen = %v, want [%s]", got, want)
	}
	if _, n := m.appCounts(); n != 1 {
		t.Errorf("APPS count = %d, want 1", n)
	}
	if ev := m.visibleEvents(); len(ev) != 1 || ev[0].App != "seashore/blog" {
		t.Errorf("events on the seashore screen = %+v", ev)
	}
}

func TestSameAppNameOnTwoDaemonsStaysApart(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	if st, ok := m.statusOf("seashore/blog"); !ok || st.Host != "seashore/demo" {
		t.Errorf("seashore/blog = %+v, %v", st, ok)
	}
	if st, ok := m.statusOf("lakeside/blog"); !ok || st.Host != "lakeside/demo" {
		t.Errorf("lakeside/blog = %+v, %v", st, ok)
	}
}

// TestUnreachableDaemonMarksOnlyItsHosts: the row of the down daemon's host
// says when it was last reached; the other row does not.
func TestUnreachableDaemonMarksOnlyItsHosts(t *testing.T) {
	cells := ovCells(t, multiModel(t, 120, 32, true), 200)
	if got := cells["host:seashore/demo"]["last event"]; got != "<danger>last reached 18:39" {
		t.Errorf("seashore's last event = %q", got)
	}
	if got := cells["host:lakeside/demo"]["last event"]; !strings.HasPrefix(got, "<warn>18:40 check blog ") {
		t.Errorf("lakeside's last event = %q", got)
	}
}

func TestDaemonChipsShowTheirState(t *testing.T) {
	m := multiModel(t, 120, 32, true)
	bar := ansi.Strip(m.topBarBlock(120).lines[0])
	for _, want := range []string{"lakeside·ssh ●", "seashore·ssh ○ unreachable 2m"} {
		if !strings.Contains(bar, want) {
			t.Errorf("top bar %q lacks %q", bar, want)
		}
	}
}

// TestEnterOnDaemonHeaderTogglesItsHosts: Enter on a daemon header folds its
// hosts away and back, and leaves the Overview on show.
func TestEnterOnDaemonHeaderTogglesItsHosts(t *testing.T) {
	m := daemonsModel(t)
	idx := -1
	for i, r := range m.sidebarRows() {
		if r.kind == rowDaemon && r.daemon == "lakeside" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no lakeside header")
	}
	m.cursor = idx
	m = pressKeys(t, m, "enter")
	if !m.collapsed["lakeside"] || m.dash != true {
		t.Fatalf("after enter: collapsed=%v dash=%v", m.collapsed["lakeside"], m.dash)
	}
	for _, r := range m.sidebarRows() {
		if r.kind == rowHost && r.host == "lakeside/demo" {
			t.Error("collapsed lakeside still shows its host")
		}
	}
	m = pressKeys(t, m, "enter")
	if m.collapsed["lakeside"] {
		t.Error("second enter did not open the daemon again")
	}
}

func TestSingleDaemonKeepsBareNames(t *testing.T) {
	m := goldenModel(t, 120, 32)
	if m.multi() || m.nested() {
		t.Fatal("one daemon: multi view on")
	}
	if got := m.label("demo/blog"); got != "demo/blog" {
		t.Errorf("label = %q, want the name as it is", got)
	}
	if got := m.daemonTag("blog"); got != "" {
		t.Errorf("daemonTag = %q, want none", got)
	}
}

// selectApp puts the sidebar cursor on the named app's row.
func selectApp(t *testing.T, m Model, app string) Model {
	t.Helper()
	for i, r := range m.sidebarRows() {
		if r.kind == rowApp && r.app == app {
			m.cursor = i
			return m
		}
	}
	t.Fatalf("no sidebar row for %s", app)
	return m
}

// A HOSTS row opens the page of its own daemon's host, from the dashboard and from
// the palette.
func TestOpeningAHostRowLandsOnItsDaemon(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m.focus = focusMain
	m = pressKeys(t, m, "down", "down") // past the problem and lakeside
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.hostShown() || m.selectedHost() != "seashore/demo" {
		t.Fatalf("enter on the seashore/demo row: host = %q, dash = %v", m.selectedHost(), m.dash)
	}

	m = multiModel(t, 120, 32, false)
	ran := false
	for _, it := range m.paletteItems() {
		if it.id == "host:seashore/demo" {
			it.run(&m)
			ran = true
		}
	}
	if !ran {
		t.Fatal("no palette item for seashore/demo")
	}
	if !m.hostShown() || m.selectedHost() != "seashore/demo" {
		t.Errorf("palette go to host: host = %q, tab = %v", m.selectedHost(), m.tab)
	}
}

// The default name of a draft made from an app is the app's bare name.
func TestDraftFromAppDefaultNameIsBare(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m = selectApp(t, m, "seashore/blog")
	m = key(t, m, runeKey('F'))
	if m.draftUI == nil || m.draftUI.kind != dkFromApp {
		t.Fatalf("F did not open the draft-from-app form: %+v", m.draftUI)
	}
	if got := m.draftUI.text; got != "blog-draft" {
		t.Errorf("default name = %q, want blog-draft", got)
	}
}

// The preview form's default name is built from the bare app name.
func TestPreviewDefaultNameIsBare(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m = selectApp(t, m, "seashore/blog")
	m = key(t, m, runeKey('W'))
	if m.draftUI == nil || m.draftUI.kind != dkPreviewNew {
		t.Fatalf("P did not open the preview form: %+v", m.draftUI)
	}
	m.draftUI.pv[pvBranch] = "feat/x"
	view := stripANSI(m.View().Content)
	if strings.Contains(view, "seashore/blog-") || !strings.Contains(view, "blog-feat") {
		t.Errorf("preview form default name not bare:\n%s", view)
	}
}

// A typed confirm asks for the bare name the screen shows, not the key.
func TestTypedConfirmAsksForTheBareName(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m.draftUI = &draftUI{kind: dkDiscard, draft: "seashore/blog-draft"}
	m = typeText(t, m, "seashore/blog-draft")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err != "type blog-draft exactly to confirm" {
		t.Fatalf("typing the key: ui = %+v, want the bare name asked for", m.draftUI)
	}

	m = multiModel(t, 120, 32, false)
	m.draftUI = &draftUI{kind: dkDiscard, draft: "seashore/blog-draft"}
	m = typeText(t, m, "blog-draft")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Errorf("typing the bare name: form still open with err %q", m.draftUI.err)
	}
}

// allDaemonsDown makes every daemon of the fake unreachable and reads the
// snapshot in, as the refresh does.
func allDaemonsDown(t *testing.T, m Model, state string) Model {
	t.Helper()
	fb := testBackend(m)
	for i := range fb.Daemons {
		fb.Daemons[i].State = state
		fb.Daemons[i].Since = goldenNow.Add(-2 * time.Minute)
	}
	return mustUpdate(t, m, m.refreshData()())
}

// With every daemon down the top bar shows disconnected, and the chips keep
// each daemon's state; one daemon back clears it.
func TestTopBarShowsDisconnectedWhenEveryDaemonIsDown(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m = allDaemonsDown(t, m, client.DaemonUnreachable)
	if !m.disconnected {
		t.Fatal("every daemon down: disconnected not set")
	}
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "disconnected") || !strings.Contains(view, "unreachable") {
		t.Errorf("view does not show the disconnected top bar and the unreachable chips:\n%s", view)
	}

	testBackend(m).Daemons[0].State = client.DaemonConnected
	m = mustUpdate(t, m, m.refreshData()())
	if m.disconnected {
		t.Error("one daemon connected again: disconnected still set")
	}
}

func TestGoldenMultiAllDown(t *testing.T) {
	for _, size := range goldenSizes {
		t.Run(size.name, func(t *testing.T) {
			m := allDaemonsDown(t, multiModel(t, size.w, size.h, false), client.DaemonUnreachable)
			goldenCompare(t, size.name+"-multi-alldown", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}

// An action's success text is the state the action left: it is read after the
// action ran.
func TestActionReportsTheStateItLeft(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	fb := testBackend(m)
	run := func(context.Context) error {
		for i := range fb.Apps {
			if fb.Apps[i].App == "lakeside/blog" {
				fb.Apps[i].Sync = model.SyncSynced
				fb.Apps[i].Health = model.HealthHealthy
			}
		}
		return nil
	}
	msg, ok := m.actionCmd(0, "lakeside/blog", run)().(refreshMsg)
	if !ok {
		t.Fatal("action did not end in a refresh")
	}
	if want := fmt.Sprintf("%s / %s", model.SyncSynced, model.HealthHealthy); msg.done != want {
		t.Errorf("done = %q, want %q", msg.done, want)
	}
}

// Dialog titles name the app and host bare, and the daemon once.
func TestDialogTitlesNameTheDaemonOnce(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	app := m.snap.Apps[0]
	name, host, daemon := m.label(app.App), m.label(app.Host), m.daemonOf(app.App)
	m.confirm = &confirmState{app: app.App, action: "stop"}
	if d, _ := m.dialog(); d.title != "Stop "+name+" on "+host+" · "+daemon+"?" {
		t.Errorf("confirm title = %q", d.title)
	}
	m.confirm, m.actionsOpen, m.actionsFor = nil, true, app.App
	if d, _ := m.dialog(); d.title != "Actions · "+daemon+" / "+name {
		t.Errorf("actions title = %q", d.title)
	}
}

// sideLines are the sidebar's rows that show text, w cells inside, as markColors
// gives them, without the mascot.
func sideLines(t *testing.T, m Model, w int) []string {
	t.Helper()
	b := m.appsPanel(w+4, 40)
	var out []string
	for range m.sidebarRows() {
		out = append(out, markColors(t, ansi.Cut(b.lines[1+len(out)], 2, 2+w)))
	}
	return out
}

// TestSidebarHostRows pins the row of a host, and of its apps, in each state.
func TestSidebarHostRows(t *testing.T) {
	blog, shop := model.AppStatus{App: "blog", Host: "demo", Sync: model.SyncSynced, Health: model.HealthHealthy}, model.AppStatus{App: "shop", Host: "edge", Sync: model.SyncError, InFlight: true}
	m := overviewModel(t, 120, 40, fake.New([]model.HostPill{{Name: "demo"}, {Name: "edge", Unreachable: true}}, []model.AppStatus{blog, shop}))
	host := m.icons.Host
	m.cursor = -1 // no selection
	wantDrawn(t, "one daemon", sideLines(t, m, 24), []string{
		"  <dim>▾ " + host + " demo", "  <ok>✓ <text>blog",
		"  <dim>▾ " + host + " edge <danger>○ !", "  <dim>✗ <text>shop             <danger>err"})
	m.disconnected = true
	if got := sideLines(t, m, 24)[1]; got != "  <dim>✓ <text>blog" {
		t.Errorf("no answer from the daemon: %q", got)
	}

	b := testBackend(daemonsModel(t))
	b.Hosts[0].Name = "lakeside/a-rather-long-host-name"
	b.Apps[0].Host = b.Hosts[0].Name
	b.Daemons[2].State, b.Daemons[2].Warning, b.Daemons[2].API = client.DaemonConnected, "older", 3
	draw := func() []string {
		m := overviewModel(t, 160, 60, b)
		m.cursor = -1
		return sideLines(t, m, 24)
	}
	want := []string{
		"  <dim>▾ <soft+>lakeside· <ok>●", "    <dim>▾ " + host + " a-rather-long-h…", "    <soft>? <text>blog", "    <dim>▾ " + host + " edge <danger>○ !",
		"  <dim>▾ " + host + " <danger+>seashore <danger>○ !", "  <dim>? <text>blog",
		"  <dim>▾ " + host + " <soft+>hill <ok>● <warn>⚠ API 3"}
	wantDrawn(t, "several daemons", draw(), want)
	b.Daemons[1].State, b.Daemons[2].Warning = client.DaemonReconnecting, ""
	b.Hosts[3].Unreachable = true // its daemon answers
	want[4], want[6] = "  <dim>▾ "+host+" <soft+>seashore <warn>○", "  <dim>▾ "+host+" <danger+>hill <danger>○ !"
	wantDrawn(t, "reconnecting, and a host its daemon cannot reach", draw(), want)
}

// TestSoleHostRowActsAsAHost: enter opens the host, h and l fold it, a click
// selects it.
func TestSoleHostRowActsAsAHost(t *testing.T) {
	m := mustClickHit(t, multiModel(t, 120, 32, false), "host:seashore/demo")
	if m.selectedHost() != "seashore/demo" || m.focus != focusSidebar || !m.dash {
		t.Fatalf("click: host %q, focus %v, dash %v", m.selectedHost(), m.focus, m.dash)
	}
	open := pressKeys(t, m, "enter")
	if open.tab != tabHost || open.focus != focusMain || open.dash || open.selectedHost() != "seashore/demo" {
		t.Errorf("enter: tab %v, focus %v, dash %v, host %q", open.tab, open.focus, open.dash, open.selectedHost())
	}
	all := "host:lakeside/demo app:lakeside/blog app:lakeside/shop host:seashore/demo app:seashore/blog"
	m = pressKeys(t, m, "h")
	if got := strings.Join(sideRowsText(m), " "); got != strings.TrimSuffix(all, " app:seashore/blog") || !strings.Contains(sideLines(t, m, 24)[3], "▸") {
		t.Errorf("h: rows %s\n%s", got, sideLines(t, m, 24)[3])
	}
	if got := strings.Join(sideRowsText(pressKeys(t, m, "l")), " "); got != all {
		t.Errorf("l: rows %s", got)
	}
	// Folded as a daemon with more hosts: the one row is folded too, and l opens it.
	m = pressKeys(t, m, "l")
	m.collapsed["seashore"] = true
	if got := len(m.sidebarRows()); got != 4 {
		t.Errorf("folded daemon: %d rows, want 4", got)
	}
	if got := strings.Join(sideRowsText(pressKeys(t, m, "l")), " "); got != all {
		t.Errorf("l on a folded daemon: rows %s", got)
	}
}

// TestDaemonGainsAndLosesAHost: the cursor stays on what it was on when a daemon's
// rows become two levels or one, and no app is selected that was not before.
func TestDaemonGainsAndLosesAHost(t *testing.T) {
	two := model.HostPill{Name: "seashore/attic", Transport: "ssh"}
	gain := func(m Model) Model {
		b := testBackend(m)
		b.Hosts = append(slices.Clone(b.Hosts), two)
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	lose := func(m Model, i int) Model {
		b := testBackend(m)
		b.Hosts = slices.Delete(slices.Clone(b.Hosts), i, i+1)
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	want := func(what string, m Model, row sideRow, app string) {
		t.Helper()
		if got := m.rowAt(m.cursor); got == nil || *got != row || m.selectedApp() != app {
			t.Errorf("%s: cursor %d on %+v, app %q; want %+v, app %q", what, m.cursor, got, m.selectedApp(), row, app)
		}
	}
	host, daemon := sideRow{kind: rowHost, host: "seashore/demo"}, sideRow{kind: rowDaemon, daemon: "seashore"}
	app := sideRow{kind: rowApp, host: "seashore/demo", app: "seashore/blog"}

	m := gain(mustClickHit(t, multiModel(t, 120, 32, false), "host:seashore/demo"))
	want("gained, on the host", m, host, "seashore/blog")
	m = lose(m, 2)
	want("lost again", m, host, "seashore/blog")
	m = gain(m)
	want("gained, on an app", gain(mustClickHit(t, multiModel(t, 120, 32, false), "app:seashore/blog")), app, "seashore/blog")

	m = lose(mustClickHit(t, m, "daemon:seashore"), 2)
	want("lost, on the daemon", m, host, "")
	if m = pressKeys(t, m, "s", "r", "P"); len(m.ops) != 0 {
		t.Errorf("a key acted: %+v", m.ops)
	}
	want("gained back", gain(m), daemon, "")
	want("picked", mustClickHit(t, m, "host:seashore/demo"), host, "seashore/blog")

	m = gain(multiModel(t, 120, 32, false))
	m = lose(mustClickHit(t, m, "host:seashore/demo"), 1)
	if m.cursor != -1 || m.selectedApp() != "" {
		t.Errorf("the host under the cursor went: cursor %d, app %q", m.cursor, m.selectedApp())
	}

	m = mustClickHit(t, multiModel(t, 120, 32, false), "host:seashore/demo")
	m.collapsed["seashore"] = true
	want("gained, folded", gain(m), daemon, "")
}

// TestLongDaemonNameKeepsItsState: a daemon's name is cut before its state mark.
func TestLongDaemonNameKeepsItsState(t *testing.T) {
	m := multiModel(t, 120, 32, true)
	for _, c := range []struct{ host, want string }{{"seashore/demo", "  seas… ○ !"}, {"lakeside/demo", "  lakesi… ●"}} {
		if got := ansi.Strip(m.hostLine(c.host, "  ", 11, lipgloss.NewStyle())); got != c.want {
			t.Errorf("%s: %q, want %q", c.host, got, c.want)
		}
	}
}

// TestBackToOverviewUnderAFilter: going back to the Overview with a filter that
// matches nothing opens no host's page.
func TestBackToOverviewUnderAFilter(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m.setScreen("seashore")
	m.filter.SetValue("no such app")
	m.setScreen("")
	if m.tab == tabHost || !m.dash {
		t.Errorf("tab %v, dash %v", m.tab, m.dash)
	}
}
