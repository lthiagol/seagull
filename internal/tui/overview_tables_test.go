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

// ovHeads are the heads of the Overview's tables.
var ovHeads = []string{"host", "app", "in sync", "sync", "health", "containers", "seagull", "git every", "last event",
	"last sync", "auto-sync", "newer image"}

// markColors is a styled line as text with a mark before each change of colour:
// "<ok>━━<dim>╌╌<ok> 1/2", with + for bold ("<text+>"). Spaces at the end go.
func markColors(t *testing.T, line string) string {
	t.Helper()
	rl := r("macchiato")
	names := map[string]string{"": "none"}
	for name, c := range map[string]lipgloss.Style{"text": lipgloss.NewStyle().Foreground(rl.Text),
		"soft": lipgloss.NewStyle().Foreground(rl.Soft), "dim": lipgloss.NewStyle().Foreground(rl.Dim),
		"ok": lipgloss.NewStyle().Foreground(rl.OK), "warn": lipgloss.NewStyle().Foreground(rl.Warn),
		"danger": lipgloss.NewStyle().Foreground(rl.Danger), "info": lipgloss.NewStyle().Foreground(rl.Info),
		"wait": lipgloss.NewStyle().Foreground(rl.Wait), "accent": lipgloss.NewStyle().Foreground(rl.Accent)} {
		names[sgrParams(c)] = name
	}
	var out strings.Builder
	fg, bold, drawn := "", false, ""
	var state byte
	for len(line) > 0 {
		seq, w, n, next := ansi.DecodeSequence(line, state, nil)
		line, state = line[n:], next
		if w > 0 {
			mark := names[fg]
			if mark == "" {
				t.Fatalf("a colour with no role: %q", fg)
			}
			if bold {
				mark += "+"
			}
			if seq != " " && mark != drawn {
				out.WriteString("<" + mark + ">")
				drawn = mark
			}
			out.WriteString(seq)
			continue
		}
		p := strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";")
		for i := 0; i < len(p); i++ {
			switch p[i] {
			case "", "0":
				fg, bold = "", false
			case "1":
				bold = true
			case "38", "48":
				if p[i] == "38" {
					fg = strings.Join(p[i:i+5], ";")
				}
				i += 4
			}
		}
	}
	return strings.TrimRight(out.String(), " ")
}

// ovTable is one drawn table of the Overview: its heads with their columns'
// first cells, and each row's cells by head, as markColors gives them.
type ovTable struct {
	heads  []string
	starts []int
	rows   map[string]map[string]string
}

// ovTables are the tables of the Overview drawn w cells wide.
func ovTables(t *testing.T, m Model, w int) []ovTable {
	t.Helper()
	b := m.overviewBlock(w)
	var out []ovTable
	for _, h := range b.hits {
		if strings.HasPrefix(h.id, "ov:problem:") || strings.HasPrefix(h.id, "ov:update:") {
			continue // no table
		}
		head := h.y
		for head > 0 && !strings.HasPrefix(stripANSI(b.lines[head]), "host ") {
			head--
		}
		first := head+tableHead == h.y
		if first {
			tab := ovTable{rows: map[string]map[string]string{}}
			line, at := stripANSI(b.lines[head]), 0
			// Heads are separated by two spaces or more.
			for _, part := range strings.SplitAfter(line, "  ") {
				if name := strings.TrimSpace(part); name != "" {
					if !slices.Contains(ovHeads, name) {
						t.Fatalf("unknown head %q in %q", name, line)
					}
					tab.heads = append(tab.heads, name)
					tab.starts = append(tab.starts, at+len(part)-len(strings.TrimLeft(part, " ")))
				}
				at += len(part)
			}
			out = append(out, tab)
		}
		tab := &out[len(out)-1]
		cells := map[string]string{}
		for i, name := range tab.heads {
			end := w
			if i+1 < len(tab.starts) {
				end = tab.starts[i+1]
			}
			cells[name] = markColors(t, ansi.Cut(b.lines[h.y], tab.starts[i], end))
		}
		tab.rows[strings.TrimPrefix(h.id, "ov:")] = cells
	}
	return out
}

// ovCells are the cells of every Overview row by row id and head, the Overview
// drawn w cells wide.
func ovCells(t *testing.T, m Model, w int) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tab := range ovTables(t, m, w) {
		for id, cells := range tab.rows {
			out[id] = cells
		}
	}
	return out
}

// live is n containers, the first up of them running.
func live(up, n int) []model.Container {
	out := make([]model.Container, n)
	for i := range out {
		out[i] = model.Container{Name: fmt.Sprintf("c%d", i), State: "exited"}
		if i < up {
			out[i].State = "running"
		}
	}
	return out
}

// overviewModel is an Overview of the hosts and apps given, tall enough for the
// APPS table, in the unicode icon set.
func overviewModel(t *testing.T, w, h int, b *fake.Backend) Model {
	t.Helper()
	m := New(b, context.Background(), Options{Theme: "macchiato", Icons: "unicode"})
	m.now = func() time.Time { return goldenNow }
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	return onSidebar(mustUpdate(t, m, tickMsg(goldenNow)))
}

func diffOf(n int) *model.Diff {
	return &model.Diff{Items: make([]model.DiffItem, n)}
}

