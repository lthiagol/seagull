package tui

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// ACTIVITY and LOGS: what happened to the app of the page, and the log of its
// selected container. On one page (onePage) they are panels beside the page, or
// below it, in the place of EVENTS; on the other layouts they are the Activity and
// the Log tab. Both draw exactly the rows they have room for.

const (
	opEventLag  = 2 * time.Second // how far outside an operation its event may be dated: the daemon has its own clock
	activityGap = 60              // from here the columns stand two cells apart
)

// opActions are the event actions of an operation, by its verb, where they are not
// the verb itself. The check of an app that is being added records no event.
var opActions = map[string][]string{
	"refresh": {"check"}, "check": {},
	"create": {"draft-create"}, "expiry": {"preview-expiry"}, "discard": {"discard", "preview-discard"},
}

// actions are the event actions of the operation.
func (op opEntry) actions() []string {
	if actions, ok := opActions[op.verb]; ok {
		return actions
	}
	return []string{op.verb}
}

// causes reports whether the event may be the operation's: the same action, dated
// from a little before its start to a little after its end. One that runs has none
// yet: what comes meanwhile is another pass's. One that failed takes no success for
// its own, so that its error stays on show.
func (op opEntry) causes(ev model.Event, now time.Time) bool {
	if op.state == opRunning || op.state == opFailed && eventSync(ev.Result) != model.SyncError {
		return false
	}
	if ev.By == model.ByDaemon {
		return false // no one asked for it
	}
	return slices.Contains(op.actions(), ev.Action) && !ev.Time.Before(op.start.Add(-opEventLag)) && !ev.Time.After(op.end(now).Add(opEventLag))
}

// end is when the operation ended, now while it runs.
func (op opEntry) end(now time.Time) time.Time {
	if op.state == opRunning {
		return now
	}
	return op.start.Add(op.dur)
}

// matchOps is the event of each operation, as an index of evs, -1 for none. Both are
// one app's, oldest first. An event is one operation's, and they pair in order: as
// many pairs as there can be, then those that are nearest in time.
func matchOps(ops []opEntry, evs []model.Event, now time.Time) []int {
	out := make([]int, len(ops))
	for from := 0; from < len(ops); {
		// Only operations whose windows meet can want the same event.
		limit := ops[from].end(now).Add(opEventLag)
		to := from + 1
		for ; to < len(ops) && !ops[to].start.Add(-opEventLag).After(limit); to++ {
			if t := ops[to].end(now).Add(opEventLag); t.After(limit) {
				limit = t
			}
		}
		lo := sort.Search(len(evs), func(i int) bool { return !evs[i].Time.Before(ops[from].start.Add(-opEventLag)) })
		hi := sort.Search(len(evs), func(i int) bool { return evs[i].Time.After(limit) })
		matchRun(ops[from:to], evs[lo:max(lo, hi)], now, lo, out[from:to])
		from = to
	}
	return out
}

// matchRun is matchOps for operations that may share events; lo is added to the
// indexes. best[i][j] is the best pairing of ops[i:] with evs[j:].
func matchRun(ops []opEntry, evs []model.Event, now time.Time, lo int, out []int) {
	type score struct {
		pairs int
		apart time.Duration
	}
	better := func(a, b score) bool { return a.pairs > b.pairs || a.pairs == b.pairs && a.apart < b.apart }
	best := make([][]score, len(ops)+1)
	for i := range best {
		best[i] = make([]score, len(evs)+1)
	}
	pair := func(i, j int) (score, bool) {
		if !ops[i].causes(evs[j], now) {
			return score{}, false
		}
		s := best[i+1][j+1]
		return score{s.pairs + 1, s.apart + evs[j].Time.Sub(ops[i].end(now)).Abs()}, true
	}
	for i := len(ops) - 1; i >= 0; i-- {
		for j := len(evs) - 1; j >= 0; j-- {
			best[i][j] = best[i+1][j]
			if s := best[i][j+1]; better(s, best[i][j]) {
				best[i][j] = s
			}
			if s, ok := pair(i, j); ok && better(s, best[i][j]) {
				best[i][j] = s
			}
		}
	}
	for i, j := 0, 0; i < len(ops); {
		out[i] = -1
		switch {
		case j == len(evs) || best[i][j] == best[i+1][j]:
			i++
		case best[i][j] == best[i][j+1]:
			j++
		default:
			out[i] = lo + j
			i, j = i+1, j+1
		}
	}
}

