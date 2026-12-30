package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The Overview: on the Overview screen the main panel shows a list of sections
// instead of an app's tabs: NEEDS ATTENTION and UPDATES (attention.go), HOSTS,
// then APPS on tall terminals. One cursor moves over the rows of all of them. Everything comes
// from the model's snapshot and events; View makes no backend call.

const (
	ovGap  = 2  // blank lines between two sections
	ovBarW = 12 // cells of the in sync bar
)

// ovSection is one section of the Overview: its title, its rows and what is
// drawn under the title.
type ovSection struct {
	title string
	n     int         // the count after the title
	note  string      // dim, after the count
	c     color.Color // the title's colour
	rows  []ovRow
	start int // the title's line in the body (overviewLayout)
	lead  int // the blank lines under the title
	heads int // the lines of a table's heads
	gap   int // the blank lines between two rows
	tail  int // the lines after the last row
	// draw is what is under the title and the lead, w cells wide, with the row
	// sel selected. s is the section with its lines set.
	draw func(s ovSection, st ovStyles, sel string, w int) block
}

// bodyLine is the line of the Overview's body where draw's block starts.
func (s ovSection) bodyLine() int { return s.start + 1 + s.lead }

// ovRow is a selectable row of the Overview. Its id is unique over all sections
// (problem:, update:, host: or app: and a key). app, host, daemon and tab are
// what it stands for and what enter opens (openOverview).
type ovRow struct {
	id                string
	app, host, daemon string
	tab               mainTab
	high              int // its lines
	// overviewLayout sets these: line and last are its lines in the body; top is
	// the first line to show when the cursor moves to it (its section's title for
	// the first row of one).
	line, last, top int
}

// ovHost is a host and its apps, as both tables show them.
type ovHost struct {
	pill model.HostPill
	down bool
	apps []*model.AppStatus
}

// ovStyles are the text styles of the Overview, built once per draw.
type ovStyles struct {
	bold, soft, dim, ok, warn, danger, info, wait lipgloss.Style
}

