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
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// hostInvDefault is the interval as the package sets it, before the init below shrinks
// it for the tests' timer path.
var hostInvDefault = hostInvEvery

func init() { hostInvEvery = time.Nanosecond }

// hostSizes are the sizes a host's page is tested at: each layout.
var hostSizes = [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}}

// hostModel is demo's page after a scan, with main focused.
func hostModel(t *testing.T, w, h int) Model {
	t.Helper()
	return goldenCaseModel(t, "host-page", w, h)
}

// hostBody is the whole page as text, a line each.
func hostBody(m Model, w int) []string {
	return strings.Split(stripANSI(strings.Join(m.hostPage(m.pageHost, w).body.lines(), "\n")), "\n")
}

// words is a line with single spaces.
func words(s string) string { return strings.Join(strings.Fields(s), " ") }

// wantBody checks that the page has each line, whatever its spaces.
func wantBody(t *testing.T, what string, m Model, w int, want ...string) {
	t.Helper()
	var got []string
	for _, ln := range hostBody(m, w) {
		got = append(got, words(ln))
	}
	for _, ln := range want {
		if !slices.Contains(got, ln) {
			t.Errorf("%s: no line %q in\n%s", what, ln, strings.Join(got, "\n"))
		}
	}
}

func noBody(t *testing.T, what string, m Model, w int, not ...string) {
	t.Helper()
	text := strings.Join(hostBody(m, w), "\n")
	for _, s := range not {
		if strings.Contains(text, s) {
			t.Errorf("%s: %q in\n%s", what, s, text)
		}
	}
}

// checkFrame checks the drawn screen: its panels, or on a narrow one its rows alone.
func checkFrame(t *testing.T, name string, m Model) {
	t.Helper()
	if !m.narrow() {
		checkInvariants(t, name, m, cellGrid(m), "screen")
		return
	}
	lines := viewLines(m)
	if len(lines) != m.height {
		t.Errorf("%s: %d rows, want %d", name, len(lines), m.height)
	}
	for y, ln := range lines {
		if w := lipgloss.Width(ln); w != m.width {
			t.Errorf("%s: row %d is %d cells: %q", name, y, w, ln)
		}
	}
}

// TestHostPageLayouts: the page at every size, with ACTIVITY where an app's page has
// panels, EVENTS elsewhere, and none of the app's tabs in the key bar's way.
func TestHostPageLayouts(t *testing.T) {
	for _, size := range hostSizes {
		name := fmt.Sprint(size)
		m := hostModel(t, size[0], size[1])
		checkFrame(t, name, m)
		text := frameText(m)
		if !m.hostShown() || !strings.Contains(text, m.icons.Host+" demo ─") || !strings.Contains(text, "● connected") {
			t.Errorf("%s: not demo's page:\n%s", name, text)
		}
		if got := strings.Contains(text, "ACTIVITY · demo · 4"); got != m.onePage() {
			t.Errorf("%s: ACTIVITY %v, one page %v", name, got, m.onePage())
		}
		if m.pageRowID() != "app:blog" {
			t.Errorf("%s: starts on %q", name, m.pageRowID())
		}
	}
}

// TestHostPageFacts: the first line and the facts, with one daemon.
func TestHostPageFacts(t *testing.T) {
	m := hostModel(t, 154, 87)
	wantBody(t, "facts", m, 120, "● connected "+m.icons.Sync+" 1/2 in sync 1/1 running",
		"daemon seagull v1.4.0 git every 30m", "reached by mem notify ntfy, webhook", "last answer 18:41:00, 0s ago drafts 0 previews 0")
	wantBody(t, "one column", m, 60, "daemon seagull v1.4.0", "git every 30m")

	b := testBackend(m)
	b.Version, b.Notify, b.GitInterval = "", nil, ""
	b.Apps[0].Sync, b.Apps[0].Updates = model.SyncSynced, []model.ServiceUpdate{{Service: "a", Latest: "2"}, {Service: "b", Latest: "3"}}
	b.Drafts = []model.DraftInfo{{Name: "ledger", Host: "demo"}, {Name: "other", Host: "seashore"}}
	b.Previews = []model.PreviewInfo{{Name: "blog-x", Host: "demo", App: "blog"}}
	b.Apps = append(b.Apps, model.AppStatus{App: "ledger", Host: "demo"}, model.AppStatus{App: "blog-x", Host: "demo"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantBody(t, "older server", m, 60, "drafts 1 previews 1", "APPS 2")
	noBody(t, "older server", m, 60, "daemon", "git every  ", "notify")
	zero := 0
	b.ConfigApps = &zero
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantBody(t, "no channel", m, 60, "notify none")
	wantBody(t, "updates", m, 120, "● connected "+m.icons.Check+" 2/2 in sync 1/1 running "+m.icons.ImageUpdate+" 2 newer images")

	b.Apps[1].Live[0].State = "exited"
	b.Apps[0].Sync, b.Apps[0].LastSync = "", time.Time{}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantBody(t, "unknown", m, 120, "● connected "+m.icons.Sync+" 1/2 in sync 0/1 running · 1 app unknown "+m.icons.ImageUpdate+" 2 newer images")

	m.disconnected = true
	wantBody(t, "lost", m, 120, "○ daemon not answering "+m.icons.Sync+" 1/2 in sync containers 0/1 last known "+m.icons.ImageUpdate+" 2 newer images")
}

// TestHostPageDaemons: with several daemons each host has its own daemon's facts, and
// one that is down says so with its error and its warning.
func TestHostPageDaemons(t *testing.T) {
	m := daemonsModel(t)
	b := testBackend(m)
	b.Notify = []string{"ntfy"}
	b.Hosts[0].Transport = "socket"
	b.Daemons[0].Transport, b.Daemons[1].Transport = "ssh", "ssh"
	b.Daemons[1].Err, b.Daemons[1].Warning = "dial \x1b[31mtcp: refused", "speaks API 2"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	open := func(host string) Model {
		t.Helper()
		m := m
		m.openHostPage(host)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.selectedHost() != host || !m.hostShown() || m.focus != focusMain {
			t.Fatalf("on %q, page %v", m.selectedHost(), m.hostShown())
		}
		return m
	}
	wantBody(t, "one of two hosts", open("lakeside/demo"), 60, "daemon seagull v0.16.0", "git every 30m", "reached by socket",
		"last answer 18:41:00, 0s ago")
	noBody(t, "several daemons", open("lakeside/demo"), 60, "notify", "ERROR", "WARNINGS") // both are too old to say
	b.Daemons[0].Notify, b.Daemons[1].Notify = []string{"ntfy", "mail\x1b[31m"}, []string{}
	wantBody(t, "its daemon's channels", open("lakeside/demo"), 60, "notify ntfy, mail")
	wantBody(t, "its daemon has none", open("seashore/demo"), 60, "notify none")
	edge := open("lakeside/edge")
	wantBody(t, "host down", edge, 60, "○ unreachable no apps", "APPS 0", "none")
	noBody(t, "host down", edge, 60, "last answer")
	sole := open("seashore/demo")
	wantBody(t, "daemon down", sole, 90, "○ unreachable for 24h "+sole.icons.Check+" 1/1 in sync containers none", "daemon seagull v0.15.0",
		"reached by ssh", "last answer Dec 17 18:41, 24h ago", "git every 1h", "ERROR", "┃ dial tcp: refused", "WARNINGS 1", sole.icons.Warn+" speaks API 2")
	if row := rowWith(strings.Split(frameText(sole), "\n"), "● seagull"); row != "" {
		t.Errorf("connected: %q", row)
	}
	wantBody(t, "never answered", open("hill/demo"), 60, "○ reconnecting no apps")
}

// TestHostPageAppsColumns: which columns of APPS stay as the page narrows. git every is
// the app's own interval, else the daemon's.
func TestHostPageAppsColumns(t *testing.T) {
	m := hostModel(t, 310, 87)
	testBackend(m).Apps[1].Interval = "2m"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	for _, c := range []struct {
		w    int
		want string
	}{
		{180, "app sync health containers last sync auto-sync git every"},
		{66, "app sync health containers last sync auto-sync"},
		{52, "app sync health containers last sync"},
		{42, "app sync health containers"},
		{32, "app sync health"},
		{22, "app sync"},
	} {
		if !slices.Contains(wordLines(hostBody(m, c.w)), c.want) {
			t.Errorf("%d cells: no heads %q in\n%s", c.w, c.want, strings.Join(hostBody(m, c.w), "\n"))
		}
	}
	wantBody(t, "intervals", m, 180, "blog "+m.icons.Sync+" 2 to apply missing none — on 30m",
		"shop "+m.icons.Check+" synced healthy 1/1 running 18:41 on 2m")
}

func wordLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = words(ln)
	}
	return out
}

