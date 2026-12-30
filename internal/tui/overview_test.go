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

// dashText is the drawn frame of m, ANSI stripped.
func dashText(m Model) string {
	return stripANSI(m.View().Content)
}

// TestDashboardIsTheStartScreen: Overview opens on the HOSTS table with no app
// selected: the main panel is titled Overview, has a row per host, and no tab
// row or buttons.
func TestDashboardIsTheStartScreen(t *testing.T) {
	m := twoHostModel(t)
	if !m.dashboardShown() {
		t.Fatal("Overview at start: dashboard not shown")
	}
	got := dashText(m)
	if !strings.Contains(got, " Overview ") || !strings.Contains(got, "HOSTS 2") {
		t.Errorf("no Overview title or HOSTS 2:\n%s", got)
	}
	if ids := ovHits(m); !slices.Equal(ids, []string{"ov:problem:app:shop", "ov:host:demo", "ov:host:seashore"}) {
		t.Errorf("rows = %v, want the problem, then one per host", ids)
	}
	if strings.Contains(got, "Detail") {
		t.Error("dashboard draws the tab row")
	}
	for _, h := range m.draw().hits {
		if strings.HasPrefix(h.id, "btn:") {
			t.Errorf("dashboard has the button %s", h.id)
		}
	}
}

// ovHits are the drawn rows of the Overview, top to bottom.
func ovHits(m Model) []string {
	var out []string
	for _, h := range m.draw().hits {
		if strings.HasPrefix(h.id, "ov:") {
			out = append(out, h.id)
		}
	}
	return out
}

// TestHostRowClickOpensItsPage: a click on a HOSTS row opens that host's page, and
// leaves the dashboard.
func TestHostRowClickOpensItsPage(t *testing.T) {
	m := mustClickHit(t, twoHostModel(t), "ov:host:seashore")
	if !m.hostShown() || m.selectedHost() != "seashore" || m.screen != "" {
		t.Fatalf("host %q, tab %v, screen %q, want seashore's page", m.selectedHost(), m.tab, m.screen)
	}
	if m.dashboardShown() {
		t.Error("host screen still shows the dashboard")
	}
	if m.focus != focusMain {
		t.Errorf("focus = %v, want main", m.focus)
	}
	if m.ovSel != "host:seashore" {
		t.Errorf("selected row = %q, want the clicked one", m.ovSel)
	}
}

