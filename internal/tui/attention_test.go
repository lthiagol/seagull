package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// attnLines are the lines of the Overview's section title, its title's included
// and the blank lines at its end left out, as markColors gives them.
func attnLines(t *testing.T, m Model, w int, title string) []string {
	t.Helper()
	var out []string
	on := false
	for _, ln := range m.overviewBlock(w).lines {
		text := strings.TrimSpace(stripANSI(ln))
		if strings.HasPrefix(text, title+" ") {
			on = true
		} else if on && slices.ContainsFunc([]string{"UPDATES ", "HOSTS ", "APPS "}, func(p string) bool { return strings.HasPrefix(text, p) }) {
			break
		}
		if on {
			out = append(out, strings.TrimRight(markColors(t, ln), " "))
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func wantDrawn(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// attnBackend has every reason of NEEDS ATTENTION, worst last.
func attnBackend() *fake.Backend {
	synced := func(app string) model.AppStatus {
		return model.AppStatus{App: app, Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}
	}
	warned, paused, manual, manual1, pending, hurt, mute, failed, old, down1, down2, busy := synced("warned"), synced("paused"),
		synced("manual"), synced("manual1"), synced("pending"), synced("hurt"), synced("mute"), synced("failed"), synced("old"),
		synced("down1"), synced("down2"), synced("busy")
	warned.Warnings = []string{"first\nthing", "second"}
	paused.Paused, paused.Warnings = true, []string{"hidden by the pause"}
	items := []model.DiffItem{{Service: "web", Container: "x-web-1", Type: model.DiffUpdate, Reason: "image differs"},
		{Service: "db", Type: model.DiffCreate}, {Service: "c", Type: model.DiffCreate}}
	manual.AutoSync, manual.Sync, manual.Diff = false, model.SyncOutOfSync, &model.Diff{Items: items}
	manual1.AutoSync, manual1.Sync, manual1.Diff = false, model.SyncOutOfSync, &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffStart, Reason: "stopped"}}}
	manual1.Paused = true
	pending.Sync, pending.Diff = model.SyncOutOfSync, &model.Diff{Items: []model.DiffItem{{Service: "old", Type: model.DiffRemove, Reason: "not in the file"}}}
	busy.Sync, busy.Diff, busy.InFlight = model.SyncOutOfSync, pending.Diff, true
	hurt.Health, hurt.Diff = model.HealthDegraded, pending.Diff
	hurt.Live = []model.Container{{Service: "web", State: "running", Health: "unhealthy"}, {Service: "ok", State: "running", Health: "healthy"}, {Name: "hurt-db-1", State: "exited"},
		{Service: "migrate", State: "exited", Finished: true}}
	mute.Health = model.HealthDegraded
	failed.Sync, failed.Health, failed.Error, failed.LastSync = model.SyncError, model.HealthDegraded, "pull nginx:dev:\n\ttimeout", goldenNow.Add(-5*time.Minute)
	old.Sync, old.LastSync = model.SyncError, goldenNow.Add(-48*time.Hour)
	down1.Host, down2.Host = "edge", "edge"
	down1.Sync, down1.Error, down2.Health = model.SyncError, "observe: no route", model.HealthDegraded
	b := fake.New([]model.HostPill{{Name: "demo"}, {Name: "edge", Unreachable: true}, {Name: "bare", Unreachable: true}},
		[]model.AppStatus{warned, paused, manual, manual1, pending, busy, hurt, mute, failed, old, down1, down2})
	b.OrphansIncomplete, b.Unreconciled = true, 4 // two are failed and old
	return b
}

func attnModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := overviewModel(t, w, h, attnBackend())
	m.orphans = []model.Orphan{{Host: "demo", Name: "a"}, {Host: "edge", Name: "b"}, {Host: "demo", Name: "c"}}
	return m
}

// TestAttentionItems pins the text, colour and order of every reason, one line
// each on a short terminal.
func TestAttentionItems(t *testing.T) {
	m := attnModel(t, 160, 40)
	wantDrawn(t, "one line each", attnLines(t, m, 140, "NEEDS ATTENTION"), []string{
		"<warn+>NEEDS ATTENTION 15",
		"<danger>✗ <text+>edge     <dim>host  <danger>unreachable <dim>· <soft>2 apps, showing their last known state",
		"<danger>✗ <text+>bare     <dim>host  <danger>unreachable",
		"<danger>✗ <text+>failed   <dim>demo  <danger>sync failed at 18:36 <dim>· <soft>pull nginx:dev: timeout",
		"<danger>✗ <text+>old      <dim>demo  <danger>sync failed on Dec 16",
		"<danger>⚠ <text+>hurt     <dim>demo  <danger>degraded <dim>· <soft>web is running but unhealthy, hurt-db-1 is exited",
		"<danger>⚠ <text+>mute     <dim>demo  <danger>degraded",
		"<warn>↻ <text+>pending  <dim>demo  <warn>1 change to apply <dim>· <danger>- remove <soft>old  not in the file",
		"<warn>↻ <text+>manual   <dim>demo  <warn>3 changes wait for you · auto-sync is off <dim>· <warn>~ update <soft>web  image differs <dim>· 2 more",
		"<wait>⏸ <text+>manual1  <dim>demo  <wait>paused · 1 change waits <dim>· <soft>P resumes it",
		"<wait>⚠ <text+>warned   <dim>demo  <soft>2 warnings <dim>· <soft>first thing",
		"<wait>⏸ <text+>paused   <dim>demo  <soft>paused <dim>· <soft>P resumes it",
		"<dim>∅ <text+>demo     <dim>host  <soft>2 orphaned resources",
		"<dim>∅ <text+>edge     <dim>host  <soft>1 orphaned resource",
		"<dim>∅ <text+>orphans        <soft>orphan scan incomplete <dim>· <soft>a host could not be scanned",
		"<dim>? <text+>apps           <soft>2 apps not reconciled yet",
	})
}

// TestAttentionPaused: the pause is said with what else is wrong, and pending
// changes of a paused app are never about to be applied, auto-sync or not.
func TestAttentionPaused(t *testing.T) {
	st := func(app string, auto bool, n int) model.AppStatus {
		return model.AppStatus{App: app, Host: "demo", AutoSync: auto, Paused: true, Sync: model.SyncOutOfSync, Diff: diffOf(n)}
	}
	apps := []model.AppStatus{st("auto", true, 1), st("hand", false, 2), st("fail", true, 1), st("mine", true, 1), st("hurt", true, 1)}
	apps[4].Health = model.HealthDegraded
	apps[2].Sync, apps[2].LastSync = model.SyncError, goldenNow
	b := fake.New([]model.HostPill{{Name: "demo"}}, apps)
	b.Drafts = []model.DraftInfo{{Name: "mine", Host: "demo"}}
	m := overviewModel(t, 160, 40, b)
	want := []string{
		"<warn+>NEEDS ATTENTION 5",
		"<danger>✗ <text+>fail  <dim>demo  <danger>sync failed at 18:41 · paused",
		"<danger>⚠ <text+>hurt  <dim>demo  <danger>degraded · paused",
		"<wait>⏸ <text+>auto  <dim>demo  <wait>paused · 1 change waits <dim>· <soft>P resumes it",
		"<wait>⏸ <text+>hand  <dim>demo  <wait>paused · 2 changes wait <dim>· <soft>P resumes it",
		"<wait>⏸ <text+>mine  <dim>demo  <wait>paused · 1 change waits <dim>· <soft>P resumes it",
	}
	wantDrawn(t, "paused", attnLines(t, m, 140, "NEEDS ATTENTION"), want)
	m.focus, m.ovSel = focusMain, "problem:app:hand"
	if got := dashText(m); strings.Contains(got, "applies") {
		t.Errorf("s is offered on a paused app:\n%s", got)
	}
}