// wantCells checks the cells of a row by head.
func wantCells(t *testing.T, all map[string]map[string]string, id string, want map[string]string) {
	t.Helper()
	got, ok := all[id]
	if !ok {
		t.Errorf("no row %s", id)
		return
	}
	for head, text := range want {
		if got[head] != text {
			t.Errorf("%s, %s = %q, want %q", id, head, got[head], text)
		}
	}
}

// TestHostsTableCells pins the text and colours of HOSTS with one daemon.
func TestHostsTableCells(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo"}, {Name: "seashore"}, {Name: "edge", Unreachable: true}, {Name: "spare"}, {Name: "attic"}},
		[]model.AppStatus{
			{App: "blog", Host: "demo", Sync: model.SyncOutOfSync, Live: live(1, 2)},
			{App: "shop", Host: "demo", Sync: model.SyncSynced, Live: live(1, 1)},
			{App: "ledger", Host: "demo", Sync: model.SyncOutOfSync, Live: live(0, 9)},         // a draft: not counted
			{App: "blog-feature-x", Host: "demo", Sync: model.SyncOutOfSync, Live: live(0, 9)}, // a preview: not counted
			{App: "gitea", Host: "seashore", Sync: model.SyncSynced, Live: live(2, 2)},
			{App: "cache", Host: "edge", Sync: model.SyncSynced, Live: live(1, 2)},
			{App: "ghost", Host: "attic", Sync: model.SyncError},
		})
	b.Drafts = []model.DraftInfo{{Name: "ledger", Host: "demo"}}
	b.Previews = []model.PreviewInfo{{Name: "blog-feature-x", App: "blog", Host: "demo"}}
	b.GitInterval = "30m"
	b.AddEvent(model.Event{App: "ghost", Time: goldenNow.Add(-24 * time.Hour), Action: "sync", Result: string(model.SyncError)})
	b.AddEvent(model.Event{App: "cache", Time: goldenNow, Action: "sync", Result: string(model.SyncSynced)})
	b.AddEvent(model.Event{App: "blog", Time: goldenNow.Add(-time.Minute), Action: "check", Result: string(model.SyncOutOfSync)})
	b.AddEvent(model.Event{App: "gitea", Time: goldenNow, Action: "sync", Result: string(model.SyncSynced)})
	m := overviewModel(t, 160, 60, b)
	m.snap.Version = "v0.16.0"

	all := ovCells(t, m, 120)
	wantCells(t, all, "host:demo", map[string]string{"host": "<text+>demo", "in sync": "<warn>━━━━━━<dim>╌╌╌╌╌╌ <warn>1/2",
		"containers": "<warn>2/3 running", "seagull": "<soft>v0.16.0", "git every": "<soft>30m", "last event": "<warn>18:40 check blog ↻"})
	wantCells(t, all, "host:seashore", map[string]string{"in sync": "<ok>━━━━━━━━━━━━ 1/1",
		"containers": "<ok>2/2 running", "last event": "<soft>18:41 sync gitea <ok>✓"})
	wantCells(t, all, "host:edge", map[string]string{"host": "<danger+>edge", "in sync": "<dim>━━━━━━━━━━━━ 1/1",
		"containers": "<dim>1/2 last known", "last event": "<danger>unreachable"})
	wantCells(t, all, "host:spare", map[string]string{"in sync": "<dim>no apps", "containers": "<dim>none", "last event": "<dim>—"})
	wantCells(t, all, "host:attic", map[string]string{"in sync": "<dim>╌╌╌╌╌╌╌╌╌╌╌╌ <warn>0/1", "last event": "<danger>Dec 17 sync ghost ✗"})
}

// TestTimeOrDay: the clock today, the day otherwise, both in local time.
func TestTimeOrDay(t *testing.T) {
	old := time.Local
	defer func() { time.Local = old }()
	time.Local = time.FixedZone("east", 6*3600) // goldenNow is 00:41 on the 19th here
	m := goldenModel(t, 120, 32)
	for at, want := range map[time.Time]string{
		goldenNow:                        "00:41",
		goldenNow.Add(-40 * time.Minute): "00:01",
		goldenNow.Add(-42 * time.Minute): "Dec 18",
		goldenNow.AddDate(-1, 0, 0):      "Dec 19",
	} {
		if got := m.timeOrDay(at); got != want {
			t.Errorf("timeOrDay(%v) = %q, want %q", at, got, want)
		}
	}
}

