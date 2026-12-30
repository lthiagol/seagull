package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// dockPollDefault is the poll interval as the package sets it, before the
// init below shrinks it for the tests' timer path.
var dockPollDefault = dockEvery

// The poll's tick is a real timer on the tests' drainCmd path; shrink it, as
// main_test.go shrinks the other timers.
func init() { dockEvery = time.Nanosecond }

// invSpy records the hosts the Docker view reads, in order.
type invSpy struct {
	client.Backend
	hosts []string
}

func (s *invSpy) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	s.hosts = append(s.hosts, host)
	return s.Backend.Inventory(ctx, host)
}

// dockNames are the rows of a kind's list by name, notes as "host: note" and those of NOT
// USED with a star.
func dockNames(m Model, kind dockKind) []string {
	var out []string
	for _, row := range m.dockList(kind).rows {
		switch {
		case row.note != "":
			out = append(out, row.host+": "+row.note)
		case row.unused:
			out = append(out, "*"+row.name())
		default:
			out = append(out, row.name())
		}
	}
	return out
}

// dockFind is the row of the item with that name, on its kind's table.
func dockFind(t *testing.T, m Model, name string) dockRow {
	t.Helper()
	for k := range dockKinds {
		for _, row := range m.dockList(k).rows {
			if row.note == "" && !row.unused && row.name() == name {
				return row
			}
		}
	}
	t.Fatalf("no item %q", name)
	return dockRow{}
}

// dockGoto moves the Docker view's cursor onto the item with that name, by the keys.
func dockGoto(t *testing.T, m Model, name string) Model {
	t.Helper()
	target := dockFind(t, m, name)
	for m.dock.kind != target.kind {
		m = pressKeys(t, m, "right")
	}
	rows := m.dockList(target.kind).rows
	to := slices.IndexFunc(rows, func(row dockRow) bool { return row.id == target.id })
	for n := 0; m.dockCursor() != to; n++ {
		k := "j"
		if m.dockCursor() > to {
			k = "k"
		}
		if m = pressKeys(t, m, k); n > len(rows) {
			t.Fatalf("the cursor stays on %q, want %q", dockAt(m), name)
		}
	}
	return m
}

// dockAt is the name of the selected row, with a star on NOT USED.
func dockAt(m Model) string {
	row, ok := m.dockSelected()
	switch {
	case !ok:
		return ""
	case row.unused:
		return "*" + row.name()
	}
	return row.name()
}

// dockText is the drawn table, a line each with single spaces, without the empty ones.
func dockText(m Model) []string {
	var out []string
	for _, ln := range m.dockWindow(m.bodyWidth(), m.dockBodyRows()).lines {
		if ln = words(stripANSI(ln)); ln != "" {
			out = append(out, ln)
		}
	}
	return out
}

// dockFactsText are the facts of the selected item, a line each with single spaces.
func dockFactsText(m Model) []string {
	var out []string
	for _, ln := range m.dockFacts(100) {
		out = append(out, words(stripANSI(ln)))
	}
	return out
}

// dockLogText is the log on show, without the empty lines.
func dockLogText(m Model) []string {
	var out []string
	w, h := m.dockLogsRoom()
	for _, ln := range m.dockLogs(w, h).lines {
		if ln = strings.TrimRight(stripANSI(ln), " "); ln != "" {
			out = append(out, ln)
		}
	}
	return out
}

// dockModel is the Docker view, all read.
func dockModel(t *testing.T, w, h int) Model {
	t.Helper()
	return pressKeys(t, goldenModel(t, w, h), "d")
}

// wantLines fails the test unless got is the lines of want, in order.
func wantLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDockToggleKey(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = key(t, m, runeKey('d'))
	if !m.docker {
		t.Fatal("d did not show the Docker view")
	}
	if !strings.Contains(stripANSI(m.View().Content), "d apps") {
		t.Error("the Docker footer has no d apps hint")
	}
	m = key(t, m, runeKey('d'))
	if m.docker {
		t.Error("d again did not show the Apps view")
	}
}

// The top bar's tabs: the view on show is the solid chip, and each tab is
// clickable.
func TestDockTabsHighlightAndClick(t *testing.T) {
	m := goldenModel(t, 120, 32)
	rl := r(m.opts.Theme)
	tabs, _ := m.viewTabs()
	if want := screenChip(rl, "Apps", 0, false, chipSelected) + " " + screenChip(rl, "Docker", 0, false, chipIdle); tabs != want {
		t.Errorf("on Apps the tabs are %q, want Apps solid and Docker idle", tabs)
	}
	m = mustClickHit(t, m, "view:docker")
	if !m.docker {
		t.Fatal("clicking the Docker tab did not show the Docker view")
	}
	tabs, _ = m.viewTabs()
	if want := screenChip(rl, "Apps", 0, false, chipIdle) + " " + screenChip(rl, "Docker", 0, false, chipSelected); tabs != want {
		t.Errorf("on Docker the tabs are %q, want Docker solid and Apps idle", tabs)
	}
	m = mustClickHit(t, m, "view:apps")
	if m.docker {
		t.Error("clicking the Apps tab did not show the Apps view")
	}
}

// Going to the Docker view and back leaves the Apps screen exactly as it was.
func TestDockRoundTripLeavesAppsUntouched(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "3")
	before := m.View().Content
	m = pressKeys(t, m, "d", "d")
	if after := m.View().Content; after != before {
		t.Errorf("Apps view changed after d d:\n%s\n--- want ---\n%s", after, before)
	}
}

// The Apps view's keys do nothing over the Docker view; the global ones still work.
func TestDockAppKeysDoNothing(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog") // so s would have an app to sync in the Apps view
	cursor, tab := m.cursor, m.tab
	m = pressKeys(t, m, "d", "s", "tab", "tab", "1", "j")
	if n := testBackend(m).Syncs; n != 0 {
		t.Errorf("s synced %d app(s) over the Docker view", n)
	}
	if !m.docker {
		t.Fatal("an Apps key left the Docker view")
	}
	if len(m.busy) != 0 {
		t.Errorf("s started a sync over the Docker view: busy %v", m.busy)
	}
	if m.cursor != cursor || m.tab != tab {
		t.Errorf("an Apps key moved the Apps state: cursor %d, tab %d", m.cursor, m.tab)
	}
	if got := dockAt(m); got != "blog-feature-x-web-1" {
		t.Errorf("j moved the cursor to %q", got)
	}
	m = pressKeys(t, m, "T")
	if m.opts.Theme == goldenModel(t, 120, 32).opts.Theme {
		t.Error("T did not switch the theme over the Docker view")
	}
}

// enter on a seagull container opens its app in Apps, selected, and ends the poll.
func TestDockEnterOpensAppContainer(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "d")
	m = dockGoto(t, m, "blog-db-1")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.docker {
		t.Fatal("enter on a seagull container stayed in the Docker view")
	}
	if got := m.selectedApp(); got != "blog" {
		t.Errorf("selected app %q, want blog", got)
	}
}

// Entering reads every host, in snapshot order.
func TestDockPollOnEntering(t *testing.T) {
	m := goldenModel(t, 120, 32)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	m = pressKeys(t, m, "d")
	if strings.Join(spy.hosts, ",") != "demo,seashore" {
		t.Errorf("reads on entering: %v, want demo and seashore", spy.hosts)
	}
}

// Every dockEvery the view reads again; the interval is five seconds.
func TestDockPollTickRereads(t *testing.T) {
	if dockPollDefault != 5*time.Second {
		t.Errorf("poll interval %v, want 5s", dockPollDefault)
	}
	m := goldenModel(t, 120, 32)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	m = pressKeys(t, m, "d")
	spy.hosts = nil
	m = mustUpdate(t, m, dockTickMsg{gen: m.dock.gen})
	if strings.Join(spy.hosts, ",") != "demo,seashore" {
		t.Errorf("a tick read %v, want demo and seashore", spy.hosts)
	}
}

// One read in flight per host: a tick while the reads are out issues none.
func TestDockPollOneReadInFlight(t *testing.T) {
	m := goldenModel(t, 120, 32)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	upd, _ := m.Update(runeKey('d')) // the entering reads are not run: both hosts are in flight
	m = upd.(Model)
	upd, cmd := m.Update(dockTickMsg{gen: m.dock.gen})
	m = drainCmd(t, upd.(Model), cmd)
	if len(spy.hosts) != 0 {
		t.Errorf("a tick read %v while the hosts' reads were in flight", spy.hosts)
	}
}

// Leaving the Docker view ends the poll: its pending tick issues nothing.
func TestDockLeaveStopsTicks(t *testing.T) {
	m := goldenModel(t, 120, 32)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	m = pressKeys(t, m, "d")
	gen := m.dock.gen
	m = pressKeys(t, m, "d")
	spy.hosts = nil
	upd, cmd := m.Update(dockTickMsg{gen: gen})
	if cmd != nil {
		t.Error("a tick from before leaving returned a command")
	}
	if m = upd.(Model); len(spy.hosts) != 0 || m.docker {
		t.Errorf("a tick after leaving read %v (docker %v)", spy.hosts, m.docker)
	}
}

// A tick from an earlier visit does not run beside the new visit's own loop:
// leaving and coming back must not double the polling.
func TestDockReenterDropsOldTick(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = pressKeys(t, m, "d")
	old := m.dock.gen
	m = pressKeys(t, m, "d", "d")
	if !m.docker || m.dock.gen == old {
		t.Fatalf("re-entered: docker %v gen %d (old %d)", m.docker, m.dock.gen, old)
	}
	if _, cmd := m.Update(dockTickMsg{gen: old}); cmd != nil {
		t.Error("a tick from the earlier visit started another poll")
	}
}

// The events panel's own keys work over the Docker view; the Apps keys do not,
// even with the panel focused.
func TestDockEventsFocusRunsOnlyEventKeys(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog")
	m = pressKeys(t, m, "d", "tab")
	if m.focus != focusEvents {
		t.Fatalf("focus %v, want the events panel", m.focus)
	}
	m = pressKeys(t, m, "s")
	if n := testBackend(m).Syncs; n != 0 {
		t.Errorf("s synced %d app(s) over the Docker view from the events panel", n)
	}
	if len(m.busy) != 0 {
		t.Errorf("s started a sync: busy %v", m.busy)
	}
	before := m.evCursor
	m = pressKeys(t, m, "k")
	if m.evCursor != before-1 {
		t.Errorf("k moved the events cursor to %d, want %d", m.evCursor, before-1)
	}
	m = pressKeys(t, m, "j", "enter")
	if m.evCursor != before || m.activeOverlay() != ovEvent {
		t.Errorf("j then enter: cursor %d (want %d), overlay %v (want the event modal)", m.evCursor, before, m.activeOverlay())
	}
	if !m.docker {
		t.Error("the events keys left the Docker view")
	}
}

