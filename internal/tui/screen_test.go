package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// twoHostModel: blog and shop on demo, gitea on seashore, one event per
// host's app. Sidebar on Overview: [demo, blog, shop, seashore, gitea].
func twoHostModel(t *testing.T) Model {
	t.Helper()
	hosts := []model.HostPill{{Name: "demo", Transport: "mem"}, {Name: "seashore", Transport: "ssh"}}
	apps := []model.AppStatus{
		{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy},
		{App: "shop", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthMissing,
			Diff: &model.Diff{App: "shop", Items: []model.DiffItem{{Service: "web", Type: model.DiffCreate}}}},
		{App: "gitea", Host: "seashore", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy},
	}
	backend := fake.New(hosts, apps)
	now := time.Now()
	backend.AddEvent(model.Event{App: "blog", Time: now.Add(-time.Minute), Action: "check", Result: string(model.SyncSynced), Summary: "ok"})
	backend.AddEvent(model.Event{App: "gitea", Time: now, Action: "check", Result: string(model.SyncSynced), Summary: "ok"})
	m := New(backend, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	return onSidebar(mustUpdate(t, m, tickMsg(now)))
}

// appRows lists the app names in the sidebar and whether host headers show.
func appRows(m Model) (apps []string, hostHeaders bool) {
	for _, r := range m.sidebarRows() {
		switch r.kind {
		case rowApp:
			apps = append(apps, r.app)
		case rowHost:
			hostHeaders = true
		}
	}
	return apps, hostHeaders
}

func sameNames(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestScreenKeysScopeAppsAndEvents: ←/→ cycle Overview → demo → seashore →
// Overview; each host screen lists only its apps and events, with no host
// header; Overview lists everything again.
func TestScreenKeysScopeAppsAndEvents(t *testing.T) {
	m := twoHostModel(t)
	if apps, headers := appRows(m); !headers || !sameNames(apps, []string{"blog", "shop", "gitea"}) {
		t.Fatalf("overview: apps=%v headers=%v, want all apps with host headers", apps, headers)
	}

	m = pressKeys(t, m, "right")
	if m.screen != "demo" {
		t.Fatalf("→: screen = %q, want demo", m.screen)
	}
	if apps, headers := appRows(m); headers || !sameNames(apps, []string{"blog", "shop"}) {
		t.Errorf("demo: apps=%v headers=%v, want blog and shop without headers", apps, headers)
	}
	if got := m.selectedApp(); got != "blog" {
		t.Errorf("demo: selection = %q, want the first app of the host (blog)", got)
	}
	for _, ev := range m.visibleEvents() {
		if ev.App != "blog" {
			t.Errorf("demo events include %q", ev.App)
		}
	}
	if !strings.Contains(stripANSI(m.View().Content), "EVENTS · demo · 1") {
		t.Error("demo: events title does not name the scope and count")
	}

	m = pressKeys(t, m, "right")
	if m.screen != "seashore" || m.selectedApp() != "gitea" {
		t.Fatalf("seashore: screen=%q selection=%q", m.screen, m.selectedApp())
	}
	if apps, _ := appRows(m); !sameNames(apps, []string{"gitea"}) {
		t.Errorf("seashore: apps=%v, want gitea only", apps)
	}

	m = pressKeys(t, m, "right") // wraps to Overview
	if m.screen != "" {
		t.Fatalf("wrap: screen = %q, want Overview", m.screen)
	}
	if apps, headers := appRows(m); !headers || !sameNames(apps, []string{"blog", "shop", "gitea"}) {
		t.Errorf("overview again: apps=%v headers=%v", apps, headers)
	}
	if !strings.Contains(stripANSI(m.View().Content), "EVENTS · all ·") {
		t.Error("overview: events title should say all")
	}

	m = pressKeys(t, m, "left") // back to seashore
	if m.screen != "seashore" {
		t.Errorf("←: screen = %q, want seashore", m.screen)
	}
}

// TestScreenArrowsNeedApps: ←/→ switch screens while APPS is focused only.
func TestScreenArrowsNeedApps(t *testing.T) {
	m := twoHostModel(t)
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	if m.screen != "demo" {
		t.Fatalf("right with APPS focused: screen = %q, want demo", m.screen)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyRight})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyRight}) // wraps back to Overview
	if m.screen != "" {
		t.Errorf("right, right, right: screen = %q, want Overview", m.screen)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.screen != "seashore" {
		t.Errorf("left from Overview: screen = %q, want seashore", m.screen)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}) // focus the main panel
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyLeft})
	if m.screen != "seashore" {
		t.Errorf("left with main focused: screen = %q, want unchanged", m.screen)
	}
}