// TestAttentionTall: on a tall terminal the detail is under the headline, an item
// without one is one line, and an item's lines are its click area and selection.
func TestAttentionTall(t *testing.T) {
	m := attnModel(t, 160, 87)
	got := attnLines(t, m, 122, "NEEDS ATTENTION")
	pad := strings.Repeat(" ", 2+7+2+4+2)
	wantDrawn(t, "the first items", got[:9], []string{
		"<warn+>NEEDS ATTENTION 15",
		"",
		"<danger>✗ <text+>edge     <dim>host  <danger>unreachable",
		pad + "<soft>2 apps, showing their last known state",
		"",
		"<danger>✗ <text+>bare     <dim>host  <danger>unreachable",
		"",
		"<danger>✗ <text+>failed   <dim>demo  <danger>sync failed at 18:36",
		pad + "<soft>pull nginx:dev: timeout",
	})
	h := hitOf(t, m, "ov:problem:app:failed")
	if bare := hitOf(t, m, "ov:problem:host:bare"); h.h != 2 || bare.h != 1 {
		t.Errorf("the click areas are %d lines, and %d without a detail; want 2 and 1", h.h, bare.h)
	}
	lines := strings.Split(pressKeys(t, onSidebar(m), "tab", "j", "j").View().Content, "\n")
	bg := cellBgs(t, lines[h.y])[h.x]
	if bg == "" || cellBgs(t, lines[h.y+1])[h.x] != bg || cellBgs(t, lines[h.y+2])[h.x] == bg {
		t.Error("the selection is not the item's two lines")
	}
}

// TestAttentionApplyHint: the selected manual item says that s applies it, unless
// s would be refused, and only while main has focus.
func TestAttentionApplyHint(t *testing.T) {
	line := func(m Model, app string) string {
		m.ovSel = "problem:app:" + app
		return rowWith(strings.Split(stripANSI(strings.Join(m.overviewBlock(140).lines, "\n")), "\n"), app+" ")
	}
	m := attnModel(t, 160, 40)
	m.focus = focusMain
	if got := line(m, "manual"); !strings.Contains(got, "auto-sync is off, s applies them · ~ update") {
		t.Errorf("selected: %q", got)
	}
	one := testBackend(m)
	one.Apps[3].Paused = false
	if got := line(mustUpdate(t, m, tickMsg(goldenNow)), "manual1"); !strings.Contains(got, "auto-sync is off, s applies it · ") {
		t.Errorf("one change: %q", got)
	}
	if got := line(onSidebar(m), "manual"); strings.Contains(got, "applies") {
		t.Errorf("APPS focused: %q", got)
	}
	m.markBusy("manual")
	if got := line(m, "manual"); !strings.Contains(got, "3 changes wait") || strings.Contains(got, "applies") {
		t.Errorf("busy: %q", got)
	}
}

// TestAttentionDraftsAndPreviews: a draft or a preview is listed for an error, bad
// health, changes that wait and a pause, not for what its owner is working on.
func TestAttentionDraftsAndPreviews(t *testing.T) {
	st := func(app string) model.AppStatus {
		return model.AppStatus{App: app, Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}
	}
	apps := []model.AppStatus{st("d-auto"), st("d-warned"), st("d-failed"), st("p-manual"), st("p-paused"), st("p-auto")}
	apps[0].Diff, apps[1].Warnings, apps[2].Sync = diffOf(1), []string{"x"}, model.SyncError
	apps[3].Diff, apps[3].AutoSync, apps[4].Paused, apps[5].Diff = diffOf(1), false, true, diffOf(1)
	b := fake.New([]model.HostPill{{Name: "demo"}}, apps)
	b.Drafts = []model.DraftInfo{{Name: "d-auto", Host: "demo"}, {Name: "d-warned", Host: "demo"}, {Name: "d-failed", Host: "demo"}}
	b.Previews = []model.PreviewInfo{{Name: "p-manual", App: "x", Host: "demo"}, {Name: "p-paused", App: "x", Host: "demo"},
		{Name: "p-auto", App: "x", Host: "demo"}}
	m := overviewModel(t, 160, 87, b)
	if got, want := ovHits(m)[:4], []string{"ov:problem:app:d-failed", "ov:problem:app:p-manual", "ov:problem:app:p-paused", "ov:host:demo"}; !slices.Equal(got, want) {
		t.Fatalf("rows %v, want %v", got, want)
	}
	for id, tab := range map[string]mainTab{"d-failed": tabDetail, "p-manual": tabDiff} {
		if got := mustClickHit(t, m, "ov:problem:app:"+id); got.selectedApp() != id || sectionTab(got) != tab || got.dash {
			t.Errorf("opening %s: app %q, tab %v, dash %v", id, got.selectedApp(), got.tab, got.dash)
		}
	}
}

// TestAttentionScope: a screen of one host lists its problems and those with no
// host.
func TestAttentionScope(t *testing.T) {
	m := attnModel(t, 160, 40)
	m.screen = "edge"
	var got []string
	for _, p := range m.problems(m.overviewHosts()) {
		got = append(got, p.row.id)
	}
	if want := []string{"problem:host:edge", "problem:orphans:edge", "problem:scan", unreconciledID}; !slices.Equal(got, want) {
		t.Errorf("edge lists %v, want %v", got, want)
	}
}

// TestAttentionDaemons: with several daemons, one item per host that is down, and
// one for a daemon that never sent a host.
func TestAttentionDaemons(t *testing.T) {
	m := daemonsModel(t)
	b := testBackend(m)
	b.Hosts = b.Hosts[:3] // hill never answered
	b.Daemons[2].State, b.Daemons[2].Err = client.DaemonUnreachable, "ssh: no route\nmore"
	b.Daemons[1].Since = goldenNow.Add(-2 * time.Minute)
	b.Apps = append(b.Apps, model.AppStatus{App: "lakeside/lost", Host: "lakeside/gone", Sync: model.SyncError})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 160, Height: 40})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantDrawn(t, "three daemons", attnLines(t, m, 140, "NEEDS ATTENTION"), []string{
		"<warn+>NEEDS ATTENTION 4",
		"<danger>✗ <text+>lakeside/edge  <dim>host           <danger>unreachable",
		"<danger>✗ <text+>seashore       <dim>host           <danger>unreachable for 2m <dim>· <soft>1 app, showing its last known state",
		"<danger>✗ <text+>hill           <dim>daemon         <danger>unreachable <dim>· <soft>ssh: no route",
		"<danger>✗ <text+>lost           <dim>lakeside/gone  <danger>sync failed",
	})
	if got := mustClickHit(t, m, "ov:problem:daemon:hill"); got.screen != "hill" || got.selectedApp() != "" {
		t.Errorf("enter on hill: screen %q, app %q", got.screen, got.selectedApp())
	}
	if got := mustClickHit(t, onMain(m), "ov:problem:daemon:hill"); got.focus != focusSidebar {
		t.Errorf("opening a daemon: focus %v, want APPS", got.focus)
	}
	b.Daemons[1].State = client.DaemonReconnecting
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := stripANSI(attnLines(t, m, 140, "NEEDS ATTENTION")[2]); !strings.Contains(got, "<danger>reconnecting <dim>·") {
		t.Errorf("reconnecting: %q", got)
	}
}