// Over the Docker view the palette lists the actions that run there and the
// jumps to an app or a host; a jump leaves the view before it runs.
func TestDockPaletteRunsOnlyDockActions(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog")
	m = pressKeys(t, m, "d", ":")
	labels := map[string]bool{}
	for _, it := range m.paletteItems() {
		labels[it.label] = true
	}
	if labels["Sync: apply the changes"] || labels["Remove from seagull"] {
		t.Error("the palette lists Apps actions over the Docker view")
	}
	if !labels["Switch between Apps and Docker"] || !labels["blog"] || !labels["seashore"] {
		t.Errorf("palette over the Docker view lacks the Docker toggle or a jump: %v", labels)
	}
	if !labels["Turn serious mode on or off"] || !labels["Use theme mocha"] {
		t.Errorf("palette over the Docker view lacks the look toggles: %v", labels)
	}

	m = typeText(t, m, "blog")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.docker || m.selectedApp() != "blog" {
		t.Errorf("go to app: docker %v, selected %q; want Apps with blog selected", m.docker, m.selectedApp())
	}

	m = pressKeys(t, goldenModel(t, 120, 32), "d", ":")
	m = typeText(t, m, "seashore")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.docker {
		t.Error("go to host stayed in the Docker view")
	}
}

// With several daemons the sidebar names an app daemon/app: enter on its
// container selects that row.
func TestDockEnterOpensMultiDaemonApp(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	testBackend(m).Inventories = map[string]model.HostInventory{
		"lakeside/demo": {Containers: []model.InvContainer{{ID: "abc123", Name: "shop-web-1", Image: "nginx:1.27-alpine",
			State: "running", Owner: model.OwnerApp, OwnerName: "shop"}}},
	}
	m = pressKeys(t, m, "d")
	m = dockGoto(t, m, "shop-web-1")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.docker || m.selectedApp() != "lakeside/shop" {
		t.Errorf("docker %v, selected %q; want Apps with lakeside/shop selected", m.docker, m.selectedApp())
	}
}

// enter on a container of an app the sidebar hides (another screen, a filter,
// a folded host) clears what hides it and lands on the app.
func TestDockEnterRevealsHiddenApp(t *testing.T) {
	hide := map[string]func(*Model){
		"other screen": func(m *Model) { m.setScreen("seashore") },
		"filter":       func(m *Model) { m.filter.SetValue("gitea") },
		"folded host":  func(m *Model) { m.collapsed["demo"] = true },
	}
	for name, hideIt := range hide {
		t.Run(name, func(t *testing.T) {
			m := pressKeys(t, goldenModel(t, 120, 32), "d")
			m = dockGoto(t, m, "blog-db-1")
			hideIt(&m)
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if m.docker || m.selectedApp() != "blog" {
				t.Errorf("docker %v, selected %q; want Apps with blog selected", m.docker, m.selectedApp())
			}
		})
	}
}

// An app the Apps list does not hold keeps the Docker view and says so.
func TestDockEnterUnknownAppStays(t *testing.T) {
	m := goldenModel(t, 120, 32)
	inv := goldenInventories()["demo"]
	inv.Containers = append(inv.Containers, model.InvContainer{ID: "g1", Name: "ghost-web-1", Image: "busybox",
		State: "running", Owner: model.OwnerApp, OwnerName: "ghost"})
	testBackend(m).Inventories["demo"] = inv
	m = pressKeys(t, m, "d")
	m = dockGoto(t, m, "ghost-web-1")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.docker {
		t.Fatal("enter on an app the Apps list lacks left the Docker view")
	}
	if msg := stripANSI(m.msg); !strings.Contains(msg, "ghost is not in the Apps list") {
		t.Errorf("flash %q, want ghost is not in the Apps list", msg)
	}
}

// enter on a container leaves the Docker view, and the poll of that visit
// reads nothing more.
func TestDockEnterStopsPoll(t *testing.T) {
	m := goldenModel(t, 120, 32)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	m = pressKeys(t, m, "d")
	gen := m.dock.gen
	m = dockGoto(t, m, "blog-db-1")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.docker {
		t.Fatal("enter did not open Apps")
	}
	spy.hosts = nil
	upd, cmd := m.Update(dockTickMsg{gen: gen})
	if cmd != nil {
		t.Error("a tick from the Docker visit returned a command after enter")
	}
	if m = upd.(Model); len(spy.hosts) != 0 {
		t.Errorf("a tick after enter read %v", spy.hosts)
	}
}

// esc from the events panel over the Docker view goes back to the table and
// leaves the hidden Apps view as it was.
func TestDockEscFromEventsKeepsApps(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog")
	m.dash = false
	m = pressKeys(t, m, "d")
	m.focus = focusEvents
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.docker || m.focus != focusMain {
		t.Errorf("esc from events: docker %v focus %v, want the table focused", m.docker, m.focus)
	}
	if m.dash || m.selectedApp() != "blog" {
		t.Errorf("esc changed the hidden Apps view: dash %v, selected %q", m.dash, m.selectedApp())
	}
}

// ctrSample is shop-web-1's stats sample: 12.3% CPU, 64 MiB of a 512 MiB
// limit, seven processes, and traffic and block totals.
var ctrSample = model.ContainerStats{CPUPercent: 12.3, MemUsage: 64 << 20, MemLimit: 512 << 20, MemPercent: 12.5,
	PIDs: 7, NetRx: 1_258_291, NetTx: 348_160, BlockRead: 10 << 20, BlockWrite: 2 << 20}

// ctrLogs are shop-web-1's log lines, the last with an escape sequence and a bell.
func ctrLogs() []model.LogLine {
	return []model.LogLine{
		{Time: goldenNow.Add(-40 * time.Second), Stream: "stdout", Text: "booting"},
		{Time: goldenNow.Add(-12 * time.Second), Stream: "stderr", Text: "upstream timed out"},
		{Time: goldenNow.Add(-2 * time.Second), Stream: "stdout", Text: "\x1b[32mGET / 200\x1b[0m\x07"},
	}
}

// ctrCalls is the container reads the backend answered since the last call,
// joined by commas, and clears them.
func ctrCalls(m Model) string {
	calls := strings.Join(testBackend(m).HostContainerCalls, ",")
	testBackend(m).HostContainerCalls = nil
	return calls
}

// dockSizes are a size per layout.
var dockSizes = [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}}

// TestDockTables: each kind's table over all hosts, with its tabs' counts, and under the
// containers what no container uses.
func TestDockTables(t *testing.T) {
	m := dockModel(t, 310, 87)
	rule := strings.Repeat("─", m.bodyWidth())
	tabs := func(m Model) string { return words(stripANSI(m.dockTabs(m.bodyWidth()).lines[0])) }
	if got := tabs(m); got != "Containers 8 Images 5 Volumes 3 Networks 3 ←/→ switches · f hides what seagull manages" {
		t.Errorf("tabs: %q", got)
	}
	wantLines(t, "containers", dockText(m), []string{
		"host container owner state health image published up", rule,
		"demo blog-db-1 blog exited — postgres:16 — —",
		"blog-feature-x-web-1 blog-feature-x running — nginx:1.27-alpine — 3h",
		"blog-web-1 blog running unhealthy nginx:1.27-alpine 127.0.0.1:8081 3h",
		"cache-tmp — exited — redis:7 — —",
		"ledger-web-1 ledger running — nginx:1.28 — 3h",
		"ops-agent-1 compose ops running — redis:7 — 3h",
		"shop-web-1 shop running healthy nginx:1.27-alpine 127.0.0.1:8080 3h",
		"seashore gitea gitea running — gitea/gitea:1.22 — 3h",
		"NOT USED BY ANY CONTAINER 3 images, volumes and networks · seagull never removes these by itself",
		"host kind name size project age", rule,
		"demo image <untagged> 7e2f0a9c1b3d 8.6 MiB — 90d",
		"volume old-cache 4.0 KiB — 31d",
		"network old_net — old 31d",
	})
	m = pressKeys(t, m, "right")
	wantLines(t, "images", dockText(m), []string{
		"host image size used by created newer", rule,
		"demo nginx:1.27-alpine 47.5 MiB blog-feature-x-web-1, blog-web-1, ledger-web-1, shop-web-1 12d ago —",
		"<untagged> 7e2f0a9c1b3d 8.6 MiB — 90d ago —",
		"postgres:16 392.9 MiB blog-db-1 40d ago —",
		"redis:7 111.6 MiB cache-tmp, ops-agent-1 5d ago " + m.icons.ImageUpdate + " available",
		"seashore gitea/gitea:1.22 200.3 MiB gitea 30d ago —",
	})
	m = pressKeys(t, m, "l")
	wantLines(t, "volumes", dockText(m), []string{
		"host volume driver project size used by created", rule,
		"demo blog-pgdata local blog — blog-db-1 40d ago",
		"old-cache local — 4.0 KiB — 31d ago",
		"shop-cache local shop 1.1 MiB shop-web-1 9d ago",
	})
	m = pressKeys(t, m, "l")
	wantLines(t, "networks", dockText(m), []string{
		"host network driver project used by created", rule,
		"demo bridge bridge — cache-tmp 90d ago",
		"old_net bridge old — 31d ago",
		"shop_default bridge shop shop-web-1 9d ago",
	})
	if m = pressKeys(t, m, "l"); m.dock.kind != dkContainer {
		t.Errorf("→ from Networks: kind %d", m.dock.kind)
	}
	if m = pressKeys(t, m, "left"); m.dock.kind != dkNetwork {
		t.Errorf("← from Containers: kind %d", m.dock.kind)
	}
	if m = mustClickHit(t, m, "dockkind:1"); m.dock.kind != dkImage {
		t.Errorf("a click on Images: kind %d", m.dock.kind)
	}
}

// TestDockCells: what the tables make of the values that are missing or special.
func TestDockCells(t *testing.T) {
	for _, c := range []struct {
		ports []model.Port
		want  string
	}{
		{nil, ""}, {[]model.Port{{Ctl: 80}}, ""},
		{[]model.Port{{Host: 80, Ctl: 80, HostIP: "0.0.0.0"}, {Host: 80, Ctl: 80, HostIP: "::"}, {Host: 443, Ctl: 443}}, "80, 443"},
		{[]model.Port{{Host: 53, Ctl: 53, Proto: "udp"}, {Host: 81, Ctl: 80, HostIP: "::1", Proto: "tcp"}}, "53/udp, [::1]:81"},
	} {
		if got := publishedPorts(c.ports); got != c.want {
			t.Errorf("publishedPorts(%v) = %q, want %q", c.ports, got, c.want)
		}
	}
	m := goldenModel(t, 310, 87)
	inv := model.HostInventory{Images: []model.InvImage{{ID: "sha256:01", Tags: []string{"a:1", "a:2", "b:1"}, Size: 5}},
		Networks: []model.InvNetwork{{Name: "none", Builtin: true}, {Name: "twin", Project: "p"}, {Name: "twin", Project: "q"}}}
	inv.LinkUsage()
	testBackend(m).Inventories = map[string]model.HostInventory{"demo": inv, "seashore": {}}
	m = pressKeys(t, m, "d", "right")
	if got := dockText(m)[2]; got != "demo a:1 +2 5 B — — —" {
		t.Errorf("an image of three tags with no date: %q", got)
	}
	m = pressKeys(t, m, "right", "right")
	wantLines(t, "networks", dockText(m)[2:], []string{"demo none — — built in", "twin — p —", "twin — q —"})
	m = pressKeys(t, m, "j", "j")
	if i := m.dockCursor(); i != 2 {
		t.Errorf("two networks of one name: the cursor is on row %d, want the second of them", i)
	}
}

