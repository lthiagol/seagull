package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// filterModel is a 120x40 model over the given apps, on hosts demo and
// seashore.
func filterModel(t *testing.T, apps ...model.AppStatus) Model {
	t.Helper()
	hosts := []model.HostPill{{Name: "demo", Transport: "mem"}, {Name: "seashore", Transport: "ssh"}}
	m := New(fake.New(hosts, apps), context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	return mustUpdate(t, m, tickMsg(time.Now()))
}

// filterApps is a mix for the status chips: blog has a change to apply, shop is
// paused, gitea has a sync error and a newer image on the other host.
func filterApps() []model.AppStatus {
	return []model.AppStatus{
		{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthMissing, Diff: diffOf(1)},
		{App: "shop", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy, Paused: true},
		{App: "gitea", Host: "seashore", AutoSync: true, Sync: model.SyncError, Health: model.HealthHealthy,
			Updates: []model.ServiceUpdate{{Service: "web", Latest: "2"}}},
	}
}

// TestFilterFuzzyRanksMatches: the text narrows APPS to fuzzy matches, best
// first: a prefix, then a word start, ties by name.
func TestFilterFuzzyRanksMatches(t *testing.T) {
	m := filterModel(t,
		model.AppStatus{App: "api-blog", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "blogger", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "blog", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "shop", Host: "demo", Sync: model.SyncSynced},
	)
	m = pressKeys(t, m, "/", "b", "l", "o", "g")
	apps, _ := appRows(m)
	if want := []string{"blog", "blogger", "api-blog"}; !sameNames(apps, want) {
		t.Errorf("filtered apps = %v, want %v", apps, want)
	}

	m = filterModel(t,
		model.AppStatus{App: "zeta-x", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "alpha-x", Host: "demo", Sync: model.SyncSynced},
	)
	m = pressKeys(t, m, "/", "x")
	if apps, _ := appRows(m); !sameNames(apps, []string{"alpha-x", "zeta-x"}) {
		t.Errorf("equal matches should sort by name: %v", apps)
	}
}

// TestFilterMatchesHostName: an app also shows when its host name matches,
// and a host with no match loses its header.
func TestFilterMatchesHostName(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = pressKeys(t, m, "/", "s", "e", "a")
	apps, headers := appRows(m)
	if !sameNames(apps, []string{"gitea"}) || !headers {
		t.Errorf("seashore filter: apps %v, host headers %v", apps, headers)
	}
	for _, r := range m.sidebarRows() {
		if r.kind == rowHost && r.host == "demo" {
			t.Error("demo header kept although no demo app matches")
		}
	}
}

// TestFilterShowsCollapsedMatches: a match under a collapsed host still shows.
func TestFilterShowsCollapsedMatches(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m.collapsed["demo"] = true
	if apps, _ := appRows(m); len(apps) != 1 {
		t.Fatalf("collapsed demo: apps %v, want only seashore's", apps)
	}
	m.filter.SetValue("blog")
	if apps, _ := appRows(m); !sameNames(apps, []string{"blog"}) {
		t.Errorf("filter under a collapsed host: apps %v, want [blog]", apps)
	}
}

// TestStatusChipsCycle: f steps all → problems → updates → paused → all, and
// each step narrows APPS to its apps.
func TestStatusChipsCycle(t *testing.T) {
	m := filterModel(t, filterApps()...)
	steps := []struct {
		status string
		want   []string
	}{
		{"problems", []string{"blog", "gitea"}},
		{"updates", []string{"gitea"}},
		{"paused", []string{"shop"}},
		{"", []string{"blog", "shop", "gitea"}},
	}
	for _, s := range steps {
		m = pressKeys(t, m, "f")
		if m.status != s.status {
			t.Fatalf("status = %q, want %q", m.status, s.status)
		}
		if apps, _ := appRows(m); !sameNames(apps, s.want) {
			t.Errorf("status %q: apps %v, want %v", s.status, apps, s.want)
		}
	}
}

// TestStatusAndTextCombine: both filters must pass; a filter that hides every
// app clears the selection and says so in APPS.
func TestStatusAndTextCombine(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = pressKeys(t, m, "f", "/", "b")
	if apps, _ := appRows(m); !sameNames(apps, []string{"blog"}) {
		t.Fatalf("problems + b: apps %v, want [blog]", apps)
	}
	m.filter.SetValue("shop")
	if apps, _ := appRows(m); len(apps) != 0 {
		t.Fatalf("problems + shop: apps %v, want none", apps)
	}
	if got := m.selectedApp(); got != "" {
		t.Errorf("selection %q with no app matching, want none", got)
	}
	if !strings.Contains(stripANSI(m.View().Content), "no apps match") {
		t.Error("APPS does not say no apps match")
	}
}

// TestFilterEscClearsTextThenStatus: esc in the input clears the text and
// closes it; the next esc clears the status chip.
func TestFilterEscClearsTextThenStatus(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = pressKeys(t, m, "f", "/", "b")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.filter.Value() != "" || m.filter.Focused() {
		t.Fatalf("esc in the input: text %q focused %v", m.filter.Value(), m.filter.Focused())
	}
	if m.status != "problems" {
		t.Fatalf("esc cleared the status too early: %q", m.status)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.status != "" {
		t.Errorf("second esc: status %q, want cleared", m.status)
	}
}

// TestFilterEnterKeepsFilterAndFocusesApps: enter closes the input, keeps the
// text and moves the focus to APPS.
func TestFilterEnterKeepsFilterAndFocusesApps(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}) // focus MAIN
	m = pressKeys(t, m, "/", "b")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.filter.Focused() || m.filter.Value() != "b" {
		t.Errorf("enter: focused %v text %q, want closed with b", m.filter.Focused(), m.filter.Value())
	}
	if m.focus != focusSidebar {
		t.Errorf("enter: focus %v, want APPS", m.focus)
	}
}