// TestAppsTableCells pins the text and colours of APPS in every state.
func TestAppsTableCells(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo"}, {Name: "edge", Unreachable: true}},
		[]model.AppStatus{
			{App: "synced", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy, LastDeploy: goldenNow, Live: live(1, 1),
				Updates: []model.ServiceUpdate{{Service: "web", Latest: "1.28", Major: "2.0"}, {Service: "db", Latest: "17"}, {Service: "x", Latest: "3"}}},
			{App: "down1", Host: "edge", Sync: model.SyncSynced, Health: model.HealthHealthy, LastSync: goldenNow, Live: live(1, 1), Paused: true, InFlight: true},
			{App: "pending", Host: "demo", Sync: model.SyncOutOfSync, Health: model.HealthMissing, Diff: diffOf(2), LastSync: goldenNow, LastDeploy: goldenNow.Add(-48 * time.Hour),
				Updates: []model.ServiceUpdate{{Service: "web", Major: "2.0"}}},
			{App: "failed", Host: "demo", Sync: model.SyncError, Health: model.HealthDegraded, Live: live(1, 2)},
			{App: "paused", Host: "demo", Sync: model.SyncError, Health: model.HealthHealthy, Paused: true},
			{App: "busy", Host: "demo", Sync: model.SyncSynced, Health: model.HealthHealthy, Paused: true, InFlight: true},
			{App: "unknown", Host: "demo", Sync: model.SyncUnknown, Health: model.HealthUnknown},
			{App: "blind", Host: "demo", Sync: model.SyncError, Health: model.HealthMissing},
			{App: "ledger", Host: "demo"}, {App: "synced-x", Host: "demo"},
		})
	b.Drafts = []model.DraftInfo{{Name: "ledger", Host: "demo"}}
	b.Previews = []model.PreviewInfo{{Name: "synced-x", App: "synced", Host: "demo"}}
	m := overviewModel(t, 160, 87, b)

	want := []string{"ov:host:demo", "ov:host:edge", "ov:app:synced", "ov:app:pending", "ov:app:failed", "ov:app:paused", "ov:app:busy", "ov:app:unknown", "ov:app:blind", "ov:app:down1"}
	got := ovHits(m)
	if got = got[slices.Index(got, want[0]):]; !slices.Equal(got, want) { // under the problems and updates
		t.Fatalf("rows = %v, want %v", got, want)
	}
	all := ovCells(t, m, 160)
	wantCells(t, all, "app:synced", map[string]string{"host": "<dim>demo", "app": "<text+>synced", "sync": "<ok>✓ synced", "health": "<ok>healthy",
		"containers": "<ok>1/1 running", "last sync": "<soft>18:41", "auto-sync": "<soft>on", "newer image": "<info>^ 1.28 +2"})
	wantCells(t, all, "app:pending", map[string]string{"host": "", "sync": "<warn>↻ 2 to apply", "health": "<dim>missing",
		"containers": "<dim>none", "last sync": "<soft>Dec 16", "auto-sync": "<dim>off · by hand", "newer image": "<info>^ 2.0"})
	wantCells(t, all, "app:failed", map[string]string{"sync": "<danger>✗ sync failed", "health": "<danger>degraded",
		"containers": "<warn>1/2 running", "last sync": "<dim>—", "newer image": ""})
	wantCells(t, all, "app:paused", map[string]string{"sync": "<wait>⏸ paused", "containers": "<dim>unknown"})
	wantCells(t, all, "app:busy", map[string]string{"sync": "<info>" + spinGlyph(0) + " working"})
	wantCells(t, all, "app:unknown", map[string]string{"sync": "<dim>? not checked yet", "health": "<dim>unknown", "containers": "<dim>unknown"})
	wantCells(t, all, "app:down1", map[string]string{"host": "<danger>edge", "app": "<text+>down1", "sync": "<dim>✓ last known", "health": "<dim>unknown",
		"containers": "<dim>1/1 last known"})

	// A failed pass that lists no containers does not say there are none.
	wantCells(t, all, "app:blind", map[string]string{"health": "<dim>unknown", "containers": "<dim>unknown"})

	// A command of ours makes an app busy before the controller says so.
	m.markBusy("unknown")
	wantCells(t, ovCells(t, m, 160), "app:unknown", map[string]string{"sync": "<info>" + spinGlyph(0) + " working"})
}

// daemonsModel is three daemons: lakeside with two hosts, seashore, which also
// calls its host demo, and hill, an older daemon that sends no version.
func daemonsModel(t *testing.T) Model {
	t.Helper()
	b := fake.New([]model.HostPill{{Name: "lakeside/demo"}, {Name: "lakeside/edge", Unreachable: true}, {Name: "seashore/demo"}, {Name: "hill/demo"}},
		[]model.AppStatus{{App: "lakeside/blog", Host: "lakeside/demo", Sync: model.SyncSynced}, {App: "seashore/blog", Host: "seashore/demo", Sync: model.SyncSynced}})
	b.GitInterval = "5m" // the snapshot's own is not a daemon's
	b.Daemons = []client.DaemonStatus{
		{Name: "lakeside", State: client.DaemonConnected, Version: "v0.16.0", GitInterval: "30m", Since: goldenNow},
		{Name: "seashore", State: client.DaemonUnreachable, Version: "v0.15.0", GitInterval: "1h", Since: goldenNow.Add(-24 * time.Hour)},
		{Name: "hill", State: client.DaemonReconnecting},
	}
	return overviewModel(t, 160, 60, b)
}

// TestTablesWithSeveralDaemons: hosts are told apart, and each has its own
// daemon's version, interval and silence.
func TestTablesWithSeveralDaemons(t *testing.T) {
	m := daemonsModel(t)
	all := ovCells(t, m, 150)
	wantCells(t, all, "host:lakeside/demo", map[string]string{"host": "<text+>lakeside/demo", "seagull": "<soft>v0.16.0", "git every": "<soft>30m"})
	// Its daemon answers, so the daemon's last answer is not the host's.
	wantCells(t, all, "host:lakeside/edge", map[string]string{"host": "<danger+>lakeside/edge", "last event": "<danger>unreachable"})
	wantCells(t, all, "host:seashore/demo", map[string]string{"host": "<danger+>seashore", "seagull": "<soft>v0.15.0", "git every": "<soft>1h",
		"in sync": "<dim>━━━━━━━━━━━━ 1/1", "last event": "<danger>last reached Dec 17"})
	wantCells(t, all, "host:hill/demo", map[string]string{"host": "<danger+>hill", "seagull": "<dim>—", "git every": "<dim>—", "last event": "<danger>unreachable"})
	wantCells(t, all, "app:lakeside/blog", map[string]string{"host": "<dim>lakeside/demo", "app": "<text+>blog"})
	wantCells(t, all, "app:seashore/blog", map[string]string{"host": "<danger>seashore", "app": "<text+>blog"})

	for i := range m.snap.Daemons {
		m.snap.Daemons[i].Version, m.snap.Daemons[i].GitInterval = "", ""
	}
	if got := ovTables(t, m, 150)[0].heads; !slices.Equal(got, []string{"host", "in sync", "containers", "last event"}) {
		t.Errorf("no daemon sends a version: heads %v", got)
	}
}