// TestAttentionDownHostWithoutApps: with no app to speak of, a silent daemon's host
// says why it does not answer.
func TestAttentionDownHostWithoutApps(t *testing.T) {
	m := daemonsModel(t)
	b := testBackend(m)
	b.Apps = b.Apps[:1]
	b.Daemons[1].Err = "ssh: no route\nmore"
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 160, Height: 40})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if got := attnLines(t, m, 140, "NEEDS ATTENTION")[2]; got != "<danger>✗ <text+>seashore       <dim>host  <danger>unreachable for 24h <dim>· <soft>ssh: no route" {
		t.Errorf("seashore: %q", got)
	}
}

// TestAttentionDisconnected: one daemon attached that does not answer is one
// item, not one per host, and nothing is said to be well.
func TestAttentionDisconnected(t *testing.T) {
	m := goldenModel(t, 160, 40)
	m.icons = PickIcons("unicode")
	m.disconnected = true
	m.snap.At = goldenNow.Add(-9 * time.Minute)
	wantDrawn(t, "disconnected", attnLines(t, m, 140, "NEEDS ATTENTION"), []string{"<warn+>NEEDS ATTENTION 1",
		"<danger>✗ <text+>seagull  <dim>daemon  <danger>daemon not answering, last reached 18:32 <dim>· <soft>3 apps, showing their last known state"})
}

