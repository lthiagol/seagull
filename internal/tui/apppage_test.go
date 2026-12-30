package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// sectionTab is the tab on show; on one page, the tab whose key stands for the
// section that the page was opened at.
func sectionTab(m Model) mainTab {
	if m.composeOnPage() && m.mainScope == m.mainScopeKey() {
		return m.pageTab
	}
	return m.tab
}

// pageSizes are a size per layout; the first three are the ones with one page.
var pageSizes = [][2]int{{310, 87}, {154, 87}, {120, 50}, {120, 32}, {80, 24}, {60, 24}}

// pageModel is the golden model with blog's page open, main focused, after edit
// has changed blog.
func pageModel(t *testing.T, w, h int, edit func(*model.AppStatus)) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	goldenAppPage(b, "app-syncing")
	if edit != nil {
		edit(&b.Apps[0])
	}
	return pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "enter")
}

// pageLines are the lines of the shown app's whole page, styled.
func pageLines(m Model) []string {
	return m.appPage(m.currentApp(), m.bodyWidth()).body.lines()
}

func pageText(m Model) string { return stripANSI(strings.Join(pageLines(m), "\n")) }

// longCompose is a compose file of n lines, "key001: x" and on.
func longCompose(n int) model.ComposeView {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("key%03d: x", i+1)
	}
	text := strings.Join(lines, "\n")
	return model.ComposeView{Path: "blog/compose.yaml", Raw: strings.ReplaceAll(text, "x", "raw"), Rendered: text}
}

// longPage is blog with all of it long: an error, 30 changes, 12 containers and a
// compose file of 400 lines.
func longPage(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	st := &b.Apps[0]
	st.Sync = model.SyncError
	for i := range 40 {
		st.Error += fmt.Sprintf("error line %02d\n", i)
	}
	st.Diff.Items = nil
	for i := range 30 {
		st.Diff.Items = append(st.Diff.Items, model.DiffItem{Service: fmt.Sprintf("svc%02d", i), Type: model.DiffCreate})
	}
	for i := range 12 {
		st.Live = append(st.Live, model.Container{Name: fmt.Sprintf("ctr%02d", i), Image: "img:1", State: "running"})
	}
	b.ComposeViews["blog"] = longCompose(400)
	return pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "enter")
}

// TestPageStatusLine: the words and the colour of the first line in each state.
func TestPageStatusLine(t *testing.T) {
	rl := r("macchiato")
	fg := func(s lipgloss.Style) string { return paramsOf(s.Bold(true)) }
	c := func(role string) string {
		return map[string]string{"ok": paramsOf(lipgloss.NewStyle().Foreground(rl.OK)), "warn": fg(lipgloss.NewStyle().Foreground(rl.Warn)),
			"danger": fg(lipgloss.NewStyle().Foreground(rl.Danger)), "info": fg(lipgloss.NewStyle().Foreground(rl.Info)),
			"wait": fg(lipgloss.NewStyle().Foreground(rl.Wait)), "dim": paramsOf(lipgloss.NewStyle().Foreground(rl.Dim))}[role]
	}
	ic := PickIcons("unicode")
	for _, tc := range []struct {
		name  string
		edit  func(*model.AppStatus)
		model func(*Model)
		want  string
		role  string
	}{
		{"synced", func(st *model.AppStatus) { st.Sync, st.Diff, st.Health = model.SyncSynced, nil, model.HealthHealthy }, nil,
			"✓ synced     ✓ healthy     1/2 running", "ok"},
		{"by hand", nil, nil, "↻ 3 changes wait for you     missing     1/2 running", "warn"},
		{"one by hand", func(st *model.AppStatus) { st.Diff.Items = st.Diff.Items[:1] }, nil, "↻ 1 change waits for you     missing     1/2 running", "warn"},
		{"auto", func(st *model.AppStatus) { st.AutoSync = true }, nil, "↻ 3 changes to apply     missing     1/2 running", "warn"},
		{"failed", func(st *model.AppStatus) { st.Sync, st.LastSync = model.SyncError, goldenNow.Add(-time.Hour) }, nil,
			"✗ sync failed at 17:41     missing     1/2 running", "danger"},
		{"failed and paused", func(st *model.AppStatus) { st.Sync, st.LastSync, st.Paused = model.SyncError, time.Time{}, true }, nil,
			"✗ sync failed · paused     missing     1/2 running", "danger"},
		{"paused", func(st *model.AppStatus) { st.Paused = true }, nil, "⏸ paused · P resumes     missing     1/2 running", "wait"},
		{"never checked", func(st *model.AppStatus) { st.Sync, st.Diff, st.Live, st.Health = "", nil, nil, model.HealthUnknown }, nil,
			"? not checked yet     unknown", "dim"},
		{"working elsewhere", func(st *model.AppStatus) { st.InFlight = true }, nil, "⠋ working     s, r and a are off until it ends", "info"},
		{"syncing", nil, func(m *Model) {
			m.opByID(m.startOp("sync", "blog")).start = goldenNow.Add(-6 * time.Second)
			m.markBusy("blog")
		}, "⠋ syncing, 6s     s, r and a are off until it ends", "info"},
		{"updates", func(st *model.AppStatus) {
			st.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.26", Kind: "tag", Latest: "1.28"}, {Service: "db"}}
		}, nil, "↻ 3 changes wait for you     missing     1/2 running     ^ newer image 1.28 +1", "warn"},
		{"daemon down", nil, func(m *Model) { m.disconnected = true },
			"last known state · daemon not answering     missing     1/2 last known", "danger"},
		{"host down", nil, func(m *Model) { m.snap.Hosts[0].Unreachable = true },
			"last known state · demo unreachable     missing     1/2 last known", "danger"},
	} {
		m := pageModel(t, 310, 87, tc.edit)
		m.icons = ic
		if tc.model != nil {
			tc.model(&m)
		}
		line := pageLines(m)[0]
		if got := stripANSI(line); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
		if !strings.HasPrefix(line, "\x1b["+c(tc.role)) {
			t.Errorf("%s: want it in %s (%s): %q", tc.name, tc.role, c(tc.role), line)
		}
	}

	// Of several daemons one says since when it is silent.
	m := pageModel(t, 310, 87, nil)
	m.snap.Daemons = []client.DaemonStatus{{Name: "lakeside", State: client.DaemonUnreachable, Since: goldenNow.Add(-2 * time.Minute)}, {Name: "other", State: client.DaemonConnected}}
	m.snap.Hosts = []model.HostPill{{Name: "lakeside/demo"}, {Name: "other/x"}}
	if got := m.downText("lakeside/demo"); got != "lakeside unreachable for 2m" {
		t.Errorf("down: %q", got)
	}
	// A narrow page has the whole line, on more lines.
	m = pageModel(t, 60, 24, nil)
	if got := strings.Join(strings.Fields(strings.Join(strings.Split(pageText(m), "\n")[:2], " ")), " "); !strings.HasSuffix(got, "3 changes wait for you missing 1/2 running") {
		t.Errorf("narrow: %q", got)
	}
}