// ovManyModel is the Overview of a real-sized setup: three hosts on two
// daemons, one of them down, and 15 apps in mixed states:
// every kind of problem, and nine newer images.
func ovManyModel(t *testing.T, w, h int) Model {
	t.Helper()
	hosts := []string{"lakeside/demo", "lakeside/edge", "seashore/demo"}
	var apps []model.AppStatus
	for i := 1; i <= 15; i++ {
		host := hosts[(i-1)/6]
		daemon, _, _ := strings.Cut(host, "/")
		st := model.AppStatus{App: fmt.Sprintf("%s/ledger-%d", daemon, i), Host: host, AutoSync: i%4 != 0, Sync: model.SyncSynced,
			Health: model.HealthHealthy, LastSync: goldenNow.Add(-time.Duration(i*i) * 10 * time.Minute), Live: live(i%3+1, i%3+1)}
		switch i {
		case 2:
			st.Sync, st.Diff = model.SyncOutOfSync, &model.Diff{Items: []model.DiffItem{
				{Service: "web", Container: "ledger-2-web-1", Type: model.DiffUpdate, Reason: "image nginx:1.26 != nginx:1.27; env changed"},
				{Service: "db", Type: model.DiffCreate, Reason: "service not running"}, {Service: "old", Type: model.DiffRemove}}}
		case 3:
			for _, name := range []string{"api", "cache", "cron", "mail", "proxy", "queue"} {
				st.Updates = append(st.Updates, model.ServiceUpdate{Service: name, Image: "registry.example/" + name + ":2.4.1", Current: "2.4.1", Latest: "2.4.3"})
			}
		case 4:
			st.Sync, st.Health, st.Live = model.SyncError, model.HealthDegraded, live(1, 2)
			st.Error = "pull nginx:dev: timeout awaiting response headers\nGet \"https://registry.example/v2/\": net/http: request canceled while waiting for connection"
		case 5:
			st.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27", Current: "1.27", Latest: "1.28.1"},
				{Service: "db", Image: "postgres:16", Current: "16", Major: "17"}, {Service: "log", Image: "loki:3.1", Current: "3.1", Latest: "3.2"}}
		case 6:
			st.Health = model.HealthDegraded
			st.Live = []model.Container{{Service: "web", State: "running", Health: "unhealthy"}, {Service: "db", State: "exited"}}
		case 7:
			st.Paused = true
		case 8:
			st.Sync, st.Diff = model.SyncOutOfSync, &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffStart, Reason: "container stopped"}}}
		case 9:
			st.InFlight = true
		case 10:
			st.Sync, st.Health, st.Live, st.LastSync = model.SyncUnknown, model.HealthUnknown, nil, time.Time{}
		case 11:
			st.Sync, st.Diff, st.Health, st.Live = model.SyncOutOfSync, diffOf(1), model.HealthMissing, nil
		case 12:
			st.AutoSync, st.Warnings = true, []string{warnText}
		}
		st.LastDeploy = st.LastSync
		apps = append(apps, st)
	}
	b := fake.New([]model.HostPill{{Name: hosts[0], Transport: "socket"}, {Name: hosts[1], Transport: "ssh"}, {Name: hosts[2], Transport: "ssh"}}, apps)
	b.Daemons = []client.DaemonStatus{
		{Name: "lakeside", Transport: "ssh", State: client.DaemonConnected, API: client.APIVersion, Version: "v0.16.0", GitInterval: "30m", Since: goldenNow},
		{Name: "seashore", Transport: "ssh", State: client.DaemonUnreachable, API: client.APIVersion, Version: "v0.15.2", GitInterval: "1h", Since: goldenNow.Add(-9 * time.Minute)},
	}
	b.OrphansIncomplete, b.Unreconciled = true, 1
	b.AddEvent(model.Event{App: "lakeside/ledger-8", Time: goldenNow.Add(-26 * time.Hour), Action: "sync", Result: string(model.SyncSynced), Summary: "no changes"})
	b.AddEvent(model.Event{App: "seashore/ledger-14", Time: goldenNow.Add(-10 * time.Minute), Action: "check", Result: string(model.SyncSynced), Summary: "no changes"})
	b.AddEvent(model.Event{App: "lakeside/ledger-4", Time: goldenNow.Add(-time.Minute), Action: "sync", Result: string(model.SyncError), Summary: "compose up: exit status 1"})
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m.now = func() time.Time { return goldenNow }
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	m.orphans = []model.Orphan{{Host: hosts[0], Kind: "volume", Name: "old-data"}, {Host: hosts[0], Kind: "network", Name: "old_net"}, {Host: hosts[1], Kind: "volume", Name: "tmp"}}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// TestGoldenOverviewMany keeps the Overview of a real-sized setup at every size,
// as the session starts: on the first problem.
func TestGoldenOverviewMany(t *testing.T) {
	for _, size := range slices.Concat(goldenSizes, bigGoldenSizes) {
		t.Run(size.name, func(t *testing.T) {
			m := ovManyModel(t, size.w, size.h)
			goldenCompare(t, size.name+"-overview-many", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}

// TestGoldenFilterProblems keeps the Overview narrowed to the apps with problems.
func TestGoldenFilterProblems(t *testing.T) {
	m := pressKeys(t, ovManyModel(t, 310, 87), "f")
	goldenCompare(t, "310x87-filter-problems", 310, stripANSI(m.View().Content)+"\n")
}

// TestOverviewColumnsBySize: which columns each terminal shows, where they
// start on the widest, and that APPS needs a tall one.
func TestOverviewColumnsBySize(t *testing.T) {
	hostCols := []string{"host", "in sync", "containers", "seagull", "git every", "last event"}
	appCols := []string{"host", "app", "sync", "health", "containers", "last sync", "auto-sync", "newer image"}
	for _, c := range []struct {
		w, h        int
		hosts, apps []string
		starts      [][]int // nil: not pinned
	}{
		{310, 87, hostCols, appCols, [][]int{{0, 21, 46, 71, 88, 105}, {0, 15, 36, 57, 74, 95, 112, 133}}},
		{154, 87, hostCols, appCols, nil},
		{120, 32, hostCols, nil, nil},
		{80, 24, hostCols[:3], nil, nil},
		{60, 24, []string{"host", "in sync", "containers"}, nil, nil},
	} {
		name := fmt.Sprintf("%dx%d", c.w, c.h)
		m := goldenCaseModel(t, "updates", c.w, c.h) // shop has a newer image
		m.snap.Version = "v0.16.0"
		m.focus = focusMain // the narrow screen shows main
		// What View draws is the block at the body's width.
		if got := ovHits(m); !slices.Contains(got, "ov:host:demo") {
			t.Fatalf("%s: rows %v", name, got)
		}
		tabs := ovTables(t, m, m.bodyWidth())
		if !slices.Equal(tabs[0].heads, c.hosts) {
			t.Errorf("%s: HOSTS columns %v, want %v", name, tabs[0].heads, c.hosts)
		}
		if (len(tabs) == 2) != (c.apps != nil) {
			t.Errorf("%s: %d tables", name, len(tabs))
			continue
		}
		if c.apps != nil && !slices.Equal(tabs[1].heads, c.apps) {
			t.Errorf("%s: APPS columns %v, want %v", name, tabs[1].heads, c.apps)
		}
		for i := range c.starts {
			if !slices.Equal(tabs[i].starts, c.starts[i]) {
				t.Errorf("%s: columns of table %d start at %v, want %v", name, i, tabs[i].starts, c.starts[i])
			}
		}
	}
}

// TestOverviewColumnsDropInOrder: one column at a time as the panel narrows;
// host, app and the sync state always stay.
func TestOverviewColumnsDropInOrder(t *testing.T) {
	m := goldenCaseModel(t, "updates", 154, 87)
	m.snap.Version = "v0.16.0"
	gone := func(i int) []string {
		all := ovTables(t, m, 149)[i].heads
		var out []string
		for w := 149; w >= 36; w-- {
			heads := ovTables(t, m, w)[i].heads
			for _, h := range all {
				if !slices.Contains(heads, h) && !slices.Contains(out, h) {
					out = append(out, h)
				}
			}
		}
		return out
	}
	if got, want := gone(0), []string{"git every", "seagull", "last event", "containers"}; !slices.Equal(got, want) {
		t.Errorf("HOSTS drops %v, want %v", got, want)
	}
	if got, want := gone(1), []string{"newer image", "auto-sync", "last sync", "containers", "health"}; !slices.Equal(got, want) {
		t.Errorf("APPS drops %v, want %v", got, want)
	}
}

// selectedRows are the Overview rows drawn on the selection's background.
func selectedRows(t *testing.T, m Model) []string {
	t.Helper()
	bg := bgOf(lipgloss.NewStyle().Background(r(m.opts.Theme).Panel))
	lines := strings.Split(m.View().Content, "\n")
	var out []string
	for _, h := range m.draw().hits {
		if strings.HasPrefix(h.id, "ov:") && cellBgs(t, lines[h.y])[h.x] == bg {
			out = append(out, h.id)
		}
	}
	return out
}

func wantSelected(t *testing.T, what string, m Model, want ...string) {
	t.Helper()
	if got := selectedRows(t, m); !slices.Equal(got, want) {
		t.Errorf("%s: selected %v, want %v", what, got, want)
	}
}

// TestOverviewCursorMovesOverSections: one cursor over the problems, HOSTS then APPS, shown
// only while main has focus.
func TestOverviewCursorMovesOverSections(t *testing.T) {
	m := goldenModel(t, 154, 87)
	wantSelected(t, "sidebar focused", m)
	m = pressKeys(t, m, "tab")
	for _, id := range []string{"problem:app:blog", "host:demo", "host:seashore", "app:blog", "app:shop", "app:gitea", "app:gitea"} {
		wantSelected(t, "going down", m, "ov:"+id)
		m = pressKeys(t, m, "j")
	}
	m = pressKeys(t, m, "k", "k", "k")
	wantSelected(t, "back up", m, "ov:host:seashore")
}

// TestOverviewCursorKeepsItsRow: hosts and apps that arrive above the row leave
// it selected, from the start too.
func TestOverviewCursorKeepsItsRow(t *testing.T) {
	arrive := func(m Model) Model {
		b := testBackend(m)
		b.Hosts = append([]model.HostPill{{Name: "attic"}}, b.Hosts...)
		b.Apps = append([]model.AppStatus{{App: "aaa", Host: "demo"}, {App: "bbb", Host: "attic"}}, b.Apps...)
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	m := arrive(pressKeys(t, goldenModel(t, 154, 87), "tab", "j", "j", "j", "j"))
	wantSelected(t, "an app", m, "ov:app:shop")
	m = pressKeys(t, m, "enter")
	if m.selectedApp() != "shop" {
		t.Errorf("enter opened %q, want shop", m.selectedApp())
	}
	wantSelected(t, "never moved", arrive(pressKeys(t, goldenModel(t, 154, 87), "tab")), "ov:problem:app:blog")
}

// TestOverviewGoneRowSelectsNothing: when the selected app leaves the snapshot
// no row takes its place, enter and a late click on it do nothing, and j or k
// goes on from the old index.
func TestOverviewGoneRowSelectsNothing(t *testing.T) {
	for _, k := range []string{"j", "k"} {
		m := pressKeys(t, goldenModel(t, 154, 87), "tab", "j", "j", "j", "j")
		wantSelected(t, "before", m, "ov:app:shop")
		b := testBackend(m)
		b.Hosts = append([]model.HostPill{{Name: "attic"}}, b.Hosts...) // shop moves from row 4 to 5
		m = mustUpdate(t, m, tickMsg(goldenNow))
		b.Apps = slices.Delete(b.Apps, 1, 2) // shop goes: gitea is row 5 now
		m = mustUpdate(t, m, tickMsg(goldenNow))
		wantSelected(t, "gone", m)

		before := m.View().Content
		for what, after := range map[string]Model{"enter": pressKeys(t, m, "enter"), "click": func() Model { c, _ := m.clickHit("ov:app:shop"); return c }()} {
			if !after.dashboardShown() || after.View().Content != before {
				t.Errorf("%s on a row that is gone changed the screen", what)
			}
		}
		if got := m.moveDoes(); got != "move" {
			t.Errorf("j/k with no row selected: %q, want move", got)
		}
		wantSelected(t, k, pressKeys(t, m, k), "ov:app:gitea")
	}
}

// TestOverviewOpensApp: enter and a click on an APPS row open the app's Detail
// tab with main focused and the sidebar on it, also when the sidebar does not
// list the app: its host is folded, or a filter hides it (from a problem's row, on
// a terminal too short for a filtered Overview).
func TestOverviewOpensApp(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(m *Model)
		query string
	}{
		{"listed", func(*Model) {}, ""},
		{"folded host", func(m *Model) { m.collapsed["demo"] = true }, ""},
		{"filter matches", func(m *Model) { m.filter.SetValue("shop") }, "shop"},
		{"ops tab under it", func(m *Model) { m.tab = tabOps }, ""},
	} {
		open := map[string]func(m Model) Model{
			"enter": func(m Model) Model { return pressKeys(t, m, "tab", "j", "j", "j", "j", "enter") },
			"click": func(m Model) Model { return mustClickHit(t, m, "ov:app:shop") },
		}
		for how, open := range open {
			m := goldenModel(t, 154, 87)
			c.setup(&m)
			got := open(mustUpdate(t, m, tickMsg(goldenNow)))
			row := got.rowAt(got.cursor)
			if got.dashboardShown() || got.tab != tabDetail || got.focus != focusMain || row == nil || row.kind != rowApp || row.app != "shop" {
				t.Errorf("%s, %s: dash %v, tab %v, focus %v, sidebar row %+v; want shop's Detail in main",
					c.name, how, got.dashboardShown(), got.tab, got.focus, row)
			}
			if got.query() != c.query {
				t.Errorf("%s, %s: filter %q, want %q", c.name, how, got.query(), c.query)
			}
		}
	}
	m := goldenModel(t, 154, 40)
	m.filter.SetValue("gitea")
	m = mustClickHit(t, mustUpdate(t, m, tickMsg(goldenNow)), "ov:problem:app:blog")
	if m.selectedApp() != "blog" || m.query() != "" || m.focus != focusMain || m.dash {
		t.Errorf("filter hides it: app %q, filter %q, focus %v, dash %v", m.selectedApp(), m.query(), m.focus, m.dash)
	}
}

// ovHostsModel is an Overview of n hosts, h1 to hn, with main focused.
func ovHostsModel(t *testing.T, w, h, n int) Model {
	t.Helper()
	var hosts []model.HostPill
	for i := 1; i <= n; i++ {
		hosts = append(hosts, model.HostPill{Name: fmt.Sprintf("h%d", i), Transport: "mem"})
	}
	m := overviewModel(t, w, h, fake.New(hosts, nil))
	m.focus = focusMain
	return m
}

// noProblemsH is the lines of NEEDS ATTENTION with no item, and the gap under it.
const noProblemsH = 2 + ovGap

// TestOverviewScrollFollowsCursor: moving past the window's end scrolls one
// line at a time, and the first row brings its section's title back.
func TestOverviewScrollFollowsCursor(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {60, 24}} {
		m := ovHostsModel(t, size[0], size[1], 30)
		bodyH := m.bodyRows(m.middleHeight())
		for i := 1; i < 30; i++ {
			m = pressKeys(t, m, "j")
			if want := max(0, noProblemsH+i+1+tableHead-bodyH+1); m.mainOffset() != want {
				t.Fatalf("%v: on row %d the body is at %d, want %d", size, i, m.mainOffset(), want)
			}
			wantSelected(t, "down", m, fmt.Sprintf("ov:host:h%d", i+1))
		}
		// The last body row is the panel's last inner row: no button row under it.
		if h := hitOf(t, m, "ov:host:h30"); h.y != m.middleHeight()-1 {
			t.Errorf("%v: the last row is on line %d, want %d", size, h.y, m.middleHeight()-1)
		}
		for range 29 {
			m = pressKeys(t, m, "k")
		}
		wantSelected(t, "top", m, "ov:host:h1")
		if m.mainOffset() != 0 || !strings.Contains(dashText(m), "HOSTS 30") {
			t.Errorf("%v: on the first row the body is at %d, want its title in view", size, m.mainOffset())
		}
	}

	// The first row of APPS brings its title and heads too.
	var apps []model.AppStatus
	for i := range 40 {
		apps = append(apps, model.AppStatus{App: fmt.Sprintf("app%d", i), Host: "demo"})
	}
	m := overviewModel(t, 120, 50, fake.New([]model.HostPill{{Name: "demo"}}, apps))
	m = pressKeys(t, m, "tab")
	for range 40 {
		m = pressKeys(t, m, "j")
	}
	title := 1 + noProblemsH + 1 + tableHead + 1 + ovGap // tall: a blank line under the first title
	if m.mainOffset() <= title {
		t.Fatalf("the body is at %d; the test needs the APPS title out of view", m.mainOffset())
	}
	for range 39 {
		m = pressKeys(t, m, "k")
	}
	wantSelected(t, "first app", m, "ov:app:app0")
	if m.mainOffset() != title {
		t.Errorf("on the first app the body is at %d, want the APPS title's line %d", m.mainOffset(), title)
	}
}

// TestOverviewRowStaysInViewOnResize: a smaller terminal, or a taller events
// panel, moves the window to the selected row.
func TestOverviewRowStaysInViewOnResize(t *testing.T) {
	m := ovHostsModel(t, 100, 45, 25)
	for range 20 {
		m = pressKeys(t, m, "j")
	}
	wantSelected(t, "before", m, "ov:host:h21")
	wantSelected(t, "resized", mustUpdate(t, m, tea.WindowSizeMsg{Width: 100, Height: 24}), "ov:host:h21")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 100, Height: 36})
	wantSelected(t, "a bit smaller", m, "ov:host:h21")
	rows := m.eventsHeight()
	m = pressKeys(t, m, "+")
	if m.eventsHeight() <= rows {
		t.Fatalf("+ left the events panel at %d rows", m.eventsHeight())
	}
	wantSelected(t, "after +", m, "ov:host:h21")
}

// TestOverviewWheelScrolls: the wheel over a row scrolls the body by its three
// lines, and the cursor goes along only when its row would leave the window.
func TestOverviewWheelScrolls(t *testing.T) {
	m := ovHostsModel(t, 80, 24, 30)
	wheel := func(m Model, b tea.MouseButton) Model {
		h := hitOf(t, m, ovHits(m)[2])
		return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: h.x + 1, Y: h.y}))
	}
	m = wheel(m, tea.MouseWheelDown)
	if m.mainOffset() != 3 {
		t.Fatalf("wheel: the body is at %d, want 3", m.mainOffset())
	}
	wantSelected(t, "its row is in the window", m, "ov:host:h1")
	m = wheel(wheel(m, tea.MouseWheelDown), tea.MouseWheelDown)
	wantSelected(t, "its row left the window", m, "ov:host:h3") // line 9 of the body
	bodyH := m.bodyRows(m.middleHeight())
	for range bodyH - 1 {
		m = pressKeys(t, m, "j")
	}
	m = wheel(m, tea.MouseWheelUp)
	if m.mainOffset() != 6 {
		t.Fatalf("wheel up: the body is at %d, want 6", m.mainOffset())
	}
	wantSelected(t, "pushed up", m, fmt.Sprintf("ov:host:h%d", bodyH-1))
}