// TestAttentionBeforeFirstSnapshot: a daemon that does not answer the first read is
// said, not "loading".
func TestAttentionBeforeFirstSnapshot(t *testing.T) {
	m := New(fake.New(nil, nil), context.Background(), Options{Theme: "macchiato", Icons: "unicode"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, readErrMsg{err: client.ErrUnreachable})
	wantDrawn(t, "no answer yet", attnLines(t, m, 88, "NEEDS ATTENTION"), []string{"<warn+>NEEDS ATTENTION 1",
		"<danger>✗ <text+>seagull  <dim>daemon  <danger>daemon not answering"})
}

// TestAllWellLine: said only when every app is synced and healthy.
func TestAllWellLine(t *testing.T) {
	well := func(apps, hosts int) *fake.Backend {
		b := fake.New(nil, nil)
		for i := range hosts {
			b.Hosts = append(b.Hosts, model.HostPill{Name: fmt.Sprintf("h%d", i)})
		}
		for i := range apps {
			b.Apps = append(b.Apps, model.AppStatus{App: fmt.Sprintf("a%d", i), Host: "h0", Sync: model.SyncSynced, Health: model.HealthHealthy})
		}
		return b
	}
	for _, c := range []struct {
		name string
		b    *fake.Backend
		mod  func(b *fake.Backend)
		want string
	}{
		{"all", well(19, 3), nil, "<ok>✓ All 19 apps on 3 hosts are synced and healthy"},
		{"one", well(1, 1), nil, "<ok>✓ 1 app on 1 host is synced and healthy"},
		{"no apps", well(0, 2), nil, "<dim>No apps yet"},
		{"nothing", well(0, 0), nil, "<dim>No apps yet"},
		{"working", well(2, 1), func(b *fake.Backend) { b.Apps[0].InFlight = true }, "<dim>1 of 2 apps on 1 host synced and healthy"},
		{"missing", well(2, 1), func(b *fake.Backend) { b.Apps[0].Health = model.HealthMissing }, "<dim>1 of 2 apps on 1 host synced and healthy"},
		{"unknown", well(2, 1), func(b *fake.Backend) { b.Apps[0].Sync = model.SyncUnknown }, "<dim>1 of 2 apps on 1 host synced and healthy"},
	} {
		if c.mod != nil {
			c.mod(c.b)
		}
		wantDrawn(t, c.name, attnLines(t, overviewModel(t, 120, 40, c.b), 88, "NEEDS ATTENTION"), []string{"<dim+>NEEDS ATTENTION 0", c.want})
	}
	own := overviewModel(t, 120, 40, well(2, 1))
	own.markBusy("a0")
	wantDrawn(t, "our own command", attnLines(t, own, 88, "NEEDS ATTENTION")[1:], []string{"<dim>1 of 2 apps on 1 host synced and healthy"})
	wantDrawn(t, "tall", attnLines(t, overviewModel(t, 120, 50, well(1, 1)), 88, "NEEDS ATTENTION"),
		[]string{"<dim+>NEEDS ATTENTION 0", "", "<ok>✓ 1 app on 1 host is synced and healthy"})

	m := New(well(2, 1), context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	if got := dashText(m); strings.Contains(got, "ATTENTION") || !strings.Contains(got, "loading…") {
		t.Errorf("before the first snapshot:\n%s", got)
	}
}

// TestUpdatesSection pins the rows, and the cut on a short terminal.
func TestUpdatesSection(t *testing.T) {
	up := func(n int) *fake.Backend {
		us := []model.ServiceUpdate{{Service: "s0", Image: "nginx:1.27", Current: "1.27", Latest: "1.28", Major: "2.0"},
			{Service: "s1", Image: "postgres:16", Current: "16", Major: "17"}}
		for i := 2; i < n; i++ {
			us = append(us, model.ServiceUpdate{Service: fmt.Sprintf("s%d", i), Image: "x:1", Current: "1", Latest: "1.1"})
		}
		return fake.New([]model.HostPill{{Name: "demo"}}, []model.AppStatus{{App: "shop", Host: "demo", Updates: us[:n]}})
	}
	wantDrawn(t, "two", attnLines(t, overviewModel(t, 120, 40, up(2)), 88, "UPDATES"), []string{"<soft+>UPDATES 2",
		"<info>^ <text+>shop  <dim>demo  <soft>nginx     <info>1.27 → 1.28",
		"<info>^ <text+>shop  <dim>demo  <soft>postgres  <info>16 → 17 (major)"})
	if got := attnLines(t, overviewModel(t, 120, 40, up(0)), 88, "UPDATES"); len(got) != 0 {
		t.Errorf("no update: %q", got)
	}
	for _, c := range []struct{ n, h, rows int }{{8, 49, 8}, {9, 49, 5}, {9, 50, 9}} {
		m := overviewModel(t, 120, c.h, up(c.n))
		got := attnLines(t, m, 88, "UPDATES")
		want := 1 + c.rows
		if c.h >= tallH {
			want++
			if got[1] != "" {
				t.Errorf("%+v: %q under the title, want a blank line", c, got[1])
			}
		}
		if c.rows < c.n {
			want++
			if last := got[len(got)-1]; last != "<dim>+4 more" {
				t.Errorf("%+v: last line %q", c, last)
			}
		}
		if len(got) != want {
			t.Errorf("%+v: %d lines, want %d", c, len(got), want)
		}
		if n := len(slices.DeleteFunc(m.overviewRows(), func(r ovRow) bool { return !strings.HasPrefix(r.id, "update:") })); n != c.rows {
			t.Errorf("%+v: %d selectable rows, want %d", c, n, c.rows)
		}
		// What View draws is what the rows' lines say.
		b := m.overviewBlock(88)
		if len(b.lines) != m.overviewLen() {
			t.Errorf("%+v: %d lines drawn, overviewLen %d", c, len(b.lines), m.overviewLen())
		}
	}
}

// TestUpdatesHostNames: with several daemons an update names its host as the other
// sections do.
func TestUpdatesHostNames(t *testing.T) {
	m := daemonsModel(t)
	b := testBackend(m)
	for i := range b.Apps {
		b.Apps[i].Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1", Current: "1", Latest: "2"}}
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantDrawn(t, "updates", attnLines(t, m, 140, "UPDATES")[2:], []string{
		"<info>^ <text+>blog  <dim>lakeside/demo  <soft>nginx  <info>1 → 2",
		"<info>^ <text+>blog  <dim>seashore       <soft>nginx  <info>1 → 2"})
}

// TestOverviewRowsAreWhereDrawn: the lines the cursor and the scroll count with
// are those the rows are drawn on.
func TestOverviewRowsAreWhereDrawn(t *testing.T) {
	for i, m := range []Model{ovManyModel(t, 160, 40), ovManyModel(t, 160, 87), attnModel(t, 160, 40), attnModel(t, 160, 87)} {
		h := fmt.Sprint(i, ", ", m.height)
		b := m.overviewBlock(120)
		rows := m.overviewRows()
		if len(rows) != len(b.hits) || len(b.lines) != m.overviewLen() {
			t.Fatalf("model %s: %d rows, %d hits; %d lines, overviewLen %d", h, len(rows), len(b.hits), len(b.lines), m.overviewLen())
		}
		seen := map[string]bool{}
		for i, r := range rows {
			if hh := b.hits[i]; hh.id != "ov:"+r.id || hh.y != r.line || hh.y+hh.h-1 != r.last || seen[r.id] {
				t.Errorf("model %s: row %+v, drawn %+v, seen %v", h, r, hh, seen[r.id])
			}
			seen[r.id] = true
		}
	}
}

// startModel is a session of the backend up to its first snapshot, with msgs
// before it.
func startModel(t *testing.T, b *fake.Backend, w, h int, msgs ...tea.Msg) Model {
	t.Helper()
	m := New(b, context.Background(), Options{Theme: "macchiato", Icons: "unicode"})
	m.now = func() time.Time { return goldenNow }
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	for _, msg := range msgs {
		m = mustUpdate(t, m, msg)
	}
	return mustUpdate(t, m, readMsg{})
}

// TestStartFocus: a session starts on the first problem, if the first snapshot
// has one and nothing was pressed yet; later snapshots never move the focus.
func TestStartFocus(t *testing.T) {
	m := startModel(t, attnBackend(), 120, 40)
	if m.focus != focusMain {
		t.Fatalf("problems: focus %v, want main", m.focus)
	}
	wantSelected(t, "problems", m, "ov:problem:host:edge")

	wellB := func() *fake.Backend { return testBackend(newTestModel(t)) }
	m = startModel(t, wellB(), 120, 40)
	if m.focus != focusSidebar {
		t.Errorf("no problem: focus %v, want APPS", m.focus)
	}
	testBackend(m).Apps[0].Health = model.HealthDegraded
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.focus != focusSidebar || len(ovHits(m)) == 0 || ovHits(m)[0] != "ov:problem:app:blog" {
		t.Errorf("a problem that came later: focus %v, rows %v", m.focus, ovHits(m))
	}

	for name, msg := range map[string]tea.Msg{"key": runeKey('x'), "click": tea.MouseClickMsg(tea.Mouse{Button: tea.MouseLeft, X: 50, Y: 10}),
		"wheel": tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 50, Y: 10}), "paste": tea.PasteMsg{Content: "x"}} {
		if m = startModel(t, attnBackend(), 120, 40, msg); m.focus != focusSidebar {
			t.Errorf("a %s before the first snapshot: focus %v, want APPS", name, m.focus)
		}
	}
	if m = startModel(t, attnBackend(), 60, 24); m.focus != focusSidebar {
		t.Errorf("narrow: focus %v, want APPS", m.focus)
	}
	if m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40}); m.focus != focusSidebar {
		t.Errorf("widened later: focus %v, want APPS", m.focus)
	}

	// An embedded controller starts with no app reconciled: that is no data yet,
	// and the apps still waiting are not a problem to start on.
	b := wellB()
	apps := b.Apps
	b.Apps, b.Unreconciled = nil, 2
	m = startModel(t, b, 120, 40)
	b.Apps, b.Unreconciled = apps[:1], 1
	waiting := mustUpdate(t, m, tickMsg(goldenNow))
	if m.focus != focusSidebar || waiting.focus != focusSidebar {
		t.Errorf("apps waiting for their first pass: focus %v then %v, want APPS", m.focus, waiting.focus)
	}
	b.Apps = attnBackend().Apps
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.focus != focusMain {
		t.Errorf("the first statuses have problems: focus %v, want main", m.focus)
	}
	wantSelected(t, "the first statuses", m, "ov:problem:app:failed")
}