// TestDockerTotals: what is in use and what can be freed: a volume of unknown size is
// said, not counted as 0, and Docker's own networks are never unused.
func TestDockerTotals(t *testing.T) {
	inv := model.HostInventory{
		Containers: []model.InvContainer{{State: "running"}, {State: "paused"}, {State: "exited"}},
		Images:     []model.InvImage{{Size: 5}, {Size: 400 << 20, Unused: true}, {Size: 12 << 20, Unused: true}},
		Volumes:    []model.InvVolume{{Size: -1}, {Size: -1, Unused: true}, {Size: 412 << 20, Unused: true}},
		Networks:   []model.InvNetwork{{Builtin: true, Unused: true}, {Unused: true}, {}},
	}
	totals := dockerTotals(&inv)
	var got []string
	for _, x := range totals {
		got = append(got, fmt.Sprintf("%s %d %d %q", x.kind, x.total, x.unused, x.freedText()))
	}
	want := []string{`containers 3 2 ""`, `images 3 2 "412.0 MiB"`, `volumes 3 2 "412.0 MiB + 1 unknown"`, `networks 3 1 ""`}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if only := (dockerTotal{unknown: 2}).freedText(); only != "2 unknown" {
		t.Errorf("only unknown sizes: %q", only)
	}
	m := hostModel(t, 154, 87)
	wantBody(t, "table", m, 90, "containers 7 5 running 2", "images 4 3 1 8.6 MiB", "volumes 3 2 1 4.0 KiB", "networks 3 2 1")
	for w, heads := range map[int]string{60: "total in use unused can be freed", 45: "in use unused can be freed", 40: "in use can be freed", 30: "can be freed"} {
		if !slices.Contains(wordLines(hostBody(m, w)), heads) {
			t.Errorf("%d cells: no heads %q in\n%s", w, heads, strings.Join(hostBody(m, w), "\n"))
		}
	}
}

// TestHostPageDockerStates: no read yet, a runtime that has none, and a failed read: a
// line each, with no row to select where there was no good read, else over the last rows.
func TestHostPageDockerStates(t *testing.T) {
	docker := func(id string) bool { return strings.HasPrefix(id, hostDockerRow) }
	for _, c := range []struct {
		err  error
		want string
	}{
		{model.ErrInventoryUnsupported, "inventory not supported by this host's runtime"},
		{errors.New("boom \x1b[31mred\nagain"), "could not be read: boom red again"},
	} {
		m := hostModel(t, 154, 87)
		testBackend(m).InventoryErr = c.err
		got := mustUpdate(t, m, hostInvTickMsg{m.hostInvGen})
		wantBody(t, c.want, got, 120, "as of 18:41 · "+c.want, "containers 7 5 running 2")
		if n := countWhere(got.currentPage().ids(), docker); n != 4 {
			t.Errorf("%s: %d rows of the last good read, want 4", c.want, n)
		}
		delete(m.dock.hosts, "demo")
		wantBody(t, "no read", m, 120, "reading…")
		got = mustUpdate(t, m, hostInvTickMsg{m.hostInvGen})
		wantBody(t, c.want, got, 120, c.want)
		if slices.ContainsFunc(got.currentPage().ids(), docker) {
			t.Errorf("%s: rows of a host that was never read", c.want)
		}
	}
}

// TestClickOnAHeader: with an app's page in focus, a click on a host, a daemon or DRAFTS
// in APPS, or a wheel over them that ends on one, selects the header and nothing under it: APPS has
// the focus, what is folded stays so, and no key acts on an app.
func TestClickOnAHeader(t *testing.T) {
	check := func(what string, m Model, want sideRow) {
		t.Helper()
		if r := m.rowAt(m.cursor); r == nil || *r != want || m.focus != focusSidebar {
			t.Errorf("%s: on %+v, focus %v, want %+v in APPS", what, r, m.focus, want)
		}
		noAppKey(t, what, m)
	}
	demo := sideRow{kind: rowHost, host: "demo"}
	for _, size := range [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}} {
		page := func() Model {
			m := goldenModel(t, size[0], size[1])
			goldenDraftFixture(testBackend(m), false)
			m = mustUpdate(t, m, tickMsg(goldenNow))
			m.openApp("gitea", tabDetail)
			return mustUpdate(t, m, tickMsg(goldenNow))
		}
		check(fmt.Sprint(size, " host"), mustClickHit(t, page(), "host:demo"), demo)
		check(fmt.Sprint(size, " DRAFTS"), mustClickHit(t, page(), "drafts:demo"), sideRow{kind: rowDraftHead, host: "demo"})
		m := page()
		m.collapsed["demo"] = true
		m = mustClickHit(t, m, "host:demo")
		check(fmt.Sprint(size, " folded"), m, demo)
		if !m.collapsed["demo"] {
			t.Errorf("%v: the click unfolded the host", size)
		}
		m = page()
		m.focus = focusEvents
		m.coerceFocus()
		check(fmt.Sprint(size, " from another panel"), mustClickHit(t, m, "host:demo"), demo)
	}
	m := lakeModel(t, 120, 32)
	m.openApp("lakeside/blog", tabDetail)
	check("daemon", mustClickHit(t, mustUpdate(t, m, tickMsg(goldenNow)), "daemon:lakeside"), sideRow{kind: rowDaemon, daemon: "lakeside"})

	// The Diff tab does not scroll: the wheel over APPS moves its selection.
	m = goldenModel(t, 120, 32)
	m.openApp("blog", tabDiff)
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: 4, Y: 6}))
	check("wheel", m, demo)
}

// countInv counts the inventory reads of each host.
type countInv struct {
	*fake.Backend
	reads []string
}

func (b *countInv) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	b.reads = append(b.reads, host)
	return b.Backend.Inventory(ctx, host)
}

// TestHostPageReads: the inventory is read when the page comes on show and at each tick
// while it is, one read at a time, and never for a page that is not on show.
func TestHostPageReads(t *testing.T) {
	if hostInvDefault != 30*time.Second {
		t.Errorf("read every %v, want 30s", hostInvDefault)
	}
	start := func(w, h int) (Model, *countInv) {
		m := goldenModel(t, w, h)
		b := &countInv{Backend: testBackend(m)}
		m.backend = b
		return m, b
	}
	for _, size := range hostSizes {
		m, b := start(size[0], size[1])
		want := func(what string, hosts ...string) {
			t.Helper()
			if !slices.Equal(b.reads, hosts) {
				t.Errorf("%v: %s: read %v, want %v", size, what, b.reads, hosts)
			}
			b.reads = nil
		}
		m = pressKeys(t, m, "down", "enter")
		want("an app's page")
		m = pressKeys(t, m, "4")
		want("4", "demo")
		m = mustUpdate(t, mustUpdate(t, m, tickMsg(goldenNow)), tickMsg(goldenNow))
		want("snapshots")
		old := hostInvTickMsg{m.hostInvGen}
		m = mustUpdate(t, m, old)
		want("a tick", "demo")

		m = mustUpdate(t, pressKeys(t, m, "?"), old)
		want("under a dialog")
		m = pressKeys(t, m, "esc")
		want("the dialog closed", "demo")

		m = pressKeys(t, m, "d")
		b.reads = nil
		m = mustUpdate(t, m, old)
		want("under the Docker view, which polls")
		m = pressKeys(t, m, "d")
		want("back from it", "demo")

		m = pressKeys(t, m, "esc")
		m = mustUpdate(t, m, old)
		want("on the Overview")
		m.openHostPage("seashore")
		m = mustUpdate(t, m, old)
		want("another host, and a tick of the page before", "seashore")
	}

	// One read out at a time.
	m, b := start(154, 87)
	upd, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if !m.dock.host("demo").busy {
		t.Fatal("no read out")
	}
	m = mustUpdate(t, m, hostInvTickMsg{m.hostInvGen}) // runs a second read, were there one
	if len(b.reads) != 0 {
		t.Errorf("read %v while one was out", b.reads)
	}
	m = drainCmd(t, m, cmd)
	if len(b.reads) != 1 || m.hostInvDue {
		t.Errorf("read %v while one was out, due %v", b.reads, m.hostInvDue)
	}

	// On a narrow screen the page is not on show behind the sidebar.
	m, b = start(60, 24)
	m = pressKeys(t, m, "enter")
	b.reads = nil
	m = mustUpdate(t, onSidebar(m), hostInvTickMsg{m.hostInvGen})
	if len(b.reads) != 0 {
		t.Errorf("narrow: read %v behind APPS", b.reads)
	}
}