// activity is a row of ACTIVITY: an event, an operation of this session, or an
// operation with the event it caused.
type activity struct {
	ev *model.Event
	op *opEntry
}

// at is the row's time: the event's, else the operation's start.
func (a activity) at() time.Time {
	if a.ev != nil {
		return a.ev.Time
	}
	return a.op.start
}

// app is the app that the row is of.
func (a activity) app() string {
	if a.ev != nil {
		return a.ev.App
	}
	return a.op.app
}

// id names the row: by its event, else by its operation.
func (a activity) id() string {
	if a.ev != nil {
		return eventHitID(*a.ev)
	}
	return opID(*a.op)
}

// is reports whether id names the row. An operation's id also names the row of the
// event it became.
func (a activity) is(id string) bool {
	return a.id() == id || a.op != nil && opID(*a.op) == id
}

// opID names an operation, or the pass of an app that has no operation here (daemonPass).
func opID(op opEntry) string {
	if op.id == 0 {
		return "run:" + op.app
	}
	return "op:" + strconv.Itoa(op.id)
}

// maxPassAge is the longest that a pass may be said to run: past it the daemon's clock
// and this machine's do not agree.
const maxPassAge = 24 * time.Hour

// passAge is how long a pass has run that began at since on the daemon's clock, which
// may be ahead of this machine's. ok is false when that is not known or makes no sense.
func (m Model) passAge(since time.Time) (age time.Duration, ok bool) {
	if since.IsZero() {
		return 0, false
	}
	if age = m.now().Sub(since); age < 0 {
		age = 0
	}
	return age, age <= maxPassAge
}

// daemonPass is the pass that runs for an app and that no operation of this session
// asked for, as an operation with no id; nil when there is none or the daemon does not
// say what runs.
func (m Model) daemonPass(st *model.AppStatus) *opEntry {
	if !st.InFlight || st.InFlightSince.IsZero() || st.InFlightAction == "" || m.hostKeyDown(st.Host) {
		return nil
	}
	for _, op := range m.ops {
		// One that ended may be ahead of the snapshot, which still has its pass.
		own := op.state == opRunning || !st.InFlightSince.Before(op.start.Add(-opEventLag)) && !st.InFlightSince.After(op.end(m.now()))
		if op.app == st.App && !op.noApp && own && slices.Contains(op.actions(), st.InFlightAction) {
			return nil
		}
	}
	return &opEntry{verb: st.InFlightAction, app: st.App, start: st.InFlightSince, state: opRunning}
}

// withPass are the rows of an app with that of its daemonPass.
func (m Model) withPass(rows []activity, st *model.AppStatus) []activity {
	if op := m.daemonPass(st); op != nil {
		rows = append(rows, activity{op: op})
	}
	return rows
}

// opTook is how long an operation took, or runs so far; "" when that is not known.
func (m Model) opTook(op opEntry) string {
	if op.id != 0 {
		return durText(m.opDur(op))
	}
	if age, ok := m.passAge(op.start); ok && op.state == opRunning {
		return durText(age)
	}
	return ""
}

// eventTook is how long what the event records took, "" when the daemon does not say.
func eventTook(ev model.Event) string {
	if ev.TookMs <= 0 {
		return ""
	}
	return durText(time.Duration(ev.TookMs) * time.Millisecond)
}

// activities are the rows of the app's ACTIVITY, newest first.
func (m Model) activities(st *model.AppStatus) []activity {
	if st == nil {
		return nil
	}
	var ops []opEntry
	for _, op := range m.ops {
		if op.app == st.App && !op.noApp {
			ops = append(ops, op)
		}
	}
	rows := m.withPass(m.paired(m.appEvents(st), ops), st)
	newestFirst(rows)
	return rows
}

// paired are the rows of one app's events, newest first, and operations, oldest first:
// a row for each event, with the operation that caused it, and for each other operation.
func (m Model) paired(evs []model.Event, ops []opEntry) []activity {
	slices.Reverse(evs)
	rows := make([]activity, len(evs), len(evs)+len(ops))
	for i := range evs {
		rows[i].ev = &evs[i]
	}
	for i, j := range matchOps(ops, evs, m.now()) {
		if j >= 0 {
			rows[j].op = &ops[i]
			continue
		}
		rows = append(rows, activity{op: &ops[i]})
	}
	return rows
}