// TestPageFacts: the facts and their columns, two from 110 cells; one with no
// value is left out, as from an older daemon.
func TestPageFacts(t *testing.T) {
	facts := func(m Model) []string {
		m2 := m.factLines(m.currentApp(), newOvStyles(r("macchiato")), m.bodyWidth())
		for i := range m2 {
			m2[i] = strings.TrimRight(stripANSI(m2[i]), " ")
		}
		return m2
	}
	own := func(st *model.AppStatus) {
		st.Interval, st.Desired.Name = "5m", "site"
		st.LastSync = goldenNow
	}
	left := []string{"repo        ssh://git@git.example/ops/demo.git", "commit      4e1c0d2  on main", "git every   5m", "project     site"}
	right := []string{"last sync   03:41:00, 15h ago", "checked     18:41", "auto-sync   off  s applies the changes"}
	for _, c := range []struct{ w, h, second int }{{310, 87, 82}, {154, 87, 61}, {120, 32, 0}, {80, 24, 0}} {
		got := facts(pageModel(t, c.w, c.h, own))
		want := slices.Concat(left, right)
		if c.second > 0 {
			want = slices.Clone(left)
			for i, s := range right {
				want[i] = fmt.Sprintf("%-*s%s", c.second, want[i], s)
			}
		} else if c.w == 80 {
			want[0] = "repo        ssh://git@git.example/ops/demo.git"
		}
		if !slices.Equal(got, want) {
			t.Errorf("%dx%d:\n%s\nwant\n%s", c.w, c.h, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	m := pageModel(t, 154, 87, func(st *model.AppStatus) {
		st.Repo, st.Ref, st.Revision, st.LastSync, st.AutoSync = "", "", "", time.Time{}, true
		st.LastDeploy = time.Time{}
	})
	m.snap.GitInterval, m.events = "", nil
	if got := facts(m); !slices.Equal(got, []string{"auto-sync   on"}) {
		t.Errorf("older daemon: %q", got)
	}
	// What happens next to the waiting changes; a paused app says nothing.
	for _, c := range []struct {
		auto, paused, busy bool
		sync               model.SyncStatus
		want               string
	}{
		{false, false, true, model.SyncOutOfSync, "off  s applies the changes"}, {false, true, false, model.SyncOutOfSync, "off"},
		{true, false, false, model.SyncError, "on  tries again by itself"}, {true, true, false, model.SyncError, "on"},
	} {
		st := model.AppStatus{App: "blog", Host: "demo", AutoSync: c.auto, Paused: c.paused, InFlight: c.busy, Sync: c.sync, Diff: diffOf(2)}
		if got := facts(pageModel(t, 154, 87, func(s *model.AppStatus) { *s = st })); !strings.HasSuffix(got[len(got)-1], "auto-sync   "+c.want) {
			t.Errorf("%+v: %q", c, got)
		}
	}
	// The last sync is the daemon's to tell, not the events'; another day shows its date.
	m.events = []model.Event{{App: "blog", Action: "sync", Result: string(model.SyncSynced), Time: goldenNow}}
	if got := facts(m); !slices.Equal(got, []string{"auto-sync   on"}) {
		t.Errorf("a sync event alone: %q", got)
	}
	m.currentApp().LastDeploy = goldenNow.Add(-72 * time.Hour)
	if got := facts(m); !slices.Equal(got, []string{"last sync   Dec 15 18:41, 3d ago", "auto-sync   on"}) {
		t.Errorf("last sync: %q", got)
	}
}

// TestPageError: a short error is whole and is no row; a long one is cut to six
// lines and is the first row: enter, and a click, open all of it, and enter on a
// container still opens the container.
func TestPageError(t *testing.T) {
	short := pageModel(t, 154, 87, func(st *model.AppStatus) {
		st.Sync, st.Error, st.Live = model.SyncError, "pull web:dev: timeout", nil
		st.Diff.Items = st.Diff.Items[:1]
	})
	want := "ERROR\n\n┃ pull web:dev: timeout\n┃ 1 change is still pending.\n┃ s syncs again\n\n\nPENDING"
	if got := pageText(short); !strings.Contains(got, want) {
		t.Errorf("short error:\n%s", got)
	}
	if id := short.pageRowID(); id != "" {
		t.Errorf("a short error is the row %q", id)
	}

	one, cut := errorText(strings.Repeat("word ", 40), 13) // one long line keeps its start
	if want := strings.Repeat("word word|", 5) + "word word …"; !cut || strings.Join(one, "|") != want {
		t.Errorf("one long line: %q, cut %v", one, cut)
	}
	for _, size := range pageSizes {
		m := longPage(t, size[0], size[1])
		text := pageText(m)
		if !strings.Contains(text, "┃ error line 00 …\n┃ error line 35\n") ||
			!strings.Contains(text, "┃ error line 39\n┃ 30 changes are still pending.\n┃ s syncs again     enter full output") {
			t.Fatalf("%v: long error:\n%s", size, text)
		}
		for range 20 { // its last line may be below the window
			if m.enterDoes() == "" {
				m = pressKeys(t, m, "j")
			}
		}
		if m.pageRowID() != errRowID || m.enterDoes() != "full output" {
			t.Fatalf("%v: row %q, enter does %q", size, m.pageRowID(), m.enterDoes())
		}
		open := pressKeys(t, m, "enter")
		if open.eventModal == nil || !strings.Contains(open.eventModal.ev.Summary, "error line 39") || open.eventModal.ev.App != "blog" {
			t.Errorf("%v: enter on the error opened %+v", size, open.eventModal)
		}
		if size[1] > 24 {
			if got := mustClickHit(t, m, errRowID); got.eventModal == nil {
				t.Errorf("%v: a click on the error opened nothing", size)
			}
		}
		for m.pageRowID() == errRowID {
			m = pressKeys(t, m, "j")
		}
		if m = pressKeys(t, m, "enter"); m.eventModal != nil || m.tab != tabContainer || m.ctrName != "ctr00" {
			t.Errorf("%v: enter on the container: dialog %v, tab %v", size, m.eventModal != nil, m.tab)
		}
	}
}

// TestPageErrorSaysOnlyWhatIsKnown: after a failed pass that lists no container the
// page never says that none runs; one that lists them is taken at its word, unless
// the host does not answer.
func TestPageErrorSaysOnlyWhatIsKnown(t *testing.T) {
	exited := []model.Container{{Name: "blog-web-1", Image: "nginx:1", State: "exited"}}
	page := func(live []model.Container, health model.Health, pending int, down bool) string {
		m := pageModel(t, 154, 87, func(st *model.AppStatus) {
			st.Sync, st.Error, st.Live, st.Health, st.Diff = model.SyncError, "bad file", live, health, diffOf(pending)
		})
		m.snap.Hosts[0].Unreachable = down
		return pageText(m)
	}
	for _, size := range pageSizes {
		m := pageModel(t, size[0], size[1], func(st *model.AppStatus) {
			st.Sync, st.Error, st.Live, st.Health = model.SyncError, "bad file", nil, model.HealthMissing
		})
		text := pageText(m)
		if !strings.Contains(text, "CONTAINERS\n"+strings.Repeat("\n", m.titleGap())+"not known: the last sync failed") || strings.Contains(text, "missing") {
			t.Errorf("%v:\n%s", size, text)
		}
	}
	m := pageModel(t, 154, 87, func(st *model.AppStatus) {
		st.Sync, st.Live, st.Health, st.LastSync = model.SyncUnknown, nil, model.HealthMissing, time.Time{}
	})
	if text := pageText(m); !strings.Contains(text, "not known: not checked yet") || strings.Contains(text, "missing") {
		t.Errorf("never checked:\n%s", text)
	}
	// An unsealed draft has a time but was never judged: nothing of it runs.
	m = pageModel(t, 154, 87, func(st *model.AppStatus) { st.Sync, st.Live, st.LastSync = model.SyncUnknown, nil, goldenNow })
	if text := pageText(m); !strings.Contains(text, "CONTAINERS 0\n") || strings.Contains(text, "not known") || strings.Contains(text, "checked  ") {
		t.Errorf("unsealed draft:\n%s", text)
	}
	for _, health := range []model.Health{model.HealthMissing, model.HealthUnknown, model.HealthHealthy} {
		text := page(nil, health, 0, false)
		for _, claim := range []string{"o container runs", "running", "missing", "CONTAINERS 0"} {
			if strings.Contains(text, claim) {
				t.Errorf("%s, no container listed: the page says %q:\n%s", health, claim, text)
			}
		}
		if !strings.Contains(text, "┃ bad file\n┃ s syncs again") {
			t.Errorf("%s: more than the error and the key:\n%s", health, text)
		}
	}
	for _, c := range []struct {
		pending int
		down    bool
		want    string
	}{
		{0, false, "┃ bad file\n┃ No container runs.\n"}, {2, false, "┃ bad file\n┃ 2 changes are still pending and no container runs.\n"},
		{0, true, "┃ bad file\n┃ s syncs again"}, {2, true, "┃ bad file\n┃ 2 changes are still pending.\n"},
	} {
		text := page(exited, model.HealthDegraded, c.pending, c.down)
		if !strings.Contains(text, c.want) || !strings.Contains(text, "CONTAINERS 1\n") || !strings.Contains(text, "0/1") {
			t.Errorf("%+v:\n%s", c, text)
		}
	}
	// A pass that did not fail and found none did look.
	ok := pageText(pageModel(t, 154, 87, func(st *model.AppStatus) { st.Live = nil }))
	if !strings.Contains(ok, "missing") || !strings.Contains(ok, "CONTAINERS 0\n\nnone") {
		t.Errorf("a good pass with no container:\n%s", ok)
	}
}

// TestPageErrorKeys: the ERROR section offers s only while it works.
func TestPageErrorKeys(t *testing.T) {
	for _, c := range []struct {
		paused, busy, want bool
	}{{false, false, true}, {true, false, false}, {false, true, false}} {
		m := pageModel(t, 154, 87, func(st *model.AppStatus) {
			st.Sync, st.Error, st.Paused, st.InFlight = model.SyncError, "bad file", c.paused, c.busy
		})
		if got := strings.Contains(pageText(m), "s syncs again"); got != c.want {
			t.Errorf("paused %v, busy %v: s offered %v, want %v", c.paused, c.busy, got, c.want)
		}
	}
}

// TestPageChangeWithoutValues: a change that brings no value says so in git's
// column, dim; the dash stays for a live value that is empty.
func TestPageChangeWithoutValues(t *testing.T) {
	m := pageModel(t, 310, 87, func(st *model.AppStatus) {
		st.Diff = &model.Diff{Items: []model.DiffItem{
			{Container: "blog-web-1", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "healthcheck"}, {Field: "env"}, {Field: "user", New: "app"}, {Field: "init", Old: "true"}}},
			{Container: "blog-db-1", Type: model.DiffUpdate},
		}}
	})
	lines := pageLines(m)
	for field, want := range map[string]string{"healthcheck": "— changed", "env": "— changed", "service": "— changed", "user": "— app", "init": "true"} {
		i := slices.IndexFunc(lines, func(s string) bool { return slices.Contains(strings.Fields(stripANSI(s)), field) })
		if i < 0 {
			t.Fatalf("no row for %s", field)
		}
		_, got, _ := strings.Cut(strings.Join(strings.Fields(stripANSI(lines[i])), " "), field+" ")
		if got != want {
			t.Errorf("%s: %q, want %q", field, got, want)
		}
		if dim := lipgloss.NewStyle().Foreground(r("macchiato").Dim).Render("changed"); strings.HasSuffix(want, "changed") && !strings.Contains(lines[i], dim) {
			t.Errorf("%s: %q is not dim", field, lines[i])
		}
	}
}

// TestPageNamesEveryUpdate: each newer image is on the page with its service and
// both versions or its row in the table: where the column went, or for a service with
// no container, on a line under the table.
func TestPageNamesEveryUpdate(t *testing.T) {
	edit := func(st *model.AppStatus) {
		st.Live = []model.Container{{Name: "blog-web-1", Service: "web", Image: "nginx:1.27", State: "running"}, {Name: "blog-db-1", Service: "db", Image: "postgres:16", State: "running"}}
		st.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.27", Kind: "tag", Current: "1.27", Latest: "1.28"},
			{Service: "db", Image: "postgres:16", Kind: "tag", Current: "16", Major: "17"},
			{Service: "job", Image: "job:edge", Kind: "digest", Current: "aaa", Latest: "bbb"}}
	}
	web, db, job := "web  nginx 1.27 → 1.28", "db  postgres 16 → 17 (major)", "job  job:edge aaa → bbb"
	for _, size := range pageSizes {
		m := pageModel(t, size[0], size[1], edit)
		up := m.icons.ImageUpdate + " "
		_, text, _ := strings.Cut(pageText(m), "CONTAINERS 2\n")
		lines := strings.Split(text, "\n")
		under := lines[tableHead+2:]
		want := []string{up + web, up + db, up + job}
		if strings.Contains(lines[0], "newer image") {
			want = want[2:]
			if !strings.Contains(lines[2], up+"1.28") || !strings.Contains(lines[3], up+"17 (major)") {
				t.Errorf("%v: the column does not have them:\n%s", size, text)
			}
		}
		if !slices.Equal(under[:len(want)], want) || len(under) > len(want) && strings.Contains(under[len(want)], up) {
			t.Errorf("%v: under the table %q, want %q", size, under[:len(want)], want)
		}
		for _, ln := range viewLines(m) {
			if n := lipgloss.Width(ln); n > size[0] {
				t.Errorf("%v: a line of %d cells", size, n)
			}
		}
	}
	narrow := pageModel(t, 60, 24, edit)
	narrow = key(t, key(t, narrow, tea.KeyPressMsg{Code: tea.KeyPgDown}), tea.KeyPressMsg{Code: tea.KeyPgDown})
	if !strings.Contains(stripANSI(narrow.View().Content), job) {
		t.Error("60x24: the last one cannot be reached")
	}
	none := pageText(pageModel(t, 154, 87, func(st *model.AppStatus) { edit(st); st.Live = nil }))
	for _, want := range []string{web, db, job} {
		if !strings.Contains(none, want) {
			t.Errorf("no containers: no %q:\n%s", want, none)
		}
	}
}