// TestStartWaitsForAProblem: at an embedded start the apps get their first pass one
// by one. The first to finish does not decide the start; a real problem does, or
// the end of the wait, or the user.
func TestStartWaitsForAProblem(t *testing.T) {
	app := func(name string) model.AppStatus {
		return model.AppStatus{App: name, Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}
	}
	good, quiet, bad := app("good"), app("quiet"), app("bad")
	quiet.Paused, bad.Sync = true, model.SyncError
	hosts := []model.HostPill{{Name: "demo"}}
	// waiting is a session with two of three apps in, and one a mere note.
	waiting := func() Model {
		b := fake.New(hosts, nil)
		b.Unreconciled = 3
		m := startModel(t, b, 120, 40)
		b.Apps, b.Unreconciled = []model.AppStatus{good, quiet}, 1
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if m.focus != focusSidebar || m.started || m.ovSel != "" {
			t.Fatalf("still waiting: focus %v, started %v, row %q", m.focus, m.started, m.ovSel)
		}
		return m
	}
	last := func(m Model, st model.AppStatus) Model {
		b := testBackend(m)
		b.Apps, b.Unreconciled = []model.AppStatus{good, quiet, st}, 0
		return mustUpdate(t, m, tickMsg(goldenNow))
	}

	m := last(waiting(), bad)
	if m.focus != focusMain {
		t.Errorf("the last app failed: focus %v, want main", m.focus)
	}
	wantSelected(t, "the last app failed", m, "ov:problem:app:bad")
	m = last(waiting(), app("fine"))
	if m.focus != focusMain {
		t.Errorf("only a note at the end: focus %v, want main", m.focus)
	}
	wantSelected(t, "only a note at the end", m, "ov:problem:app:quiet")

	// tab during the wait selects the first row at once.
	m = pressKeys(t, waiting(), "tab")
	wantSelected(t, "tab", m, "ov:problem:app:quiet")
	// A key settles it for APPS; tab selects the first row of that moment, not of
	// the wait.
	m = last(pressKeys(t, waiting(), "z"), bad)
	if m.focus != focusSidebar {
		t.Errorf("a key during the wait: focus %v, want APPS", m.focus)
	}
	wantSelected(t, "tab later", pressKeys(t, m, "tab"), "ov:problem:app:bad")

	// A host that is down is a problem with no app read.
	b := fake.New([]model.HostPill{{Name: "demo", Unreachable: true}}, nil)
	b.Unreconciled = 2
	m = startModel(t, b, 120, 40)
	if m.focus != focusMain {
		t.Errorf("a host down and no app: focus %v, want main", m.focus)
	}
	wantSelected(t, "a host down", m, "ov:problem:host:demo")

	// An empty snapshot decides nothing.
	b = fake.New(nil, nil)
	m = startModel(t, b, 120, 40)
	b.Hosts, b.Apps = hosts, []model.AppStatus{bad}
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.focus != focusMain {
		t.Errorf("after an empty snapshot: focus %v, want main", m.focus)
	}
}

// TestOverviewKeysActOnTheRow: s, r, a and P act on the app of the Overview's
// row, not on the sidebar's, also when a snapshot reorders the problems in
// between; with the row gone they act on nothing.
func TestOverviewKeysActOnTheRow(t *testing.T) {
	const app = "manual"
	at := func(id string) Model {
		m := attnModel(t, 160, 87)
		b := testBackend(m)
		b.Apps[7].Updates = []model.ServiceUpdate{{Service: "web", Current: "1", Latest: "2"}}
		b.Apps[2].Updates = b.Apps[7].Updates
		b.Apps[2].Live = []model.Container{{Name: "manual-web-1", Service: "web", State: "running"}}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.cursor = slices.IndexFunc(m.sidebarRows(), func(r sideRow) bool { return r.app == "failed" })
		m.anchorCursor()
		m.focus = focusMain
		for range 60 {
			if m.ovSel == id {
				break
			}
			m = pressKeys(t, m, "j")
		}
		wantSelected(t, "on the row", m, "ov:"+id)
		// Another app becomes the worst.
		b.Apps[0].Sync = model.SyncError
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	for _, id := range []string{"problem:app:" + app, "update:" + app + ":web", "app:" + app} {
		for k, verb := range map[string]string{"s": "sync", "r": "refresh", "P": "pause-reconcile"} {
			m := pressKeys(t, at(id), k)
			if len(m.ops) != 1 || m.ops[0].app != app || m.ops[0].verb != verb {
				t.Errorf("%s, %s: operations %+v, want one %s of %s", id, k, m.ops, verb, app)
			}
		}
		m := pressKeys(t, at(id), "a")
		if !m.actionsOpen || m.actionsFor != app || !strings.Contains(dashText(m), app) {
			t.Fatalf("%s, a: open %v for %q", id, m.actionsOpen, m.actionsFor)
		}
		if m = pressKeys(t, m, "s"); m.confirm == nil || m.confirm.app != app {
			t.Fatalf("%s, stop: confirm %+v", id, m.confirm)
		}
		if m = pressKeys(t, m, "y"); !slices.Equal(testBackend(m).LifecycleCalls, []string{app + ":stop"}) {
			t.Errorf("%s, stop: calls %v", id, testBackend(m).LifecycleCalls)
		}
	}

	m := at("problem:app:" + app)
	b := testBackend(m)
	b.Apps = slices.Delete(b.Apps, 2, 3)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	wantSelected(t, "gone", m)
	if m = pressKeys(t, m, "s", "r", "a", "P"); len(m.ops) != 0 || m.actionsOpen {
		t.Errorf("the row is gone: operations %+v, actions open %v", m.ops, m.actionsOpen)
	}
	// Nor on a row that is no app's.
	m.ovSel = "host:demo"
	if m = pressKeys(t, m, "s", "r", "a", "P"); len(m.ops) != 0 || m.actionsOpen {
		t.Errorf("a host's row: operations %+v, actions open %v", m.ops, m.actionsOpen)
	}
}

// TestOverviewHidesSidebarKeys: with the Overview focused the sidebar's selection
// is not on show, so the keys that act on it do nothing, and a tab key opens the
// tab of the row's app.
func TestOverviewHidesSidebarKeys(t *testing.T) {
	at := func(app string, row int) Model {
		m := goldenModel(t, 160, 60)
		goldenDraftFixture(testBackend(m), false)
		goldenPreviewFixture(testBackend(m))
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.cursor = slices.IndexFunc(m.sidebarRows(), func(r sideRow) bool { return r.app == app })
		m.anchorCursor()
		m.focus = focusMain
		rows := m.overviewRows()
		m.ovSel, m.ovIdx = rows[row].id, row
		return m
	}
	for app, keys := range map[string]string{"shop": "XiAFW", "ledger": "eSBARDXi", "blog-feature-x": "EDXi"} {
		for _, k := range keys {
			m := pressKeys(t, at(app, 0), string(k))
			if m.draftUI != nil || len(m.ops) != 0 || !m.dash {
				t.Errorf("%c with %s in the sidebar: dialog %+v, operations %+v, dash %v", k, app, m.draftUI, m.ops, m.dash)
			}
		}
	}
	for k, tab := range map[string]mainTab{"1": tabDetail, "3": tabDiff, "4": tabHost, "6": tabCompose} {
		if m := pressKeys(t, at("gitea", 0), k); m.selectedApp() != "blog" || sectionTab(m) != tab || m.dash {
			t.Errorf("%s on blog's row: app %q, tab %v, dash %v", k, m.selectedApp(), m.tab, m.dash)
		}
	}
	if m := pressKeys(t, at("gitea", 0), "2"); m.selectedApp() != "blog" || m.focus != focusActivity || !m.appSide() {
		t.Errorf("2 on blog's row: app %q, focus %v, tab %v", m.selectedApp(), m.focus, m.tab)
	}
	m := mustClickHit(t, at("gitea", 0), "host:demo")
	if m.focus != focusSidebar || m.selectedHost() != "demo" {
		t.Errorf("a click on a host's header: focus %v, host %q", m.focus, m.selectedHost())
	}
}

// TestOverviewTabKeysWithoutApp: on a host's row 4 opens that host's Host tab, not
// the one of the sidebar's app, and the other tab keys do nothing. With no row, or
// one that is nobody's, none does. 5 is no app's and always opens.
func TestOverviewTabKeysWithoutApp(t *testing.T) {
	for _, c := range []struct{ id, host string }{
		{"problem:host:edge", "edge"}, {"host:edge", "edge"}, {"problem:orphans:edge", "edge"},
		{"problem:scan", ""}, {unreconciledID, ""}, {"problem:app:vanished", ""},
	} {
		for _, k := range []string{"1", "2", "3", "4", "5", "6"} {
			m := attnModel(t, 160, 87)
			m.selectApp("failed")
			m.dash, m.focus, m.ovSel = true, focusMain, c.id
			m.collapsed["edge"] = true
			got := pressKeys(t, m, k)
			switch {
			case k == "5":
				if got.dash || got.tab != tabOps {
					t.Errorf("5 on %s: dash %v, tab %v", c.id, got.dash, got.tab)
				}
			case k == "4" && c.host != "":
				if got.dash || got.tab != tabHost || got.selectedHost() != c.host || got.focus != focusMain {
					t.Errorf("4 on %s: dash %v, tab %v, host %q, focus %v", c.id, got.dash, got.tab, got.selectedHost(), got.focus)
				}
			case !got.dash || got.tab != m.tab || got.selectedApp() != "failed":
				t.Errorf("%s on %s: dash %v, tab %v, app %q; want nothing", k, c.id, got.dash, got.tab, got.selectedApp())
			}
		}
	}
}

// TestDockerViewHidesTheOverviewRow: over the Docker view the Overview's row is not
// on show, so it is no command's app.
func TestDockerViewHidesTheOverviewRow(t *testing.T) {
	m := onMain(goldenModel(t, 120, 40))
	if got := m.actionable(); got != "blog" {
		t.Fatalf("on the Overview the app is %q, want blog", got)
	}
	if m = pressKeys(t, m, "d"); !m.docker || m.actionable() != "" {
		t.Errorf("Docker view %v, app %q, want none", m.docker, m.actionable())
	}
}

// TestClickDraftOrPreviewRow: a click on a draft's or a preview's sidebar row opens
// its own page, not the page of the app the cursor was on.
func TestClickDraftOrPreviewRow(t *testing.T) {
	for app, title := range map[string]string{"ledger": "ledger  draft", "blog-feature-x": "blog / feature/x  preview"} {
		m := goldenModel(t, 160, 60)
		goldenDraftFixture(testBackend(m), false)
		goldenPreviewFixture(testBackend(m))
		m = onMain(mustUpdate(t, m, tickMsg(goldenNow)))
		m = mustClickHit(t, m, "app:"+app)
		if m.selectedApp() != app || m.dash || m.tab != tabDetail {
			t.Fatalf("%s: app %q, dash %v, tab %v", app, m.selectedApp(), m.dash, m.tab)
		}
		if !strings.Contains(dashText(m), "─ demo / "+title+" ─") {
			t.Errorf("%s: the page does not name it:\n%s", app, dashText(m))
		}
		if m = pressKeys(t, m, "s"); len(m.ops) != 1 || m.ops[0].app != app {
			t.Errorf("%s, s: operations %+v", app, m.ops)
		}
	}
}

// TestOverviewArrowsSwitchScreens: ←/→ work from the Overview, and go on working.
func TestOverviewArrowsSwitchScreens(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "tab", "right")
	if m.screen != "demo" || m.focus != focusSidebar {
		t.Fatalf("→: screen %q, focus %v", m.screen, m.focus)
	}
	if m = pressKeys(t, m, "right"); m.screen != "seashore" {
		t.Errorf("→ again: screen %q", m.screen)
	}
	if m = pressKeys(t, goldenModel(t, 120, 32), "tab", "left"); m.screen != "seashore" || m.focus != focusSidebar {
		t.Errorf("←: screen %q, focus %v", m.screen, m.focus)
	}
	// A narrow screen shows one panel: it stays the one on show.
	if m = pressKeys(t, onMain(goldenModel(t, 60, 24)), "right"); m.screen != "demo" || m.focus != focusMain {
		t.Errorf("→ when narrow: screen %q, focus %v", m.screen, m.focus)
	}
	if m = mustClickHit(t, onMain(daemonsModel(t)), "daemon:lakeside"); m.focus != focusSidebar {
		t.Errorf("a click on a daemon's header: focus %v, want APPS", m.focus)
	}
}