// TestDockColumnsDrop: the columns go in their order, and host, name and state stay on
// the smallest screen, with long names too.
func TestDockColumnsDrop(t *testing.T) {
	m := goldenModel(t, 310, 87)
	inv := goldenInventories()["demo"]
	inv.Containers[0].Name = strings.Repeat("long-", 20)
	inv.Containers[0].Ports = []model.Port{{Host: 18080, HostIP: "127.0.0.1", Ctl: 80}}
	inv.LinkUsage()
	testBackend(m).Inventories["demo"] = inv
	m = pressKeys(t, m, "d")
	all := []string{"host", "container", "owner", "state", "health", "image", "published", "up"}
	gone := map[string]int{}
	for w := 200; w >= 36; w-- {
		heads := strings.Fields(stripANSI(m.dockWindow(w, 20).lines[0]))
		for _, h := range all {
			if on := slices.Contains(heads, h); !on && gone[h] == 0 {
				gone[h] = w
			} else if on && gone[h] > 0 {
				t.Errorf("%q is back at %d cells", h, w)
			}
		}
		if !slices.Contains(heads, "state") || !strings.Contains(stripANSI(strings.Join(m.dockWindow(w, 20).lines, "\n")), "running") {
			t.Fatalf("%d cells: no whole state in %q", w, heads)
		}
	}
	order := []string{"published", "up", "image", "health", "owner"}
	for i, h := range order {
		if gone[h] == 0 || i > 0 && gone[h] > gone[order[i-1]] {
			t.Errorf("%q goes at %d cells, want after %v: %v", h, gone[h], order[:i], gone)
		}
	}
	for _, h := range []string{"host", "container", "state"} {
		if gone[h] != 0 {
			t.Errorf("%q goes at %d cells", h, gone[h])
		}
	}
}

// TestDockLayouts: the frame at every size; APPS stays, the facts and the log are beside
// or below the table where a page has panels, EVENTS elsewhere.
func TestDockLayouts(t *testing.T) {
	for _, size := range dockSizes {
		m := dockModel(t, size[0], size[1])
		for range dockKinds {
			name := fmt.Sprint(size, dockKindNames[m.dock.kind])
			checkFrame(t, name, m)
			text := frameText(m)
			if !strings.Contains(text, "Docker · 2 hosts") || strings.Contains(text, "APPS 3") == m.narrow() {
				t.Errorf("%s:\n%s", name, text)
			}
			ctr := m.dock.kind == dkContainer
			if got := strings.Contains(text, "LOGS · blog-db-1"); got != (m.onePage() && ctr) {
				t.Errorf("%s: LOGS %v", name, got)
			}
			if got := strings.Contains(text, "EVENTS"); got != (!m.onePage() && !m.narrow()) {
				t.Errorf("%s: EVENTS %v", name, got)
			}
			if m.onePage() && !strings.Contains(text, dockAt(m)+" · demo") {
				t.Errorf("%s: no facts of %q", name, dockAt(m))
			}
			m = pressKeys(t, m, "right")
		}
	}
}

// TestDockHostStates: a host with no read yet, a failed one or no inventory has a row
// that says so, on every kind; the other hosts keep their rows, and the cursor stays on
// the host it is on.
func TestDockHostStates(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{errors.New("dial tcp: connection refused\n  retrying"), "could not be read: dial tcp: connection refused retrying"},
		{model.ErrInventoryUnsupported, "inventory not supported by this host's runtime"},
	} {
		upd, _ := goldenModel(t, 310, 87).Update(runeKey('d')) // the reads are not run yet
		m := mustUpdate(t, upd.(Model), dockReadMsg{host: "seashore", inv: goldenInventories()["seashore"]})
		m = mustUpdate(t, m, dockReadMsg{host: "demo", err: c.err})
		for k := range dockKinds {
			m.dockShow(k)
			if got := dockText(m)[2]; got != "demo "+c.want {
				t.Errorf("kind %d: %q, want the note %q", k, got, c.want)
			}
		}
		m.dockShow(dkContainer)
		wantLines(t, "rows", dockNames(m, dkContainer), []string{"demo: " + c.want, "gitea"})
		if tabs := stripANSI(m.dockTabs(200).lines[0]); !strings.Contains(tabs, "Containers 1 ") {
			t.Errorf("a note counts: %q", tabs)
		}
		// The cursor is on demo, whose whole error is in the panel; enter has nothing to open.
		text := frameText(m)
		if row, _ := m.dockCursorRow(); row.host != "demo" || row.note == "" || dockAt(m) != "" || m.dockEnterDoes() != "" {
			t.Errorf("on %+v, enter does %q", row, m.dockEnterDoes())
		}
		if strings.Count(text, c.want) != 2 || !strings.Contains(text, "Docker · 2 hosts · 1 failed") {
			t.Errorf("no %q beside the table, or not in its title:\n%s", c.want, text)
		}
		if at := pressKeys(t, m, "j"); dockAt(at) != "gitea" {
			t.Errorf("j goes to %q", dockAt(at))
		}
		m = pressKeys(t, m, "k", "enter")
		m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: goldenInventories()["demo"]})
		if names := dockNames(m, dkContainer); len(names) != 11 || dockAt(m) != "blog-db-1" || strings.Contains(frameText(m), "failed") {
			t.Errorf("after a good read: on %q of %q", dockAt(m), names)
		}
	}

	upd, _ := goldenModel(t, 120, 32).Update(runeKey('d'))
	m := upd.(Model)
	wantLines(t, "before the reads", dockNames(m, dkContainer), []string{"demo: reading…", "seashore: reading…"})
	if m = pressKeys(t, m, "j", "enter", "g", "G"); !m.docker || dockAt(m) != "" || m.dock.detail {
		t.Errorf("keys on notes alone: docker %v, on %q", m.docker, dockAt(m))
	}

	none := goldenModel(t, 120, 32)
	testBackend(none).Inventories = map[string]model.HostInventory{"demo": {}, "seashore": {}}
	none = pressKeys(t, none, "d", "right")
	wantLines(t, "nothing", dockText(none), []string{"no images"})
}

// TestDockCursorKept: the cursor stays on its item as a refresh moves it, each kind has
// its own, and when the item is gone the one now at its place has it.
func TestDockCursorKept(t *testing.T) {
	m := dockGoto(t, dockModel(t, 120, 32), "old-cache")
	m = dockGoto(t, m, "cache-tmp")

	inv := goldenInventories()["demo"]
	inv.Containers = append(inv.Containers, model.InvContainer{ID: "n1", Name: "aaa-1", Image: "busybox", State: "running",
		Owner: model.OwnerApp, OwnerName: "aaa"})
	inv.LinkUsage()
	m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv})
	if got, i := dockAt(m), m.dockCursor(); got != "cache-tmp" || i != 4 {
		t.Errorf("after a reorder the cursor is on %q, row %d", got, i)
	}

	// The same name with another ID is another container.
	i := slices.IndexFunc(inv.Containers, func(c model.InvContainer) bool { return c.Name == "cache-tmp" })
	gone := inv.Clone()
	gone.Containers = slices.Delete(gone.Containers, i, i+1)
	m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: gone})
	if got := dockAt(m); got != "ledger-web-1" {
		t.Errorf("after it left the cursor is on %q, want the row at its place", got)
	}
	m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv})
	if got := dockAt(m); got != "ledger-web-1" {
		t.Errorf("then it moved to %q", got)
	}
	for m.dock.kind != dkVolume {
		m = pressKeys(t, m, "right")
	}
	if dockAt(m) != "old-cache" {
		t.Errorf("the volumes' cursor is on %q, want old-cache", dockAt(m))
	}
	last := pressKeys(t, m, "left", "left", "G")
	if got := dockAt(last); got != "*old_net" {
		t.Errorf("G goes to %q", got)
	}
	if last = pressKeys(t, last, "g"); dockAt(last) != "aaa-1" || last.dock.at[dkContainer].off != 0 {
		t.Errorf("g goes to %q, line %d", dockAt(last), last.dock.at[dkContainer].off)
	}
}

// manyContainers gives demo n containers, two of each three seagull's, and three
// volumes that none uses.
func manyContainers(n int) model.HostInventory {
	inv := model.HostInventory{Host: "demo"}
	for i := range n {
		c := model.InvContainer{ID: fmt.Sprint("id", i), Name: fmt.Sprintf("web-%04d", i), Image: "nginx:1.27-alpine", State: "running",
			Health: "healthy", Owner: model.OwnerApp, OwnerName: "shop", StartedAt: goldenNow.Add(-time.Hour)}
		if i%3 == 0 {
			c.Owner, c.OwnerName = model.OwnerStandalone, ""
		}
		inv.Containers = append(inv.Containers, c)
	}
	for i := range 3 {
		inv.Volumes = append(inv.Volumes, model.InvVolume{Name: fmt.Sprint("old-", i), Unused: true})
	}
	return inv
}

// TestDockScroll: the selected row is always on the screen, the pages move by half of
// what it shows, and the columns stand still.
func TestDockScroll(t *testing.T) {
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		testBackend(m).Inventories["demo"] = manyContainers(200)
		m = pressKeys(t, m, "d")
		shown := func(what string) {
			t.Helper()
			if !strings.Contains(strings.Join(dockText(m), "\n"), strings.TrimPrefix(dockAt(m), "*")) {
				t.Fatalf("%v, %s: %q is off the screen:\n%s", size, what, dockAt(m), strings.Join(dockText(m), "\n"))
			}
		}
		for i := range 60 {
			m = pressKeys(t, m, "j")
			if shown("j"); m.dockCursor() != i+1 {
				t.Fatalf("%v: j is on row %d, want %d", size, m.dockCursor(), i+1)
			}
		}
		half := max(1, m.dockBodyRows()/2)
		if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgDown}); m.dockCursor() != 60+half {
			t.Errorf("%v: pgdown to %d, want %d", size, m.dockCursor(), 60+half)
		}
		shown("pgdown")
		if first := dockText(m)[0]; !strings.HasPrefix(first, "demo web-") {
			t.Errorf("%v: the first row on show does not name its host: %q", size, first)
		}
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyPgUp})
		if shown("pgup"); m.dockCursor() != 60 {
			t.Errorf("%v: pgup to %d", size, m.dockCursor())
		}
		m = pressKeys(t, m, "G")
		if shown("G"); m.dockCursor() != 203 {
			t.Errorf("%v: G to %d of %q", size, m.dockCursor(), dockAt(m))
		}
		m = pressKeys(t, m, "g")
		if first := dockText(m)[0]; !strings.HasPrefix(first, "host container") {
			t.Errorf("%v: g does not show the heads: %q", size, first)
		}
		// The first row of NOT USED comes with its title.
		m = pressKeys(t, m, "G")
		m.dockSetCursor(150)
		m.dockSetCursor(m.dockList(dkContainer).main)
		if !strings.Contains(strings.Join(dockText(m), "\n"), "NOT USED BY ANY CONTAINER 3") {
			t.Errorf("%v: no title over the first row of NOT USED", size)
		}
	}
}

