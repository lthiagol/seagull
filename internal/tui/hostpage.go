package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// A host's page (tabHost): its state and facts, its APPS, what its Docker holds and
// its ORPHANS, one under another as one scrolling body. The cursor and the scroll are
// those of an app's page (apppage.go). On layouts with one page the ACTIVITY of the
// whole host stands beside it, or below it.

// hostInvEvery is how often the page on show reads the host's inventory again. A var
// so the tests can shrink it.
var hostInvEvery = 30 * time.Second

// The sections of a host's page, in the order they are drawn.
const (
	secHostStatus pageSec = 400 + iota
	secHostFacts
	secHostError
	secHostWarning
	secHostApps
	secHostDocker
	secHostOrphans
)

// hostOwner starts the pageOwner of a host's page. No app's name has the zero byte.
const hostOwner = "host\x00"

// Rows of the page: app:<app>, docker:<kind> and orphan:<kind>, project and name.
const (
	hostAppRow    = "app:"
	hostDockerRow = "docker:"
	hostOrphanRow = "orphan:"
)

// hostShown reports whether main shows a host's page. The Docker view may be over it.
func (m Model) hostShown() bool {
	return m.tab == tabHost && !m.dashboardShown() && m.hostIndex(m.pageHost) >= 0
}

// pickHost makes the host of the sidebar's row the page's, after the user moved the
// cursor. A daemon's header is of no one host: the page stays.
func (m *Model) pickHost() {
	if h := m.selectedHost(); h != "" {
		m.pageHost = h
	}
}

// closeLostHost closes the page of a host that left the config: the Overview shows, with
// nothing selected and APPS in focus, so that no key acts on what the Overview has there.
func (m *Model) closeLostHost() {
	if m.tab != tabHost || m.dashboardShown() || m.pageHost == "" || m.hostIndex(m.pageHost) >= 0 {
		return
	}
	m.leaveHostPage()
	m.selectNone("")
	m.leaveMain()
}

// hostVisible reports whether that page is on the screen, but for a dialog over it.
func (m Model) hostVisible() bool {
	return m.hostShown() && !m.docker && (!m.narrow() || m.focus == focusMain)
}

// hostSide reports whether the host's ACTIVITY has the place of EVENTS.
func (m Model) hostSide() bool { return !m.docker && m.onePage() && m.hostShown() }

// sidebarHidden reports whether the keys of an app must not take the sidebar's: the
// focus is on the Overview, or beside APPS on a host's page.
func (m Model) sidebarHidden() bool {
	return m.overviewFocused() || m.hostShown() && m.focus != focusSidebar
}

// hostPageApp is the app of the selected row of a host's page, "" when the cursor is on
// another kind of row, on none, or out of the window.
func (m Model) hostPageApp() string {
	if !m.hostVisible() || m.focus != focusMain {
		return ""
	}
	app, ok := strings.CutPrefix(m.pageRowShown(), hostAppRow)
	if !ok {
		return ""
	}
	return app
}

// hostTabApp is the app whose tab a tab's key opens from a host's page: the selected
// row's, else, where main has a row of tabs, the one they are of.
func (m Model) hostTabApp() string {
	if app := m.hostPageApp(); app != "" {
		return app
	}
	if m.tabsShown() {
		return m.rowApp()
	}
	return ""
}

// openHostPage opens a host's page, with main focused and the sidebar on the host.
func (m *Model) openHostPage(host string) {
	m.setScreen("") // a host's screen has no row for it
	m.revealHost(host)
	m.showTab(tabHost)
	m.pageHost = host
	m.focus = focusMain
}

// openHostOrphans is openHostPage at ORPHANS, on its first row.
func (m *Model) openHostOrphans(host string) {
	m.openHostPage(host)
	if !m.hostShown() {
		return
	}
	p, _, _ := m.pageWindow()
	i := slices.IndexFunc(p.rows, func(r pageRow) bool { return strings.HasPrefix(r.id, hostOrphanRow) })
	m.setPage(p, p.lineOf(pagePos{sec: secHostOrphans}), i)
}