// TestOverviewToastReachesTheBottom: with no button row the toasts sit on the
// Overview's last body rows.
func TestOverviewToastReachesTheBottom(t *testing.T) {
	for _, size := range [][2]int{{310, 87}, {120, 32}, {60, 24}} {
		m := goldenModel(t, size[0], size[1])
		m.focus = focusMain
		m.toasts = []toast{{id: 7, title: "blog · sync", detail: "synced", ok: true}}
		if h := hitOf(t, m, "toast:7"); h.y+h.h-1 != m.middleHeight()-1 {
			t.Errorf("%v: the toast ends on line %d, want %d", size, h.y+h.h-1, m.middleHeight()-1)
		}
	}
}

// TestDisconnectedDaemonShowsLastKnown: with one daemon attached that stopped
// answering, no row shows its last snapshot as the state now.
func TestDisconnectedDaemonShowsLastKnown(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo"}}, []model.AppStatus{{App: "blog", Host: "demo", Sync: model.SyncSynced, Live: live(1, 2)}})
	m := overviewModel(t, 160, 60, b)
	m.disconnected = true
	m.answered = goldenNow.Add(-9 * time.Minute)
	all := ovCells(t, m, 160)
	wantCells(t, all, "host:demo", map[string]string{"host": "<danger+>demo", "containers": "<dim>1/2 last known", "last event": "<danger>last reached 18:32"})
	wantCells(t, all, "app:blog", map[string]string{"health": "<dim>unknown", "containers": "<dim>1/2 last known"})
	m.answered = time.Time{}
	wantCells(t, ovCells(t, m, 160), "host:demo", map[string]string{"last event": "<danger>unreachable"})
}