// TestDockDrawsRowsOnShow: a frame costs what the rows on show cost, however many there
// are.
func TestDockDrawsRowsOnShow(t *testing.T) {
	cost := func(n int) float64 {
		m := goldenModel(t, 310, 87)
		testBackend(m).Inventories["demo"] = manyContainers(n)
		m = pressKeys(t, m, "d")
		m.dockSetCursor(n / 2)
		return testing.AllocsPerRun(5, func() { _ = m.View() })
	}
	if few, many := cost(200), cost(2000); many > few*1.2 {
		t.Errorf("a frame of 2000 containers makes %.0f allocations, one of 200 %.0f", many, few)
	}
}

// BenchmarkDockView is a frame of 2,000 containers.
func BenchmarkDockView(b *testing.B) {
	m, backend := benchModel(b)
	backend.Inventories = map[string]model.HostInventory{"host0": manyContainers(2000)}
	m = benchUpdate(m, tea.WindowSizeMsg{Width: 310, Height: 87})
	upd, _ := m.Update(runeKey('d'))
	m = upd.(Model)
	for _, h := range m.snap.Hosts {
		m = benchUpdate(m, dockReadMsg{host: h.Name, inv: backend.Inventories[h.Name]})
	}
	m.dockSetCursor(1000)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = m.View()
	}
}

// TestDockFilterAndSearch: f hides what seagull manages, / finds names, owners and
// images over all kinds, the tabs count what is left, and esc ends the search, then the
// filter, then does nothing.
func TestDockFilterAndSearch(t *testing.T) {
	for _, size := range dockSizes {
		m := dockModel(t, size[0], size[1])
		tabs := func() string { return fmt.Sprint(m.dockLists().counts) }
		m = pressKeys(t, m, "f")
		wantLines(t, fmt.Sprint(size, " containers but seagull's"), dockNames(m, dkContainer),
			[]string{"cache-tmp", "ops-agent-1", "*<untagged> 7e2f0a9c1b3d", "*old-cache", "*old_net"})
		wantLines(t, "images but seagull's", dockNames(m, dkImage), []string{"<untagged> 7e2f0a9c1b3d", "redis:7"})
		wantLines(t, "volumes but seagull's", dockNames(m, dkVolume), []string{"old-cache"})
		wantLines(t, "networks but seagull's", dockNames(m, dkNetwork), []string{"bridge", "old_net"})
		if tabs() != "[2 2 1 2]" || !strings.Contains(frameText(m), "2 hosts · without seagull's") {
			t.Errorf("%v: filtered: %s", size, tabs())
		}
		m = pressKeys(t, m, "f")
		for _, c := range []struct{ query, counts string }{
			{"SHOP", "[1 0 1 1]"},       // a name, an owner, a project
			{"compose op", "[1 0 0 0]"}, // an owner as the table says it
			{"redis", "[2 1 0 0]"},      // the image of a container
			{"zzz", "[0 0 0 0]"},
		} {
			m = pressKeys(t, m, "esc", "/", c.query)
			if !m.typingSearch() || tabs() != c.counts {
				t.Errorf("%v: %q typed: %v, counts %s, want %s", size, c.query, m.typingSearch(), tabs(), c.counts)
			}
		}
		if got := dockText(m); got[0] != "no containers match the search" {
			t.Errorf("%v: nothing found: %q", size, got)
		}
		// The prompt takes every key; enter keeps the search.
		m = pressKeys(t, m, "/", "dfgjL", "esc")
		if !m.docker || m.dock.query != "" || m.dock.typing || m.dock.hide || tabs() != "[8 5 3 3]" {
			t.Errorf("%v: esc in the prompt: %+v", size, m.dock.query)
		}
		m = pressKeys(t, m, "f", "/", "redis", "enter")
		if m.typingSearch() || tabs() != "[2 1 0 0]" || !strings.Contains(frameText(m), "/redis 3 matches") {
			t.Errorf("%v: kept: %s\n%s", size, tabs(), frameText(m))
		}
		for _, want := range []string{"clear search", "clear filter", ""} {
			if got := m.escDoes(); got != want {
				t.Errorf("%v: esc does %q, want %q", size, got, want)
			}
			m = pressKeys(t, m, "esc")
		}
		if !m.docker || tabs() != "[8 5 3 3]" {
			t.Errorf("%v: after esc: docker %v, %s", size, m.docker, tabs())
		}
	}
}

// TestDockSearchEnds: the prompt takes the keys only while the view is on show.
func TestDockSearchEnds(t *testing.T) {
	for name, leave := range map[string]func(Model) Model{
		"apps":   func(m Model) Model { return mustClickHit(t, m, "view:apps") },
		"events": func(m Model) Model { return mustClickHit(t, m, eventHitID(m.events[len(m.events)-1])) },
	} {
		m := leave(pressKeys(t, dockModel(t, 120, 32), "/", "re"))
		if m.typingSearch() || m.dock.typing {
			t.Errorf("%s: still typing", name)
		}
		if m = pressKeys(t, m, "k"); m.dock.query != "re" {
			t.Errorf("%s: a key went to the prompt: %q", name, m.dock.query)
		}
	}
	// A prompt of APPS left open does not take the view's keys.
	m := pressKeys(t, goldenModel(t, 120, 32), "/", "b")
	if m = pressKeys(t, mustClickHit(t, m, "view:docker"), "j"); m.query() != "b" || m.dockCursor() != 1 {
		t.Errorf("the filter took j: %q, row %d", m.query(), m.dockCursor())
	}
}

// TestDockManagedUnused: the unused volume of an app in the config is seagull's, a
// resource that another container uses too is not, nor a network of Docker itself.
func TestDockManagedUnused(t *testing.T) {
	m := goldenModel(t, 120, 32)
	inv := goldenInventories()["demo"]
	inv.Volumes = append(inv.Volumes, model.InvVolume{Name: "shop-old", Project: "shop"}, model.InvVolume{Name: "shared"})
	inv.Containers[0].Volumes = append(inv.Containers[0].Volumes, "shared")
	inv.Containers[5].Volumes = []string{"shared"}
	inv.Networks = append(inv.Networks, model.InvNetwork{Name: "host", Builtin: true})
	inv.Containers[0].Networks = append(inv.Containers[0].Networks, "host")
	inv.LinkUsage()
	testBackend(m).Inventories["demo"] = inv
	m = pressKeys(t, m, "d", "f")
	wantLines(t, "volumes", dockNames(m, dkVolume), []string{"old-cache", "shared"})
	wantLines(t, "networks", dockNames(m, dkNetwork), []string{"bridge", "host", "old_net"})
}

// TestDockEnter: on a row of NOT USED enter goes to the item on its kind's table; on what
// has no app it opens the detail where the panels are not on show, and nothing else.
func TestDockEnter(t *testing.T) {
	for _, size := range dockSizes {
		m := pressKeys(t, dockModel(t, size[0], size[1]), "G", "k")
		if dockAt(m) != "*old-cache" || m.dockEnterDoes() != "show in Volumes" {
			t.Fatalf("%v: on %q, enter does %q", size, dockAt(m), m.dockEnterDoes())
		}
		m = pressKeys(t, m, "enter")
		if m.dock.kind != dkVolume || dockAt(m) != "old-cache" || m.dock.detail {
			t.Errorf("%v: enter on NOT USED: kind %d on %q, detail %v", size, m.dock.kind, dockAt(m), m.dock.detail)
		}
		small := !m.onePage()
		for _, name := range []string{"old-cache", "redis:7", "bridge", "cache-tmp"} {
			m = dockGoto(t, m, name)
			if does := m.dockEnterDoes(); (does == "open") != small || !small && does != "" {
				t.Errorf("%v: enter on %q does %q", size, name, does)
			}
			before := m.View().Content
			m = pressKeys(t, m, "enter")
			if !m.docker || m.dockDetailed() != small || small == (m.View().Content == before) {
				t.Fatalf("%v: enter on %q: detail %v", size, name, m.dockDetailed())
			}
			if !small {
				continue
			}
			checkFrame(t, fmt.Sprint(size, name), m)
			text := frameText(m)
			if !strings.Contains(text, name+" · demo") || strings.Contains(text, "Docker · 2 hosts") {
				t.Errorf("%v: the detail of %q:\n%s", size, name, text)
			}
			// A terminal with room for the panels shows them instead, for good.
			big := mustUpdate(t, m, tea.WindowSizeMsg{Width: 310, Height: 87})
			if big.dockDetailed() || big.dock.detail {
				t.Errorf("%v: the detail stays on a big terminal", size)
			}
			m = pressKeys(t, mustUpdate(t, big, tea.WindowSizeMsg{Width: size[0], Height: size[1]}), "enter", "esc")
			if m.dockDetailed() || dockAt(m) != name || !strings.Contains(frameText(m), "Docker · 2 hosts") {
				t.Errorf("%v: esc from %q: detail %v, on %q", size, name, m.dockDetailed(), dockAt(m))
			}
		}
	}
	// The detail of an item that is gone closes: it does not turn into another's.
	m := pressKeys(t, dockGoto(t, dockModel(t, 80, 24), "cache-tmp"), "enter")
	inv := goldenInventories()["demo"]
	inv.Containers = slices.DeleteFunc(inv.Containers, func(c model.InvContainer) bool { return c.Name == "cache-tmp" })
	if m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv}); m.dockDetailed() {
		t.Errorf("the detail is of %q now", dockAt(m))
	}
	// Panels below that are hidden leave the detail to enter.
	m = pressKeys(t, dockGoto(t, dockModel(t, 154, 87), "cache-tmp"), "-", "-", "enter")
	if !m.dockDetailed() || !strings.Contains(frameText(m), "cache-tmp · demo") {
		t.Error("hidden panels: enter shows no detail")
	}
}