// TestPageContainersOfASilentHost: of a host that does not answer the time up is not
// told, and the last health known is dim.
func TestPageContainersOfASilentHost(t *testing.T) {
	m := pageModel(t, 310, 87, func(st *model.AppStatus) {
		st.Live = []model.Container{{Name: "blog-web-1", Image: "nginx:1", State: "running", Health: "healthy", StartedAt: goldenNow.Add(-15 * time.Hour)}}
	})
	rl := r("macchiato")
	row := func() string {
		return lineWith(strings.Join(pageLines(m), "\n"), "blog-web-1")
	}
	m.snap.Apps[0].Diff = nil // no other row names the container
	if got := row(); !strings.Contains(got, lipgloss.NewStyle().Foreground(rl.OK).Render("healthy")) || !strings.Contains(stripANSI(got), "15h") {
		t.Errorf("up: %q", got)
	}
	m.snap.Hosts[0].Unreachable = true
	if got := row(); !strings.Contains(got, lipgloss.NewStyle().Foreground(rl.Dim).Render("healthy")) || strings.Contains(stripANSI(got), "15h") {
		t.Errorf("down: %q", got)
	}
}

// TestPageGitEveryOfItsDaemon: with several daemons the interval is the app's own.
func TestPageGitEveryOfItsDaemon(t *testing.T) {
	m := multiModel(t, 154, 87, false)
	b := testBackend(m)
	b.GitInterval, b.Daemons[0].GitInterval, b.Daemons[1].GitInterval = "1h", "7m", "9m"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	for app, want := range map[string]string{"lakeside/blog": "7m", "seashore/blog": "9m"} {
		if m.selectApp(app); !strings.Contains(pageText(m), "git every   "+want) {
			t.Errorf("%s: want %s:\n%s", app, want, pageText(m))
		}
	}
}