// TestHostPageOrphans: what ORPHANS says before a scan, during one and after it.
func TestHostPageOrphans(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 154, 87), "enter")
	wantBody(t, "no scan", m, 100, "ORPHANS left by removed apps · o scans", "not scanned yet")
	noBody(t, "no scan", m, 100, "Nothing left")

	upd, cmd := m.Update(runeKey('o'))
	busy := upd.(Model)
	wantBody(t, "first scan", busy, 100, "scanning hosts…")
	m = drainCmd(t, busy, cmd)
	if !m.hostShown() {
		t.Errorf("o left the page: tab %v", m.tab)
	}
	wantBody(t, "clean", m, 100, "ORPHANS 0 left by removed apps · o scans again", m.icons.Check+" Nothing left behind. Scanned at 18:41.")

	b := testBackend(m)
	b.OrphanItems = []model.Orphan{{Host: "seashore", Kind: "volume", Name: "elsewhere", Project: "old"}}
	m = pressKeys(t, m, "o")
	wantBody(t, "another host's", m, 100, m.icons.Check+" Nothing left behind. Scanned at 18:41.")
	b.OrphanItems = append(b.OrphanItems, model.Orphan{Host: "demo", Kind: "network", Name: "a\x1b[31mb\nc", Project: "old"},
		model.Orphan{Host: "demo", Kind: "checkout", Name: "x"}, model.Orphan{Host: "demo", Kind: "checkout", Name: "x"})
	m = pressKeys(t, m, "o")
	wantBody(t, "found", m, 100, "ORPHANS 3 left by removed apps · scanned at 18:41 · o scans again", "kind name project", "checkout x —")
	noBody(t, "found", m, 100, "elsewhere", "\x1b")
	if ids := m.currentPage().ids(); len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
		t.Errorf("two rows with one id: %q", ids)
	}
	upd, _ = m.Update(runeKey('o'))
	wantBody(t, "again", upd.(Model), 100, "ORPHANS 3 scanning hosts…", "checkout x —")

	b.OrphanItems, b.OrphansIncomplete, b.Unreconciled = nil, true, 2
	m = mustUpdate(t, pressKeys(t, m, "o"), tickMsg(goldenNow))
	wantBody(t, "unsure", m, 100, "2 app(s) not reconciled yet — report may be incomplete", "the last scan could not reach every host. Scanned at 18:41.")
	noBody(t, "unsure", m, 100, "Nothing left", "lower bound")
	b.OrphansIncomplete = false
	m = mustUpdate(t, pressKeys(t, m, "o"), tickMsg(goldenNow))
	wantBody(t, "not reconciled", m, 100, "2 app(s) not reconciled yet — report may be incomplete", "none found. Scanned at 18:41.")
	b.OrphansIncomplete, b.OrphanItems = true, []model.Orphan{{Host: "demo", Kind: "volume", Name: "old-cache"}}
	m = pressKeys(t, m, "o")
	wantBody(t, "some found", m, 100, "ORPHANS 1 left by removed apps · scanned at 18:41 · o scans again", "some hosts could not be scanned — report is a lower bound", "volume old-cache —")
}

// TestOrphansScanTime: the page and the report say when the last good scan landed, with
// the day once that is over; a failed one after it does not count.
func TestOrphansScanTime(t *testing.T) {
	clock := goldenNow
	m := pressKeys(t, goldenModel(t, 154, 87), "enter")
	m.now, m.orphansUp = func() time.Time { return clock }, m.hostsUp()
	if got := strings.Join(m.orphanLines(80), "\n"); strings.Contains(got, "scanned") {
		t.Errorf("no scan yet: %q", got)
	}
	m = mustUpdate(t, m, orphansMsg{})
	clock = clock.Add(5 * time.Minute)
	m = mustUpdate(t, m, orphansMsg{err: errors.New("no")})
	wantBody(t, "today", m, 100, m.icons.Check+" Nothing left behind. Scanned at 18:41.")
	wantBody(t, "narrow", m, 30, m.icons.Check+" Nothing left behind.", "Scanned at 18:41.")
	wantLines(t, "clean report", strings.Split(stripANSI(strings.Join(m.orphanLines(80), "\n")), "\n"), []string{"no orphaned resources", "scanned at 18:41"})

	clock = clock.Add(24 * time.Hour)
	wantBody(t, "yesterday", m, 100, m.icons.Check+" Nothing left behind. Scanned on Dec 18 at 18:41.")
	m = mustUpdate(t, m, orphansMsg{items: []model.Orphan{{Host: "demo", Kind: "volume", Name: "x"}}})
	wantBody(t, "found", m, 100, "ORPHANS 1 left by removed apps · scanned at 18:46 · o scans again")
	wantBody(t, "found, 48 wide", m, 48, "ORPHANS 1 scanned at 18:46 · o scans again")
	clock = clock.Add(48 * time.Hour)
	wantBody(t, "found days ago, 48 wide", m, 48, "ORPHANS 1 scanned on Dec 19 at 18:46")
	clock = clock.Add(-48 * time.Hour)
	if got := stripANSI(m.orphanLines(80)[0]); got != "scanned at 18:46" {
		t.Errorf("report starts with %q", got)
	}
}

// TestHostPageKeys: j and k go over apps, docker rows and orphans as one list, and the
// keys of an app act on the selected APP row, never on an app that is not selected.
func TestHostPageKeys(t *testing.T) {
	rows := []string{"app:blog", "app:shop", "docker:containers", "docker:images", "docker:volumes", "docker:networks",
		"orphan:network\x00old\x00old_net", "orphan:volume\x00old\x00old-cache"}
	for _, size := range hostSizes {
		m := hostModel(t, size[0], size[1])
		for i := 0; i < 80 && m.pageRowID() != rows[len(rows)-1]; i++ {
			was := m.pageRowID()
			if m = pressKeys(t, m, "j"); m.pageRowID() != was && slices.Index(rows, m.pageRowID()) != slices.Index(rows, was)+1 {
				t.Fatalf("%v: j from %q to %q", size, was, m.pageRowID())
			}
		}
		if m.pageRowShown() != rows[len(rows)-1] {
			t.Fatalf("%v: j ends on %q", size, m.pageRowShown())
		}
		for _, id := range rows {
			at := m
			at.selectPageRow(id)
			at = mustUpdate(t, at, tickMsg(goldenNow))
			app, isApp := strings.CutPrefix(id, hostAppRow)
			if !isApp {
				app = ""
			}
			if at.actionable() != app {
				t.Errorf("%v on %q: acts on %q", size, id, at.actionable())
			}
			for _, k := range []string{"s", "r", "P"} {
				n := len(at.ops)
				got := pressKeys(t, at, k)
				if ran := got.ops[n:]; len(ran) != len(app)/max(1, len(app)) || isApp && ran[0].app != app {
					t.Errorf("%v on %q: %s ran %+v", size, id, k, ran)
				}
				if isApp && k == "P" { // the copies share the backend
					testBackend(at).Paused[app] = false
				}
			}
			if got := pressKeys(t, at, "a"); got.actionsOpen != isApp || got.actionsFor != app {
				t.Errorf("%v on %q: a opened actions %v for %q", size, id, got.actionsOpen, got.actionsFor)
			}
			got := pressKeys(t, at, "enter")
			switch {
			case isApp:
				if !got.pageShown() || got.selectedApp() != app {
					t.Errorf("%v on %q: enter opened tab %v of %q", size, id, got.tab, got.selectedApp())
				}
			case strings.HasPrefix(id, hostDockerRow):
				if !got.docker {
					t.Errorf("%v on %q: enter did not open the Docker view", size, id)
				}
				at.leaveDocker() // its state is shared
			default:
				if got.docker || !got.hostShown() {
					t.Errorf("%v on %q: enter opened something", size, id)
				}
			}
		}
		if got := pressKeys(t, m, "esc"); !got.dashboardShown() || got.escDoes() == "overview" {
			t.Errorf("%v: esc: dash %v", size, got.dash)
		}
	}
}