// TestStatusChipClicks: a click on a status chip sets the status; all clears it.
func TestStatusChipClicks(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = pressKeys(t, m, "/") // the chip row shows while the filter is open
	m = mustClickHit(t, m, "filter:paused")
	if m.status != "paused" {
		t.Fatalf("click filter:paused: status %q", m.status)
	}
	if apps, _ := appRows(m); !sameNames(apps, []string{"shop"}) {
		t.Errorf("paused: apps %v, want [shop]", apps)
	}
	m = mustClickHit(t, m, "filter:all")
	if m.status != "" {
		t.Errorf("click filter:all: status %q, want cleared", m.status)
	}
}

// TestStatusChipsRow: the chips draw as the first APPS row while the filter
// is set, the active one solid Accent, on one line where they fit, else on two:
// each keeps its whole label and its click area.
func TestStatusChipsRow(t *testing.T) {
	m := filterModel(t, filterApps()...)
	if strings.Contains(stripANSI(m.View().Content), "all problems updates") {
		t.Fatal("status chips drawn with no filter")
	}
	m = pressKeys(t, m, "f")
	if !strings.Contains(stripANSI(m.View().Content), "all problems updates") {
		t.Error("status chips missing while a status filter is set")
	}
	rl := r(m.opts.Theme)
	for w, want := range map[int][]string{
		60: {" all   problems   updates   paused "}, 27: {"all problems updates paused"},
		24: {"all problems updates", "paused"}, 16: {"all problems", "updates paused"},
	} {
		b := m.statusChips(w)
		var got []string
		for _, ln := range b.lines {
			if n := lipgloss.Width(ln); n != w {
				t.Errorf("a chip row at %d cells is %d wide", w, n)
			}
			got = append(got, strings.TrimRight(stripANSI(ln), " "))
		}
		if w == 60 {
			got[0] += " "
		}
		if !slices.Equal(got, want) {
			t.Errorf("chips at %d cells: %q, want %q", w, got, want)
		}
		for _, h := range b.hits {
			label := strings.TrimSpace(ansi.Cut(stripANSI(b.lines[h.y]), h.x, h.x+h.w))
			if "filter:"+label != h.id {
				t.Errorf("at %d cells the click area %s is on %q", w, h.id, label)
			}
		}
		if len(b.hits) != len(statusFilters) {
			t.Errorf("at %d cells: %d click areas", w, len(b.hits))
		}
	}
	active := lipgloss.NewStyle().Background(rl.Accent).Foreground(rl.Bg).Bold(true).Render(" problems ")
	if !strings.Contains(m.statusChips(60).lines[0], active) {
		t.Error("the active status chip is not a solid Accent chip")
	}
}