// TestPageTitleNamesTheOtherPages: with no tab row the title says which of the app's
// pages is on show.
func TestPageTitleNamesTheOtherPages(t *testing.T) {
	m := pageModel(t, 154, 87, nil)
	for k, want := range map[string]string{"1": "─ demo / blog ─", "4": "─ " + m.icons.Host + " demo"} {
		if got := stripANSI(viewLines(pressKeys(t, m, k))[1]); !strings.Contains(got, want) || k == "4" && strings.Contains(got, "blog ") {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

// TestPageFromAHostsPage: on one page the sidebar goes from a host's own page to the
// next app's page, and esc on the host's leaves for the Overview, not for an app.
func TestPageFromAHostsPage(t *testing.T) {
	m := goldenModel(t, 154, 87)
	m.cursor = m.rowIndexOfHost("demo")
	m.anchorCursor()
	m = pressKeys(t, m, "enter")
	if m.tab != tabHost || m.dashboardShown() {
		t.Fatalf("enter on the host: tab %v, dash %v", m.tab, m.dash)
	}
	if back := pressKeys(t, m, "esc"); !back.dashboardShown() {
		t.Errorf("esc: tab %v, dash %v, want the Overview", back.tab, back.dash)
	}
	if next := pressKeys(t, onSidebar(m), "down"); next.tab != tabDetail || next.selectedApp() != "blog" || !next.pageShown() {
		t.Errorf("down: tab %v on %q, want blog's page", next.tab, next.selectedApp())
	}
}

// TestPagePending: one row per field, the verb and the container on the first of
// an item, keys and never values for env; the columns where the drawing has them.
func TestPagePending(t *testing.T) {
	edit := func(st *model.AppStatus) {
		st.Diff = &model.Diff{Items: []model.DiffItem{
			{Service: "web", Container: "blog-web-1", Type: model.DiffUpdate, Changes: []model.FieldChange{
				{Field: "env", Keys: []string{"MAIL_ON", "MAIL_PASS"}, Old: "hunter1", New: "hunter2"}, {Field: "ports", Old: "80/tcp", New: "8080->80/tcp"}}},
			{Service: "db", Type: model.DiffCreate, Reason: "service not running"},
			{Container: "blog-old-1", Type: model.DiffRemove, Reason: "not in the file"},
		}}
	}
	m := pageModel(t, 310, 87, edit)
	lines := strings.Split(pageText(m), "\n")
	at := slices.IndexFunc(lines, func(s string) bool { return strings.HasPrefix(s, "PENDING CHANGES 3  live now → what git says") })
	if at < 0 {
		t.Fatalf("no title:\n%s", pageText(m))
	}
	row := func(verb, target, field, live, git string) string {
		return strings.TrimRight(fmt.Sprintf("%-11s%-19s%-19s%-55s%s", verb, target, field, live, git), " ")
	}
	ic := m.icons
	want := []string{row("", "container", "field", "live now", "in git"), strings.Repeat("─", 164),
		row(ic.Update+" update", "blog-web-1", "env", "—", "~ MAIL_ON, MAIL_PASS"), row("", "", "ports", "80/tcp", "8080->80/tcp"),
		row(ic.Create+" create", "db", "service", "not running", "postgres:16"), row(ic.Remove+" remove", "blog-old-1", "service", "not in the file", "")}
	for i, w := range want {
		if got := strings.TrimRight(lines[at+1+i], " "); got != w {
			t.Errorf("line %d:\n got %q\nwant %q", i, got, w)
		}
	}
	styled := pageLines(m)
	rl := r("macchiato")
	for text, c := range map[string]lipgloss.Style{"~ MAIL_ON, MAIL_PASS": lipgloss.NewStyle().Foreground(rl.OK),
		ic.Remove + " remove": lipgloss.NewStyle().Foreground(rl.Danger), "80/tcp": lipgloss.NewStyle().Foreground(rl.Soft)} {
		if !strings.Contains(strings.Join(styled, "\n"), c.Render(text)) {
			t.Errorf("%q is not in its colour", text)
		}
	}
	for _, size := range pageSizes {
		if text := pageText(pageModel(t, size[0], size[1], edit)); strings.Contains(text, "hunter") || !strings.Contains(text, "~ MA") {
			t.Errorf("%v: the env row shows a value, or no key:\n%s", size, text)
		}
	}

	// An env change that names no key shows no value either.
	keyless := pageText(pageModel(t, 310, 87, func(st *model.AppStatus) {
		st.Diff = &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "env", Old: "hunter1", New: "hunter2"}}}}}
	}))
	if strings.Contains(keyless, "hunter") || !strings.Contains(keyless, ic.Update+" update") {
		t.Errorf("an env change without keys:\n%s", keyless)
	}

	// A long value is whole somewhere: on the page, or on the Diff tab.
	long := "sh -c 'until ready; do sleep 1; done; " + strings.Repeat("exec serve --all ", 8) + "END'"
	for _, size := range pageSizes {
		m := pageModel(t, size[0], size[1], func(st *model.AppStatus) {
			st.Diff = &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "command", Old: long, New: long}}}}}
		})
		text := pageText(m)
		if !m.onePage() {
			text = stripANSI(strings.Join(m.diffLines(m.currentApp(), m.bodyWidth()), "\n"))
		}
		if n := strings.Count(text, "END'"); n != 2 {
			t.Errorf("%v: the ends of the two values show %d times:\n%s", size, n, text)
		}
	}

	none := func(sync model.SyncStatus) string {
		return pageText(pageModel(t, 154, 87, func(st *model.AppStatus) { st.Diff, st.Sync = nil, sync }))
	}
	if got := none(model.SyncSynced); !strings.Contains(got, "PENDING CHANGES 0\n\n"+ic.Check+" What runs is what git says\n") {
		t.Errorf("synced, nothing pending:\n%s", got)
	}
	if got := none(model.SyncError); !strings.Contains(got, "PENDING CHANGES\n\nnot known: the last sync failed\n") {
		t.Errorf("failed, nothing pending:\n%s", got)
	}
}