// TestHostPageFocus: beside the page no key acts on an app, in the sidebar the keys act
// on its row, and a host's own row is no app's.
func TestHostPageFocus(t *testing.T) {
	m := hostModel(t, 310, 87)
	m.focus = focusActivity
	if got := m.actionable(); got != "" {
		t.Errorf("in ACTIVITY: acts on %q", got)
	}
	if back := pressKeys(t, m, "esc"); !back.hostShown() || back.focus != focusMain {
		t.Errorf("esc from ACTIVITY: page %v, focus %v", back.hostShown(), back.focus)
	}
	if got := onSidebar(m).actionable(); got != "" {
		t.Errorf("on the host's row: acts on %q", got)
	}
	m = pressKeys(t, goldenModel(t, 120, 32), "down", "down", "4")
	if m.selectedApp() != "shop" || m.pageRowID() != "app:shop" {
		t.Fatalf("4 from %q: on %q", m.selectedApp(), m.pageRowID())
	}
	if got := m.actionable(); m.focus != focusSidebar || got != "shop" {
		t.Errorf("focus %v on an app's row: acts on %q", m.focus, got)
	}
	// The page's cursor and the sidebar's may be on two apps: the focus decides.
	m = pressKeys(t, onMain(m), "k")
	if got := m.actionable(); got != "blog" {
		t.Errorf("main on blog: acts on %q", got)
	}
	for k, tab := range map[string]mainTab{"1": tabDetail, "2": tabActivity, "3": tabDiff, "5": tabLogs, "6": tabCompose} {
		if got := pressKeys(t, m, k); got.selectedApp() != "blog" || got.tab != tab {
			t.Errorf("%s: tab %v of %q, want blog's %v", k, got.tab, got.selectedApp(), tab)
		}
	}
	if got := pressKeys(t, m, "ctrl+p"); got.palette.app != "blog" {
		t.Errorf("the palette's commands are for %q", got.palette.app)
	}
}

// TestHostPageLostRow: an app that leaves the config leaves nothing selected, so that no
// key acts on the one at its place; j goes on from there.
func TestHostPageLostRow(t *testing.T) {
	m := hostModel(t, 154, 87)
	if m.actionable() != "blog" {
		t.Fatalf("on %q", m.actionable())
	}
	b := testBackend(m)
	b.Apps = b.Apps[1:]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m.pageRowID() != "" || m.actionable() != "" || m.moveDoes() != "move" {
		t.Errorf("row %q, acts on %q, j/k %q", m.pageRowID(), m.actionable(), m.moveDoes())
	}
	n := len(m.ops)
	if got := pressKeys(t, m, "s", "r", "P", "a", "enter"); len(got.ops) != n || got.actionsOpen || !got.hostShown() {
		t.Errorf("a key acted: %+v", got.ops[n:])
	}
	if m = pressKeys(t, m, "j"); m.pageRowID() != "app:shop" {
		t.Errorf("j: on %q, want shop", m.pageRowID())
	}
	b.Hosts = b.Hosts[1:]
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.hostShown() || m.actionable() != "" {
		t.Errorf("the host left: page %v, acts on %q", m.hostShown(), m.actionable())
	}
}

// TestHostPageMouse: a click selects a row, one on the selected row opens it, and the
// wheel scrolls the page over its rows.
func TestHostPageMouse(t *testing.T) {
	m := mustClickHit(t, hostModel(t, 154, 87), "hp:app:shop")
	if !m.hostShown() || m.pageRowID() != "app:shop" || m.actionable() != "shop" {
		t.Fatalf("a click: row %q", m.pageRowID())
	}
	if got := mustClickHit(t, m, "hp:app:shop"); !got.pageShown() || got.selectedApp() != "shop" {
		t.Errorf("a second click: tab %v of %q", got.tab, got.selectedApp())
	}
	if m = mustClickHit(t, m, "hp:docker:images"); m.docker || m.actionable() != "" {
		t.Errorf("a click on images: docker %v, acts on %q", m.docker, m.actionable())
	}
	if m = mustClickHit(t, m, "hp:docker:images"); !m.docker {
		t.Error("a second click on images did not open the Docker view")
	}
	m = hostOf200(t, 154, 87)
	for _, h := range m.draw().hits {
		if h.id == "hp:app:app005" {
			m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: h.x + 1, Y: h.y}))
		}
	}
	if _, off, _ := m.pageWindow(); off != 3 {
		t.Errorf("the wheel over a row: page at %d, want 3", off)
	}
}

// hostOf200 is demo's page with 200 apps.
func hostOf200(t *testing.T, w, h int) Model {
	t.Helper()
	apps := make([]model.AppStatus, 200)
	for i := range apps {
		apps[i] = model.AppStatus{App: fmt.Sprintf("app%03d", i), Host: "demo", Sync: model.SyncSynced, Live: live(1, 1)}
	}
	return pressKeys(t, overviewModel(t, w, h, fake.New([]model.HostPill{{Name: "demo"}}, apps)), "enter")
}

// onlyInView checks that the page draws the rows of a kind that are in the window, and no
// other: a row that is not drawn has no hit.
func onlyInView(t *testing.T, what string, m Model, kind string) {
	t.Helper()
	p, off, bodyH := m.pageWindow()
	var want, got []string
	for _, row := range p.rows {
		if strings.HasPrefix(row.id, kind) && row.line >= off && row.line < off+bodyH {
			want = append(want, "hp:"+row.id)
		}
	}
	for _, h := range p.body.draw(off, off+bodyH).hits {
		if strings.HasPrefix(h.id, "hp:"+kind) {
			got = append(got, h.id)
		}
	}
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("%s: %d rows drawn, %d in view", what, len(got), len(want))
	}
}

// TestHostPageManyApps: only the rows in view are drawn, in columns that a scroll does
// not move, and the cursor reaches the last one.
func TestHostPageManyApps(t *testing.T) {
	for _, size := range hostSizes {
		m := hostOf200(t, size[0], size[1])
		onlyInView(t, fmt.Sprint(size), m, hostAppRow)
		m.selectPageRow("app:app199")
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if got := frameText(m); !strings.Contains(got, "app199") || m.actionable() != "app199" {
			t.Errorf("%v: acts on %q\n%s", size, m.actionable(), got)
		}
		onlyInView(t, fmt.Sprint(size)+" at the end", m, hostAppRow)
		p := m.currentPage()
		if n := len(hostBody(m, m.bodyWidth())); n != p.body.len() {
			t.Errorf("%v: %d lines, body says %d", size, n, p.body.len())
		}
	}
}

// TestHostPageBare: a host without apps.
func TestHostPageBare(t *testing.T) {
	for _, size := range hostSizes {
		m := pressKeys(t, overviewModel(t, size[0], size[1], fake.New([]model.HostPill{{Name: "bare"}}, nil)), "enter")
		wantBody(t, fmt.Sprint(size), m, 60, "● connected no apps", "APPS 0", "none")
		if got := pressKeys(t, m, "s", "r", "a", "P", "enter", "1", "3"); len(got.ops) != 0 || got.actionsOpen || !got.hostShown() {
			t.Errorf("%v: a key acted: %+v", size, got.ops)
		}
		if m.onePage() && !strings.Contains(frameText(m), "nothing happened on bare yet") {
			t.Errorf("%v: ACTIVITY:\n%s", size, frameText(m))
		}
	}
}

// TestHostActivity: ACTIVITY of a host has the rows of all its apps, newest first, each
// app's operations paired with its own events.
func TestHostActivity(t *testing.T) {
	m := hostModel(t, 310, 87)
	ev := func(app, action string, ago time.Duration) model.Event {
		return model.Event{App: app, Time: goldenNow.Add(-ago), Action: action, Result: "Synced"}
	}
	op := func(id int, app string, ago time.Duration) opEntry {
		return opEntry{id: id, app: app, verb: "sync", start: goldenNow.Add(-ago), dur: time.Second, state: opOK}
	}
	m.events = []model.Event{ev("gitea", "sync", time.Second), ev("shop", "sync", 10*time.Second), ev("blog", "sync", 11*time.Second), ev("", "config", 20*time.Second)}
	m.ops = []opEntry{op(1, "blog", 12*time.Second), op(2, "shop", 11*time.Second), op(3, "blog", 5*time.Minute), op(4, "gitea", time.Second)}
	var got []string
	for _, a := range m.activityRows() {
		id := 0
		if a.op != nil {
			id = a.op.id
		}
		got = append(got, fmt.Sprintf("%s %v %d", a.app(), a.ev != nil, id))
	}
	if want := []string{"shop true 2", "blog true 1", "blog false 3"}; !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}

	heads := func(w int) string { return words(stripANSI(m.activityBlock(w, 10).lines[0])) }
	for w, want := range map[int]string{100: "time app action result took what", 52: "time app action result what", 42: "time action result what"} {
		if got := heads(w); got != want {
			t.Errorf("%d cells: heads %q, want %q", w, got, want)
		}
	}

	// The cursor stays on its row as another app's event comes, and enter opens it.
	m.focus = focusActivity
	m = pressKeys(t, m, "j")
	m.events = append([]model.Event{ev("shop", "check", 0)}, m.events...)
	m.settleActivity()
	rows := m.activityRows()
	if i := m.activityCursor(rows); i != 2 || rows[i].op.id != 1 {
		t.Errorf("cursor on row %d", i)
	}
	if open := pressKeys(t, m, "enter"); open.eventModal == nil {
		t.Error("enter opened nothing")
	}
	// An app's own ACTIVITY starts at its newest.
	m.openApp("shop", tabActivity)
	if i := m.activityCursor(m.activityRows()); i != 0 {
		t.Errorf("shop's ACTIVITY starts on row %d", i)
	}
}