// leaveHostPage goes from a host's page to the Overview.
func (m *Model) leaveHostPage() {
	m.setScreen("")
	m.tab, m.dash = tabDetail, true
}

// openHostRow opens the selected row: an app's page, or the Docker view on what the
// row counts.
func (m *Model) openHostRow() tea.Cmd {
	id := m.pageRowShown()
	if app, ok := strings.CutPrefix(id, hostAppRow); ok {
		m.openApp(app, tabDetail)
	} else if kind, ok := m.hostDockerKind(id); ok {
		return m.openDock(kind, m.pageHost)
	}
	return nil
}

// hostDockerKind is the kind that a DOCKER row of the page opens. One that counts 0 opens
// nothing: the view would be on another host's item.
func (m Model) hostDockerKind(id string) (dockKind, bool) {
	name, ok := strings.CutPrefix(id, hostDockerRow)
	st := m.dock.hosts[m.pageHost]
	if !ok || st == nil {
		return 0, false
	}
	kind := slices.IndexFunc(dockKindNames[:], func(k string) bool { return strings.ToLower(k) == name })
	return dockKind(kind), kind >= 0 && dockerTotals(&st.inv)[kind].total > 0
}

// hostOf is the host with its apps, as the Overview has it.
func (m Model) hostOf(host string) ovHost {
	for _, h := range m.overviewHosts() {
		if h.pill.Name == host {
			return h
		}
	}
	return ovHost{pill: model.HostPill{Name: host}}
}