// TestDockActsOnNoApp: with a container of blog selected and shop in APPS, no key of an
// app does anything; enter opens blog, a click in APPS the app clicked.
func TestDockActsOnNoApp(t *testing.T) {
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		m.selectApp("shop")
		m = pressKeys(t, m, "d")
		if m.actionable() != "" {
			t.Errorf("%v: acts on %q", size, m.actionable())
		}
		n, before := len(m.ops), m.dockCursor()
		m = pressKeys(t, m, "s", "r", "P", "a", "i", "X", "o", "u", "1", "4", "0", "5", "D", "A", "E")
		if len(m.ops) != n || m.activeOverlay() != ovNone || !m.docker || m.dockCursor() != before || m.selectedApp() != "shop" {
			t.Errorf("%v: a key of an app ran: ops %v, overlay %v, docker %v", size, m.ops[n:], m.activeOverlay(), m.docker)
		}
		if m = pressKeys(t, m, "enter"); m.docker || m.selectedApp() != "blog" || !m.pageShown() || m.focus != focusMain {
			t.Errorf("%v: enter: docker %v, app %q, tab %v, focus %v", size, m.docker, m.selectedApp(), m.tab, m.focus)
		}
		if m.narrow() {
			continue
		}
		m = mustClickHit(t, pressKeys(t, m, "d"), "app:gitea")
		if m.docker || m.selectedApp() != "gitea" || !m.pageShown() {
			t.Errorf("%v: a click in APPS: docker %v, app %q", size, m.docker, m.selectedApp())
		}
		m = mustClickHit(t, pressKeys(t, m, "d"), "host:demo")
		if m.docker || !m.hostShown() || m.pageHost != "demo" {
			t.Errorf("%v: a click on a host: docker %v, host %q", size, m.docker, m.pageHost)
		}
		m = mustClickHit(t, pressKeys(t, m, "d"), "chip:overview")
		if m.docker || !m.dashboardShown() {
			t.Errorf("%v: a click on Overview: docker %v", size, m.docker)
		}
	}
}

// TestDockSameAppTwoHosts: two daemons have an app of the same name: enter opens the one
// of the row's host.
func TestDockSameAppTwoHosts(t *testing.T) {
	m := lakeModel(t, 154, 87)
	b := testBackend(m)
	b.Inventories = map[string]model.HostInventory{}
	want := map[string]string{} // by container
	for i, st := range b.Apps {
		_, name := client.Split(st.App)
		inv := b.Inventories[st.Host]
		id := fmt.Sprint("x", i)
		inv.Containers = append(inv.Containers, model.InvContainer{ID: id, Name: id, State: "running", Owner: model.OwnerApp, OwnerName: name})
		b.Inventories[st.Host] = inv
		want[id] = st.App
	}
	for id, app := range want {
		at := dockGoto(t, pressKeys(t, m, "d"), id)
		if at = pressKeys(t, at, "enter"); at.docker || at.selectedApp() != app {
			t.Errorf("enter on %s: docker %v, app %q, want %q", id, at.docker, at.selectedApp(), app)
		}
		m.dock.back = focusSidebar // the copies share the view's state
	}
	// An app of the config that is on another host is not the container's.
	g := goldenModel(t, 120, 32)
	testBackend(g).Inventories["seashore"] = model.HostInventory{Containers: []model.InvContainer{{ID: "z", Name: "stray", Owner: model.OwnerApp, OwnerName: "blog"}}}
	g = pressKeys(t, dockGoto(t, pressKeys(t, g, "d"), "stray"), "enter")
	if !g.docker || !strings.Contains(stripANSI(g.msg), "blog is not in the Apps list") {
		t.Errorf("docker %v, message %q", g.docker, g.msg)
	}
}

// TestDockFromHostPage: a DOCKER row of a host's page opens its kind on that host's first
// row, on the first unused image or volume, whatever was searched or filtered before.
func TestDockFromHostPage(t *testing.T) {
	for _, size := range dockSizes {
		for _, c := range []struct{ host, row, want string }{
			{"demo", "containers", "blog-db-1"}, {"demo", "images", "<untagged> 7e2f0a9c1b3d"}, {"demo", "volumes", "old-cache"},
			{"demo", "networks", "bridge"}, {"seashore", "containers", "gitea"}, {"seashore", "images", "gitea/gitea:1.22"},
		} {
			m := pressKeys(t, dockModel(t, size[0], size[1]), "f", "/", "zz", "enter", "d")
			m.openHostPage(c.host)
			m = mustUpdate(t, m, tickMsg(goldenNow))
			m.selectPageRow(hostDockerRow + c.row)
			m = pressKeys(t, m, "enter")
			row, _ := m.dockSelected()
			if !m.docker || strings.ToLower(dockKindNames[m.dock.kind]) != c.row || row.host != c.host || dockAt(m) != c.want {
				t.Errorf("%v: %s of %s: docker %v, on %q of %q", size, c.row, c.host, m.docker, dockAt(m), row.host)
			}
			if m = pressKeys(t, m, "d"); !m.hostShown() || m.pageHost != c.host || m.focus != focusMain {
				t.Errorf("%v: back: host %q, focus %v", size, m.pageHost, m.focus)
			}
		}
	}
}

// TestDockHostReadsShared: with the read of a host's page out, the view reads only the
// other host.
func TestDockHostReadsShared(t *testing.T) {
	m := goldenModel(t, 154, 87)
	spy := &invSpy{Backend: m.backend}
	m.backend = spy
	m.openHostPage("demo")
	upd, page := m.Update(tickMsg(goldenNow)) // its read is out
	upd, view := upd.(Model).Update(runeKey('d'))
	m = drainCmd(t, upd.(Model), view)
	if strings.Join(spy.hosts, ",") != "seashore" {
		t.Errorf("read %v with demo's read out", spy.hosts)
	}
	m = drainCmd(t, m, page)
	if strings.Join(spy.hosts, ",") != "seashore,demo" || m.dockLists().counts[dkContainer] != 8 {
		t.Errorf("read %v, containers %v", spy.hosts, m.dockLists().counts)
	}
}

// TestDockCreatedGoesFirst: where a table has no room for all its columns, created is the
// first to go.
func TestDockCreatedGoesFirst(t *testing.T) {
	for _, rights := range []int{2, 3} { // volumes, networks
		all, without := false, false
		for w := 160; w >= 60; w-- {
			m := pressKeys(t, goldenModel(t, w, 40), "d")
			for range rights {
				m = pressKeys(t, m, "right")
			}
			head := dockText(m)[0]
			rest := strings.Contains(head, "driver") && strings.Contains(head, "project") && strings.Contains(head, "used by")
			switch {
			case strings.Contains(head, "created"):
				all = true
				if !rest {
					t.Errorf("%d wide: created stays, others are gone: %q", w, head)
				}
			case rest:
				without = true
			}
		}
		if !all || !without {
			t.Errorf("table %d: with every column %v, without created only %v", rights, all, without)
		}
	}
}

// TestDockCreatedUnknown: a daemon that does not tell when volumes and networks were made
// leaves the column and the fact out; where one of them has no date it is a dash.
func TestDockCreatedUnknown(t *testing.T) {
	m := goldenModel(t, 310, 87)
	inv := goldenInventories()["demo"]
	for i := range inv.Volumes {
		inv.Volumes[i].Created = time.Time{}
	}
	for i := range inv.Networks {
		inv.Networks[i].Created = time.Time{}
	}
	testBackend(m).Inventories["demo"] = inv
	m = pressKeys(t, m, "d")
	if text := strings.Join(dockText(m), "\n"); !strings.Contains(text, "volume old-cache 4.0 KiB — —") || !strings.Contains(text, "network old_net — old —") {
		t.Errorf("not used:\n%s", text)
	}
	m = pressKeys(t, m, "right", "right")
	if got := dockText(m); got[0] != "host volume driver project size used by" || got[2] != "demo blog-pgdata local blog — blog-db-1" {
		t.Errorf("volumes: %q", got)
	}
	m = dockGoto(t, m, "old-cache")
	wantLines(t, "volume", dockFactsText(m), []string{"driver local", "project —", "size 4.0 KiB", "used by no container"})
	m = dockGoto(t, m, "bridge")
	if got := dockText(m); got[0] != "host network driver project used by" || got[2] != "demo bridge bridge — cache-tmp" {
		t.Errorf("networks: %q", got)
	}
	wantLines(t, "network", dockFactsText(m), []string{"driver bridge", "project —", "used by cache-tmp", "built in yes Docker keeps it"})

	some := goldenInventories()["demo"]
	some.Volumes[0].Created = time.Time{}
	m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: some})
	m = pressKeys(t, m, "left")
	if got := dockText(m); got[0] != "host volume driver project size used by created" || got[2] != "demo blog-pgdata local blog — blog-db-1 —" {
		t.Errorf("one volume with no date: %q", got)
	}
}

// TestDockFacts: each kind's facts.
func TestDockFacts(t *testing.T) {
	m := goldenModel(t, 310, 87)
	testBackend(m).HostStats["c1"] = ctrSample
	m = dockGoto(t, pressKeys(t, m, "d"), "shop-web-1")
	wantLines(t, "container", dockFactsText(m), []string{
		"owner seagull app shop enter opens it", "state running 3h", "health healthy", "image nginx:1.27-alpine 4f1c2a9e8b7d",
		"ports 127.0.0.1:8080->80/tcp, 9090/tcp", "volumes shop-cache, bind:/usr/share/nginx/html", "networks shop_default, ingress", "",
		"cpu 12.3%", "memory 64.0 MiB of 512.0 MiB, 12.5%", "pids 7", "net ↓ 1.2 MiB ↑ 340.0 KiB", "block r 10.0 MiB w 2.0 MiB",
	})
	m = dockGoto(t, m, "ops-agent-1")
	if got := dockFactsText(m); got[0] != "owner compose ops" || got[9] != "memory 7.0 MiB no limit" {
		t.Errorf("another project's container: %q", got)
	}
	m = dockGoto(t, m, "cache-tmp")
	wantLines(t, "stopped", dockFactsText(m), []string{"owner standalone", "state exited started 15:29:00, 3h ago", "health no healthcheck",
		"image redis:7 c3d2e1f0a9b8", "ports —", "volumes —", "networks bridge", "", "stats not running"})
	m = dockGoto(t, m, "old-cache")
	wantLines(t, "volume", dockFactsText(m), []string{"driver local", "project —", "size 4.0 KiB", "created 2026-11-17 31d ago", "used by no container"})
	m = dockGoto(t, m, "bridge")
	wantLines(t, "network", dockFactsText(m), []string{"driver bridge", "project —", "created 2026-09-19 90d ago", "used by cache-tmp", "built in yes Docker keeps it"})
	m = dockGoto(t, m, "redis:7")
	wantLines(t, "image", dockFactsText(m), []string{"tags redis:7", "id c3d2e1f0a9b8", "size 111.6 MiB", "created 2026-12-13 5d ago",
		"used by cache-tmp, ops-agent-1", "newer " + m.icons.ImageUpdate + " available"})
}