func newOvStyles(rl roles) ovStyles {
	fg := func(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
	return ovStyles{bold: fg(rl.Text).Bold(true), soft: fg(rl.Soft), dim: fg(rl.Dim),
		ok: fg(rl.OK), warn: fg(rl.Warn), danger: fg(rl.Danger), info: fg(rl.Info), wait: fg(rl.Wait)}
}

// dashboardShown reports whether the main panel shows the Overview's sections:
// the Overview screen with no app or tab opened.
func (m Model) dashboardShown() bool {
	return m.screen == "" && m.dash
}

// overviewFiltered reports whether the Overview shows only its APPS table,
// filtered: where it has one and a filter is set or being typed. On shorter
// terminals the sidebar is the filtered list.
func (m Model) overviewFiltered() bool {
	return m.dashboardShown() && m.height >= tallH && m.filterShown()
}

// filteredSection is the APPS table of the apps that pass the filters, ranked as
// in the sidebar.
func (m Model) filteredSection() ovSection {
	var hosts []ovHost
	var rows []ovRow
	for _, p := range m.snap.Hosts {
		h := ovHost{pill: p, down: m.hostDown(p), apps: m.hostApps(p.Name)}
		if len(h.apps) > 0 {
			hosts = append(hosts, h)
			rows = append(rows, h.appRows()...)
		}
	}
	var note []string
	if q := m.query(); q != "" {
		note = append(note, `matching "`+q+`"`)
	}
	if m.status != "" {
		note = append(note, m.status)
	}
	s := m.appsSection(hosts, rows)
	s.note = strings.Join(note, " · ")
	if len(rows) == 0 {
		s.heads, s.tail = 0, 1
		s.draw = func(_ ovSection, st ovStyles, _ string, w int) block {
			return block{w: w, lines: []string{fit(st.dim.Render("no apps match"), w)}}
		}
	}
	return s
}

// appsSection is APPS with the apps of hosts, whose rows are given.
func (m Model) appsSection(hosts []ovHost, rows []ovRow) ovSection {
	return ovSection{title: "APPS", n: len(rows), c: r(m.opts.Theme).Soft, rows: rows, heads: tableHead,
		draw: func(_ ovSection, st ovStyles, sel string, w int) block {
			return m.appsTable(hosts, st, sel, w, appsView{})
		}}
}

// appRows are the rows of a host's apps in APPS.
func (h ovHost) appRows() []ovRow {
	out := make([]ovRow, len(h.apps))
	for i, st := range h.apps {
		out[i] = ovRow{high: 1, id: "app:" + st.App, app: st.App, host: st.Host}
	}
	return out
}

// overviewHosts are the hosts in the snapshot's order, each with its apps in
// the snapshot's order. Drafts and previews are not apps here, as in the APPS
// table: only the sidebar has them.
func (m Model) overviewHosts() []ovHost {
	byHost := make(map[string][]*model.AppStatus, len(m.snap.Hosts))
	for i := range m.snap.Apps {
		st := &m.snap.Apps[i]
		if !m.isDraft(st.App) && !m.isPreview(st.App) {
			byHost[st.Host] = append(byHost[st.Host], st)
		}
	}
	out := make([]ovHost, len(m.snap.Hosts))
	for i, p := range m.snap.Hosts {
		out[i] = ovHost{pill: p, down: m.hostDown(p), apps: byHost[p.Name]}
	}
	return out
}

// overviewSections are the sections on show, top to bottom; one with no rows is
// left out, but NEEDS ATTENTION, which then says so. On short terminals the
// sidebar alone has the apps. There are none before the first snapshot.
func (m Model) overviewSections() []ovSection {
	if m.snapGen == 0 && !m.disconnected {
		return nil
	}
	if m.overviewFiltered() {
		return []ovSection{m.filteredSection()}
	}
	hosts := m.overviewHosts()
	rl := r(m.opts.Theme)
	out := []ovSection{m.attentionSection(hosts)}
	if s, ok := m.updatesSection(); ok {
		out = append(out, s)
	}
	var hostRows, appRows []ovRow
	for _, h := range hosts {
		hostRows = append(hostRows, ovRow{high: 1, id: "host:" + h.pill.Name, host: h.pill.Name})
		appRows = append(appRows, h.appRows()...)
	}
	if len(hostRows) > 0 {
		out = append(out, ovSection{title: "HOSTS", n: len(hostRows), c: rl.Soft, rows: hostRows, heads: tableHead,
			draw: func(_ ovSection, st ovStyles, sel string, w int) block { return m.hostsTable(hosts, st, sel, w) }})
	}
	if len(appRows) > 0 && m.height >= tallH {
		out = append(out, m.appsSection(hosts, appRows))
	}
	return out
}

// overviewLayout is the sections with the lines each one and its rows are on,
// all their rows, and the line count: what is drawn, what the cursor moves over
// and what the body scrolls by. Within one frame it is built once and shared: callers
// must not modify it.
func (m Model) overviewLayout() (sections []ovSection, rows []ovRow, n int) {
	f := m.memo
	if f == nil {
		return m.buildOverview()
	}
	if !f.ok {
		f.sections, f.rows, f.n = m.buildOverview()
		f.ok = true
	}
	return f.sections, f.rows, f.n
}

// overviewBuilds counts the layouts built, for the test that a frame builds one.
var overviewBuilds atomic.Int64

func (m Model) buildOverview() (sections []ovSection, rows []ovRow, n int) {
	overviewBuilds.Add(1)
	sections = m.overviewSections()
	for i := range sections {
		s := &sections[i]
		if i > 0 {
			n += ovGap
		}
		s.start = n
		n = s.bodyLine() + s.heads
		for j := range s.rows {
			if j > 0 {
				n += s.gap
			}
			row := &s.rows[j]
			row.line, row.last, row.top = n, n+row.high-1, n
			switch {
			case len(rows) == 0:
				row.top = 0 // a section above it may have no rows
			case j == 0:
				row.top = s.start
			}
			n += row.high
			rows = append(rows, *row)
		}
		n += s.tail
	}
	return sections, rows, max(1, n) // the hint
}

// overviewRows are the selectable rows of every section, top to bottom.
func (m Model) overviewRows() []ovRow {
	_, rows, _ := m.overviewLayout()
	return rows
}

// overviewLen is the line count of overviewBlock.
func (m Model) overviewLen() int {
	_, _, n := m.overviewLayout()
	return n
}

// overviewBlock is the Overview's body, w cells wide. Row hits are ov:<row id>.
func (m Model) overviewBlock(w int) block {
	sections, rows, _ := m.overviewLayout()
	if len(sections) == 0 {
		return block{w: w, lines: []string{fit(m.hint("loading…"), w)}}
	}
	sel := ""
	if i := m.overviewIndex(rows); i >= 0 && m.focus == focusMain {
		sel = rows[i].id
	}
	st := newOvStyles(r(m.opts.Theme))
	out := block{w: w, exact: true}
	for _, s := range sections {
		title := lipgloss.NewStyle().Bold(true).Foreground(s.c).Render(fmt.Sprintf("%s %d", s.title, s.n))
		if s.note != "" {
			title += st.dim.Render("  " + s.note)
		}
		out = below(vstack(below(out, s.start), block{w: w, lines: []string{fit(title, w)}}), s.bodyLine())
		out = vstack(out, s.draw(s, st, sel, w))
	}
	return out
}

// ovColumns are cols as an Overview table w cells wide shows them: the least
// widths that keep the columns apart are for wide panels only.
func ovColumns(cols []column, w int) []column {
	if w < roomyW {
		for i := range cols {
			cols[i].min = 0
		}
	}
	return cols
}

// hostsTable is the HOSTS table, one row per host.
func (m Model) hostsTable(hosts []ovHost, st ovStyles, sel string, w int) block {
	versions, intervals := make([]string, len(hosts)), make([]string, len(hosts))
	for i, h := range hosts {
		versions[i], intervals[i] = m.snap.Version, m.snap.GitInterval
		if m.multi() {
			d, _ := m.daemonStatus(m.daemonOf(h.pill.Name))
			versions[i], intervals[i] = d.Version, d.GitInterval
		}
	}
	// An older daemon sends neither: with no value at all the column goes.
	some := func(s string) bool { return s != "" }
	hasVersion, hasInterval := slices.ContainsFunc(versions, some), slices.ContainsFunc(intervals, some)

	// A long host name leaves room for the bar and its count.
	cols := []column{{head: "host", min: 19, max: max(8, w-20)}, {head: "in sync", min: 23}, {head: "containers", min: 23, drop: 4}}
	if hasVersion {
		cols = append(cols, column{head: "seagull", min: 15, drop: 2})
	}
	if hasInterval {
		cols = append(cols, column{head: "git every", min: 15, drop: 1})
	}
	cols = append(cols, column{head: "last event", drop: 3})

	rows := make([]tableRow, len(hosts))
	for i, h := range hosts {
		name := st.bold
		if h.down {
			name = st.danger.Bold(true)
		}
		cells := []string{name.Render(m.hostName(h.pill.Name)), inSyncCell(st, h), containersCell(st, h.apps, h.down)}
		if hasVersion {
			cells = append(cells, st.orDash(versions[i]))
		}
		if hasInterval {
			cells = append(cells, st.orDash(intervals[i]))
		}
		id := "host:" + h.pill.Name
		rows[i] = tableRow{cells: append(cells, m.lastEventCell(st, h)), hit: "ov:" + id, selected: id == sel}
	}
	return m.tableBlock(ovColumns(cols, w), rows, 2, w)
}

// orDash is a value in Soft, or a dash when there is none.
func (st ovStyles) orDash(s string) string {
	if s == "" {
		return st.dim.Render("—")
	}
	return st.soft.Render(s)
}

// inSync is how many of a host's apps are synced, and the style of that count.
func inSync(st ovStyles, h ovHost) (synced int, c lipgloss.Style) {
	for _, a := range h.apps {
		if a.Sync == model.SyncSynced {
			synced++
		}
	}
	switch {
	case h.down:
		return synced, st.dim
	case synced == len(h.apps):
		return synced, st.ok
	}
	return synced, st.warn
}

// inSyncCell is how many of a host's apps are synced, as a bar and a count.
func inSyncCell(st ovStyles, h ovHost) string {
	n := len(h.apps)
	if n == 0 {
		return st.dim.Render("no apps")
	}
	synced, c := inSync(st, h)
	filled := ovBarW * synced / n
	return c.Render(strings.Repeat("━", filled)) + st.dim.Render(strings.Repeat("╌", ovBarW-filled)) +
		" " + c.Render(fmt.Sprintf("%d/%d", synced, n))
}

// containersCell is how many containers of apps run. down marks a host that
// does not answer: its counts are the last ones known. Apps whose containers are not
// known are named, as the count is without them. A finished one does not run, and that
// is no alarm.
func containersCell(st ovStyles, apps []*model.AppStatus, down bool) string {
	total, running, finished, unknown := 0, 0, 0, 0
	for _, a := range apps {
		if liveUnknown(a) {
			unknown++
		}
		total += len(a.Live)
		for _, c := range a.Live {
			if c.State == "running" {
				running++
			} else if c.Finished {
				finished++
			}
		}
	}
	count := fmt.Sprintf("%d/%d", running, total)
	switch {
	case total == 0 && unknown > 0:
		return st.dim.Render("unknown")
	case total == 0:
		return st.dim.Render("none")
	case down:
		return st.dim.Render(count + " last known")
	case unknown > 0:
		c := st.soft
		if running+finished < total {
			c = st.warn
		}
		return c.Render(count+" running") + st.dim.Render(" · "+plural(unknown, "app")+" unknown")
	case running+finished == total:
		return st.ok.Render(count + " running")
	}
	return st.warn.Render(count + " running")
}

// lastEventCell is a host's newest event, or since when the host is silent.
func (m Model) lastEventCell(st ovStyles, h ovHost) string {
	if h.down {
		// Since is when the daemon last answered: it says nothing about a host
		// that a daemon which does answer cannot reach.
		daemon := m.daemonOf(h.pill.Name)
		if d, ok := m.daemonStatus(daemon); ok && m.daemonDown(daemon) && !d.Since.IsZero() {
			return st.danger.Render("last reached " + m.timeOrDay(d.Since))
		}
		if !m.multi() && m.disconnected && !m.answered.IsZero() {
			return st.danger.Render("last reached " + m.timeOrDay(m.answered))
		}
		return st.danger.Render("unreachable")
	}
	ev, ok := m.lastEventOn(h.pill.Name)
	if !ok {
		return st.dim.Render("—")
	}
	icon, c := m.resultGlyph(ev.Result)
	result, text := lipgloss.NewStyle().Foreground(c), st.soft
	if eventSync(ev.Result) != model.SyncSynced {
		text = result
	}
	return text.Render(m.timeOrDay(ev.Time)+" "+shortVerb(ev.Action)+" "+m.label(ev.App)) + " " + result.Render(icon)
}

// timeOrDay is t as a table shows it: the time today, else the day.
func (m Model) timeOrDay(t time.Time) string {
	return m.clockOrDay(t, "15:04")
}

// clockOrDay is t in the clock layout today, else the day.
func (m Model) clockOrDay(t time.Time, clock string) string {
	y, mo, d := m.now().Local().Date()
	if ty, tmo, td := t.Local().Date(); ty != y || tmo != mo || td != d {
		return t.Local().Format("Jan 02")
	}
	return t.Local().Format(clock)
}

// atTimeOrDay is timeOrDay in a sentence: "at 15:04" or "on Dec 17".
func (m Model) atTimeOrDay(t time.Time) string {
	s := m.timeOrDay(t)
	if strings.Contains(s, ":") {
		return "at " + s
	}
	return "on " + s
}

// appsView is how appsTable draws: the zero value is the Overview's APPS.
type appsView struct {
	// oneHost is the table of a host's page: no host column, how often git is read,
	// and hp: hits. Only the rows from from to to are drawn.
	oneHost  bool
	from, to int
}

// appsTable is the APPS table, one row per app, grouped by host.
func (m Model) appsTable(hosts []ovHost, st ovStyles, sel string, w int, v appsView) block {
	rl := r(m.opts.Theme)
	hasUpdate, hasSync := false, false // an older daemon does not tell the last syncs
	for _, h := range hosts {
		hasSync = hasSync || slices.ContainsFunc(h.apps, func(a *model.AppStatus) bool { return !a.LastDeploy.IsZero() })
		hasUpdate = hasUpdate || slices.ContainsFunc(h.apps, func(a *model.AppStatus) bool { return len(a.Updates) > 0 })
	}
	name := max(8, (w-21)/2) // long names leave room for the sync state
	cols := []column{
		{head: "host", min: 13, max: name},
		{head: "app", min: 19, max: name},
		{head: "sync", min: 19},
		{head: "health", min: 15, drop: 5},
		{head: "containers", min: 19, drop: 4},
		{head: "last sync", min: 15, drop: 3},
		{head: "auto-sync", min: 19, drop: 2},
	}
	const syncCol = 5
	if !hasSync {
		cols = slices.Delete(cols, syncCol, syncCol+1)
	}
	hits := "ov:"
	if v.oneHost {
		hits = "hp:"
		cols = append(cols[1:], column{head: "git every", min: 13, drop: 1})
		cols[0].min, cols[1].min = 24, 17
	}
	if hasUpdate {
		cols = append(cols, column{head: "newer image", drop: 1})
	}
	var rows []tableRow
	drawn := st
	for _, h := range hosts {
		for i, a := range h.apps {
			off := v.oneHost && (i < v.from || i >= v.to)
			if st = drawn; off {
				st = ovStyles{} // only its widths count
			}
			host := ""
			if i == 0 {
				c := st.dim
				if h.down {
					c = st.danger
				}
				host = c.Render(m.hostName(h.pill.Name))
			}
			synced := ""
			if !a.LastDeploy.IsZero() {
				synced = m.timeOrDay(a.LastDeploy)
			}
			auto := st.dim.Render("off · by hand")
			if a.AutoSync {
				auto = st.soft.Render("on")
			}
			cells := []string{host, m.appName(m.label(a.App), lipgloss.NewStyle(), true, rl), m.syncCell(st, a, h.down), healthCell(st, a.Health, h.down || a.Health == model.HealthMissing && liveUnknown(a)),
				containersCell(st, []*model.AppStatus{a}, h.down), st.orDash(synced), auto}
			if !hasSync {
				cells = slices.Delete(cells, syncCol, syncCol+1)
			}
			if v.oneHost {
				cells = append(cells[1:], st.orDash(m.gitEvery(a)))
			}
			if hasUpdate {
				cells = append(cells, m.updateCell(st, a.Updates))
			}
			id := "app:" + a.App
			rows = append(rows, tableRow{cells: cells, hit: hits + id, selected: id == sel, off: off})
		}
	}
	return m.tableBlock(ovColumns(cols, w), rows, 2, w)
}

// syncCell is an app's sync state. Its health has a column of its own, so the
// icon is the sync state's alone.
func (m Model) syncCell(st ovStyles, a *model.AppStatus, down bool) string {
	c, icon, words := m.syncWords(st, a, down)
	return c.Render(icon + " " + words)
}

// syncWords is an app's sync state as an icon and words, and their style.
func (m Model) syncWords(st ovStyles, a *model.AppStatus, down bool) (c lipgloss.Style, icon, words string) {
	icon = m.statusIcon(a.Sync, model.HealthHealthy)
	switch {
	case down:
		return st.dim, icon, "last known"
	case m.busy[a.App] || a.InFlight:
		return st.info, spinGlyph(m.spinFrame), "working"
	case a.Paused:
		return st.wait, m.icons.Pause, "paused"
	}
	switch a.Sync {
	case model.SyncSynced:
		return st.ok, icon, "synced"
	case model.SyncOutOfSync:
		if n := countPending(a); n > 0 {
			return st.warn, icon, fmt.Sprintf("%d to apply", n)
		}
		return st.warn, icon, "out of sync"
	case model.SyncError:
		return st.danger, icon, m.failWord(a)
	}
	return st.dim, icon, "not checked yet"
}

// healthCell is an app's health; a host that does not answer cannot tell it.
func healthCell(st ovStyles, h model.Health, down bool) string {
	switch {
	case down:
		return st.dim.Render("unknown")
	case h == model.HealthHealthy:
		return st.ok.Render("healthy")
	case h == model.HealthDegraded:
		return st.danger.Render("degraded")
	case h == model.HealthMissing:
		return st.dim.Render("missing")
	}
	return st.dim.Render("unknown")
}

// updateCell is the newest version of the first service that has one, and how
// many more services do. Empty when the app is up to date.
func (m Model) updateCell(st ovStyles, us []model.ServiceUpdate) string {
	if len(us) == 0 {
		return ""
	}
	version := us[0].Latest
	if version == "" {
		version = us[0].Major
	}
	text := m.icons.ImageUpdate + " " + version
	if n := len(us) - 1; n > 0 {
		text += fmt.Sprintf(" +%d", n)
	}
	return st.info.Render(text)
}

// lastEventOn is the newest event of an app on host. m.events is newest first.
func (m Model) lastEventOn(host string) (model.Event, bool) {
	for i := range m.events {
		if st, ok := m.statusOf(m.events[i].App); ok && st.Host == host {
			return m.events[i], true
		}
	}
	return model.Event{}, false
}

// resultGlyph is the icon and colour of a sync result, as the events tail
// colours it.
func (m Model) resultGlyph(result string) (string, color.Color) {
	rl := r(m.opts.Theme)
	switch eventSync(result) {
	case model.SyncSynced:
		return m.icons.Check, rl.OK
	case model.SyncOutOfSync:
		return m.icons.Sync, rl.Warn
	case model.SyncError:
		return m.icons.Err, rl.Danger
	}
	return m.icons.Miss, rl.Dim
}

// overviewIndex is the row under the cursor, -1 when there is none: the row it
// was on has left the Overview. Before any move it is the first row.
func (m Model) overviewIndex(rows []ovRow) int {
	if m.ovSel == "" {
		return min(0, len(rows)-1)
	}
	return slices.IndexFunc(rows, func(r ovRow) bool { return r.id == m.ovSel })
}

// trackOverview keeps the cursor on its row: it records the row's id the first
// time the Overview has the focus and rows, and its index while the row is
// there. When the row goes the index stays, so that j or k goes on from the same
// place.
func (m *Model) trackOverview() {
	if m.ovSel == "" && !m.overviewFocused() {
		return // not on show yet: the first row may be another by then
	}
	rows := m.overviewRows()
	if i := m.overviewIndex(rows); i >= 0 {
		m.ovSel, m.ovIdx = rows[i].id, i
	}
}

// moveOverview moves the cursor by d rows and scrolls the body the least that
// shows the row, the first of a section with its title and heads. With no row
// selected it takes the one now at the old index.
func (m *Model) moveOverview(d int) {
	rows := m.overviewRows()
	if len(rows) == 0 {
		return
	}
	to := m.ovIdx
	if i := m.overviewIndex(rows); i >= 0 {
		to = i + d
	}
	bodyH := m.bodyRows(m.middleHeight())
	off := m.bodyOffset(bodyH)
	m.ovIdx = clamp(to, 0, len(rows)-1)
	row := rows[m.ovIdx]
	m.ovSel = row.id
	off = rowInWindow(rowInWindow(off, row.top, bodyH), row.last, bodyH)
	m.mainOff, m.mainScope = scrollFit(off, m.overviewLen(), bodyH), m.mainScopeKey()
}

// overviewOffset is off moved the least that keeps the selected row in a
// bodyH-row window.
func (m Model) overviewOffset(off, bodyH int) int {
	rows := m.overviewRows()
	if i := m.overviewIndex(rows); i >= 0 {
		return rowInWindow(rowInWindow(off, rows[i].last, bodyH), rows[i].line, bodyH)
	}
	return off
}

// pinOverview moves the cursor the least that puts it inside the window of
// bodyH rows at off, after a scroll. No selected row stays none.
func (m *Model) pinOverview(off, bodyH int) {
	rows := m.overviewRows()
	i := m.overviewIndex(rows)
	if i < 0 {
		return
	}
	for i < len(rows)-1 && rows[i].line < off {
		i++
	}
	for i > 0 && rows[i].last >= off+bodyH {
		i--
	}
	m.ovSel, m.ovIdx = rows[i].id, i
}

// overviewFocused reports whether the keys act on the Overview's cursor.
func (m Model) overviewFocused() bool {
	return m.focus == focusMain && m.dashboardShown() && !m.docker
}

// leaveOverviewRow gives APPS the focus when the Overview has it: for what acts
// on the sidebar's cursor. A narrow screen shows one of them, which stays.
func (m *Model) leaveOverviewRow() {
	if m.overviewFocused() && !m.narrow() {
		m.focus = focusSidebar
	}
}

// overviewRow is the row under the Overview's cursor: none when it is gone, or
// the Overview has no focus.
func (m Model) overviewRow() (ovRow, bool) {
	if !m.overviewFocused() {
		return ovRow{}, false
	}
	rows := m.overviewRows()
	if i := m.overviewIndex(rows); i >= 0 {
		return rows[i], true
	}
	return ovRow{}, false
}

// overviewApp is the app of the row under the Overview's cursor, "" when there
// is none.
func (m Model) overviewApp() string {
	row, _ := m.overviewRow()
	return row.app
}

// startFocus runs after every update until it has decided where the session
// starts: on the first problem, with main focused, or in APPS. A key or the
// mouse decides for APPS. Until every app had its first pass only a real problem
// decides, not a note: the first app to finish says nothing about the others.
func (m *Model) startFocus() {
	if m.started {
		return
	}
	if m.touched {
		m.started = true
		return
	}
	s := m.snap
	if m.width == 0 || m.snapGen == 0 || len(s.Apps) == 0 && len(s.Hosts) == 0 && len(s.Daemons) == 0 {
		return // nothing read yet
	}
	ps := m.problems(m.overviewHosts())
	if s.Unreconciled > 0 && (len(ps) == 0 || ps[0].sev >= sevNote) {
		return
	}
	m.started = true
	if len(ps) > 0 && !m.narrow() && m.dashboardShown() && m.focus == focusSidebar {
		m.focus = focusMain
		m.ovSel, m.ovIdx = ps[0].row.id, 0
	}
}

// opens reports whether enter on the row opens something.
func (row ovRow) opens() bool {
	return row.app != "" || row.host != "" || row.daemon != "" || row.tab == tabOrphans
}

// openOverview selects the row id and opens what it stands for: an app's tab, a
// host's or a daemon's screen, the ORPHANS of a host's page, or the orphan report. A row that is gone does
// nothing.
func (m *Model) openOverview(id string) {
	rows := m.overviewRows()
	i := slices.IndexFunc(rows, func(r ovRow) bool { return r.id == id })
	if i < 0 {
		return
	}
	m.ovSel, m.ovIdx = id, i
	switch row := rows[i]; {
	case row.app != "":
		m.openApp(row.app, row.tab)
	case row.tab == tabOrphans && m.hostIndex(row.host) >= 0: // else it left the config
		m.openHostOrphans(row.host)
	case row.tab == tabOrphans:
		m.showTab(tabOrphans)
		m.focus = focusMain
	case row.host != "":
		m.openHostPage(row.host)
	case row.daemon != "":
		m.setScreen(row.daemon)
		m.focus = focusSidebar
	}
}

// revealHost puts the sidebar's cursor on a host's header, unfolding its daemon.
func (m *Model) revealHost(host string) {
	if host == "" {
		return
	}
	if m.hostIndex(host) < 0 { // it left the config
		m.selectNone("")
		return
	}
	m.resetFilters()
	delete(m.collapsed, m.daemonOf(host))
	m.cursor = m.rowIndexOfHost(host)
	m.anchorCursor()
}

// openApp selects the app in the sidebar and opens a tab of it, with main
// focused. An app no sidebar row can show, as when its host left the config,
// leaves the screen as it is, with the app's error as the message.
func (m *Model) openApp(app string, tab mainTab) {
	st, ok := m.statusOf(app)
	if !ok {
		return
	}
	if !m.selectApp(app) {
		// Its host is folded, or a filter hides it.
		was := *m
		if !m.revealApp(app, st.Host) {
			*m = was
			why := oneSpaced(st.Error)
			if why == "" {
				why = "not in the APPS list"
			}
			m.setMsg(m.label(app)+": "+why, true)
			return
		}
	}
	m.focus = focusMain
	m.showTab(tab)
}

// tabKey is a tab's key: it opens the tab on the app selected in the sidebar.
// With the Overview focused that app is not on show: the key opens the tab of the
// selected row's app, or the page of its host, else nothing. On a host's page it is
// the tab of hostTabApp. A host's page opened from an app has the cursor on that app.
func (m *Model) tabKey(t mainTab) {
	if m.hostShown() && m.focus != focusSidebar {
		if app := m.hostTabApp(); app != "" && t != tabHost {
			m.openApp(app, t)
		}
		return
	}
	if !m.overviewFocused() {
		app, there := m.selectedApp(), m.hostShown()
		m.showTab(t)
		if t == tabHost && app != "" && !there {
			m.selectPageRow(hostAppRow + app)
		}
		return
	}
	row, _ := m.overviewRow()
	switch {
	case row.app != "":
		m.openApp(row.app, t)
	case t == tabHost && row.host != "":
		m.revealHost(row.host)
		m.showTab(tabHost)
	}
}

// appOpen reports whether an app's page or one of its tabs is open.
func appOpen(m Model) bool { return !m.dashboardShown() && m.selectedApp() != "" }