// TestHostPageResize: the page stays, on its row, through every size; ACTIVITY's focus
// goes to main where there is none.
func TestHostPageResize(t *testing.T) {
	m := hostModel(t, 310, 87)
	m.selectPageRow("docker:volumes")
	m.focus = focusActivity
	for _, size := range hostSizes[1:] {
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		want := focusMain
		if m.onePage() {
			want = focusActivity
		}
		if !m.hostShown() || m.pageRowID() != "docker:volumes" || m.focus != want {
			t.Errorf("%v: page %v, row %q, focus %v", size, m.hostShown(), m.pageRowID(), m.focus)
		}
	}
}

// TestHostPageNames: names from outside draw as plain text on one line.
func TestHostPageNames(t *testing.T) {
	bad := "a\x1b[31mb\u202ec\nd"
	b := fake.New([]model.HostPill{{Name: bad, Transport: bad}}, []model.AppStatus{{App: bad, Host: bad, Interval: bad}})
	b.Notify, b.GitInterval, b.Version = []string{bad}, bad, bad
	b.OrphanItems = []model.Orphan{{Host: bad, Kind: bad, Name: bad, Project: bad}}
	b.AddEvent(model.Event{App: bad, Time: goldenNow, Action: bad, Result: bad, Summary: bad})
	for _, size := range hostSizes {
		m := pressKeys(t, overviewModel(t, size[0], size[1], b), "enter", "o", "x")
		if !m.hostShown() {
			t.Fatalf("%v: tab %v", size, m.tab)
		}
		checkFrame(t, fmt.Sprint(size), m)
		for _, ln := range append(hostBody(m, 120), viewLines(m)...) {
			if strings.ContainsAny(ln, "\x1b\u202e") {
				t.Errorf("%v: %q", size, ln)
			}
		}
	}
}

// lakeModel is two daemons: lakeside with the hosts demo (blog) and edge (shop, ledger),
// and seashore with demo (gitea, which has a change to apply).
func lakeModel(t *testing.T, w, h int) Model {
	t.Helper()
	b := fake.New([]model.HostPill{{Name: "lakeside/demo"}, {Name: "lakeside/edge"}, {Name: "seashore/demo"}}, []model.AppStatus{
		{App: "lakeside/blog", Host: "lakeside/demo", Sync: model.SyncSynced},
		{App: "lakeside/shop", Host: "lakeside/edge", Sync: model.SyncSynced, Live: live(1, 1)},
		{App: "lakeside/ledger", Host: "lakeside/edge", Sync: model.SyncSynced},
		{App: "seashore/gitea", Host: "seashore/demo", Sync: model.SyncOutOfSync, Diff: diffOf(1)}})
	b.Daemons = []client.DaemonStatus{{Name: "lakeside", State: client.DaemonConnected, Since: goldenNow},
		{Name: "seashore", State: client.DaemonConnected, Since: goldenNow}}
	return overviewModel(t, w, h, b)
}

// appKeys are the keys of one app, draft or preview.
var appKeys = []string{"s", "r", "a", "P", "X", "i", "A", "F", "W", "E", "e", "D", "S", "B", "R"}

// noAppKey checks that no key of an app does anything, each pressed alone.
func noAppKey(t *testing.T, what string, m Model) {
	t.Helper()
	for _, k := range appKeys {
		if got := pressKeys(t, m, k); len(got.ops) != len(m.ops) || got.draftUI != nil || got.actionsOpen || got.msg != m.msg {
			t.Errorf("%s: %s ran %+v, dialog %+v, actions %v, message %q", what, k, got.ops[len(m.ops):], got.draftUI, got.actionsOpen, got.msg)
		}
	}
}

// syncs checks that s syncs the app.
func syncs(t *testing.T, what string, m Model, app string) {
	t.Helper()
	if got := pressKeys(t, m, "s"); len(got.ops) != len(m.ops)+1 || got.ops[len(m.ops)].app != app {
		t.Errorf("%s: s ran %+v, want a sync of %s", what, got.ops[len(m.ops):], app)
	}
}

// onEdge checks that main shows lakeside/edge's page, with the row selected.
func onEdge(t *testing.T, what string, m Model, row string) {
	t.Helper()
	if !m.hostShown() || m.pageHost != "lakeside/edge" || m.pageRowID() != row {
		t.Fatalf("%s: page %v of %q, row %q", what, m.hostShown(), m.pageHost, m.pageRowID())
	}
	text := frameText(onMain(m))
	if !strings.Contains(text, m.icons.Host+" edge · lakeside") || m.onePage() && !strings.Contains(text, "ACTIVITY · edge") {
		t.Errorf("%s: not titled edge:\n%s", what, text)
	}
}

// TestHostPageKeepsItsHost: the page stays on its host when the sidebar's app leaves the
// snapshot on a screen that has no header row; nothing is selected in APPS until the app
// is back, and the keys of main act on the page's own row.
func TestHostPageKeepsItsHost(t *testing.T) {
	for _, size := range hostSizes {
		name := fmt.Sprint(size)
		m := lakeModel(t, size[0], size[1])
		m.setScreen("lakeside")
		m.selectApp("lakeside/shop")
		m = pressKeys(t, onMain(pressKeys(t, onSidebar(m), "4")), "j")
		onEdge(t, name, m, "app:lakeside/ledger")
		b := testBackend(m)
		all := slices.Clone(b.Apps)
		b.Apps = slices.Delete(slices.Clone(all), 1, 2)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		onEdge(t, name+" lost", m, "app:lakeside/ledger")
		if m.cursor != -1 || m.focus != focusMain {
			t.Errorf("%s: sidebar on row %d, focus %v", name, m.cursor, m.focus)
		}
		syncs(t, name, m, "lakeside/ledger")
		noAppKey(t, name+" in APPS", onSidebar(m))
		if ui := pressKeys(t, onSidebar(m), "I").draftUI; ui == nil || ui.host != "lakeside/edge" {
			t.Errorf("%s: I opened %+v, want edge's", name, ui)
		}
		b.Apps = all
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.rowApp() != "lakeside/shop" {
			t.Errorf("%s: back, the sidebar is on %q", name, m.rowApp())
		}
		onEdge(t, name+" back", m, "app:lakeside/ledger")

		// The only app of a host's screen.
		m = goldenModel(t, size[0], size[1])
		m.setScreen("seashore")
		m = onMain(pressKeys(t, onSidebar(m), "4"))
		b = testBackend(m)
		b.Apps = b.Apps[:2]
		if m = mustUpdate(t, m, tickMsg(goldenNow)); !m.hostShown() || m.pageHost != "seashore" {
			t.Errorf("%s: seashore's last app left: page %v of %q", name, m.hostShown(), m.pageHost)
		}
	}
}

// TestLostAppOnAScreen: an app that leaves while its own page or its container's is open,
// on a screen with no header row, leaves no row selected until it is back.
func TestLostAppOnAScreen(t *testing.T) {
	for _, size := range hostSizes {
		for what, keys := range map[string][]string{"page": {"enter"}, "container": {"enter", "enter"}} {
			m := goldenModel(t, size[0], size[1])
			m.setScreen("demo")
			m.selectApp("shop")
			m = pressKeys(t, onSidebar(m), keys...)
			if (what == "container") != inContainer(m) {
				t.Fatalf("%v %s: tab %v", size, what, m.tab)
			}
			b := testBackend(m)
			all := slices.Clone(b.Apps)
			b.Apps = slices.Delete(slices.Clone(all), 1, 2)
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.cursor != -1 || m.selectedApp() != "" || m.tab != tabDetail {
				t.Errorf("%v %s: row %d, app %q, tab %v", size, what, m.cursor, m.selectedApp(), m.tab)
			}
			noAppKey(t, fmt.Sprint(size, what), m)
			noAppKey(t, fmt.Sprint(size, what, " APPS"), onSidebar(m))
			b.Apps = all
			if m = mustUpdate(t, m, tickMsg(goldenNow)); m.rowApp() != "shop" {
				t.Errorf("%v %s: back, on %q", size, what, m.rowApp())
			}
		}
	}
}