// TestOverviewLongNames: long host and app names are cut, not the state.
func TestOverviewLongNames(t *testing.T) {
	host, app := strings.Repeat("lake", 7), strings.Repeat("ledger-", 4)
	m := overviewModel(t, 40, 60, fake.New([]model.HostPill{{Name: host}}, []model.AppStatus{{App: app, Host: host, Sync: model.SyncOutOfSync, Diff: diffOf(2)}}))
	got := stripANSI(strings.Join(m.overviewBlock(36).lines, "\n"))
	for _, want := range []string{" 0/1", "2 to apply", "lakela"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// TestOverviewCellEdges: the rules of the cells that a common state hides.
func TestOverviewCellEdges(t *testing.T) {
	apps := []model.AppStatus{
		{App: "hurt", Host: "demo", Sync: model.SyncSynced, Health: model.HealthDegraded},
		{App: "vague", Host: "demo", Sync: model.SyncOutOfSync},
	}
	for i := range 23 {
		apps = append(apps, model.AppStatus{App: fmt.Sprintf("ledger-%d", i), Host: "demo", Sync: model.SyncSynced})
	}
	b := fake.New([]model.HostPill{{Name: "demo"}}, apps)
	b.AddEvent(model.Event{App: "hurt", Time: goldenNow, Action: "update", Result: "ok"})
	m := overviewModel(t, 160, 60, b)
	all := ovCells(t, m, 160)
	wantCells(t, all, "app:hurt", map[string]string{"sync": "<ok>" + m.icons.Check + " synced"})
	wantCells(t, all, "app:vague", map[string]string{"sync": "<warn>" + m.icons.Sync + " out of sync"})
	wantCells(t, all, "host:demo", map[string]string{"in sync": "<warn>" + strings.Repeat("━", 11) + "<dim>╌ <warn>24/25"})
	if got := all["host:demo"]["last event"]; !strings.HasPrefix(got, "<soft>18:41 update hurt") {
		t.Errorf("an ok event = %q, want its text in Soft", got)
	}

	empty := overviewModel(t, 160, 60, fake.New([]model.HostPill{{Name: "demo"}}, nil))
	if got := stripANSI(strings.Join(empty.overviewBlock(160).lines, "\n")); strings.Contains(got, "APPS") {
		t.Errorf("no apps, but an APPS section:\n%s", got)
	}
}

// TestOverviewScopeIsItsOwn: the Overview's scroll does not depend on the app
// selected in the sidebar.
func TestOverviewScopeIsItsOwn(t *testing.T) {
	m := goldenModel(t, 120, 32)
	was := m.mainScopeKey()
	m.cursor = 2
	m.anchorCursor()
	if !m.dashboardShown() || m.mainScopeKey() != was {
		t.Errorf("scope %q became %q with another sidebar row", was, m.mainScopeKey())
	}
}

// TestToastFloorOverDocker: the Docker view over the Overview keeps its last
// row clear of toasts.
func TestToastFloorOverDocker(t *testing.T) {
	m := goldenModel(t, 120, 32)
	if got := m.toastFloor(20); got != 20 {
		t.Errorf("Overview: floor %d, want 20", got)
	}
	if m = pressKeys(t, m, "d"); m.toastFloor(20) != 19 {
		t.Errorf("Docker view: floor %d, want 19", m.toastFloor(20))
	}
}

// TestHostCountsNameUnknownApps: a host's count of containers says when it is without
// those of an app that no pass has looked at.
func TestHostCountsNameUnknownApps(t *testing.T) {
	run := model.Container{Name: "a", State: "running"}
	for _, c := range []struct {
		live       []model.Container
		cell, line string
	}{
		{[]model.Container{run}, "<soft>1/1 running <dim>· 1 app unknown", "1/1 running · 1 app unknown"},
		{[]model.Container{run, {Name: "b", State: "exited"}}, "<warn>1/2 running <dim>· 1 app unknown", "1/2 running · 1 app unknown"},
		{nil, "<dim>unknown", "containers unknown"},
	} {
		m := overviewModel(t, 310, 87, fake.New([]model.HostPill{{Name: "demo"}}, []model.AppStatus{
			{App: "shop", Host: "demo", Sync: model.SyncSynced, Live: c.live}, {App: "blind", Host: "demo", Sync: model.SyncError}}))
		wantCells(t, ovCells(t, m, 250), "host:demo", map[string]string{"containers": c.cell})
		if got := stripANSI(m.hostPage("demo", 80).body.lines()[0]); !strings.Contains(got, c.line) {
			t.Errorf("host's page: want %q in\n%s", c.line, got)
		}
	}
}