// TestPageContainers: the columns of the table, as drawn on a wide page, and which
// of them go on smaller ones.
func TestPageContainers(t *testing.T) {
	edit := func(st *model.AppStatus) {
		st.Live = []model.Container{
			{Name: "blog-web-1", Service: "web", Image: "nginx:1.26", State: "running", Health: "healthy", StartedAt: goldenNow.Add(-15 * time.Hour),
				Ports: []model.Port{{Host: 3000, HostIP: "127.0.0.1", Ctl: 3000, Proto: "tcp"}}},
			{Name: "blog-db-1", Service: "db", Image: "postgres:16", State: "running", StartedAt: goldenNow.Add(-6 * 24 * time.Hour), Ports: []model.Port{{Ctl: 53, Proto: "udp"}}},
			{Name: "blog-job-1", Service: "job", Image: "job:1", State: "exited", StartedAt: goldenNow.Add(-time.Hour)},
			{Name: "blog-migrate-1", Service: "migrate", Image: "job:1", State: "exited", Finished: true, StartedAt: goldenNow.Add(-time.Hour)},
		}
		st.Updates = []model.ServiceUpdate{{Service: "web", Image: "nginx:1.26", Kind: "tag", Latest: "1.28"}}
	}
	m := pageModel(t, 310, 87, edit)
	lines := strings.Split(pageText(m), "\n")
	at := slices.Index(lines, "CONTAINERS 4")
	row := func(c ...any) string {
		return strings.TrimRight(fmt.Sprintf("%-25s%-35s%-13s%-13s%-31s%-17s%s", c...), " ")
	}
	want := []string{row("container", "image", "state", "health", "ports", "up", "newer image"), strings.Repeat("─", 164),
		row("blog-web-1", "nginx:1.26", "running", "healthy", "127.0.0.1:3000->3000", "15h", m.icons.ImageUpdate+" 1.28"),
		row("blog-db-1", "postgres:16", "running", "—", "53/udp", "6d", ""),
		row("blog-job-1", "job:1", "exited", "—", "—", "—", ""),
		row("blog-migrate-1", "job:1", "exited", "finished", "—", "—", "")}
	for i, w := range want {
		if got := strings.TrimRight(lines[at+1+i], " "); got != w {
			t.Errorf("line %d:\n got %q\nwant %q", i, got, w)
		}
	}
	for _, c := range []struct {
		w, h  int
		heads string
	}{
		{154, 87, "container image state health ports up newer image"},
		{120, 32, "container image state health ports up newer image"},
		{80, 24, "container image state health"},
		{60, 24, "container image state health"},
	} {
		lines := strings.Split(pageText(pageModel(t, c.w, c.h, edit)), "\n")
		if got := strings.Join(strings.Fields(lines[slices.Index(lines, "CONTAINERS 4")+1]), " "); got != c.heads {
			t.Errorf("%dx%d: heads %q, want %q", c.w, c.h, got, c.heads)
		}
	}
}