// TestHostRowEnterOpensIt: with the main panel focused, down moves the row
// selection and enter opens that row's host.
func TestHostRowEnterOpensIt(t *testing.T) {
	m := key(t, twoHostModel(t), tea.KeyPressMsg{Code: tea.KeyTab})
	if m.focus != focusMain {
		t.Fatalf("tab: focus = %v, want main", m.focus)
	}
	m = pressKeys(t, m, "down", "down") // past the problem and demo
	if m.ovSel != "host:seashore" {
		t.Fatalf("down: selected row = %q, want seashore's", m.ovSel)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.hostShown() || m.selectedHost() != "seashore" {
		t.Errorf("enter on the row: host %q, tab %v, want seashore's page", m.selectedHost(), m.tab)
	}
}

// TestAppSelectionLeavesDashboard: moving onto an app row shows its tabs; esc
// returns to the dashboard, and 0 goes there from anywhere.
func TestAppSelectionLeavesDashboard(t *testing.T) {
	m := key(t, twoHostModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // blog
	if m.dashboardShown() {
		t.Fatal("app selected: dashboard still shown")
	}
	if !strings.Contains(dashText(m), "Detail") {
		t.Error("app selected: tab row not drawn")
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.dashboardShown() {
		t.Error("esc on Overview: dashboard not shown")
	}

	m = key(t, m, runeKey('2'))
	if m.dashboardShown() {
		t.Fatal("tab key 2: dashboard still shown")
	}
	m = key(t, m, runeKey('0'))
	if !m.dashboardShown() || m.screen != "" {
		t.Errorf("0: dashboard=%v screen=%q, want the Overview dashboard", m.dashboardShown(), m.screen)
	}
}

// TestOverviewChipReturnsToDashboard: clicking the Overview chip while an app
// is open shows the dashboard again.
func TestOverviewChipReturnsToDashboard(t *testing.T) {
	m := mustClickHit(t, twoHostModel(t), "app:shop")
	if m.dashboardShown() {
		t.Fatal("app click: dashboard still shown")
	}
	m = mustClickHit(t, m, "chip:overview")
	if !m.dashboardShown() {
		t.Error("overview chip: dashboard not shown")
	}
}

// sgrParams is the SGR parameters lipgloss writes for a colour style, such as
// "48;2;1;2;3" for a background.
func sgrParams(s lipgloss.Style) string {
	return strings.TrimSuffix(strings.TrimPrefix(s.Render("x"), "\x1b["), "mx\x1b[m")
}

// TestOverviewChipStyleFollowsScreen: the Overview chip is the solid Accent
// chip only while the dashboard is on show. With an app open in the all-hosts
// scope it is an Accent scope chip with no fill, under the same label.
func TestOverviewChipStyleFollowsScreen(t *testing.T) {
	m := twoHostModel(t)
	rl := r(m.opts.Theme)
	fill := ";" + sgrParams(lipgloss.NewStyle().Background(rl.Accent)) + "m"
	accent := ";" + sgrParams(lipgloss.NewStyle().Foreground(rl.Accent)) + "m"
	overview := func(m Model) string { return m.screenChips(rl, 0)[0].s }

	if chip := overview(m); !strings.Contains(chip, fill) {
		t.Fatalf("dashboard: Overview chip has no Accent fill: %q", chip)
	}
	m = mustClickHit(t, m, "app:shop")
	chip := overview(m)
	if strings.Contains(chip, fill) {
		t.Errorf("app open: Overview chip still has the Accent fill: %q", chip)
	}
	if !strings.Contains(chip, accent) || stripANSI(chip) != " \uf009 Overview " {
		t.Errorf("app open: Overview chip = %q, want an Accent scope chip labelled Overview", chip)
	}
	// On a host scope the host chip is the solid one, Overview is plain.
	m = mustClickHit(t, m, "chip:host:demo")
	if chip := overview(m); strings.Contains(chip, fill) || strings.Contains(chip, accent) {
		t.Errorf("host scope: Overview chip = %q, want plain", chip)
	}
	if chip := m.screenChips(rl, 0)[1].s; !strings.Contains(chip, fill) {
		t.Errorf("host scope: demo chip has no Accent fill: %q", chip)
	}
}

// TestDashboardSyncKeyDoesNothing: with no app selected the sync key does not
// run, on the Overview and in the orphan report.
func TestDashboardSyncKeyDoesNothing(t *testing.T) {
	m := key(t, newTestModel(t), runeKey('s'))
	if m.busy["blog"] || m.busy["shop"] {
		t.Fatal("sync key ran on the dashboard")
	}
	m = pressKeys(t, m, "o")
	if n := len(m.ops); len(pressKeys(t, m, "s").ops) != n {
		t.Error("sync key ran on the orphans tab")
	}
}

// TestLastEventIsNewest: m.events is newest first, so a host's last event is
// the first of its events, not the oldest.
func TestLastEventIsNewest(t *testing.T) {
	m := twoHostModel(t)
	now := time.Now()
	m.events = []model.Event{
		{App: "shop", Action: "sync", Result: string(model.SyncSynced), Time: now},
		{App: "blog", Action: "check", Result: string(model.SyncSynced), Time: now.Add(-time.Minute)},
	}
	ev, ok := m.lastEventOn("demo")
	if !ok || ev.App != "shop" {
		t.Fatalf("lastEventOn(demo) = %+v, %v; want the shop sync", ev, ok)
	}
	if got := ovCells(t, m, 200)["host:demo"]["last event"]; !strings.Contains(got, "sync shop") {
		t.Errorf("demo's last event = %q, want the newest event", got)
	}
}

// TestDashboardScrollIsOwnScope: an app tab's scroll offset does not carry
// over to the dashboard for the same host, app and tab.
func TestDashboardScrollIsOwnScope(t *testing.T) {
	var items []model.DiffItem
	for i := 0; i < 30; i++ {
		items = append(items, model.DiffItem{Service: fmt.Sprintf("svc%d", i), Type: model.DiffCreate, Reason: "service not running"})
	}
	apps := []model.AppStatus{{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthMissing,
		Diff: &model.Diff{App: "blog", Items: items}}}
	m := New(fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, apps), context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = onSidebar(mustUpdate(t, m, tickMsg(time.Now())))
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // blog
	m = key(t, m, runeKey('3'))                       // diff tab, 30 lines
	m.scrollMain(6)
	if m.mainOffset() == 0 {
		t.Fatal("tab body did not scroll; the test needs a longer body")
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.dashboardShown() {
		t.Fatal("esc: dashboard not shown")
	}
	if off := m.mainOffset(); off != 0 {
		t.Errorf("dashboard opened at offset %d, want 0", off)
	}
}

// hitOf is the first hit with id in the drawn frame.
func hitOf(t *testing.T, m Model, id string) hit {
	t.Helper()
	for _, h := range m.draw().hits {
		if h.id == id {
			return h
		}
	}
	t.Fatalf("hit %q not found in frame", id)
	return hit{}
}

// TestFinishedContainerIsNoAlarm: a finished job does not run, and the host's count stays green.
func TestFinishedContainerIsNoAlarm(t *testing.T) {
	st := newOvStyles(r("macchiato"))
	apps := []*model.AppStatus{{Live: []model.Container{{State: "running"}, {State: "exited", Finished: true}}}}
	if got, want := containersCell(st, apps, false), st.ok.Render("1/2 running"); got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
	apps[0].Live[1].Finished = false
	if got, want := containersCell(st, apps, false), st.warn.Render("1/2 running"); got != want {
		t.Errorf("cell = %q, want %q", got, want)
	}
}

// TestOverviewBuiltOncePerFrame: a frame builds the Overview's layout once, however many
// key hints ask for the selected row, and so does a dialog. Nothing of it is kept for the
// next frame, which shows what came between the two.
func TestOverviewBuiltOncePerFrame(t *testing.T) {
	builds := func(f func()) int64 {
		was := overviewBuilds.Load()
		f()
		return overviewBuilds.Load() - was
	}
	for name, keys := range map[string][]string{"the page": nil, "the Keys dialog": {"?"}, "the palette": {"ctrl+p"}} {
		m := attnModel(t, 80, 24)
		m.focus = focusMain
		if m = pressKeys(t, m, keys...); m.overviewApp() == "" && !m.overviewFocused() {
			t.Fatalf("%s: the Overview has no focus", name)
		}
		if n := builds(func() { m.View() }); n != 1 {
			t.Errorf("%s: one frame built the layout %d times, want 1", name, n)
		}
		if len(keys) > 0 {
			if n := builds(func() { m.dialog() }); n != 1 {
				t.Errorf("%s: the dialog built the layout %d times, want 1", name, n)
			}
		}
		if m = mustUpdate(t, m, tickMsg(goldenNow)); m.memo != nil {
			t.Errorf("%s: an update left a layout behind", name)
		}
	}

	m := twoHostModel(t)
	m.focus = focusMain
	before := dashText(m)
	for i := range testBackend(m).Apps {
		testBackend(m).Apps[i].Sync, testBackend(m).Apps[i].Error = model.SyncError, "disk full"
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if after := dashText(m); strings.Contains(before, "disk full") || !strings.Contains(after, "disk full") {
		t.Errorf("the frame after an update:\n%s", after)
	}
}