// TestDockLongFacts: facts that have no room scroll, by the focus and by the wheel, and
// start at the top on another item.
func TestDockLongFacts(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {154, 87}, {120, 32}, {60, 24}} {
		m := goldenModel(t, size[0], size[1])
		inv := goldenInventories()["demo"]
		inv.Volumes[1].UsedBy = nil
		for i := range 900 {
			inv.Volumes[1].UsedBy = append(inv.Volumes[1].UsedBy, fmt.Sprintf("user-%03d", i))
		}
		inv.Volumes[1].Unused = false
		testBackend(m).Inventories["demo"] = inv
		m = dockGoto(t, pressKeys(t, m, "d"), inv.Volumes[1].Name)
		if m.onePage() {
			if m = pressKeys(t, m, "tab"); m.focus != focusFacts {
				t.Fatalf("%v: tab does not reach the facts: %v", size, m.focus)
			}
		} else {
			m = pressKeys(t, m, "enter")
		}
		if !strings.Contains(frameText(m), "user-000") || m.dockMoveDoes() != "scroll" {
			t.Errorf("%v: j does %q:\n%s", size, m.dockMoveDoes(), frameText(m))
		}
		at := dockAt(m)
		if m = pressKeys(t, m, "G"); !strings.Contains(frameText(m), "user-899") || dockAt(m) != at {
			t.Errorf("%v: G shows not the end:\n%s", size, frameText(m))
		}
		off := m.dock.factsOff
		h := hitOf(t, m, "pane:container")
		m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: h.x + 5, Y: h.y + 3}))
		if m.dock.factsOff != off-3 || dockAt(m) != at {
			t.Errorf("%v: the wheel scrolls from %d to %d", size, off, m.dock.factsOff)
		}
		if m = pressKeys(t, m, "esc", "j"); m.dock.factsOff != 0 || dockAt(m) == at {
			t.Errorf("%v: on %q at line %d", size, dockAt(m), m.dock.factsOff)
		}
	}
}

// ---- the container's reads -----------------------------------------------

// dockStep runs a key without the commands it returns.
func dockStep(m Model, msg tea.Msg) (Model, tea.Cmd) {
	upd, cmd := m.Update(msg)
	return upd.(Model), cmd
}

// TestDockCtrRests: the reads wait until the cursor has rested on a container for a tick;
// the first one of the view does not wait, and what the cursor only passes is not read.
func TestDockCtrRests(t *testing.T) {
	m := dockModel(t, 310, 87)
	if calls := ctrCalls(m); calls != "logs:c2" { // a stopped container has no stats
		t.Errorf("opening the view read %q", calls)
	}
	m, passed := dockStep(m, runeKey('j'))
	m, landed := dockStep(m, runeKey('j'))
	if calls := ctrCalls(m); calls != "" || m.dock.ctr.started {
		t.Errorf("moving read %q", calls)
	}
	if m = drainCmd(t, m, passed); ctrCalls(m) != "" || m.dock.ctr.started {
		t.Error("the rest on a container that was only passed started the reads")
	}
	if m = drainCmd(t, m, landed); ctrCalls(m) != "stats:c3,logs:c3" {
		t.Errorf("after the rest on %q: %+v", dockAt(m), m.dock.ctr)
	}
	m = mustUpdate(t, m, dockTickMsg{gen: m.dock.gen})
	if calls := ctrCalls(m); calls != "stats:c3,logs:c3" {
		t.Errorf("a tick read %q", calls)
	}
}

// TestDockCtrReadsOnShow: nothing is read of a container that has no place on the screen,
// under a dialog, or off the containers; the detail reads at once.
func TestDockCtrReadsOnShow(t *testing.T) {
	tick := func(m Model) Model { return mustUpdate(t, m, dockTickMsg{gen: m.dock.gen}) }
	for _, size := range dockSizes {
		m := dockGoto(t, dockModel(t, size[0], size[1]), "ops-agent-1")
		m = tick(m)
		if calls := ctrCalls(m); (calls != "") != m.onePage() {
			t.Errorf("%v: beside the table: read %q", size, calls)
		}
		if !m.onePage() {
			var cmd tea.Cmd
			m, cmd = dockStep(m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if !m.dock.ctr.started {
				t.Errorf("%v: the detail waits", size)
			}
			if m = drainCmd(t, m, cmd); ctrCalls(m) != "stats:c6,logs:c6" {
				t.Errorf("%v: the detail did not read once", size)
			}
		}
		m = tick(pressKeys(t, m, "?"))
		if calls := ctrCalls(m); calls != "" {
			t.Errorf("%v: under a dialog: read %q", size, calls)
		}
		m = tick(pressKeys(t, m, "esc"))
		if calls := ctrCalls(m); calls != "stats:c6,logs:c6" {
			t.Errorf("%v: the dialog closed: read %q", size, calls)
		}
		m = tick(pressKeys(t, m, "right"))
		if calls := ctrCalls(m); calls != "" || m.dock.ctr.key != "" {
			t.Errorf("%v: on an image: read %q", size, calls)
		}
		m = pressKeys(t, m, "left")
		ctrCalls(m)
		if m = tick(pressKeys(t, m, "d")); ctrCalls(m) != "" || m.dock.ctr.key != "" {
			t.Errorf("%v: after leaving: %q", size, m.dock.ctr.key)
		}
	}
}

// TestDockCtrOneReadInFlight: one read of each kind is out at a time: a tick does not
// queue one, and a cursor that moved while a read ran reads the new container when it
// lands. A late reply for the container it left changes nothing.
func TestDockCtrOneReadInFlight(t *testing.T) {
	m := goldenModel(t, 310, 87)
	b := testBackend(m)
	b.HostStats["c3"] = model.ContainerStats{CPUPercent: 40}
	b.HostLogs["c3"] = []model.LogLine{{Time: goldenNow, Stream: "stdout", Text: "probe"}}
	m = dockGoto(t, pressKeys(t, m, "d"), "ops-agent-1")
	ctrCalls(m)
	old := m.dock.ctr.key

	m.dock.ctr.statsBusy, m.dock.ctr.logsBusy = true, true // both reads of ops-agent-1 are out
	m = mustUpdate(t, m, dockTickMsg{gen: m.dock.gen})
	m = dockGoto(t, m, "blog-web-1")
	if calls := ctrCalls(m); calls != "" {
		t.Errorf("with both reads out: read %q", calls)
	}
	m = mustUpdate(t, m, dockStatsMsg{key: old, stats: ctrSample})
	if calls := ctrCalls(m); calls != "stats:c3" {
		t.Errorf("the stats landing read %q", calls)
	}
	m = mustUpdate(t, m, dockLogsMsg{key: old, lines: ctrLogs()})
	if calls := ctrCalls(m); calls != "logs:c3" {
		t.Errorf("the log landing read %q", calls)
	}
	m = mustUpdate(t, m, dockStatsMsg{key: old, stats: ctrSample})
	m = mustUpdate(t, m, dockLogsMsg{key: old, lines: ctrLogs()})
	if got := dockFactsText(m); !hasLine(got, "cpu 40.0%") {
		t.Errorf("a late reply changed the stats: %q", got)
	}
	wantLines(t, "log", dockLogText(m), []string{"18:41:00   probe"})
}

// TestDockCtrStates: the stats and the log before their reads, failed, empty, and of a
// container that stopped.
func TestDockCtrStates(t *testing.T) {
	m := goldenModel(t, 310, 87)
	b := testBackend(m)
	b.HostContainerErr = errors.New("dial tcp: connection refused")
	m = dockGoto(t, pressKeys(t, m, "d"), "shop-web-1")
	if got := dockFactsText(m); !hasLine(got, "stats unavailable: dial tcp: connection refused") {
		t.Errorf("failed stats: %q", got)
	}
	wantLines(t, "failed log", dockLogText(m), []string{"logs unavailable: dial tcp: connection refused"})

	k := m.dock.ctr.key
	m = mustUpdate(t, m, dockLogsMsg{key: k, lines: ctrLogs()[:1], err: errors.New("read timed out")})
	wantLines(t, "a failed read keeps its lines", dockLogText(m), []string{"logs unavailable: read timed out", "18:40:20   booting"})
	m = mustUpdate(t, m, dockLogsMsg{key: k})
	wantLines(t, "an empty log", dockLogText(m), []string{"no log lines yet"})
	m = mustUpdate(t, m, dockStatsMsg{key: k, err: fmt.Errorf("%w: c1", model.ErrNotRunning)})
	if got := dockFactsText(m); !hasLine(got, "stats not running") {
		t.Errorf("stopped meanwhile: %q", got)
	}
	m.dock.ctr = dockCtr{key: k, follow: true}
	if got := dockFactsText(m); !hasLine(got, "stats reading…") {
		t.Errorf("before the first read: %q", got)
	}
	wantLines(t, "before the first read", dockLogText(m), []string{"loading logs…"})
}

// TestDockLogs: the log follows its newest line; scrolled by the focus or the wheel, or
// paused by L, it keeps its place and its lines, until L or G.
func TestDockLogs(t *testing.T) {
	lines := func(n int) []model.LogLine {
		var out []model.LogLine
		for i := range n {
			out = append(out, model.LogLine{Time: goldenNow, Stream: "stdout", Text: fmt.Sprintf("line-%03d", i)})
		}
		return out
	}
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		b := testBackend(m)
		b.HostLogs["c6"] = lines(150)
		m = dockGoto(t, pressKeys(t, m, "d"), "ops-agent-1")
		if m.onePage() {
			if m = pressKeys(t, m, "tab"); m.focus == focusFacts {
				m = pressKeys(t, m, "tab")
			}
			if m.focus != focusLogs {
				t.Fatalf("%v: tab does not reach LOGS: %v", size, m.focus)
			}
		} else {
			m = pressKeys(t, m, "enter")
		}
		tick := func() { t.Helper(); m = mustUpdate(t, m, dockTickMsg{gen: m.dock.gen}) }
		last := func() string { got := dockLogText(m); return got[len(got)-1][11:] }
		if last() != "line-149" || !strings.Contains(frameText(m), "following") {
			t.Fatalf("%v: not on the newest line: %q", size, last())
		}
		b.HostLogs["c6"] = lines(160)
		if tick(); last() != "line-159" {
			t.Errorf("%v: does not follow: %q", size, last())
		}
		m = pressKeys(t, m, "k", "k")
		b.HostLogs["c6"] = lines(170)
		ctrCalls(m)
		if tick(); last() != "line-157" || !strings.Contains(frameText(m), "paused") || ctrCalls(m) != "stats:c6" {
			t.Errorf("%v: scrolled: on %q", size, last())
		}
		if m = pressKeys(t, m, "L"); last() != "line-169" || !m.dock.ctr.follow {
			t.Errorf("%v: L follows: %q", size, last())
		}
		m = pressKeys(t, m, "L")
		b.HostLogs["c6"] = lines(180)
		if tick(); last() != "line-169" {
			t.Errorf("%v: L pauses: %q", size, last())
		}
		if m = pressKeys(t, m, "g"); dockLogText(m)[0][11:] != "line-000" {
			t.Errorf("%v: g: %q", size, dockLogText(m)[0])
		}
		if m = pressKeys(t, m, "G"); last() != "line-179" || !m.dock.ctr.follow {
			t.Errorf("%v: G: %q", size, last())
		}
		h := hitOf(t, m, "pane:logs")
		m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: h.x + 5, Y: h.y + h.h - 3}))
		if last() != "line-176" || dockAt(m) != "ops-agent-1" {
			t.Errorf("%v: the wheel: %q, on %q", size, last(), dockAt(m))
		}
		// Another container's log follows again.
		m = dockGoto(t, pressKeys(t, m, "esc"), "ledger-web-1")
		if !m.dock.ctr.follow {
			t.Errorf("%v: the next container's log is paused", size)
		}
	}
}