// TestPageLayouts: on one page there is no tab row and the compose file is the last
// section; elsewhere the tabs stay, and Detail has the same sections without it.
func TestPageLayouts(t *testing.T) {
	for _, size := range pageSizes {
		m := pageModel(t, size[0], size[1], func(st *model.AppStatus) { st.Warnings = []string{"careful"} })
		tabs := 0
		for _, h := range m.draw().hits {
			if strings.HasPrefix(h.id, "tab:") {
				tabs++
			}
		}
		one := size[1] >= 50
		if (tabs == 0) != one {
			t.Errorf("%v: %d tabs", size, tabs)
		}
		text, last := pageText(m), -1
		for _, title := range []string{"git every", "WARNINGS 1", "PENDING CHANGES 3", "CONTAINERS 2", "COMPOSE  blog/docker-compose.yml · rendered · ▌ marks"} {
			i := strings.Index(text, title)
			if strings.HasPrefix(title, "COMPOSE") && !one {
				if i >= 0 {
					t.Errorf("%v: the Detail tab has the compose file", size)
				}
				continue
			}
			if i <= last {
				t.Errorf("%v: %q is at %d, after %d", size, title, i, last)
			}
			last = i
		}
		if !strings.Contains(stripANSI(m.View().Content), "─ demo / blog ─") {
			t.Errorf("%v: no title", size)
		}
		// Every row is a hit on the line that shows it.
		p, off, bodyH := m.pageWindow()
		for _, row := range p.rows {
			if row.line < off || row.line >= off+bodyH {
				continue
			}
			name := strings.TrimPrefix(row.id, "ctr:")
			if seg := stripANSI(hitSegment(t, m, row.id)); !strings.Contains(seg, name[:8]) {
				t.Errorf("%v: %s is over %q", size, row.id, seg)
			}
		}
	}
}

// TestPageWithNoApp: a selection that is no app says so, and no key acts.
func TestPageWithNoApp(t *testing.T) {
	for _, size := range pageSizes {
		m := pageModel(t, size[0], size[1], nil)
		m.selectNone("")
		if text := stripANSI(m.View().Content); !strings.Contains(text, "select an app in the sidebar") || strings.Contains(text, "PENDING CHANGES") {
			t.Fatalf("%v:\n%s", size, text)
		}
		for _, k := range []string{"enter", "s", "r", "a", "P", "v", "n", "N", "1", "3", "6"} {
			if got := pressKeys(t, m, k); len(got.ops) != 0 || got.actionsOpen || got.draftUI != nil || got.selectedApp() != "" || got.cmpSearching {
				t.Errorf("%v: %s did something with no app", size, k)
			}
		}
	}
}

// pageState is what a key can change on the page.
func pageState(m Model) string {
	_, off, _ := m.pageWindow()
	return fmt.Sprintf("%d %s", off, m.pageRowID())
}

// TestPageReachesEverything: j, pgdn and the wheel go through every line of a long
// page to its end, and back to its top. Every j and k changes something until the
// end, and a selection made by j or k is on show.
func TestPageReachesEverything(t *testing.T) {
	for _, size := range pageSizes[2:] {
		start := longPage(t, size[0], size[1])
		p, _, bodyH := start.pageWindow()
		n := p.body.len()
		wheel := func(b tea.MouseButton) func(Model) Model {
			return func(m Model) Model {
				return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: m.width - m.sideWidth() - 5, Y: 6}))
			}
		}
		press := func(k tea.KeyPressMsg) func(Model) Model { return func(m Model) Model { return key(t, m, k) } }
		for _, way := range []struct {
			name       string
			down, up   func(Model) Model
			everyMoves bool
		}{
			{"j/k", press(runeKey('j')), press(runeKey('k')), true},
			{"pages", press(tea.KeyPressMsg{Code: tea.KeyPgDown}), press(tea.KeyPressMsg{Code: tea.KeyPgUp}), false},
			{"wheel", wheel(tea.MouseWheelDown), wheel(tea.MouseWheelUp), false},
		} {
			m := start
			seen := make([]bool, n)
			rows := map[string]bool{}
			walk := func(step func(Model) Model, end int) {
				for range 2 * n {
					_, off, _ := m.pageWindow()
					for y := off; y < min(n, off+bodyH); y++ {
						seen[y] = true
					}
					rows[m.pageRowID()] = true
					was, sel := pageState(m), m.pageRowID()
					m = step(m)
					if way.everyMoves && m.pageRowID() != sel {
						_, off, _ := m.pageWindow()
						i := slices.Index(p.ids(), m.pageRowID())
						if line := p.rows[i].line; line < off || line >= off+bodyH {
							t.Fatalf("%v %s: selected %s on line %d, outside %d..%d", size, way.name, m.pageRowID(), line, off, off+bodyH)
						}
					}
					if pageState(m) == was {
						break
					}
				}
				if _, off, _ := m.pageWindow(); off != end {
					t.Errorf("%v %s: stopped at %d, want %d", size, way.name, off, end)
				}
			}
			walk(way.down, n-bodyH)
			if i := slices.Index(seen, false); i >= 0 {
				t.Errorf("%v %s: line %d never shown on the way down", size, way.name, i)
			}
			if way.everyMoves && len(rows) != 13 {
				t.Errorf("%v: j selected %d rows, want the error and 12 containers", size, len(rows))
			}
			walk(way.up, 0)
			if way.everyMoves && m.pageRowID() != errRowID {
				t.Errorf("%v: k ended on %s", size, m.pageRowID())
			}
		}
	}
}