// TestFilterChipShowsStatus: the top bar chip names the text and the status.
func TestFilterChipShowsStatus(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m = pressKeys(t, m, "f", "/", "b")
	if row := stripANSI(m.View().Content); !strings.Contains(strings.Split(row, "\n")[0], " b · problems ") {
		t.Errorf("top bar chip misses the filter state: %q", strings.Split(row, "\n")[0])
	}
}

// TestAppNameHighlightsMatch: the matched runes are bold Accent, the rest
// Text, and the name keeps its text.
func TestAppNameHighlightsMatch(t *testing.T) {
	m := filterModel(t, filterApps()...)
	m.filter.SetValue("bg")
	rl := r(m.opts.Theme)
	seg := lipgloss.NewStyle()
	base := seg.Foreground(rl.Text).Bold(false)
	hot := seg.Foreground(rl.Accent).Bold(true)
	got := m.appName("blog", seg, false, rl)
	want := hot.Render("b") + base.Render("l") + base.Render("o") + hot.Render("g")
	if got != want {
		t.Errorf("highlight = %q, want %q", got, want)
	}
	if ansi.Strip(got) != "blog" {
		t.Errorf("highlighted name reads %q", ansi.Strip(got))
	}
	if plain := m.appName("shop", seg, false, rl); plain != base.Render("shop") {
		t.Errorf("unmatched name is not plain: %q", plain)
	}
}

// everyStateBackend has one app in every state, on a host that answers and one
// that does not.
func everyStateBackend() *fake.Backend {
	st := func(app, host string, mod func(a *model.AppStatus)) model.AppStatus {
		a := model.AppStatus{App: app, Host: host, AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}
		mod(&a)
		return a
	}
	up := []model.ServiceUpdate{{Service: "web", Latest: "2"}}
	b := fake.New([]model.HostPill{{Name: "demo"}, {Name: "edge", Unreachable: true}}, []model.AppStatus{
		st("well", "demo", func(*model.AppStatus) {}),
		st("failed", "demo", func(a *model.AppStatus) { a.Sync = model.SyncError }),
		st("hurt", "demo", func(a *model.AppStatus) { a.Health = model.HealthDegraded }),
		st("pending", "demo", func(a *model.AppStatus) { a.Sync, a.Diff = model.SyncOutOfSync, diffOf(1) }),
		st("manual", "demo", func(a *model.AppStatus) { a.Diff, a.AutoSync = diffOf(1), false }),
		st("held", "demo", func(a *model.AppStatus) { a.Diff, a.Paused = diffOf(1), true }),
		st("paused", "demo", func(a *model.AppStatus) { a.Paused = true }),
		st("warned", "demo", func(a *model.AppStatus) { a.Warnings = []string{"x"} }),
		st("busy", "demo", func(a *model.AppStatus) { a.Diff, a.InFlight = diffOf(1), true }),
		st("newer", "demo", func(a *model.AppStatus) { a.Updates = up }),
		st("silent", "edge", func(a *model.AppStatus) { a.Updates = up }),
		st("draft-auto", "demo", func(a *model.AppStatus) { a.Diff = diffOf(1) }),
		st("draft-failed", "demo", func(a *model.AppStatus) { a.Sync = model.SyncError }),
	})
	b.Drafts = []model.DraftInfo{{Name: "draft-auto", Host: "demo"}, {Name: "draft-failed", Host: "demo"}}
	return b
}

// TestStatusOfEveryState: what each status lists. The problems are the apps of
// NEEDS ATTENTION above its notes, those of a host it lists as down, and those
// whose changes are being applied.
func TestStatusOfEveryState(t *testing.T) {
	m := overviewModel(t, 160, 40, everyStateBackend())
	for _, c := range []struct {
		status string
		apps   []string
		drafts []string
	}{
		{"problems", []string{"failed", "hurt", "pending", "manual", "held", "busy", "silent"}, []string{"draft-failed"}},
		{"updates", []string{"newer", "silent"}, nil},
		{"paused", []string{"held", "paused"}, nil},
		{"", []string{"well", "failed", "hurt", "pending", "manual", "held", "paused", "warned", "busy", "newer", "silent"}, []string{"draft-auto", "draft-failed"}},
	} {
		m.setStatus(c.status)
		if apps, _ := appRows(m); !slices.Equal(apps, c.apps) {
			t.Errorf("status %q lists %v, want %v", c.status, apps, c.apps)
		}
		if got := m.hostDrafts("demo"); !slices.Equal(got, c.drafts) {
			t.Errorf("status %q lists the drafts %v, want %v", c.status, got, c.drafts)
		}
	}
}