// TestOpenOrphansUnfoldsTheDaemon: a host's orphans open on its page, with the sidebar on that
// host, though a filter or a folded daemon hid it.
func TestOpenOrphansUnfoldsTheDaemon(t *testing.T) {
	m := mustUpdate(t, daemonsModel(t), tea.WindowSizeMsg{Width: 160, Height: 40}) // a taller Overview is filtered too
	m.orphans = []model.Orphan{{Host: "lakeside/edge", Name: "a"}}
	m.filter.SetValue("seashore")
	m.collapsed["lakeside"] = true
	m = mustClickHit(t, m, "ov:problem:orphans:lakeside/edge")
	if !m.hostShown() || m.query() != "" || m.selectedHost() != "lakeside/edge" {
		t.Errorf("tab %v, filter %q, host %q", m.tab, m.query(), m.selectedHost())
	}
}

// TestOpenAttentionRow: what enter opens for each kind of row.
func TestOpenAttentionRow(t *testing.T) {
	for _, c := range []struct {
		id, screen, app string
		tab             mainTab
		dash            bool
		focus           focus
	}{
		{"problem:app:pending", "", "pending", tabDiff, false, focusMain},
		{"problem:app:manual", "", "manual", tabDiff, false, focusMain},
		{"problem:app:failed", "", "failed", tabDetail, false, focusMain},
		{"problem:app:hurt", "", "hurt", tabDetail, false, focusMain},
		{"problem:app:paused", "", "paused", tabDetail, false, focusMain},
		{"problem:app:warned", "", "warned", tabDetail, false, focusMain},
		{"problem:host:edge", "", "down1", tabHost, false, focusMain},
		{"problem:orphans:edge", "", "down1", tabHost, false, focusMain},
		{"problem:scan", "", "", tabOrphans, false, focusMain},
		{"problem:unreconciled", "", "warned", tabDetail, true, focusMain},
		{"update:failed:web", "", "failed", tabDetail, false, focusMain},
	} {
		m := attnModel(t, 160, 87)
		testBackend(m).Apps[8].Updates = []model.ServiceUpdate{{Service: "web", Current: "1", Latest: "2"}}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.collapsed["demo"] = true
		m.focus = focusMain
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.ovSel = c.id
		if got := m.enterDoes(); (got == "open") == c.dash {
			t.Errorf("%s: the bar says enter does %q", c.id, got)
		}
		m = pressKeys(t, m, "enter")
		if m.screen != c.screen || m.selectedApp() != c.app || sectionTab(m) != c.tab || m.dash != c.dash || m.focus != c.focus {
			t.Errorf("%s: screen %q, app %q, tab %v, dash %v, focus %v", c.id, m.screen, m.selectedApp(), m.tab, m.dash, m.focus)
		}
		if c.tab == tabHost && m.selectedHost() != "edge" {
			t.Errorf("%s: host %q", c.id, m.selectedHost())
		}
	}
}