// TestPageKeyScrollsBackBeforeMoving: past the last container j scrolls by a line,
// and k scrolls back until that container is on show, then moves to the one above.
func TestPageKeyScrollsBackBeforeMoving(t *testing.T) {
	m := longPage(t, 154, 87)
	for m.pageRowID() != "ctr:ctr11" {
		m = pressKeys(t, m, "j")
	}
	p, from, _ := m.pageWindow()
	last := p.rows[len(p.rows)-1].line
	for range 100 {
		m = pressKeys(t, m, "j")
	}
	if _, off, _ := m.pageWindow(); off != from+100 || m.pageRowID() != "ctr:ctr11" {
		t.Fatalf("100 times j: at %d on %s, want %d", off, m.pageRowID(), from+100)
	}
	for m.pageRowID() == "ctr:ctr11" {
		m = pressKeys(t, m, "k")
	}
	if _, off, _ := m.pageWindow(); off != last-1 || m.pageRowID() != "ctr:ctr10" {
		t.Errorf("k moved at %d to %s, want at %d to ctr10", off, m.pageRowID(), last-1)
	}
}

// TestPageSectionKeys: 3 and 6 put their section at the top, from any focus, and 1
// goes back; 4 is the page of its host, left with 1, or with esc to the Overview. 2 and 5 go to ACTIVITY beside it.
func TestPageSectionKeys(t *testing.T) {
	for _, size := range pageSizes[:3] {
		for _, focus := range []focus{focusSidebar, focusMain} {
			m := longPage(t, size[0], size[1])
			m.focus = focus
			top := func(m Model) string {
				rows := viewLines(m)
				line := stripANSI(rows[3])
				return strings.TrimSpace(strings.SplitN(line, "││", 2)[1])
			}
			for _, c := range []struct{ key, want string }{{"6", "COMPOSE  "}, {"3", "PENDING CHANGES 30"}, {"1", m.icons.Err + " sync failed"}} {
				if m = pressKeys(t, m, c.key); !strings.HasPrefix(top(m), c.want) {
					t.Errorf("%v focus %v: %s shows %q at the top", size, focus, c.key, top(m))
				}
			}
			for k, want := range map[string]struct {
				tab   mainTab
				panel string
			}{"2": {tabDetail, "ACTIVITY"}, "4": {tabHost, ""}, "5": {tabDetail, "LOGS"}} {
				open := pressKeys(t, m, k)
				if open.tab != want.tab || open.activityFocused() != (want.panel == "ACTIVITY") || open.logsFocused() != (want.panel == "LOGS") || k == "4" && strings.Contains(stripANSI(open.View().Content), "PENDING CHANGES") {
					t.Errorf("%v: %s: tab %v, focus %v", size, k, open.tab, open.focus)
				}
				leave := "esc"
				if k == "4" {
					if out := pressKeys(t, open, "esc"); !out.dashboardShown() {
						t.Errorf("%v: esc from 4: tab %v, dash %v", size, out.tab, out.dash)
					}
					leave = "1"
				}
				if back := pressKeys(t, open, leave); !back.pageShown() || back.selectedApp() != "blog" {
					t.Errorf("%v: %s from %s: tab %v, dash %v", size, leave, k, back.tab, back.dash)
				}
			}
		}
	}
}

// TestPageSearch: / searches the compose file from the top of the page, n and N
// bring the matches on show, v switches to the raw file, esc clears the search
// before it leaves, and the search stays in sight.
func TestPageSearch(t *testing.T) {
	for _, size := range pageSizes[:3] {
		m := pressKeys(t, longPage(t, size[0], size[1]), "/", "k", "e", "y", "2")
		if !m.cmpSearching || m.filter.Focused() {
			t.Fatalf("%v: / did not start the search", size)
		}
		shows := func(want string) {
			t.Helper()
			text := stripANSI(m.View().Content)
			if !strings.Contains(text, want) || !strings.Contains(strings.Split(text, "\n")[1], "/key2") {
				t.Errorf("%v: no %q, or no search in the title:\n%s", size, want, text)
			}
		}
		shows("key200: x")
		m = pressKeys(t, m, "enter", "n")
		shows("key201: x")
		m = pressKeys(t, m, "N", "N")
		shows("key299: x")
		m = pressKeys(t, m, "v")
		if text := stripANSI(m.View().Content); !strings.Contains(text, "key299: raw") {
			t.Errorf("%v: v does not show the raw file in place", size)
		}
		m.status = "problems"
		if m = pressKeys(t, m, "esc"); m.cmpQuery != "" || m.status == "" || !m.pageShown() {
			t.Errorf("%v: esc: query %q, filter %q, page %v", size, m.cmpQuery, m.status, m.pageShown())
		}
	}
}

// TestPageResize: the Compose and the Diff tab become their sections of the page
// and the page its tab again; a selected container stays on show.
func TestPageResize(t *testing.T) {
	to := func(m Model, w, h int) Model { return mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h}) }
	title := func(m Model) string { return stripANSI(viewLines(m)[3]) }
	m := pressKeys(t, longPage(t, 120, 32), "6")
	page := to(m, 154, 87)
	if page.tab != tabDetail || !strings.Contains(title(page), "COMPOSE  ") {
		t.Fatalf("Compose tab to the page: tab %v, top %q", page.tab, title(page))
	}
	if back := to(page, 120, 32); back.tab != tabCompose || back.composeCursor() != 0 {
		t.Errorf("and back: tab %v, line %d", back.tab, back.composeCursor())
	}
	for range 150 {
		m = pressKeys(t, m, "j")
	}
	page = to(m, 154, 87)
	if text := stripANSI(page.View().Content); !strings.Contains(text, "key151: x") {
		t.Errorf("line 151 of the tab is not on the page:\n%s", text)
	}
	if back := to(page, 80, 24); back.tab != tabCompose || back.composeCursor() != 150 {
		t.Errorf("and back: tab %v, line %d", back.tab, back.composeCursor())
	}
	// Scrolled into the file by hand, a smaller terminal shows the same lines.
	page = pressKeys(t, longPage(t, 154, 87), "6")
	page = key(t, key(t, page, tea.KeyPressMsg{Code: tea.KeyPgDown}), tea.KeyPressMsg{Code: tea.KeyPgDown})
	p, off, _ := page.pageWindow()
	if small := to(page, 120, 32); small.tab != tabCompose || small.composeCursor() != off-len(p.body.head) {
		t.Errorf("scrolled: tab %v, line %d, want %d", small.tab, small.composeCursor(), off-len(p.body.head))
	}

	m = pressKeys(t, longPage(t, 120, 32), "3")
	page = to(m, 154, 87)
	if page.tab != tabDetail || !strings.Contains(title(page), "PENDING CHANGES 30") {
		t.Errorf("Diff tab to the page: tab %v, top %q", page.tab, title(page))
	}
	if back := to(page, 120, 32); back.tab != tabDiff {
		t.Errorf("and back: tab %v", back.tab)
	}
	if over := to(goldenModel(t, 120, 32), 154, 87); !over.dashboardShown() || over.mainOffset() != 0 {
		t.Errorf("the Overview: dash %v, offset %d", over.dashboardShown(), over.mainOffset())
	}

	m = longPage(t, 154, 87)
	for m.pageRowID() != "ctr:ctr11" {
		m = pressKeys(t, m, "j")
	}
	for _, size := range pageSizes {
		m = to(m, size[0], size[1])
		p, off, bodyH := m.pageWindow()
		if line := p.rows[len(p.rows)-1].line; m.pageRowID() != "ctr:ctr11" || line < off || line >= off+bodyH {
			t.Errorf("%v: %s is on line %d, outside %d..%d", size, m.pageRowID(), line, off, off+bodyH)
		}
	}
}