// filteredText is the main panel's title and the Overview's lines that have text.
func filteredText(m Model) []string {
	out := []string{strings.TrimRight(stripANSI(m.mainPanel(m.mainWidth(), 20).lines[0]), "─╮ ")}
	for _, ln := range m.overviewBlock(m.bodyWidth()).lines {
		if ln = strings.Join(strings.Fields(stripANSI(ln)), " "); ln != "" && !strings.HasPrefix(ln, "─") {
			out = append(out, ln)
		}
	}
	return out
}

// TestFilteredOverview: on a tall terminal a filter leaves only the APPS table on
// the Overview, which says what it matches, ranked as the sidebar; a shorter one
// keeps the page.
func TestFilteredOverview(t *testing.T) {
	at := func(w, h int) Model {
		b := fake.New([]model.HostPill{{Name: "demo"}, {Name: "seashore"}}, []model.AppStatus{
			{App: "api-blog", Host: "demo", Sync: model.SyncError}, {App: "shop", Host: "demo", Paused: true}, {App: "blog", Host: "demo", LastDeploy: goldenNow},
			{App: "blogger", Host: "seashore", Sync: model.SyncError}})
		return overviewModel(t, w, h, b)
	}
	heads := "host app sync health containers last sync auto-sync"
	rest := " ? not checked yet unknown unknown 18:41 off · by hand"
	failed := " ✗ sync failed unknown unknown — off · by hand"
	icon := at(120, 50).icons.Overview
	for _, size := range [][2]int{{310, 87}, {154, 87}} {
		m := pressKeys(t, at(size[0], size[1]), "/")
		title := "╭─ " + icon + " Overview · filtered"
		if got := filteredText(m); got[0] != title || got[1] != "APPS 4" {
			t.Errorf("%v, nothing typed: %q", size, got)
		}
		m = pressKeys(t, m, "b", "l", "o", "g")
		want := []string{title, `APPS 3 matching "blog"`, heads, "demo blog" + rest, "api-blog" + failed, "seashore blogger" + failed}
		if got := filteredText(m); !slices.Equal(got, want) {
			t.Errorf("%v, blog:\n%q\nwant\n%q", size, got, want)
		}
		if view := stripANSI(m.View().Content); !strings.Contains(view, "─ APPS 3 of 4 ─") {
			t.Errorf("%v: the sidebar's title does not count the matches", size)
		}
		m = pressKeys(t, m, "enter", "f")
		// No app on show has a last sync: the column goes.
		less := strings.NewReplacer(" last sync", "", " —", "").Replace
		want = []string{title, `APPS 2 matching "blog" · problems`, less(heads), "demo api-blog" + less(failed), "seashore blogger" + less(failed)}
		if got := filteredText(m); !slices.Equal(got, want) {
			t.Errorf("%v, blog and problems:\n%q\nwant\n%q", size, got, want)
		}
		if got := filteredText(pressKeys(t, m, "f")); !slices.Equal(got, []string{title, `APPS 0 matching "blog" · updates`, "no apps match"}) {
			t.Errorf("%v, no match: %q", size, got)
		}

		m = pressKeys(t, m, "esc")
		if got := filteredText(m); m.query() != "" || got[1] != "APPS 2 problems" {
			t.Errorf("%v, esc: filter %q, %q", size, m.query(), got)
		}
		m = pressKeys(t, m, "esc")
		if got := filteredText(m); m.status != "" || !m.dash || strings.Contains(got[0], "filtered") || got[1] != "NEEDS ATTENTION 3" {
			t.Errorf("%v, esc again: status %q, dash %v, %q", size, m.status, m.dash, got)
		}
		if view := stripANSI(m.View().Content); !strings.Contains(view, "─ APPS 4 ─") {
			t.Errorf("%v: the sidebar's title still counts matches", size)
		}
	}

	m := at(120, 32)
	full := filteredText(m)
	m = pressKeys(t, m, "f", "/", "b", "l", "o", "g")
	if got := filteredText(m); !slices.Equal(got, full) {
		t.Errorf("120x32: the filter changed the page:\n%q\nwant\n%q", got, full)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "─ APPS 2 of 4 ─") {
		t.Error("120x32: the sidebar's title does not count the matches")
	}
}