// newestFirst sorts rows that are oldest first.
func newestFirst(rows []activity) {
	slices.Reverse(rows)
	slices.SortStableFunc(rows, func(a, b activity) int { return b.at().Compare(a.at()) })
}

// activityRows are the rows of the ACTIVITY on show: of the app, or on a host's page of
// all its apps. activityOwner names whose they are, "" for no one's.
func (m Model) activityRows() []activity {
	if m.hostShown() {
		return m.hostActivities(m.pageHost)
	}
	return m.activities(m.currentApp())
}

func (m Model) activityOwner() string {
	if m.hostShown() {
		return hostOwner + m.pageHost
	}
	if st := m.currentApp(); st != nil {
		return st.App
	}
	return ""
}

// ---- place and focus -----------------------------------------------------

// appSide reports whether ACTIVITY and LOGS have the place of EVENTS: an app's page
// is on show, with panels beside or below it.
func (m Model) appSide() bool { return !m.docker && m.composeOnPage() }

// sidePanels is what stands beside main, or below it: EVENTS, ACTIVITY and LOGS on an
// app's page, ACTIVITY on a host's, CONTAINER and IMAGE on a container's, with ACTIVITY where there is room,
// and the selected item's in the Docker view.
func (m Model) sidePanels(w, h int) block {
	wide := m.layout() == layoutWide
	switch {
	case m.dockSide():
		return m.dockPanels(w, h)
	case !m.appSide() && !m.containerSide() && !m.hostSide():
		return m.eventsPanel(w, h)
	case h <= 0:
		return block{w: w}
	case m.hostSide():
		return m.activityPanel(w, h)
	case m.containerSide() && wide:
		facts, image := containerHeights(h)
		return vstack(m.ctrPanel(focusFacts, w, facts), m.ctrPanel(focusImage, w, image), m.activityPanel(w, h-facts-image))
	case m.containerSide():
		return hstack(m.ctrPanel(focusFacts, w/2, h), m.ctrPanel(focusImage, w-w/2, h))
	case wide:
		top := activityHeight(h)
		return vstack(m.activityPanel(w, top), m.logsPanel(w, h-top))
	}
	return hstack(m.activityPanel(w/2, h), m.logsPanel(w-w/2, h))
}

// sideLead is the blank rows above what a panel of the app holds: one in the right
// column, as in main.
func (m Model) sideLead() int {
	if m.layout() == layoutWide {
		return 1
	}
	return 0
}

// activityRoom and logsRoom are the cells that ACTIVITY and LOGS have for what they
// hold, on their panel or tab.
func (m Model) activityRoom() (w, h int) {
	switch {
	case m.tab == tabActivity:
		return m.bodyWidth(), m.bodyRows(m.middleHeight())
	case m.hostSide() && m.layout() == layoutWide:
		return m.sideWidth() - 4, max(0, m.middleHeight()-2-m.sideLead())
	case m.hostSide():
		return m.width - 4, max(0, m.eventsHeight()-2)
	case m.containerSide() && m.layout() == layoutWide:
		facts, image := containerHeights(m.middleHeight())
		return m.sideWidth() - 4, max(0, m.middleHeight()-facts-image-2-m.sideLead())
	case m.layout() == layoutWide:
		return m.sideWidth() - 4, max(0, activityHeight(m.middleHeight())-2-m.sideLead())
	}
	return m.width/2 - 4, max(0, m.eventsHeight()-2)
}

func (m Model) logsRoom() (w, h int) {
	switch {
	case m.tab == tabLogs, m.tab == tabContainer:
		return m.bodyWidth(), m.bodyRows(m.middleHeight())
	case m.layout() == layoutWide:
		return m.sideWidth() - 4, max(0, m.middleHeight()-activityHeight(m.middleHeight())-2-m.sideLead())
	}
	return m.width - m.width/2 - 4, max(0, m.eventsHeight()-2)
}

// logsInMain reports whether main shows a log: the Log tab or a container's page.
func (m Model) logsInMain() bool {
	return (m.tab == tabLogs || m.tab == tabContainer) && !m.dashboardShown()
}