// hostPage lays out the page of a host, w cells wide. The rows of its tables are drawn
// only where the window is.
func (m Model) hostPage(host string, w int) appPage {
	rl := r(m.opts.Theme)
	sty := newOvStyles(rl)
	h := m.hostOf(host)
	p := appPage{secs: []pageSection{{sec: secHostStatus}}}
	var lines []string
	var tables []bodyPart
	next := func(sec pageSec) {
		top := len(lines)
		lines = append(lines, make([]string, m.sectionGap())...)
		p.secs = append(p.secs, pageSection{sec, top, len(lines)})
	}
	// table adds the lines of a table with a row for each id.
	table := func(ids []string, draw func(y0, y1 int) block) {
		t := bodyPart{line: len(lines), n: tableHead + len(ids), draw: draw}
		for i, id := range ids {
			p.rows = append(p.rows, pageRow{id: id, line: t.line + tableHead + i})
		}
		lines, tables = append(lines, make([]string, t.n)...), append(tables, t)
	}
	title := func(text, note string) {
		text = lipgloss.NewStyle().Bold(true).Foreground(rl.Soft).Render(text)
		if note != "" {
			text += sty.dim.Render("  " + note)
		}
		lines = append(lines, text)
	}
	lead := make([]string, m.titleGap()) // under a title with no table
	sel := ""                            // set below, once the rows are known

	lines = append(lines, wrapItems(m.hostStatusItems(h, sty), w)...)
	if facts := m.hostFacts(h, sty, w); len(facts) > 0 {
		next(secHostFacts)
		lines = append(lines, facts...)
	}
	if d, ok := m.daemonStatus(m.daemonOf(host)); ok {
		if d.State != client.DaemonConnected && strings.TrimSpace(d.Err) != "" {
			next(secHostError)
			title("ERROR", "")
			lines = append(lines, lead...)
			text, _ := errorText(d.Err, w)
			for _, ln := range text {
				lines = append(lines, sty.danger.Render("┃")+" "+lipgloss.NewStyle().Foreground(rl.Text).Render(ln))
			}
		}
		if d.Warning != "" {
			next(secHostWarning)
			lines = append(append(lines, section(rl, "WARNINGS", 1)), m.warningRows([]string{d.Warning}, w)...)
		}
	}

	next(secHostApps)
	title("APPS "+strconv.Itoa(len(h.apps)), "")
	if len(h.apps) == 0 {
		lines = append(append(lines, lead...), sty.dim.Render("none"))
	} else {
		ids := make([]string, len(h.apps))
		for i, a := range h.apps {
			ids[i] = hostAppRow + a.App
		}
		table(ids, func(y0, y1 int) block {
			return m.appsTable([]ovHost{h}, sty, sel, w, appsView{oneHost: true, from: y0 - tableHead, to: y1 - tableHead})
		})
	}

	next(secHostDocker)
	why := m.dockerNote(host)
	if st := m.dock.hosts[host]; st == nil || !st.loaded {
		title("DOCKER ON THIS HOST", "")
		lines = append(append(lines, lead...), sty.dim.Render(why))
	} else {
		title("DOCKER ON THIS HOST", "enter opens the Docker view")
		if why != "" {
			lines = append(lines, fit(sty.danger.Render(why), w))
		}
		totals := dockerTotals(&m.dock.hosts[host].inv)
		ids := make([]string, len(totals))
		for i, t := range totals {
			ids[i] = hostDockerRow + t.kind
		}
		table(ids, func(_, _ int) block { return m.dockerTable(totals, sty, sel, w) })
	}

	next(secHostOrphans)
	orphans := m.hostOrphans(host)
	reached, scanned := m.orphansOf[host] // not scanned: it came after the scan
	head, note := "ORPHANS", "left by removed apps · o scans"
	if scanned || len(orphans) > 0 {
		head, note = head+" "+strconv.Itoa(len(orphans)), note+" again"
	}
	if m.orphansBusy && len(orphans) > 0 {
		note = "scanning hosts…"
	} else if len(orphans) > 0 {
		// The first that fits: the time stays, the rest gives way.
		when := "scanned " + m.scannedAt()
		for _, note = range []string{"left by removed apps · " + when + " · o scans again", when + " · o scans again", when} {
			if len(head)+2+ansi.StringWidth(note) <= w {
				break
			}
		}
	}
	title(head, note)
	unsure := m.unreconciledNote()
	if len(orphans) > 0 {
		unsure = m.orphanNotes()
	}
	for _, ln := range unsure {
		for _, part := range wrapWords(ln, w) {
			lines = append(lines, sty.warn.Render(part))
		}
	}
	if len(orphans) > 0 {
		ids := orphanIDs(orphans)
		table(ids, func(y0, y1 int) block { return m.orphansTable(orphans, ids, sty, sel, w, y0-tableHead, y1-tableHead) })
	} else {
		lines = append(lines, lead...)
		switch {
		case m.orphansBusy:
			lines = append(lines, sty.dim.Render("scanning hosts…"))
		case !scanned:
			lines = append(lines, sty.dim.Render("not scanned yet"))
		case !reached || m.scanIncomplete():
			for _, ln := range wrapWords("the last scan could not reach every host. Scanned "+m.scannedAt()+".", w) {
				lines = append(lines, sty.dim.Render(ln))
			}
		case len(unsure) > 0:
			for _, ln := range wrapWords("none found. Scanned "+m.scannedAt()+".", w) {
				lines = append(lines, sty.dim.Render(ln))
			}
		default:
			clean, when := m.icons.Check+" Nothing left behind.", "Scanned "+m.scannedAt()+"."
			if ansi.StringWidth(clean)+1+len(when) <= w {
				lines = append(lines, sty.ok.Render(clean)+" "+sty.dim.Render(when))
			} else {
				lines = append(lines, sty.ok.Render(clean), sty.dim.Render(when))
			}
		}
	}

	ids := p.ids()
	if i := m.pageCursor(ids, hostOwner+host); i >= 0 && m.focus == focusMain {
		sel = ids[i]
	}
	p.body = lazyBody{n: len(lines), draw: func(y0, y1 int) block {
		out := block{w: w, lines: slices.Clone(lines)}
		for _, t := range tables {
			from, to := max(0, y0-t.line), min(t.n, y1-t.line)
			if from >= to {
				continue
			}
			b := t.draw(from, to)
			copy(out.lines[t.line+from:t.line+to], b.lines[from:to])
			for _, hh := range b.hits {
				hh.y += t.line
				out.hits = append(out.hits, hh)
			}
		}
		return out
	}}
	return p
}