// TestFilteredOverviewHighlight: the table marks the matched characters as the
// sidebar does, and "no apps match" is Dim.
func TestFilteredOverviewHighlight(t *testing.T) {
	m := goldenModel(t, 154, 87)
	m.filter.SetValue("bg")
	wantCells(t, ovCells(t, m, 120), "app:blog", map[string]string{"app": "<accent+>b<text+>lo<accent+>g"})
	m.filter.SetValue("no such app")
	lines := m.overviewBlock(120).lines
	if got := markColors(t, lines[0]) + "|" + markColors(t, lines[1]); got != `<soft+>APPS 0  <dim>matching "no such app"|<dim>no apps match` {
		t.Errorf("no match: %q", got)
	}
}

// TestFilteredOverviewCursor: a selected row that the filter hides leaves nothing
// selected, and is selected again without the filter; the filtered page starts at
// its top.
func TestFilteredOverviewCursor(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 154, 87), "tab", "j", "j", "j", "j")
	wantSelected(t, "before", m, "ov:app:shop")
	m = pressKeys(t, m, "f")
	wantSelected(t, "hidden", m)
	if got := pressKeys(t, m, "enter", "s", "P"); !got.dash || len(got.ops) != 0 {
		t.Errorf("a key acted with no row selected: dash %v, operations %+v", got.dash, got.ops)
	}
	wantSelected(t, "j", pressKeys(t, m, "j"), "ov:app:blog")
	wantSelected(t, "no filter", pressKeys(t, m, "esc"), "ov:app:shop")

	m = pressKeys(t, goldenModel(t, 154, 87), "tab", "j", "j", "j", "f")
	wantSelected(t, "a problem's app", m, "ov:app:blog")
	m.mainOff, m.mainScope = 9, "dash"
	if m.mainOffset() != 0 {
		t.Errorf("the filtered page starts at line %d", m.mainOffset())
	}
}

// TestFilterIsTypedAtItsEnd: the filter has no caret, as the other fields: the keys that
// would move one do nothing, backspace takes the last character, and a paste goes to the
// end. No key of it starts a command.
func TestFilterIsTypedAtItsEnd(t *testing.T) {
	m := newTestModel(t)
	for _, c := range []struct {
		msg  tea.KeyPressMsg
		want string
	}{
		{runeKey('/'), ""}, {runeKey('a'), "a"}, {runeKey('é'), "aé"}, {runeKey('c'), "aéc"},
		{tea.KeyPressMsg{Code: tea.KeyLeft}, "aéc"}, {tea.KeyPressMsg{Code: tea.KeyHome}, "aéc"}, {runeKey('x'), "aécx"},
		{tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}, "aécx"}, {tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl}, "aécx"},
		{tea.KeyPressMsg{Code: tea.KeyBackspace}, "aéc"}, {tea.KeyPressMsg{Code: tea.KeyBackspace}, "aé"},
		{tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModShift}, "a"}, {tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl}, ""}, {runeKey('a'), "a"}, {runeKey('é'), "aé"},
	} {
		var cmd tea.Cmd
		if m, cmd = m.handleKey(c.msg); m.filter.Value() != c.want || !m.filter.Focused() || cmd != nil {
			t.Fatalf("%s: filter %q, focused %v, a command %v; want %q", c.msg, m.filter.Value(), m.filter.Focused(), cmd != nil, c.want)
		}
	}
	if m = mustUpdate(t, m, tea.PasteMsg{Content: "b\nc"}); m.filter.Value() != "aéb c" {
		t.Errorf("after a paste: %q", m.filter.Value())
	}
}