// TestHostPageUnderAFilter: a filter that hides the page's host moves neither the page nor
// its row, and selects no other app.
func TestHostPageUnderAFilter(t *testing.T) {
	for _, size := range hostSizes {
		name := fmt.Sprint(size)
		m := lakeModel(t, size[0], size[1])
		m.openHostPage("lakeside/edge")
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "j")
		for i := range len(statusFilters) {
			m = pressKeys(t, m, "f")
			onEdge(t, fmt.Sprint(name, " f ", i), m, "app:lakeside/ledger")
			if m.rowApp() != "" || m.focus != focusMain {
				t.Errorf("%s: f %d selects %q, focus %v", name, i, m.rowApp(), m.focus)
			}
			syncs(t, name+" f", m, "lakeside/ledger")
		}
		if m.status != "" {
			t.Fatalf("%s: filter %q", name, m.status)
		}
		for _, q := range []string{"gitea", "zzz"} {
			got := pressKeys(t, typeText(t, pressKeys(t, m, "/"), q), "enter")
			if got.query() != q || got.focus != focusSidebar {
				t.Fatalf("%s: query %q, focus %v", name, got.query(), got.focus)
			}
			onEdge(t, name+" /"+q, got, "app:lakeside/ledger")
			noAppKey(t, name+" /"+q, got)
			got = pressKeys(t, onMain(got), "esc")
			onEdge(t, name+" esc", got, "app:lakeside/ledger")
		}
	}
}