// hostStatusItems are the items of the page's first line: whether the host answers, then
// the counts of the Overview's HOSTS row and the newer images.
func (m Model) hostStatusItems(h ovHost, sty ovStyles) []string {
	state := sty.ok.Bold(true).Render("● connected")
	if h.down {
		state = sty.danger.Bold(true).Render("○ " + m.downState(h.pill.Name))
	}
	if len(h.apps) == 0 {
		return []string{state, sty.dim.Render("no apps")}
	}
	synced, c := inSync(sty, h)
	icon := m.icons.Check
	if synced < len(h.apps) {
		icon = m.icons.Sync
	}
	items := []string{state, c.Render(fmt.Sprintf("%s %d/%d in sync", icon, synced, len(h.apps)))}
	containers := containersCell(sty, h.apps, h.down)
	if !strings.Contains(containers, "running") { // it does not say what it counts
		containers = sty.dim.Render("containers ") + containers
	}
	items = append(items, containers)
	updates := 0
	for _, a := range h.apps {
		updates += len(a.Updates)
	}
	if updates > 0 {
		items = append(items, sty.info.Render(m.icons.ImageUpdate+" "+plural(updates, "newer image")))
	}
	return items
}

// hostDaemon is the version and the git interval of the daemon that runs a host, each ""
// when an older one does not send it.
func (m Model) hostDaemon(host string) (version, interval string) {
	if m.multi() {
		d, _ := m.daemonStatus(m.daemonOf(host))
		return d.Version, d.GitInterval
	}
	return m.snap.Version, m.snap.GitInterval
}

// hostNotify is the notify channels of the daemon that runs a host: empty when it has
// none, nil when an older one does not say.
func (m Model) hostNotify(host string) []string {
	if m.multi() {
		d, _ := m.daemonStatus(m.daemonOf(host))
		return d.Notify
	}
	return m.snap.KnownNotify()
}

// hostFacts are the facts of a host that have a value, in two columns where they fit.
func (m Model) hostFacts(h ovHost, sty ovStyles, w int) []string {
	host := h.pill.Name
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	var left, right []fact
	version, interval := m.hostDaemon(host)
	if version != "" {
		left = append(left, fact{"daemon", text.Render("seagull " + oneSpaced(version))})
	}
	// The only host of a daemon stands for the daemon, as in the sidebar.
	d, _ := m.daemonStatus(m.daemonOf(host))
	by, last := h.pill.Transport, m.answered
	if m.soleHost(host) && d.Transport != "" {
		by = d.Transport
	}
	if m.multi() {
		last = d.Since
	}
	if by != "" {
		left = append(left, fact{"reached by", text.Render(oneSpaced(by))})
	}
	// A daemon that answers says nothing about when a host behind it last did.
	silent := m.daemonDown(d.Name) || !m.multi() && m.disconnected
	if !last.IsZero() && (!h.down || silent) {
		left = append(left, fact{"last answer", text.Render(m.stamp(last))})
	}
	if interval != "" {
		right = append(right, fact{"git every", text.Render(oneSpaced(interval))})
	}
	if notify := m.hostNotify(host); len(notify) > 0 {
		right = append(right, fact{"notify", text.Render(oneSpaced(strings.Join(notify, ", ")))})
	} else if notify != nil {
		right = append(right, fact{"notify", sty.dim.Render("none")})
	}
	drafts := countWhere(m.snap.Drafts, func(d model.DraftInfo) bool { return d.Host == host })
	previews := countWhere(m.snap.Previews, func(p model.PreviewInfo) bool { return p.Host == host })
	right = append(right, fact{"drafts", text.Render(strconv.Itoa(drafts)) + sty.dim.Render("  previews ") + text.Render(strconv.Itoa(previews))})
	return factColumns(left, right, sty, w)
}

// ---- docker --------------------------------------------------------------

// dockerNote is why there is no list of the host's Docker, or why it is an old one, ""
// when it is good.
func (m Model) dockerNote(host string) string {
	st := m.dock.hosts[host]
	if st == nil || !st.loaded && st.err == "" {
		return "reading…"
	}
	if st.err == "" {
		return ""
	}
	why := st.err
	if why != dockErrText(model.ErrInventoryUnsupported) {
		why = "could not be read: " + why
	}
	switch {
	case !st.loaded:
		return why
	case st.inv.At.IsZero():
		return "old list · " + why
	}
	return "as of " + m.timeOrDay(st.inv.At) + " · " + why
}