// TestDockUntrusted: what a host sends cannot style the screen or break its rows.
func TestDockUntrusted(t *testing.T) {
	bad := "\x1b[31mred\x1b[0m\nnext\a\u202e"
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		inv := model.HostInventory{
			Containers: []model.InvContainer{{ID: "c6", Name: bad, Image: bad, State: bad, Health: bad, Owner: model.OwnerCompose, OwnerName: bad,
				Networks: []string{bad}, Volumes: []string{bad}, Ports: []model.Port{{Host: 1, HostIP: bad, Proto: bad}}}},
			Images:   []model.InvImage{{ID: bad, Tags: []string{bad}, Unused: true}},
			Volumes:  []model.InvVolume{{Name: bad, Driver: bad, Project: bad, UsedBy: []string{bad}}},
			Networks: []model.InvNetwork{{Name: bad, Driver: bad, Project: bad, UsedBy: []string{bad}}},
		}
		testBackend(m).Inventories = map[string]model.HostInventory{"demo": inv}
		testBackend(m).HostLogs["c6"] = []model.LogLine{{Text: bad}}
		m = pressKeys(t, m, "d")
		for range dockKinds {
			for _, at := range []Model{m, pressKeys(t, m, "enter")} {
				raw := at.View().Content
				if strings.Contains(raw, "\x1b[31m") || strings.ContainsAny(raw, "\a\u202e") {
					t.Errorf("%v, kind %d: a sequence of the host is on the screen", size, m.dock.kind)
				}
				checkFrame(t, fmt.Sprint(size, m.dock.kind), at)
			}
			m = pressKeys(t, m, "esc", "right")
		}
		m = mustUpdate(t, m, dockReadMsg{host: "demo", err: errors.New(bad)})
		checkFrame(t, fmt.Sprint(size, " error"), m)
	}
}

// TestDockClicks: a click selects a row, one on the selected row opens it, from LOGS a
// click only comes back to the table.
func TestDockClicks(t *testing.T) {
	m := dockModel(t, 310, 87)
	hit := func(name string) string { return "dock:" + dockFind(t, m, name).id }
	if m = mustClickHit(t, m, hit("ledger-web-1")); dockAt(m) != "ledger-web-1" || !m.docker {
		t.Fatalf("a click: on %q, docker %v", dockAt(m), m.docker)
	}
	m.focus = focusLogs
	if m = mustClickHit(t, m, hit("ledger-web-1")); !m.docker || m.focus != focusMain {
		t.Errorf("a click from LOGS: docker %v, focus %v", m.docker, m.focus)
	}
	m = mustClickHit(t, m, hit("shop-web-1"))
	if m = mustClickHit(t, m, hit("shop-web-1")); m.docker || m.selectedApp() != "shop" {
		t.Errorf("a click on the selected row: docker %v, app %q", m.docker, m.selectedApp())
	}
}

// dockWheel turns the wheel over the hit id, three rows a step.
func dockWheel(t *testing.T, m Model, id string, b tea.MouseButton) Model {
	t.Helper()
	h := hitOf(t, m, id)
	return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: h.x + h.w/2, Y: h.y + h.h/2}))
}

// TestDockSlowHost: rows that arrive above the cursor do not move it, whether a key was
// pressed or not, nor close the detail or turn the log on show into another one's.
func TestDockSlowHost(t *testing.T) {
	agent := model.HostInventory{Containers: []model.InvContainer{{ID: "s1", Name: "lone-1", State: "running", Owner: model.OwnerStandalone}}}
	for _, size := range dockSizes {
		open := func() Model { // seashore has answered, demo has not
			m := goldenModel(t, size[0], size[1])
			testBackend(m).HostLogs["s1"] = ctrLogs()
			upd, _ := m.Update(runeKey('d'))
			return mustUpdate(t, upd.(Model), dockReadMsg{host: "seashore", inv: agent})
		}
		lands := func(m Model) Model {
			return mustUpdate(t, m, dockReadMsg{host: "demo", inv: goldenInventories()["demo"]})
		}
		// With no key pressed the cursor waits on demo, then has its first item, and keeps it.
		m := open()
		if row, _ := m.dockCursorRow(); row.host != "demo" {
			t.Errorf("%v: demo is not read, the cursor is on %+v", size, row)
		}
		if m = lands(m); dockAt(m) != "blog-db-1" {
			t.Errorf("%v: demo answered, the cursor is on %q", size, dockAt(m))
		}
		inv := goldenInventories()["demo"]
		inv.Containers = slices.Insert(inv.Containers, 0, model.InvContainer{ID: "n1", Name: "aaa-1", State: "running"})
		if m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv}); dockAt(m) != "blog-db-1" || m.dockCursor() != 1 {
			t.Errorf("%v: a row above moved the cursor to %q", size, dockAt(m))
		}

		m = pressKeys(t, open(), "j")
		if m.onePage() {
			m = pressKeys(t, m, "tab", "L")
		} else {
			m = pressKeys(t, m, "enter", "L")
		}
		m = lands(m)
		if dockAt(m) != "lone-1" || m.dockPart() != dockInLogs || m.dock.ctr.follow || m.dockDetailed() == m.onePage() || len(m.dock.ctr.logs) != 3 {
			t.Errorf("%v: demo landed: on %q, part %v, detail %v, log %+v", size, dockAt(m), m.dockPart(), m.dockDetailed(), m.dock.ctr)
		}
	}
}

// TestDockFailedRead: a host whose read fails keeps its last list, marked as old, and
// the cursor, the detail and the log stay with their item. An item that is gone from a
// good list gives its place to the next one of its host, and what was open of it closes.
func TestDockFailedRead(t *testing.T) {
	without := func(names ...string) model.HostInventory {
		inv := goldenInventories()["demo"]
		inv.Containers = slices.DeleteFunc(inv.Containers, func(c model.InvContainer) bool { return slices.Contains(names, c.Name) })
		return inv
	}
	const old = "as of 18:41 · could not be read: no route"
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		testBackend(m).HostLogs["c6"] = ctrLogs()
		m = dockGoto(t, pressKeys(t, m, "d"), "ops-agent-1")
		if m.onePage() {
			m = pressKeys(t, m, "tab", "L")
		} else {
			m = pressKeys(t, m, "enter", "L")
		}
		same := func(what string) {
			t.Helper()
			if dockAt(m) != "ops-agent-1" || m.dockPart() != dockInLogs || m.dock.ctr.follow || len(m.dock.ctr.logs) != 3 || m.dockDetailed() == m.onePage() {
				t.Errorf("%v, %s: on %q, part %v, detail %v, log %+v", size, what, dockAt(m), m.dockPart(), m.dockDetailed(), m.dock.ctr)
			}
		}
		same("open")
		m = mustUpdate(t, m, dockReadMsg{host: "demo", err: errors.New("no route")})
		same("failed")
		if got := dockFactsText(m)[0]; got != "host "+old {
			t.Errorf("%v: the facts do not say that they are old: %q", size, got)
		}
		names := dockNames(m, dkContainer)
		if names[0] != "demo: "+old || names[1] != "blog-db-1" || len(names) != 12 {
			t.Errorf("%v: the rows of a failed host: %q", size, names)
		}
		if m.dock.host("demo").busy {
			t.Errorf("%v: a failed read is still out", size)
		}
		m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: goldenInventories()["demo"]})
		same("good again")
		m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: without("ops-agent-1")})
		if dockAt(m) != "shop-web-1" || m.dockDetailed() || m.dockPart() != dockInTable {
			t.Errorf("%v: gone: on %q, part %v, detail %v", size, dockAt(m), m.dockPart(), m.dockDetailed())
		}
		// The last one of demo: the place goes to demo's, not to seashore's after it.
		m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: without("ops-agent-1", "shop-web-1")})
		if dockAt(m) != "ledger-web-1" {
			t.Errorf("%v: the last of its host gone: on %q", size, dockAt(m))
		}
	}
}

// TestDockCursorOffShow: a kind that is not on show keeps the place of its cursor while
// the rows change.
func TestDockCursorOffShow(t *testing.T) {
	m := pressKeys(t, dockGoto(t, dockModel(t, 120, 32), "redis:7"), "left")
	inv := goldenInventories()["demo"]
	for i := range 3 {
		inv.Images = slices.Insert(inv.Images, 0, model.InvImage{ID: fmt.Sprint("n", i), Tags: []string{fmt.Sprint("a:", i)}})
	}
	m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv})
	gone := inv.Clone()
	gone.Images = slices.DeleteFunc(gone.Images, func(i model.InvImage) bool { return slices.Contains(i.Tags, "redis:7") })
	m = pressKeys(t, mustUpdate(t, m, dockReadMsg{host: "demo", inv: gone}), "right")
	if dockAt(m) != "postgres:16" {
		t.Errorf("on %q, want the last of demo's", dockAt(m))
	}
}

// TestDockWheel: the wheel scrolls the panel under the pointer; over anything else it
// does nothing, with the table on show or the detail in its place.
func TestDockWheel(t *testing.T) {
	for _, size := range dockSizes {
		m := dockModel(t, size[0], size[1])
		if got := dockWheel(t, m, "pane:docker", tea.MouseWheelDown); got.dockCursor() != 3 {
			t.Errorf("%v: over the table: row %d", size, got.dockCursor())
		}
		m = dockModel(t, size[0], size[1]) // the copies share the view's state
		h := hitOf(t, m, "dock:"+dockFind(t, m, "blog-web-1").id)
		if m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: h.x, Y: h.y})); m.dockCursor() != 3 {
			t.Errorf("%v: over a row: row %d", size, m.dockCursor())
		}
		m = pressKeys(t, dockGoto(t, m, "ops-agent-1"), "enter")
		detail, app := m.dockDetailed(), m.selectedApp()
		if detail == m.onePage() {
			t.Fatalf("%v: detail %v", size, detail)
		}
		spots := map[string][2]int{"top bar": {1, 0}, "key bar": {1, size[1] - 1}}
		if !m.narrow() {
			spots["APPS"] = [2]int{4, 5}
		}
		for what, at := range spots {
			m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: at[0], Y: at[1]}))
			if dockAt(m) != "ops-agent-1" || m.dockDetailed() != detail || m.selectedApp() != app {
				t.Errorf("%v: over the %s: on %q, detail %v, app %q", size, what, dockAt(m), m.dockDetailed(), m.selectedApp())
			}
		}
	}
}