// TestHostPageFoldedAway: a host that joins a folded daemon folds the row of the page's
// host away: the page stays.
func TestHostPageFoldedAway(t *testing.T) {
	for _, app := range []string{"", "seashore/gitea"} {
		m := lakeModel(t, 154, 87)
		m.openHostPage("seashore/demo")
		if app != "" {
			m.selectApp(app)
			m.showTab(tabHost)
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.collapsed["seashore"] = true
		b := testBackend(m)
		b.Hosts = append(b.Hosts, model.HostPill{Name: "seashore/attic"})
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if !m.hostShown() || m.pageHost != "seashore/demo" || m.rowApp() != "" {
			t.Errorf("on %q: page %v of %q, sidebar on %q", app, m.hostShown(), m.pageHost, m.rowApp())
		}
		noAppKey(t, "in APPS", onSidebar(m))
	}
	// An app's page: no other app gets the selection.
	m := mustUpdate(t, selectApp(t, lakeModel(t, 154, 87), "seashore/gitea"), tickMsg(goldenNow))
	m.collapsed["seashore"] = true
	b := testBackend(m)
	b.Hosts = append(b.Hosts, model.HostPill{Name: "seashore/attic"})
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.selectedApp() != "" {
		t.Errorf("folded away: %q is selected", m.selectedApp())
	}
}

// TestHostPageFollowsTheUser: another row, host or screen that the user picks changes the
// page; the header of a daemon with two hosts does not.
func TestHostPageFollowsTheUser(t *testing.T) {
	m := lakeModel(t, 120, 32)
	m.openHostPage("lakeside/edge")
	m = mustUpdate(t, m, tickMsg(goldenNow))
	host := func(what string, m Model, want string) {
		t.Helper()
		if !m.hostShown() || m.pageHost != want {
			t.Errorf("%s: page %v of %q, want %q", what, m.hostShown(), m.pageHost, want)
		}
	}
	host("k in APPS", pressKeys(t, onSidebar(m), "k"), "lakeside/demo")
	host("j to another host", pressKeys(t, onSidebar(m), "j", "j", "j"), "seashore/demo")
	host("a click on a host", mustClickHit(t, m, "host:seashore/demo"), "seashore/demo")
	host("a click on a daemon", mustClickHit(t, m, "daemon:lakeside"), "lakeside/edge")
	host("a click on a screen", mustClickHit(t, pressKeys(t, onSidebar(m), "right"), "chip:host:seashore"), "seashore/demo")
	host("→ keeps an app that the screen has", pressKeys(t, onSidebar(m), "right"), "lakeside/edge")
	host("→ →", pressKeys(t, onSidebar(m), "right", "right"), "seashore/demo")
	at := m
	at.selectApp("seashore/gitea")
	host("4", pressKeys(t, onSidebar(at), "4"), "seashore/demo")

	// → with nothing selected goes to the other host's page too.
	m = pressKeys(t, m, "f")
	m.status = ""
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.cursor != -1 {
		t.Fatalf("sidebar on row %d", m.cursor)
	}
	host("→ from no row", pressKeys(t, onSidebar(m), "right"), "lakeside/demo")
}

// TestHostPageHostLeaves: a host that leaves the config closes its page to the Overview,
// with nothing selected, on every screen and under the Docker view.
func TestHostPageHostLeaves(t *testing.T) {
	for _, size := range hostSizes {
		for _, how := range []string{"overview", "screen", "docker", "activity"} {
			name := fmt.Sprint(size, how)
			m := lakeModel(t, size[0], size[1])
			if how == "screen" {
				m.setScreen("lakeside")
				m.selectApp("lakeside/shop")
				m = onMain(pressKeys(t, onSidebar(m), "4"))
			} else {
				m.openHostPage("lakeside/edge")
			}
			m = mustUpdate(t, m, tickMsg(goldenNow))
			onEdge(t, name, m, "app:lakeside/shop")
			switch how {
			case "docker":
				m = pressKeys(t, m, "d")
			case "activity":
				m.focus = focusActivity
				m.coerceFocus()
			}
			b := testBackend(m)
			b.Hosts, b.Apps = slices.Delete(slices.Clone(b.Hosts), 1, 2), slices.Delete(slices.Clone(b.Apps), 1, 3)
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.docker {
				m = pressKeys(t, m, "d")
			}
			if !m.dashboardShown() || m.tab == tabHost || m.cursor != -1 || m.focus != focusSidebar {
				t.Errorf("%s: Overview %v, tab %v, row %d, focus %v", name, m.dashboardShown(), m.tab, m.cursor, m.focus)
			}
			noAppKey(t, name, m)
		}
	}
	// The host of its own screen.
	m := goldenModel(t, 120, 32)
	m.setScreen("seashore")
	m = onMain(pressKeys(t, onSidebar(m), "4"))
	b := testBackend(m)
	b.Hosts, b.Apps = b.Hosts[:1], b.Apps[:2]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if !m.dashboardShown() || m.tab == tabHost || m.cursor != -1 || m.focus != focusSidebar {
		t.Errorf("its screen: Overview %v, tab %v, row %d, focus %v", m.dashboardShown(), m.tab, m.cursor, m.focus)
	}
}

// TestHostPageOrphansNotCovered: a host that was down during the last scan, or came after
// it, is not said to be clean.
func TestHostPageOrphansNotCovered(t *testing.T) {
	missed := "the last scan could not reach every host. Scanned at 18:41."
	m := lakeModel(t, 154, 87)
	b := testBackend(m)
	b.Daemons[1].State = client.DaemonUnreachable
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openHostPage("seashore/demo")
	m = pressKeys(t, m, "o")
	want := func(what string, m Model, line string) {
		t.Helper()
		wantBody(t, what, m, 100, line)
		noBody(t, what, m, 100, "Nothing left")
	}
	want("down", m, missed)
	if ln := rowWith(m.hostPage(m.pageHost, 100).body.lines(), missed); ln != newOvStyles(r(m.opts.Theme)).dim.Render(missed) {
		t.Errorf("not dim: %q", ln)
	}
	b.Daemons[1].State = client.DaemonConnected
	m = mustUpdate(t, m, tickMsg(goldenNow))
	want("up again, not scanned since", m, missed)

	// It answers only once the scan runs: the scan may have missed it.
	b.Daemons[1].State = client.DaemonUnreachable
	m = mustUpdate(t, m, tickMsg(goldenNow))
	upd, scan := m.Update(runeKey('o'))
	b.Daemons[1].State = client.DaemonConnected
	m = drainCmd(t, mustUpdate(t, upd.(Model), tickMsg(goldenNow)), scan)
	want("up during the scan", m, missed)

	// The scan's own answer, before a snapshot says it.
	b.OrphansIncomplete = true
	m = pressKeys(t, m, "o")
	if m.snap.OrphansIncomplete {
		t.Fatal("the snapshot says it already")
	}
	want("incomplete", m, missed)

	b.OrphansIncomplete = false
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "o")
	wantBody(t, "all scanned", m, 100, "ORPHANS 0 left by removed apps · o scans again", m.icons.Check+" Nothing left behind. Scanned at 18:41.")
	b.Hosts = append(b.Hosts, model.HostPill{Name: "seashore/attic"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.openHostPage("seashore/attic")
	want("a new host", m, "not scanned yet")
	wantBody(t, "a new host", m, 100, "ORPHANS left by removed apps · o scans")
}

// TestLastAnswer: a read that brought nothing new is an answer too: the snapshot's own
// time stays then, the page's and the Overview's do not.
func TestLastAnswer(t *testing.T) {
	m := hostModel(t, 154, 87)
	now := goldenNow
	m.now = func() time.Time { return now }
	snap := m.snap
	snap.Tag, snap.At = "one", goldenNow
	m = mustUpdate(t, m, refreshMsg{snap: snap, events: m.evRaw})
	now = now.Add(time.Hour)
	m = mustUpdate(t, m, refreshMsg{snap: snap, events: m.evRaw})
	if !m.snap.At.Equal(goldenNow) {
		t.Fatalf("the snapshot was replaced: %v", m.snap.At)
	}
	wantBody(t, "unchanged", m, 60, "last answer 19:41:00, 0s ago")
	now = now.Add(5 * time.Minute)
	m = mustUpdate(t, m, readErrMsg{err: client.ErrUnreachable})
	wantBody(t, "silent", m, 120, "○ daemon not answering "+m.icons.Sync+" 1/2 in sync containers 1/1 last known", "last answer 19:41:00, 5m ago drafts 0 previews 0")
	if got := stripANSI(m.lastEventCell(newOvStyles(r(m.opts.Theme)), m.hostOf("demo"))); got != "last reached 19:41" {
		t.Errorf("the Overview says %q", got)
	}
}

// TestKeysOnAHeader: on the row of a host, a daemon or DRAFTS the keys of one app, draft
// or preview do nothing, whatever main shows, and the key bar does not list them.
func TestKeysOnAHeader(t *testing.T) {
	bar := []string{"sync", "refresh", "actions", "edit", "seal", "discard", "publish", "auto-sync", "expiry"}
	check := func(what string, m Model) {
		t.Helper()
		if r := m.rowAt(m.cursor); r == nil || r.app != "" {
			t.Fatalf("%s: on %+v, no header", what, r)
		}
		noAppKey(t, what, m)
		for _, h := range shownHints(m) {
			if slices.Contains(bar, h.label) {
				t.Errorf("%s: the key bar has %s %s", what, h.key, h.label)
			}
		}
		for _, it := range m.paletteItems() {
			if it.onApp || slices.Contains(appKeys, it.key) {
				t.Errorf("%s: the palette has %s", what, it.label)
			}
		}
	}
	for _, size := range [][2]int{{310, 87}, {120, 32}, {80, 24}} {
		m := goldenModel(t, size[0], size[1])
		goldenDraftFixture(testBackend(m), false)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		for _, row := range []sideRow{{kind: rowHost, host: "demo"}, {kind: rowDraftHead, host: "demo"}} {
			at := m
			at.cursor = slices.Index(at.sidebarRows(), row)
			at.anchorCursor()
			check(fmt.Sprint(size, row, " Overview"), at)
			check(fmt.Sprint(size, row, " 4"), pressKeys(t, at, "4"))
			// Its first app's page has that app selected, so its keys work there.
			opens := []string{"1", "2", "3"}
			if row.kind == rowDraftHead {
				opens = append(opens, "enter")
			} else {
				check(fmt.Sprint(size, row, " enter"), onSidebar(pressKeys(t, at, "enter")))
			}
			for _, k := range opens {
				if got := pressKeys(t, at, k); got.rowApp() == "" || got.rowApp() != at.selectedApp() || got.actionable() != got.rowApp() {
					t.Errorf("%v %v %s: on row %q, keys act on %q, want %q", size, row, k, got.rowApp(), got.actionable(), at.selectedApp())
				}
			}
			if got := strings.Contains(strings.Join(at.diffLines(&at.snap.Apps[0], 60), "\n"), "s to apply"); got {
				t.Errorf("%v %v: Diff says s applies", size, row)
			}
			if got := pressKeys(t, at, "n"); got.draftUI == nil || got.draftUI.kind != dkNew {
				t.Errorf("%v %v: n opened %+v", size, row, got.draftUI)
			}
		}
	}
	m := mustClickHit(t, lakeModel(t, 120, 32), "daemon:lakeside")
	check("a daemon", m)
	check("a daemon, 1", pressKeys(t, m, "1"))
}

// TestHostPageOtherRow: with the sidebar on the row of an app, a draft or a preview and the
// page's cursor on another app, the keys of the sidebar's row do nothing from the page.
func TestHostPageOtherRow(t *testing.T) {
	for _, size := range hostSizes {
		for _, app := range []string{"shop", "ledger", "blog-feature-x"} {
			m := goldenModel(t, size[0], size[1])
			goldenDraftFixture(testBackend(m), false)
			goldenPreviewFixture(testBackend(m))
			m = mustUpdate(t, m, tickMsg(goldenNow))
			m.selectApp(app)
			m = pressKeys(t, onSidebar(m), "4")
			m.focus = focusMain
			m.selectPageRow("app:blog")
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.rowApp() != app || m.actionable() != "blog" {
				t.Fatalf("%v: sidebar on %q, page on %q", size, m.rowApp(), m.actionable())
			}
			for _, k := range []string{"X", "i", "A", "F", "W", "E", "e", "D", "S", "B", "R"} {
				got := pressKeys(t, m, k)
				if got.draftUI != nil || len(got.ops) != len(m.ops) || got.msg != m.msg {
					t.Errorf("%v, sidebar on %s: %s opened %+v, ran %+v, says %q", size, app, k, got.draftUI, got.ops[len(m.ops):], got.msg)
				}
			}
		}
	}
}

// TestHostPageManyOrphans: only the orphans in view are drawn.
func TestHostPageManyOrphans(t *testing.T) {
	for _, size := range hostSizes {
		m := goldenModel(t, size[0], size[1])
		b := testBackend(m)
		for i := range 200 {
			b.OrphanItems = append(b.OrphanItems, model.Orphan{Host: "demo", Kind: "volume", Name: fmt.Sprintf("old%03d", i)})
		}
		m = pressKeys(t, m, "enter", "o", "x")
		m.selectPageRow("orphan:volume\x00\x00old100")
		m = mustUpdate(t, m, tickMsg(goldenNow))
		onlyInView(t, fmt.Sprint(size), m, hostOrphanRow)
		if !strings.Contains(frameText(m), "old100") {
			t.Errorf("%v: the selected orphan is not on show", size)
		}
	}
}

// TestOpenHostOrphans: the Overview's row of a host's orphans opens the page at ORPHANS, on
// its first row.
func TestOpenHostOrphans(t *testing.T) {
	m := hostModel(t, 80, 24)
	m.leaveHostPage()
	m.openHostOrphans("demo")
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if !m.hostShown() || m.pageHost != "demo" || m.pageRowShown() != "orphan:network\x00old\x00old_net" {
		t.Errorf("page %v of %q, on %q", m.hostShown(), m.pageHost, m.pageRowShown())
	}
	if !strings.Contains(frameText(m), "ORPHANS 2") {
		t.Errorf("ORPHANS is not on show:\n%s", frameText(m))
	}
}

// TestHostPageTabKeysOffAnApp: from a docker or an orphan row 1 to 6 open the tab of the app
// that the row of tabs is of; with no such row they do nothing, but for 5, which then
// lists every operation.
func TestHostPageTabKeysOffAnApp(t *testing.T) {
	tabs := map[string]mainTab{"1": tabDetail, "2": tabActivity, "3": tabDiff, "5": tabLogs, "6": tabCompose}
	for _, size := range hostSizes {
		m := goldenModel(t, size[0], size[1])
		goldenHostPage(testBackend(m))
		m = pressKeys(t, onMain(pressKeys(t, m, "down", "down", "4")), "o", "x")
		for _, id := range []string{"docker:images", "orphan:volume\x00old\x00old-cache"} {
			at := m
			at.selectPageRow(id)
			at = mustUpdate(t, at, tickMsg(goldenNow))
			if at.pageRowShown() != id {
				t.Fatalf("%v: on %q", size, at.pageRowShown())
			}
			for k, tab := range tabs {
				got := pressKeys(t, at, k)
				if at.tabsShown() && (got.tab != tab || got.selectedApp() != "shop") {
					t.Errorf("%v on %q: %s opened tab %v of %q, want shop's %v", size, id, k, got.tab, got.selectedApp(), tab)
				}
				if !at.tabsShown() && k == "5" {
					if got.tab != tabOps {
						t.Errorf("%v on %q: 5 opened tab %v", size, id, got.tab)
					}
				} else if !at.tabsShown() && (!got.hostShown() || got.pageRowID() != id || got.focus != focusMain) {
					t.Errorf("%v on %q: %s left the page: tab %v", size, id, k, got.tab)
				}
			}
		}
	}
}

// TestHostPageEvents: on a narrow screen esc in EVENTS goes back and the page stays; on the
// others it goes to the Overview.
func TestHostPageEvents(t *testing.T) {
	for _, size := range [][2]int{{60, 24}, {120, 32}} {
		m := hostModel(t, size[0], size[1])
		m.focus = focusEvents
		does := m.escDoes()
		m = pressKeys(t, m, "esc")
		if m.narrow() && (does != "back" || !m.hostShown()) || !m.narrow() && (does != "overview" || !m.dashboardShown()) {
			t.Errorf("%v: esc says %q, page %v, Overview %v", size, does, m.hostShown(), m.dashboardShown())
		}
	}
}

// TestHostPageBar: in APPS on the host's row the key bar has no app's keys, and j/k scroll
// a page with nothing to move to.
func TestHostPageBar(t *testing.T) {
	m := onSidebar(hostModel(t, 154, 87))
	if got := screenKeys(m); strings.Contains(got, "sync") {
		t.Errorf("beside the page: %s", got)
	}
	m = onSidebar(pressKeys(t, goldenModel(t, 120, 32), "down", "4"))
	if got := screenKeys(m); !strings.Contains(got, "sync") {
		t.Errorf("on an app's row: %s", got)
	}

	b := fake.New([]model.HostPill{{Name: "bare"}}, nil)
	b.InventoryErr = errors.New("boom")
	for h, want := range map[int]string{16: "scroll", 87: ""} {
		if m := pressKeys(t, overviewModel(t, 60, h, b), "enter"); m.moveDoes() != want {
			t.Errorf("no row, %d lines high: j/k %q, want %q", h, m.moveDoes(), want)
		}
	}
	if m := hostModel(t, 60, 24); m.moveDoes() != "move" {
		t.Errorf("rows: j/k %q", m.moveDoes())
	}
}

// TestHostPagePlaceGoes: when the section at the top of the window goes, what shows instead
// is the new place: the page does not jump back when the section returns.
func TestHostPagePlaceGoes(t *testing.T) {
	m := hostModel(t, 80, 24)
	b := testBackend(m)
	b.OrphanItems = nil
	for i := range 40 {
		b.OrphanItems = append(b.OrphanItems, model.Orphan{Host: "demo", Kind: "volume", Name: fmt.Sprintf("old%02d", i)})
	}
	m = pressKeys(t, m, "o", "x")
	p, _, _ := m.pageWindow()
	m.setPage(p, p.body.len(), len(p.rows)-1)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if at, _ := m.pagePlace(); at.sec != secHostOrphans || at.line < 20 {
		t.Fatalf("at %+v", at)
	}
	all := b.OrphanItems
	b.OrphanItems = nil
	m = pressKeys(t, m, "o", "x")
	_, off, _ := m.pageWindow()
	b.OrphanItems = all
	m = pressKeys(t, m, "o", "x")
	if _, got, _ := m.pageWindow(); got != off {
		t.Errorf("the page jumped from line %d to %d", off, got)
	}
}

// TestHostPageTooSmall: a terminal too small to show the page reads no inventory; one read
// follows once it is large enough.
func TestHostPageTooSmall(t *testing.T) {
	m := hostModel(t, 80, 24)
	b := &countInv{Backend: testBackend(m)}
	m.backend = b
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 20, Height: 5})
	if !m.tooSmall() {
		t.Fatal("20x5 is not too small")
	}
	m = mustUpdate(t, m, hostInvTickMsg{m.hostInvGen})
	if len(b.reads) != 0 {
		t.Errorf("read %v", b.reads)
	}
	if mustUpdate(t, m, tea.WindowSizeMsg{Width: 80, Height: 24}); !slices.Equal(b.reads, []string{"demo"}) {
		t.Errorf("large again: read %v", b.reads)
	}
}