// TestPageComposeReads: going down the sidebar reads no app's file until the
// selection rests; then only that app's. Opening an app reads at once, and an app
// that is not read yet does not show the last one's file.
func TestPageComposeReads(t *testing.T) {
	m := goldenModel(t, 154, 87)
	b := testBackend(m)
	for i := range 10 {
		name := fmt.Sprintf("app%02d", i)
		b.Apps = append(b.Apps, model.AppStatus{App: name, Host: "demo", Sync: model.SyncSynced})
		b.ComposeViews[name] = model.ComposeView{Rendered: "of: " + name}
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	step := func(k string) tea.Cmd {
		upd, cmd := m.Update(runeKey([]rune(k)[0]))
		m = upd.(Model)
		return cmd
	}
	// rests are the waits the walk started: each is run only at the end.
	var rests []tea.Cmd
	rests = append(rests, step("j"), step("j"))
	for range 10 {
		rests = append(rests, step("j"))
	}
	if b.ComposeReads != 0 || m.selectedApp() != "app09" {
		t.Fatalf("on the way down: %d reads, at %q", b.ComposeReads, m.selectedApp())
	}
	for _, cmd := range rests {
		m = drainCmd(t, m, cmd)
	}
	if b.ComposeReads != 1 || !strings.Contains(pageText(m), "of: app09") {
		t.Errorf("rested: %d reads\n%s", b.ComposeReads, pageText(m))
	}
	step("k")
	if text := pageText(m); strings.Contains(text, "of: app09") || !strings.Contains(text, "loading compose file") {
		t.Errorf("app08 before its read:\n%s", text)
	}
	step("j") // back on the app whose file is loaded
	if !strings.Contains(pageText(m), "of: app09") || b.ComposeReads != 1 {
		t.Errorf("back on app09: %d reads", b.ComposeReads)
	}
	step("k")
	upd, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m = upd.(Model); !m.cmpBusy || cmd == nil {
		t.Error("enter did not read the file at once")
	}
}

// TestPageDrawsOnlyFileLinesInView: a frame builds no line of the compose file that
// is outside the window.
func TestPageDrawsOnlyFileLinesInView(t *testing.T) {
	m := pressKeys(t, longPage(t, 154, 87), "6")
	p, off, bodyH := m.pageWindow()
	drawn, item := 0, p.body.item
	p.body.item = func(i int) string { drawn++; return item(i) }
	p.body.rows(m.bodyWidth(), off, off+bodyH)
	if drawn == 0 || drawn > bodyH {
		t.Errorf("%d lines of the file drawn for %d rows", drawn, bodyH)
	}
}

// TestPageCursorKeepsItsRow: a container that goes gives the cursor to the one now
// at its place, one that comes does not move it, and another app starts afresh.
func TestPageCursorKeepsItsRow(t *testing.T) {
	m := pressKeys(t, longPage(t, 154, 87), "j")
	for m.pageRowID() != "ctr:ctr03" {
		m = pressKeys(t, m, "j")
	}
	b := testBackend(m)
	b.Apps[0].Live = append([]model.Container{{Name: "aaa"}}, b.Apps[0].Live...)
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.pageRowID() != "ctr:ctr03" {
		t.Errorf("a new container moved the cursor to %s", m.pageRowID())
	}
	b.Apps[0].Live = slices.Delete(slices.Clone(b.Apps[0].Live), 4, 5)
	if m = mustUpdate(t, m, tickMsg(goldenNow)); m.pageRowID() != "ctr:ctr04" {
		t.Errorf("the container went: cursor on %s", m.pageRowID())
	}
	m = pressKeys(t, m, "enter", "esc")
	p, off, bodyH := m.pageWindow()
	if i := slices.Index(p.ids(), "ctr:ctr04"); m.pageRowID() != "ctr:ctr04" || p.rows[i].line < off || p.rows[i].line >= off+bodyH {
		t.Errorf("back from the container: cursor on %s, page at %d", m.pageRowID(), off)
	}
	m.selectApp("shop")
	if got := m.pageRowID(); got != "ctr:shop-web-1" {
		t.Errorf("another app starts on %s", got)
	}
}

// TestComposeTabWheel: the wheel scrolls the Compose tab to the file's end and
// back; its cursor line follows.
func TestComposeTabWheel(t *testing.T) {
	m := pressKeys(t, longPage(t, 120, 32), "6")
	for _, c := range []struct {
		button tea.MouseButton
		want   string
	}{{tea.MouseWheelDown, "key400: x"}, {tea.MouseWheelUp, "key001: x"}} {
		for range 200 {
			m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: c.button, X: 60, Y: 8}))
		}
		if text := stripANSI(m.View().Content); !strings.Contains(text, c.want) {
			t.Errorf("no %q:\n%s", c.want, text)
		}
	}
}