// dockerTotal is a row of DOCKER ON THIS HOST. freed is what removing the unused ones
// gives back, without the unknown ones whose size the daemon does not tell.
type dockerTotal struct {
	kind                   string
	total, unused, unknown int
	freed                  int64
}

func (t *dockerTotal) add(unused bool, size int64) {
	t.total++
	if !unused {
		return
	}
	t.unused++
	if size < 0 {
		t.unknown++
		return
	}
	t.freed += size
}

// dockerTotals counts what a host holds. A container is unused while it does not run,
// and a network that Docker makes itself never is.
func dockerTotals(inv *model.HostInventory) []dockerTotal {
	out := []dockerTotal{{kind: "containers"}, {kind: "images"}, {kind: "volumes"}, {kind: "networks"}}
	for _, c := range inv.Containers {
		out[0].add(c.State != "running", 0)
	}
	for _, i := range inv.Images {
		out[1].add(i.Unused, i.Size)
	}
	for _, v := range inv.Volumes {
		out[2].add(v.Unused, v.Size)
	}
	for _, n := range inv.Networks {
		out[3].add(n.Unused && !n.Builtin, 0)
	}
	return out
}

// freedText is what can be freed, "" for nothing.
func (t dockerTotal) freedText() string {
	var parts []string
	if t.freed > 0 {
		parts = append(parts, sizeText(t.freed))
	}
	if t.unknown > 0 {
		parts = append(parts, strconv.Itoa(t.unknown)+" unknown")
	}
	return strings.Join(parts, " + ")
}

func (m Model) dockerTable(totals []dockerTotal, st ovStyles, sel string, w int) block {
	cols := []column{
		{min: 23},
		{head: "total", min: 15, drop: 1},
		{head: "in use", min: 15, drop: 3},
		{head: "unused", min: 15, drop: 2},
		{head: "can be freed"},
	}
	rows := make([]tableRow, len(totals))
	for i, t := range totals {
		used, unused := strconv.Itoa(t.total-t.unused), st.dim
		if t.kind == "containers" {
			used += " running"
		}
		if t.unused > 0 {
			unused = st.warn
		}
		id := hostDockerRow + t.kind
		rows[i] = tableRow{cells: []string{st.bold.Render(t.kind), st.soft.Render(strconv.Itoa(t.total)), st.soft.Render(used),
			unused.Render(strconv.Itoa(t.unused)), st.soft.Render(t.freedText())}, hit: "hp:" + id, selected: id == sel}
	}
	return m.tableBlock(ovColumns(cols, w), rows, 2, w)
}

// hostInvTickMsg: the page numbered gen has been open for another hostInvEvery.
type hostInvTickMsg struct{ gen int }

func hostInvTickCmd(gen int) tea.Cmd {
	return tea.Tick(hostInvEvery, func(time.Time) tea.Msg { return hostInvTickMsg{gen} })
}

// hostInvTick asks for another read, while the page of that tick is open.
func (m *Model) hostInvTick(gen int) tea.Cmd {
	if gen != m.hostInvGen || m.hostInvOf == "" {
		return nil
	}
	m.hostInvDue = true
	return hostInvTickCmd(gen)
}

// hostInvSync runs after every update: it reads the inventory of a host whose page came
// on show, and again at each tick. A read that is due waits while a dialog or the Docker
// view, which polls by itself, is over the page.
func (m *Model) hostInvSync() tea.Cmd {
	host := ""
	if m.hostShown() && (!m.narrow() || m.focus == focusMain) {
		host = m.pageHost
	}
	var tick tea.Cmd
	if host != m.hostInvOf {
		m.hostInvGen++
		m.hostInvOf, m.hostInvDue = host, host != ""
		if host != "" {
			tick = hostInvTickCmd(m.hostInvGen)
		}
	}
	if !m.hostInvDue || !m.hostVisible() || m.tooSmall() || m.activeOverlay() != ovNone {
		return tick
	}
	m.hostInvDue = false
	st := m.dock.host(host)
	if st.busy {
		return tick // the answer on its way will do
	}
	st.busy = true
	return tea.Batch(tick, m.dockRead(host))
}