// TestHostActivityHostOps: an operation that is no app's is not in a host's ACTIVITY, even
// when what it names is an app's name.
func TestHostActivityHostOps(t *testing.T) {
	m := hostModel(t, 310, 87)
	n := len(m.activityRows())
	m.ops = append(m.ops, opEntry{id: 90, app: "blog", noApp: true, verb: "orphans", start: goldenNow, state: opOK})
	if got := len(m.activityRows()); got != n {
		t.Errorf("%d rows, want %d", got, n)
	}
}

// TestPageOpenedFromAHeader: by whichever way an app's page or its container gets the focus
// with the sidebar on a header, the sidebar goes to that app, so its keys work. A read and
// a move in APPS leave the header selected.
func TestPageOpenedFromAHeader(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {120, 32}, {80, 24}} {
		header := func() Model {
			m := onSidebar(selectApp(t, goldenModel(t, size[0], size[1]), "blog"))
			m.showTab(tabDetail)
			m = pressKeys(t, m, "k")
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.rowApp() != "" || m.dashboardShown() {
				t.Fatalf("%v: k went to %q", size, m.rowApp())
			}
			return m
		}
		folded := func() Model {
			m := pressKeys(t, header(), "h")
			if slices.ContainsFunc(m.sidebarRows(), func(r sideRow) bool { return r.app == "blog" }) {
				t.Fatalf("%v: h folded nothing", size)
			}
			return m
		}
		want := header().sidebarRows()[1].app
		for name, m := range map[string]Model{
			"focus":         key(t, header(), tea.KeyPressMsg{Code: tea.KeyTab}),
			"after orphans": pressKeys(t, onMain(pressKeys(t, header(), "o")), "1"),
			"folded, 1":     pressKeys(t, folded(), "1"),
			"folded, 6":     pressKeys(t, folded(), "6"),
		} {
			if want == "" || m.rowApp() != want || m.actionable() != want {
				t.Errorf("%v, %s: on row %q, keys act on %q, want %q", size, name, m.rowApp(), m.actionable(), want)
			}
		}
	}
}

// TestOpenOrphansOfALostHost: the orphans row of a host that left the config opens the report
// of all hosts, as the host has no page.
func TestOpenOrphansOfALostHost(t *testing.T) {
	m := attnModel(t, 160, 87)
	m.orphans = append(m.orphans, model.Orphan{Host: "gone", Kind: "volume", Name: "left"})
	m = onMain(mustUpdate(t, m, tickMsg(goldenNow)))
	m.ovSel = "problem:orphans:gone"
	if m = pressKeys(t, m, "enter"); m.tab != tabOrphans || m.hostShown() {
		t.Errorf("opened tab %v, host page %v", m.tab, m.hostShown())
	}
}

// TestNarrowMovesFromAppToApp: with one panel at a time and an app's Diff on show, j and k
// go from app to app over the headers, which are not on show.
func TestNarrowMovesFromAppToApp(t *testing.T) {
	m := selectApp(t, goldenModel(t, 60, 24), "gitea")
	m.showTab(tabDiff)
	m = onMain(m)
	for _, step := range []struct{ key, app string }{{"k", "shop"}, {"k", "blog"}, {"k", "blog"}, {"j", "shop"}, {"j", "gitea"}, {"j", "gitea"}} {
		if m = pressKeys(t, m, step.key); m.rowApp() != step.app || m.tab != tabDiff || m.focus != focusMain {
			t.Errorf("%s: on %q, tab %v, focus %v; want %s", step.key, m.rowApp(), m.tab, m.focus, step.app)
		}
	}
	// With APPS on show they stop on headers too.
	m = selectApp(t, onSidebar(goldenModel(t, 60, 24)), "gitea")
	if m = pressKeys(t, m, "k"); m.rowApp() != "" || m.selectedHost() != "seashore" {
		t.Errorf("in APPS k goes to %q of %q", m.rowApp(), m.selectedHost())
	}
}