// TestOpenAppOfALostHost: an app whose host left the config is in no table and no
// sidebar row. It is listed, and opening it says why it cannot be shown.
func TestOpenAppOfALostHost(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo"}}, []model.AppStatus{{App: "blog", Host: "demo"},
		{App: "lost", Host: "gone", Sync: model.SyncError, Error: "unknown host gone"}})
	m := overviewModel(t, 160, 40, b) // a taller Overview is filtered too
	m.filter.SetValue("blog")
	m.focus = focusMain
	wantSelected(t, "listed", m, "ov:problem:app:lost")
	for _, k := range []string{"enter", "3"} {
		got := pressKeys(t, m, k)
		if !got.dash || got.query() != "blog" || !strings.Contains(stripANSI(got.msg), "lost: unknown host gone") {
			t.Errorf("%s: dash %v, filter %q, message %q", k, got.dash, got.query(), got.msg)
		}
	}
	if m = pressKeys(t, m, "s"); len(m.ops) != 1 || m.ops[0].app != "lost" {
		t.Errorf("s: operations %+v", m.ops)
	}
}

// TestOpenHostWithoutApps: a host with no app shows its own
// page with no app selected, so no key acts on another host's app.
func TestOpenHostWithoutApps(t *testing.T) {
	m := daemonsModel(t)
	m = mustClickHit(t, m, "ov:host:lakeside/edge")
	check := func(what string) {
		t.Helper()
		if m.screen != "" || m.selectedApp() != "" || m.selectedHost() != "lakeside/edge" || m.tab != tabHost {
			t.Errorf("%s: screen %q, app %q, host %q, tab %v", what, m.screen, m.selectedApp(), m.selectedHost(), m.tab)
		}
	}
	check("opened")
	m = mustUpdate(t, m, tickMsg(goldenNow))
	check("after a snapshot")
	m = pressKeys(t, m, "s", "r", "a", "P", "X", "i", "A", "enter")
	check("after the app keys")
	if len(m.ops) != 0 || m.actionsOpen || m.draftUI != nil {
		t.Errorf("a key acted: operations %+v, actions %v, dialog %+v", m.ops, m.actionsOpen, m.draftUI)
	}
	if got := m.moveDoes(); got != "" {
		t.Errorf("j/k: %q, want nothing to move to", got)
	}
	m = pressKeys(t, m, "j")
	check("after j")
}

// TestOpenHostNamesIt: with one daemon too, a host without apps opens on its own
// page, by enter on either of its rows, and so does one with only a draft.
func TestOpenHostNamesIt(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}, {Name: "bare", Transport: "ssh", Unreachable: true}, {Name: "attic", Transport: "tcp"}},
		[]model.AppStatus{{App: "blog", Host: "demo"}, {App: "ledger", Host: "attic"}})
	b.Drafts = []model.DraftInfo{{Name: "ledger", Host: "attic"}}
	for _, w := range []int{120, 60} {
		for _, id := range []string{"problem:host:bare", "host:bare"} {
			m := onMain(overviewModel(t, w, 40, b))
			m.ovSel = id
			m = pressKeys(t, m, "enter")
			text := dashText(m)
			if m.screen != "" || m.selectedHost() != "bare" || m.tab != tabHost || m.selectedApp() != "" || !strings.Contains(text, "─ "+m.icons.Host+" bare ─") ||
				!strings.Contains(rowWith(strings.Split(text, "\n"), "reached by"), "ssh") {
				t.Errorf("%d wide, %s: screen %q, tab %v, app %q\n%s", w, id, m.screen, m.tab, m.selectedApp(), text)
			}
			if m = pressKeys(t, m, "s", "r", "a", "P"); len(m.ops) != 0 || m.actionsOpen {
				t.Errorf("%s: a key acted: %+v", id, m.ops)
			}
		}
	}
	if m := mustClickHit(t, overviewModel(t, 120, 40, b), "ov:host:attic"); m.selectedHost() != "attic" || !m.hostShown() {
		t.Errorf("a host with a draft: host %q, tab %v", m.selectedHost(), m.tab)
	}

	m := daemonsModel(t)
	d := testBackend(m)
	d.Hosts[1].Transport = "tcp"
	d.Apps = append(d.Apps, model.AppStatus{App: "lakeside/ledger", Host: "lakeside/edge"})
	d.Drafts = []model.DraftInfo{{Name: "lakeside/ledger", Host: "lakeside/edge"}}
	if got := mustClickHit(t, mustUpdate(t, m, tickMsg(goldenNow)), "ov:host:lakeside/edge"); got.selectedHost() != "lakeside/edge" || !got.hostShown() {
		t.Errorf("several daemons, a host with a draft: host %q", got.selectedHost())
	}
	d.Apps, d.Drafts = d.Apps[:2], nil
	text := dashText(mustClickHit(t, mustUpdate(t, m, tickMsg(goldenNow)), "ov:host:lakeside/edge"))
	if !strings.Contains(text, " edge · lakeside ─") || !strings.Contains(rowWith(strings.Split(text, "\n"), "reached by"), "tcp") {
		t.Errorf("several daemons:\n%s", text)
	}
}

// TestLostHostSelectsNothing: when the host of the selected row leaves the config,
// no other app gets the selection and no key acts, wherever the row was.
func TestLostHostSelectsNothing(t *testing.T) {
	onRow := func(m Model, row sideRow) Model {
		m.cursor = slices.Index(m.sidebarRows(), row)
		m.anchorCursor()
		m.dash = false
		return m
	}
	for name, start := range map[string]func() Model{
		"app": func() Model {
			return onRow(goldenModel(t, 120, 40), sideRow{kind: rowApp, host: "seashore", app: "gitea"})
		},
		"app, in main": func() Model {
			return onMain(onRow(goldenModel(t, 120, 40), sideRow{kind: rowApp, host: "seashore", app: "gitea"}))
		},
		"header": func() Model { return onRow(goldenModel(t, 120, 40), sideRow{kind: rowHost, host: "seashore"}) },
		"screen": func() Model { m := goldenModel(t, 120, 40); m.setScreen("seashore"); return onMain(m) },
	} {
		for _, listed := range []bool{true, false} { // the app may stay, with an error, or go too
			m := start()
			m.ovSel = "problem:app:blog" // the Overview's row, for when its screen comes back
			if m.selectedApp() != "gitea" {
				t.Fatalf("%s: app %q selected, want gitea", name, m.selectedApp())
			}
			b := testBackend(m)
			b.Hosts = b.Hosts[:1]
			b.Apps[2].Sync, b.Apps[2].Error = model.SyncError, "unknown host seashore"
			if !listed {
				b.Apps = b.Apps[:2]
			}
			m = mustUpdate(t, m, tickMsg(goldenNow))
			if m.cursor != -1 || m.selectedApp() != "" || m.selectedHost() != "" || m.screen != "" {
				t.Errorf("%s, listed %v: cursor %d, app %q, host %q, screen %q", name, listed, m.cursor, m.selectedApp(), m.selectedHost(), m.screen)
			}
			m = pressKeys(t, m, "s", "r", "a", "P", "X", "i", "A")
			if len(m.ops) != 0 || m.actionsOpen || m.draftUI != nil {
				t.Errorf("%s, listed %v: a key acted: operations %+v, actions %v, dialog %+v", name, listed, m.ops, m.actionsOpen, m.draftUI)
			}
		}
	}

	// The Host tab of a host opened with no row of its own goes with it.
	m := mustClickHit(t, daemonsModel(t), "ov:host:lakeside/edge")
	b := testBackend(m)
	b.Hosts = slices.Delete(b.Hosts, 1, 2)
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.selectedHost() != "" || m.selectedApp() != "" {
		t.Errorf("an opened host left: host %q, app %q", m.selectedHost(), m.selectedApp())
	}
}