// TestScreenChipClicks: screen chips are hits; clicking one scopes the screen.
func TestScreenChipClicks(t *testing.T) {
	m := twoHostModel(t)
	m = mustClickHit(t, m, "chip:host:seashore")
	if m.screen != "seashore" {
		t.Fatalf("click seashore chip: screen = %q", m.screen)
	}
	m = mustClickHit(t, m, "chip:host:demo")
	if m.screen != "demo" {
		t.Errorf("click demo chip: screen = %q", m.screen)
	}
	m = mustClickHit(t, m, "chip:overview")
	if m.screen != "" {
		t.Errorf("click overview chip: screen = %q", m.screen)
	}
}

// TestScreenKeepsSelectionInScope: switching to a screen that still lists the
// selected app keeps it; otherwise the first app of the new screen is selected.
func TestScreenKeepsSelectionInScope(t *testing.T) {
	m := twoHostModel(t)
	m = mustClickHit(t, m, "app:shop")
	m = mustClickHit(t, m, "chip:host:demo")
	if got := m.selectedApp(); got != "shop" {
		t.Errorf("demo screen: selection = %q, want shop kept", got)
	}
	m = mustClickHit(t, m, "chip:host:seashore")
	if got := m.selectedApp(); got != "gitea" {
		t.Errorf("seashore screen: selection = %q, want gitea", got)
	}
	m = mustClickHit(t, m, "chip:overview")
	if got := m.selectedApp(); got != "gitea" {
		t.Errorf("overview: selection = %q, want gitea kept", got)
	}
}