// ---- orphans -------------------------------------------------------------

// hostOrphans are the orphans that the last scan found on a host.
func (m Model) hostOrphans(host string) []model.Orphan {
	var out []model.Orphan
	for _, o := range m.orphans {
		if o.Host == host {
			out = append(out, o)
		}
	}
	return out
}

// orphanIDs are the ids of the orphans' rows, each one's own.
func orphanIDs(orphans []model.Orphan) []string {
	out, seen := make([]string, len(orphans)), map[string]int{}
	for i, o := range orphans {
		id := hostOrphanRow + o.Kind + "\x00" + o.Project + "\x00" + o.Name
		if seen[id]++; seen[id] > 1 {
			id += "\x00" + strconv.Itoa(seen[id])
		}
		out[i] = id
	}
	return out
}

// hostsUp are the hosts of the snapshot, and whether each can be reached.
func (m Model) hostsUp() map[string]bool {
	out := make(map[string]bool, len(m.snap.Hosts))
	for _, p := range m.snap.Hosts {
		out[p.Name] = !m.hostDown(p)
	}
	return out
}

// scanIncomplete reports whether the last scan could not reach every host: its own
// answer says so, or the daemon's snapshot.
func (m Model) scanIncomplete() bool { return m.orphansInc || m.snap.OrphansIncomplete }

// scannedAt says when the last orphan scan landed: "at 15:04", with the day before it
// when that is not today.
func (m Model) scannedAt() string {
	at := m.orphansAt.Local().Format("15:04")
	if day := m.timeOrDay(m.orphansAt); day != at {
		return "on " + day + " at " + at
	}
	return "at " + at
}

// orphanNotes say why the report may be short.
func (m Model) orphanNotes() []string {
	var out []string
	if m.scanIncomplete() {
		out = append(out, "some hosts could not be scanned — report is a lower bound")
	}
	return append(out, m.unreconciledNote()...)
}

func (m Model) unreconciledNote() []string {
	if m.snap.Unreconciled == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d app(s) not reconciled yet — report may be incomplete", m.snap.Unreconciled)}
}

// orphansTable is ORPHANS, with the rows from from to to drawn.
func (m Model) orphansTable(orphans []model.Orphan, ids []string, st ovStyles, sel string, w, from, to int) block {
	cols := []column{{head: "kind", min: 23}, {head: "name", min: 31, max: max(12, w*3/5)}, {head: "project"}}
	rows := make([]tableRow, len(orphans))
	for i, o := range orphans {
		rows[i] = tableRow{cells: []string{st.soft.Render(o.Kind), st.bold.Render(o.Name), st.orDash(o.Project)},
			hit: "hp:" + ids[i], selected: ids[i] == sel, off: i < from || i >= to}
	}
	return m.tableBlock(ovColumns(cols, w), rows, 2, w)
}

// ---- activity ------------------------------------------------------------

// hostActivities are the rows of ACTIVITY of every app of a host, newest first. Each
// app's operations are paired with its own events.
func (m Model) hostActivities(host string) []activity {
	evs, ops := map[string][]model.Event{}, map[string][]opEntry{}
	var apps []string
	var rows []activity
	for i := range m.snap.Apps {
		if st := &m.snap.Apps[i]; st.Host == host {
			evs[st.App] = nil
			apps = append(apps, st.App)
			rows = m.withPass(rows, st)
		}
	}
	for _, ev := range m.events {
		if _, ok := evs[ev.App]; ok {
			evs[ev.App] = append(evs[ev.App], ev)
		}
	}
	for _, op := range m.ops {
		if _, ok := evs[op.app]; ok && !op.noApp {
			ops[op.app] = append(ops[op.app], op)
		}
	}
	for _, app := range slices.Compact(slices.Sorted(slices.Values(apps))) {
		rows = append(rows, m.paired(evs[app], ops[app])...)
	}
	newestFirst(rows)
	return rows
}