// TestDockNotesReached: the note of every host can be brought on the screen, below the
// last item and with more of them than rows.
func TestDockNotesReached(t *testing.T) {
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		inv := model.HostInventory{}
		for i := range 90 {
			inv.Images = append(inv.Images, model.InvImage{ID: fmt.Sprint("i", i), Tags: []string{fmt.Sprintf("web:%02d", i)}})
		}
		testBackend(m).Inventories = map[string]model.HostInventory{"demo": inv} // seashore's read fails
		m = pressKeys(t, m, "d", "right")
		if !strings.Contains(frameText(m), "2 hosts · 1 failed") {
			t.Errorf("%v: the title does not say that a host failed", size)
		}
		m = pressKeys(t, m, "G")
		if got := dockText(m); !strings.HasPrefix(got[len(got)-1], "seashore could not be read: ") {
			t.Errorf("%v: G does not show the note of seashore: %q", size, got[len(got)-1])
		}
		checkFrame(t, fmt.Sprint(size), m)

		b := testBackend(goldenModel(t, size[0], size[1]))
		b.Hosts, b.Apps, b.Inventories = nil, nil, nil
		for i := range 100 {
			b.Hosts = append(b.Hosts, model.HostPill{Name: fmt.Sprintf("host%02d", i)})
		}
		m = pressKeys(t, overviewModel(t, size[0], size[1], b), "d", "G")
		if got := dockText(m); !strings.HasPrefix(got[len(got)-1], "host99 could not be read: ") {
			t.Errorf("%v: notes alone, G ends on %q", size, got[len(got)-1])
		}
		if m = pressKeys(t, m, "g", "j"); m.dockCursor() != 1 || m.dockMoveDoes() != "move" {
			t.Errorf("%v: notes alone, j is on %d and does %q", size, m.dockCursor(), m.dockMoveDoes())
		}
	}
}

// TestDockOpenZero: a DOCKER row that counts 0 opens nothing, by enter or a click, and
// the key bar does not offer it.
func TestDockOpenZero(t *testing.T) {
	for _, size := range dockSizes {
		m := goldenModel(t, size[0], size[1])
		m.openHostPage("seashore")
		m = mustUpdate(t, m, tickMsg(goldenNow))
		for _, c := range []struct {
			row  string
			does string
		}{{"images", "open Docker"}, {"volumes", ""}, {"networks", ""}} {
			m.selectPageRow(hostDockerRow + c.row)
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.pageRowShown() != hostDockerRow+c.row {
				t.Fatalf("%v: on %q", size, m.pageRowShown())
			}
			if got := m.enterDoes(); got != c.does {
				t.Errorf("%v, %s: enter does %q, want %q", size, c.row, got, c.does)
			}
			if c.does != "" {
				continue
			}
			for _, got := range []Model{pressKeys(t, m, "enter"), mustClickHit(t, m, "hp:"+hostDockerRow+c.row)} {
				if got.docker || !got.hostShown() || got.pageHost != "seashore" {
					t.Errorf("%v, %s: opened the Docker view on %q", size, c.row, dockAt(got))
				}
			}
		}
	}
}

// TestDockSameNameTwoHosts: every host has a network bridge: the cursor on the second
// one's stays there.
func TestDockSameNameTwoHosts(t *testing.T) {
	m := goldenModel(t, 120, 32)
	net := model.HostInventory{Networks: []model.InvNetwork{{Name: "bridge", Builtin: true}}}
	testBackend(m).Inventories = map[string]model.HostInventory{"demo": net, "seashore": net}
	m = mustUpdate(t, pressKeys(t, m, "d", "left", "j"), tickMsg(goldenNow))
	if row, _ := m.dockSelected(); row.host != "seashore" || m.dockCursor() != 1 {
		t.Errorf("on row %d of %q, want seashore's bridge", m.dockCursor(), row.host)
	}
}

// TestDockEnterOffTheTable: enter with LOGS or the facts in focus opens no app.
func TestDockEnterOffTheTable(t *testing.T) {
	for _, f := range []focus{focusLogs, focusFacts} {
		m := goldenModel(t, 310, 87)
		inv := goldenInventories()["demo"]
		for i := range 900 { // so that the facts scroll and can have the focus
			inv.Containers[0].Networks = append(inv.Containers[0].Networks, fmt.Sprintf("net-%03d", i))
		}
		testBackend(m).Inventories["demo"] = inv
		m = dockGoto(t, pressKeys(t, m, "d"), inv.Containers[0].Name)
		for range 3 {
			if m.focus != f {
				m = pressKeys(t, m, "tab")
			}
		}
		if m.focus != f || m.dockEnterDoes() != "" {
			t.Fatalf("focus %v, want %v; enter does %q", m.focus, f, m.dockEnterDoes())
		}
		if m = pressKeys(t, m, "enter"); !m.docker || m.focus != f {
			t.Errorf("focus %v: enter opened %q", f, m.selectedApp())
		}
	}
}

// TestDockClickLeavesOnHeader: a click on a daemon or DRAFTS in APPS leaves the view with
// that header selected.
func TestDockClickLeavesOnHeader(t *testing.T) {
	m := mustClickHit(t, pressKeys(t, lakeModel(t, 120, 32), "d"), "daemon:lakeside")
	if row := m.rowAt(m.cursor); m.docker || row == nil || row.daemon != "lakeside" || m.focus != focusSidebar {
		t.Errorf("a daemon: docker %v, on %+v, focus %v", m.docker, row, m.focus)
	}
	m = goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	m = mustClickHit(t, pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "d"), "drafts:demo")
	if row := m.rowAt(m.cursor); m.docker || row == nil || row.kind != rowDraftHead || m.focus != focusSidebar {
		t.Errorf("DRAFTS: docker %v, on %+v, focus %v", m.docker, row, m.focus)
	}
}

// TestDockFilterByHost: the project of an app is seagull's on that app's host only.
func TestDockFilterByHost(t *testing.T) {
	m := goldenModel(t, 120, 32)
	inv := goldenInventories()["seashore"]
	inv.Volumes = []model.InvVolume{{Name: "their-shop", Project: "shop", Unused: true}}
	testBackend(m).Inventories["seashore"] = inv
	wantLines(t, "volumes", dockNames(pressKeys(t, m, "d", "f"), dkVolume), []string{"old-cache", "their-shop"})
}

// TestDockPausedLogKept: a read that was out when the user paused does not replace the
// lines on show.
func TestDockPausedLogKept(t *testing.T) {
	m := goldenModel(t, 310, 87)
	testBackend(m).HostLogs["c6"] = ctrLogs()
	m = dockGoto(t, pressKeys(t, m, "d"), "ops-agent-1")
	m, _ = dockStep(m, dockTickMsg{gen: m.dock.gen})
	if !m.dock.ctr.logsBusy {
		t.Fatal("no read is out")
	}
	m = pressKeys(t, m, "L")
	m = mustUpdate(t, m, dockLogsMsg{key: m.dock.ctr.key, lines: []model.LogLine{{Text: "late"}}})
	if m.dock.ctr.follow || len(m.dock.ctr.logs) != 3 {
		t.Errorf("following %v, %d lines, want the 3 of before", m.dock.ctr.follow, len(m.dock.ctr.logs))
	}
}

// TestDockSearchUnderDialog: a dialog that opens over the prompt has the keys.
func TestDockSearchUnderDialog(t *testing.T) {
	m := pressKeys(t, dockModel(t, 120, 32), "/", "re")
	m.openEventAt(0)
	if m.activeOverlay() != ovEvent || m.typingSearch() {
		t.Errorf("overlay %v, typing %v", m.activeOverlay(), m.typingSearch())
	}
	if m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "z"); m.dock.query != "re" || m.dock.typing {
		t.Errorf("query %q, typing %v", m.dock.query, m.dock.typing)
	}
}

func hasLine(lines []string, s string) bool {
	return slices.Contains(lines, s)
}

// TestDockSearchPassesNotes: a search or f that hides the selected item, or that starts
// on a note, goes to what it finds and not to a failed host's note.
func TestDockSearchPassesNotes(t *testing.T) {
	for _, size := range dockSizes {
		for name, start := range map[string][]string{"on an item": nil, "on the note": {"k", "k", "k", "k", "k", "k", "k", "k", "k"}} {
			m := dockGoto(t, pressKeys(t, goldenModel(t, size[0], size[1]), "d"), "ops-agent-1")
			m = pressKeys(t, mustUpdate(t, m, dockReadMsg{host: "demo", err: errors.New("no route")}), start...)
			if row, _ := m.dockCursorRow(); (row.note != "") != (start != nil) {
				t.Fatalf("%v, %s: starts on %+v", size, name, row)
			}
			m = pressKeys(t, m, "/", "g", "i", "t", "e", "a", "enter")
			if dockAt(m) != "gitea" {
				t.Errorf("%v, %s: the search is on %q", size, name, dockAt(m))
			}
			if m = pressKeys(t, m, "esc"); dockAt(m) != "gitea" {
				t.Errorf("%v, %s: after esc on %q", size, name, dockAt(m))
			}
			m = pressKeys(t, pressKeys(t, m, start...), "f")
			if row, ok := m.dockCursorRow(); !ok || row.note != "" {
				t.Errorf("%v, %s: f is on %+v", size, name, row)
			}
		}
	}
}

// TestDockUnusedKeepsItsPlace: an item of NOT USED that is removed gives its place to the
// next one there, not to a container, where enter opens an app.
func TestDockUnusedKeepsItsPlace(t *testing.T) {
	for _, size := range dockSizes {
		m := pressKeys(t, goldenModel(t, size[0], size[1]), "d")
		for i := 0; dockAt(m) != "*old-cache"; i++ {
			if m = pressKeys(t, m, "j"); i > 20 {
				t.Fatalf("%v: j stays on %q", size, dockAt(m))
			}
		}
		for _, want := range []string{"*old_net", "*<untagged> 7e2f0a9c1b3d"} {
			inv := goldenInventories()["demo"]
			inv.Volumes = slices.DeleteFunc(inv.Volumes, func(v model.InvVolume) bool { return v.Name == "old-cache" })
			if want != "*old_net" {
				inv.Networks = slices.DeleteFunc(inv.Networks, func(n model.InvNetwork) bool { return n.Name == "old_net" })
			}
			if m = mustUpdate(t, m, dockReadMsg{host: "demo", inv: inv}); dockAt(m) != want {
				t.Errorf("%v: on %q, want %q", size, dockAt(m), want)
			}
		}
	}
}