// TestTopBarChipOverflowKeepsSelected: with more hosts than fit in 80 cols,
// the chip row scrolls so the selected chip stays drawn and clickable.
func TestTopBarChipOverflowKeepsSelected(t *testing.T) {
	var hosts []model.HostPill
	for i := 1; i <= 9; i++ {
		hosts = append(hosts, model.HostPill{Name: fmt.Sprintf("node%d", i), Transport: "ssh"})
	}
	m := New(fake.New(hosts, nil), context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	for i := 0; i < 9; i++ {
		m = pressKeys(t, m, "right")
	}
	first := strings.Split(stripANSI(m.View().Content), "\n")[0]
	if !strings.Contains(first, " node9 ") {
		t.Errorf("selected chip not drawn: %q", first)
	}
	if !strings.Contains(first, "‹") {
		t.Errorf("hidden chips on the left not marked: %q", first)
	}
	found := false
	for _, h := range m.draw().hits {
		if h.id == "chip:host:node9" {
			found = h.y == 0 && h.x+h.w <= 80
			break
		}
	}
	if !found {
		t.Error("selected chip has no hit inside the 80-col top bar")
	}
}

// TestTopBarFlashCentered: the flash sits in the free space between the chips
// and the live clock, about equally far from each.
func TestTopBarFlashCentered(t *testing.T) {
	m := twoHostModel(t)
	m.setMsg("sync done", false)
	line := strings.Split(stripANSI(m.View().Content), "\n")[0]

	chipsEnd := 0
	for _, h := range m.draw().hits {
		if strings.HasPrefix(h.id, "chip:") && h.x+h.w > chipsEnd {
			chipsEnd = h.x + h.w
		}
	}
	at := strings.Index(line, "sync done")
	if at < 0 {
		t.Fatalf("flash not drawn: %q", line)
	}
	x := lipgloss.Width(line[:at])
	clock := lipgloss.Width(line[:strings.Index(line, "live")]) - 2 // icon, space, then "live"
	gapL, gapR := x-chipsEnd, clock-(x+len("sync done"))
	if gapL < 1 || gapR < 1 || gapL-gapR > 2 || gapR-gapL > 2 {
		t.Errorf("flash not centred: %d cells after the chips, %d before the clock: %q", gapL, gapR, line)
	}
}

// TestTopBarFilterChip: the filter shows as an Info chip while it is set.
func TestTopBarFilterChip(t *testing.T) {
	m := twoHostModel(t)
	if strings.Contains(stripANSI(m.View().Content), " blo ") {
		t.Fatal("filter chip drawn with no filter")
	}
	m.filter.SetValue("blo")
	if row := stripANSI(m.View().Content); !strings.Contains(strings.Split(row, "\n")[0], " blo ") {
		t.Errorf("filter chip missing from the top bar: %q", strings.Split(row, "\n")[0])
	}
	m.filter.Reset()
	if strings.Contains(stripANSI(m.View().Content), " blo ") {
		t.Error("filter chip still drawn after reset")
	}
}

// TestChipWindow: the window keeps the selected chip, starts at the scroll
// hint when it fits, and moves forward otherwise.
func TestChipWindow(t *testing.T) {
	widths := []int{10, 10, 10, 10, 10}
	cases := []struct {
		name            string
		sel, off, avail int
		start, end      int
	}{
		{"all fit", 2, 0, 50, 0, 5},
		{"selected at the end", 4, 0, 25, 3, 5},
		{"hint kept when it fits", 0, 0, 22, 0, 2},
		{"hint moved forward", 0, 3, 25, 0, 2},
	}
	for _, c := range cases {
		start, end := chipWindow(widths, c.sel, c.off, c.avail)
		if start != c.start || end != c.end {
			t.Errorf("%s: window [%d,%d), want [%d,%d)", c.name, start, end, c.start, c.end)
		}
	}
}

// TestScreenOfAHostWithoutApps: a chip or an arrow to a host without apps opens
// its Host tab with nothing selected, and the next screen shows apps again.
func TestScreenOfAHostWithoutApps(t *testing.T) {
	bare := func(what string, m Model, screen, host, title string) {
		t.Helper()
		text := dashText(m)
		if m.screen != screen || m.tab != tabHost || m.dash || m.selectedApp() != "" || m.selectedHost() != host || !strings.Contains(text, m.icons.Host+" "+title+" ─") {
			t.Errorf("%s: screen %q, tab %v, dash %v, app %q, host %q\n%s", what, m.screen, m.tab, m.dash, m.selectedApp(), m.selectedHost(), text)
		}
		if m = pressKeys(t, m, "s", "r", "a", "P"); len(m.ops) != 0 || m.actionsOpen {
			t.Errorf("%s: a key acted: %+v", what, m.ops)
		}
	}
	b := fake.New([]model.HostPill{{Name: "bare"}, {Name: "demo"}}, []model.AppStatus{{App: "blog", Host: "demo"}})
	m := overviewModel(t, 120, 40, b)
	bare("chip", mustClickHit(t, m, "chip:host:bare"), "bare", "bare", "bare")
	right := pressKeys(t, m, "right")
	bare("arrow", right, "bare", "bare", "bare")
	bare("after a snapshot", mustUpdate(t, right, tickMsg(goldenNow)), "bare", "bare", "bare")
	narrow := pressKeys(t, overviewModel(t, 60, 24, b), "right")
	bare("narrow", narrow, "bare", "bare", "bare")
	if m = pressKeys(t, right, "right"); m.screen != "demo" || m.selectedApp() != "blog" || m.tab != tabDetail {
		t.Errorf("on to demo: screen %q, app %q, tab %v", m.screen, m.selectedApp(), m.tab)
	}

	m = daemonsModel(t)
	bare("a daemon's chip", mustClickHit(t, m, "chip:host:hill"), "hill", "hill/demo", "demo · hill")
	bare("an arrow to a daemon", pressKeys(t, m, "left"), "hill", "hill/demo", "demo · hill")
	if m = mustClickHit(t, m, "chip:host:lakeside"); m.selectedApp() != "lakeside/blog" || m.tab != tabDetail {
		t.Errorf("a daemon with an app: app %q, tab %v", m.selectedApp(), m.tab)
	}
}