// TestAttentionLongTextAndMany: on a small terminal the selected item stays in
// view and every line has the panel's width, whatever the texts.
func TestAttentionLongTextAndMany(t *testing.T) {
	var apps []model.AppStatus
	for i := range 20 {
		apps = append(apps, model.AppStatus{App: fmt.Sprintf("%02d-%s", i, strings.Repeat("ledger", 8)), Host: strings.Repeat("lake", 10),
			Sync: model.SyncError, Error: strings.Repeat("pull failed\n", 60)})
	}
	for _, size := range [][2]int{{80, 24}, {120, 50}, {40, 60}} {
		m := overviewModel(t, size[0], size[1], fake.New([]model.HostPill{{Name: apps[0].Host}}, apps))
		m.focus = focusMain
		for i := range 20 {
			wantSelected(t, fmt.Sprint(size, " going down"), m, "ov:problem:app:"+apps[i].App)
			h := hitOf(t, m, "ov:problem:app:"+apps[i].App)
			if want := map[bool]int{false: 1, true: 2}[size[1] >= tallH]; h.h != want {
				t.Fatalf("%v: item %d shows %d lines, want %d", size, i, h.h, want)
			}
			if i < 19 {
				m = pressKeys(t, m, "j")
			}
		}
		for i, ln := range viewLines(m) {
			if got := ansi.StringWidth(ln); got != size[0] {
				t.Errorf("%v: line %d is %d cells", size, i, got)
			}
		}
		if got := stripANSI(strings.Join(m.overviewBlock(m.bodyWidth()).lines, "\n")); !strings.Contains(got, "sync fail") {
			t.Errorf("%v: the names leave no room for the reason", size)
		}
		for range 19 {
			m = pressKeys(t, m, "k")
		}
		if m.mainOffset() != 0 {
			t.Errorf("%v: back on the first item the body is at %d", size, m.mainOffset())
		}
	}
}

// TestPreviewOpensUnderAFilter: a filter that matches no app leaves the previews
// listed, so a click on one opens it.
func TestPreviewOpensUnderAFilter(t *testing.T) {
	m := goldenModel(t, 160, 60)
	goldenPreviewFixture(testBackend(m))
	m = onMain(mustUpdate(t, m, tickMsg(goldenNow)))
	m.filter.SetValue("no such app")
	if !m.noAppMatch() {
		t.Fatal("the filter matches an app")
	}
	if m = mustClickHit(t, m, "app:blog-feature-x"); m.selectedApp() != "blog-feature-x" {
		t.Errorf("app %q selected, want the preview", m.selectedApp())
	}
	m.cursor = 0
	m.anchorCursor()
	if m.selectedApp() != "" {
		t.Errorf("a header with every app hidden selects %q", m.selectedApp())
	}
}

// TestEventClickSelectsItsApp: a click on an event never leaves another app
// selected, though the event's app is folded, filtered out or gone. On one page the
// Overview stays open, as the app's page has no EVENTS.
func TestEventClickSelectsItsApp(t *testing.T) {
	for name, c := range map[string]struct {
		hide func(m *Model)
		want string
	}{
		"folded":   {func(m *Model) { m.collapsed["demo"] = true }, "blog"},
		"filtered": {func(m *Model) { m.filter.SetValue("gitea") }, "blog"},
		"gone": {func(m *Model) {
			m.snap.Apps = slices.DeleteFunc(slices.Clone(m.snap.Apps), func(a model.AppStatus) bool { return a.App == "blog" })
			m.rows = nil
		}, ""},
	} {
		for _, h := range []int{40, 60} {
			m := goldenModel(t, 160, h)
			if !m.selectApp("gitea") {
				t.Fatal("no gitea row")
			}
			m.dash = h == 60
			c.hide(&m)
			id := ""
			for _, ev := range m.visibleEvents() {
				if ev.App == "blog" {
					id = eventHitID(ev)
				}
			}
			m = mustClickHit(t, m, id)
			if m.selectedApp() != c.want || m.focus != focusEvents || m.evCursor != m.eventRowOf(id) || m.dash != (h == 60) {
				t.Errorf("%s at %d: app %q, focus %v, event row %d; want %q on row %d", name, h, m.selectedApp(), m.focus, m.evCursor, c.want, m.eventRowOf(id))
			}
		}
	}
}

// TestOrphansOfALostHost: the orphans of a host that left the config select
// nothing, so key 4 shows no other host.
func TestOrphansOfALostHost(t *testing.T) {
	m := onMain(goldenModel(t, 160, 60))
	m.orphans = []model.Orphan{{Host: "gone", Name: "a"}}
	m.ovSel = "problem:orphans:gone"
	m = pressKeys(t, m, "4")
	if m.selectedApp() != "" || m.selectedHost() != "" {
		t.Errorf("app %q, host %q selected", m.selectedApp(), m.selectedHost())
	}
}

// TestCheckFailed: a check that failed is not called a sync, and the app is one item, not
// one more as "not reconciled yet"; a sync that failed after it is called a sync.
func TestCheckFailed(t *testing.T) {
	bad := model.AppStatus{App: "bad", Host: "demo", Sync: model.SyncError, Error: "no VER", LastSync: goldenNow}
	b := fake.New([]model.HostPill{{Name: "demo"}}, []model.AppStatus{bad})
	b.Unreconciled = 1
	ev := func(action string, ago time.Duration) model.Event {
		return model.Event{App: "bad", Action: action, Result: "Error", Summary: "no VER", Time: goldenNow.Add(-ago)}
	}
	m := overviewModel(t, 154, 87, b)
	for _, c := range []struct {
		events []model.Event
		want   string
	}{
		{[]model.Event{ev("check", 0), ev("sync", time.Minute)}, "check failed"},
		{[]model.Event{ev("sync", 0), ev("check", time.Minute)}, "sync failed"},
		{nil, "sync failed"},
	} {
		m.events = c.events
		ps := m.problems(m.overviewHosts())
		if len(ps) != 1 || !strings.HasPrefix(ps[0].head, c.want) {
			t.Errorf("problems %+v, want one, %s", ps, c.want)
		}
	}
}