// activityFocused and logsFocused report whether the keys act on ACTIVITY and on
// LOGS, as a panel or as what main shows.
func (m Model) activityFocused() bool {
	return m.focus == focusActivity || m.focus == focusMain && m.tab == tabActivity && !m.dashboardShown() && !m.docker
}

func (m Model) logsFocused() bool {
	return m.focus == focusLogs || m.focus == focusMain && m.logsInMain() && !m.docker
}

// besidePage reports whether the focus is on a panel that belongs to the page of an
// app, of a host or of a container.
func (m Model) besidePage() bool {
	return m.focus == focusActivity || m.focus == focusLogs || m.boxFocused()
}

// openPanel focuses a panel of the app's page, which shows them again when they are
// hidden.
func (m *Model) openPanel(f focus) {
	if m.currentApp() == nil {
		return
	}
	if !m.eventsShown() {
		m.evHeightIdx = evHeightDefault
	}
	m.focus = f
}

// ---- ACTIVITY ------------------------------------------------------------

func (m Model) activityPanel(w, h int) block {
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusActivity)
	bw, bh := m.activityRoom()
	body := vstack(blank(bw, m.sideLead()), m.activityBlock(bw, bh))
	of := m.selectedApp()
	if m.hostShown() {
		of = m.pageHost
	}
	title := "ACTIVITY · " + oneLineText(m.label(of)) + " · " + strconv.Itoa(len(m.activityRows()))
	out := framedPanel(title, m.hint("newest first"), m.paneKeys(focusActivity, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:activity", x: 0, y: 0, w: w, h: h})
	return out
}

// shortVerb is the name of an action in a table: the column of a long one would take the
// room of the others.
func shortVerb(verb string) string {
	switch verb {
	case "pause-reconcile":
		return "hold"
	case "resume-reconcile":
		return "resume"
	}
	return verb
}

// activityCells are a row's texts: time, action, result, took and what.
func (m Model) activityCells(a activity) [5]string {
	var c [5]string
	at := a.at().Local()
	c[0] = m.clockOrDay(at, "15:04:05")
	if c[0] == at.Format("Jan 02") { // another day
		c[0] += at.Format(" 15:04")
	}
	if a.op != nil {
		c[3] = m.opTook(*a.op)
	}
	if a.ev != nil {
		if took := eventTook(*a.ev); took != "" {
			c[3] = took
		}
		c[1], c[2], c[4] = shortVerb(a.ev.Action), a.ev.Result, a.ev.Summary
		if c[2] == "ok" {
			c[2] = "OK"
		}
	} else {
		c[1], c[4] = shortVerb(a.op.verb), a.op.text
		if c[1] == "refresh" {
			c[1] = "check" // what its event is called
		}
		switch a.op.state {
		case opRunning:
			c[2], c[4] = spinGlyph(m.spinFrame)+" running", "in progress"
		case opOK:
			c[2] = "OK"
		case opFailed:
			c[2] = string(model.SyncError)
		}
	}
	for i := range c {
		c[i] = oneLineText(c[i])
	}
	return c
}

// activityBlock is the table of ACTIVITY in h rows of w cells: the heads, which
// stay, and the rows on show. Each row is an act:<id> hit.
func (m Model) activityBlock(w, h int) block {
	rows := m.activityRows()
	if len(rows) == 0 {
		why := m.noAppText()
		if m.hostShown() {
			why = "nothing happened on " + m.label(m.pageHost) + " yet"
		} else if st := m.currentApp(); st != nil {
			why = "nothing happened to " + m.label(st.App) + " yet"
		}
		return blockWindow(block{w: w, lines: []string{m.hint(why)}}, 0, w, h)
	}
	rl := r(m.opts.Theme)
	cols := []column{
		{head: "time", min: 8},
		{head: "action", min: 7, max: 16},
		{head: "result", min: 9, max: 12},
		{head: "took", min: 6, drop: 1, right: true},
		{head: "what", min: 10, flex: true},
	}
	// Every row counts for the widths, so that scrolling does not move the columns.
	timed := false
	texts := make([][5]string, len(rows))
	for i, a := range rows {
		texts[i] = m.activityCells(a)
		timed = timed || texts[i][3] != ""
		for c := range cols[:4] {
			cols[c].min = max(cols[c].min, ansi.StringWidth(texts[i][c]))
		}
	}
	if !timed {
		cols = slices.Delete(cols, 3, 4)
	}
	// On a host's page each row says whose it is.
	apps := make([]string, len(rows))
	if m.hostShown() {
		app := column{head: "app", min: 8, max: 20, drop: 2}
		for i, a := range rows {
			apps[i] = oneLineText(m.label(a.app()))
			app.min = max(app.min, min(app.max, ansi.StringWidth(apps[i])))
		}
		cols = slices.Insert(cols, 1, app)
	}
	n := max(0, h-tableHead)
	cur, off := m.activityCursor(rows), m.activityOffset(rows, n)
	dim, soft, text := lipgloss.NewStyle().Foreground(rl.Dim), lipgloss.NewStyle().Foreground(rl.Soft), lipgloss.NewStyle().Foreground(rl.Text)
	var out []tableRow
	for i := off; i < min(len(rows), off+n); i++ {
		a, c := rows[i], texts[i]
		result := dim
		if a.ev == nil && a.op.state == opRunning {
			result = lipgloss.NewStyle().Foreground(rl.Info)
		}
		switch c[2] {
		case "OK", string(model.SyncSynced):
			result = lipgloss.NewStyle().Foreground(rl.OK)
		case string(model.SyncOutOfSync):
			result = lipgloss.NewStyle().Foreground(rl.Warn)
		case string(model.SyncError), "error":
			result = lipgloss.NewStyle().Foreground(rl.Danger)
		}
		cells := []string{dim.Render(c[0]), text.Render(c[1]), result.Render(c[2]), soft.Render(c[3]), soft.Render(c[4])}
		if !timed {
			cells = slices.Delete(cells, 3, 4)
		}
		if m.hostShown() {
			cells = slices.Insert(cells, 1, soft.Render(apps[i]))
		}
		out = append(out, tableRow{cells: cells, hit: "act:" + a.id(), selected: i == cur && m.activityFocused()})
	}
	gap := 1
	if w >= activityGap {
		gap = 2
	}
	return blockWindow(m.tableBlock(cols, out, gap, w), 0, w, h)
}

// activityCursor is the selected row. It belongs to the app or the host it was made on;
// another one starts at its newest. When the row is gone the one now at its place has it.
func (m Model) activityCursor(rows []activity) int {
	if of := m.activityOwner(); of == "" || of != m.actApp {
		return 0
	}
	// The operation of an event's row leaves the log before the event does.
	for _, id := range []string{m.actSel, m.actEv} {
		if i := slices.IndexFunc(rows, func(a activity) bool { return a.is(id) }); i >= 0 {
			return i
		}
	}
	return clamp(m.actIdx, 0, max(0, len(rows)-1))
}

// activityOffset is the first row on show of n. While ACTIVITY has the focus the
// selected row stays in the window.
func (m Model) activityOffset(rows []activity, n int) int {
	off := 0
	if of := m.activityOwner(); of != "" && of == m.actApp {
		off = m.actOff
	}
	if m.activityFocused() {
		off = rowInWindow(off, m.activityCursor(rows), n)
	}
	return scrollFit(off, len(rows), n)
}

// setActivity selects row i with the window at off. The row of an operation is
// known by it, whichever event it is paired with later, and by its event once the
// operation log has dropped it.
func (m *Model) setActivity(rows []activity, i, off int) {
	if of := m.activityOwner(); of != "" && i >= 0 && i < len(rows) {
		m.actApp, m.actSel, m.actEv, m.actIdx, m.actOff = of, rows[i].id(), rows[i].id(), i, off
		if rows[i].op != nil {
			m.actSel = opID(*rows[i].op)
		}
	}
}

func (m Model) activityWindow() (rows []activity, n int) {
	_, h := m.activityRoom()
	return m.activityRows(), max(0, h-tableHead)
}

// moveActivity selects row i, clamped, and scrolls the least that shows it.
func (m *Model) moveActivity(i int) {
	rows, n := m.activityWindow()
	i = clamp(i, 0, max(0, len(rows)-1))
	m.setActivity(rows, i, scrollFit(rowInWindow(m.activityOffset(rows, n), i, n), len(rows), n))
}

// scrollActivity scrolls by d rows; the selected row stays in the window.
func (m *Model) scrollActivity(d int) {
	rows, n := m.activityWindow()
	off := scrollFit(m.activityOffset(rows, n)+d, len(rows), n)
	m.setActivity(rows, clamp(m.activityCursor(rows), off, off+max(1, n)-1), off)
}

// settleActivity runs after every update: it records the row that a focused list has
// selected, so that the selection stays on it as others come and go.
func (m *Model) settleActivity() {
	if m.activityFocused() {
		rows, n := m.activityWindow()
		m.setActivity(rows, m.activityCursor(rows), m.activityOffset(rows, n))
	}
	if m.focus == focusMain && m.tab == tabOps && !m.dashboardShown() && len(m.ops) > 0 {
		m.pinOps(m.opsTabCursor())
	}
}

// openActivity opens row i in the event dialog.
func (m *Model) openActivity(rows []activity, i int) {
	m.openRow(listActivity, m.activityOwner(), rows, i)
}

// ---- LOGS ----------------------------------------------------------------

// logTarget is the container whose log is on show: the container page's own, none once
// it is gone, else the one under the cursor of the app's page. With none picked, or the
// cursor on another row, it is the one it was, else the first.
func (m Model) logTarget() (app, name string) {
	if m.containerShown() {
		if m.shownContainer() == nil {
			return "", ""
		}
		return m.ctrApp, m.ctrName
	}
	st := m.currentApp()
	if st == nil || len(st.Live) == 0 {
		return "", ""
	}
	if m.pageApp == st.App && m.pageSel != "" {
		ids := m.pageRowIDs(st, m.bodyWidth())
		if i := m.pageCursor(ids, st.App); i >= 0 {
			if name, ok := strings.CutPrefix(ids[i], "ctr:"); ok {
				return st.App, name
			}
		}
	}
	if m.ctrApp == st.App && containerIndex(st, m.ctrName) >= 0 {
		return st.App, m.ctrName
	}
	return st.App, st.Live[0].Name
}

// logRead reports whether the log read last is the one that the page shows.
func (m Model) logRead() bool {
	app, name := m.logTarget()
	return name != "" && app == m.ctrApp && name == m.ctrName
}

// logsPlaced reports whether the screen has a place for the log of the page's
// container. A dialog or the Docker view may be over it (logsOnShow).
func (m Model) logsPlaced() bool {
	if m.dashboardShown() || m.currentApp() == nil {
		return false
	}
	if m.containerShown() && m.shownContainer() == nil {
		return false // nothing to read from
	}
	if m.logsInMain() {
		return !m.narrow() || m.focus == focusMain
	}
	return m.composeOnPage() && m.eventsShown()
}

// logsOnShow reports whether that log is on the screen: only then it is read.
func (m Model) logsOnShow() bool {
	return m.logsPlaced() && !m.docker && !m.tooSmall() && m.activeOverlay() == ovNone
}

// logSync runs after every update: it reads the log of a container that came on
// show, once the selection has rested on it for a tick. Opening the page or the tab
// reads at once. The ticks read it again (followTick).
func (m *Model) logSync() tea.Cmd {
	was, asked := m.logSeen, m.logAsked
	m.logSeen, m.logAsked = m.logsOnShow(), false
	app, name := m.logTarget()
	if !m.logSeen || name == "" {
		m.logRest = ""
		return nil
	}
	if m.logRead() {
		m.logRest = ""
		if !m.ctrBusy && (!m.ctrLoaded || !was && m.logFollow) {
			return m.requestLogs()
		}
		return nil
	}
	if rest := app + "|" + name; !asked && (m.focus == focusSidebar || app == m.ctrApp) {
		if m.logRest != rest {
			m.logRestSeq++
			m.logRest, m.logRested = rest, false
			seq := m.logRestSeq
			return tea.Tick(tickEvery, func(time.Time) tea.Msg { return logRestMsg{seq} })
		}
		if !m.logRested {
			return nil
		}
	}
	m.logRest = ""
	m.setLogContainer(app, name)
	m.logFollow = true
	return m.requestLogs()
}

// logRestMsg: the selection has rested on a container for a tick (logSync).
type logRestMsg struct{ seq int }

func (m Model) logsPanel(w, h int) block {
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusLogs)
	title := "LOGS"
	if _, ctr := m.logTarget(); ctr != "" {
		title += " · " + ctr
	}
	bw, bh := m.logsRoom()
	body := vstack(blank(bw, m.sideLead()), m.logsBlock(bw, bh))
	out := framedPanel(title, m.logsTag(), m.paneKeys(focusLogs, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:logs", x: 0, y: 0, w: w, h: h})
	return out
}

// logsTag says whether the log is followed, "" with no container.
func (m Model) logsTag() string {
	if _, name := m.logTarget(); name == "" {
		return ""
	}
	return m.followTag(!m.logRead() || m.logFollow)
}

// followTag says whether a log is followed.
func (m Model) followTag(follow bool) string {
	rl := r(m.opts.Theme)
	if !follow {
		return lipgloss.NewStyle().Foreground(rl.Warn).Render("paused")
	}
	return lipgloss.NewStyle().Foreground(rl.OK).Render("following")
}

// logsBody is what LOGS holds: the log read last when it is this container's. On the
// container's page with tabs its facts come first.
func (m Model) logsBody() lazyBody {
	st := m.currentApp()
	why := ""
	switch {
	case m.containerShown():
		if m.shownContainer() == nil {
			return lazyBody{head: []string{m.goneText()}}
		}
		body := m.logBody()
		if !m.onePage() {
			body.head = append(m.containerHead().lines, body.head...)
		}
		return body
	case st == nil:
		why = m.noAppText()
	case liveUnknown(st) && st.Sync == model.SyncError:
		why = "containers not known: the last " + m.failWord(st)
	case liveUnknown(st):
		why = "containers not known: not checked yet"
	case len(st.Live) == 0:
		why = "no container to read from"
	case !m.logRead():
		why = "loading logs…"
	default:
		return m.logBody()
	}
	return lazyBody{head: []string{m.hint(why)}}
}

func (m Model) logsBlock(w, h int) block {
	body := m.logsBody()
	off := m.logsOffset(body.len(), h)
	return blockWindow(body.rows(w, off, off+h), off, w, h)
}

// logsHead is what stands above the log in logsBody.
func (m Model) logsHead() ctrHead {
	if m.onePage() || !m.containerShown() || m.shownContainer() == nil {
		return ctrHead{}
	}
	return m.containerHead()
}

// placeLogs scrolls to line off of logsBody. logOff counts from the log's own first
// line, so the place in it is the same on every layout; above the log the place is a
// section's (logAt).
func (m *Model) placeLogs(off int) {
	head := m.logsHead()
	if m.logOff = off - len(head.lines); m.logOff < 0 {
		m.logAt = head.at(off)
	}
}

// logsOffset is the first line on show of n in h rows: following pins the view to
// the newest.
func (m Model) logsOffset(n, h int) int {
	if m.logFollow || !m.logRead() {
		return scrollFit(n, n, h)
	}
	head := m.logsHead()
	if m.logOff < 0 && len(head.lines) > 0 {
		return scrollFit(head.lineOf(m.logAt), n, h)
	}
	return scrollFit(m.logOff+len(head.lines), n, h)
}

// scrollLogs scrolls the log by d lines; scrolling up leaves the newest lines.
func (m *Model) scrollLogs(d int) {
	if !m.logRead() {
		return
	}
	_, h := m.logsRoom()
	n := m.logsBody().len()
	was := m.logsOffset(n, h)
	off := scrollFit(was+d, n, h)
	m.placeLogs(off)
	m.logFollow = m.logFollow && off == was
}

// toggleLogs turns the follow of LOGS off, with the view where it is, or on.
func (m *Model) toggleLogs() tea.Cmd {
	if !m.logRead() || !m.ctrLoaded {
		return nil // it follows once it is read
	}
	if m.logFollow {
		_, h := m.logsRoom()
		m.placeLogs(m.logsOffset(m.logsBody().len(), h))
		m.logFollow = false
		return nil
	}
	return m.followLogs()
}

// followLogs goes to the newest line and stays on it.
func (m *Model) followLogs() tea.Cmd {
	if !m.logRead() {
		return nil
	}
	m.logFollow = true
	return m.requestLogs()
}

// logsMoveDoes is what j/k do in LOGS, for the key bar.
func (m Model) logsMoveDoes() string {
	if _, h := m.logsRoom(); m.logRead() && m.logsBody().len() > h {
		return "scroll"
	}
	return ""
}
