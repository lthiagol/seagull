package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// An app's page: its sections one under another, as one scrolling body. On tall
// terminals (onePage) it has everything, down to the compose file, and there is
// no tab row. On the others it is the Detail tab, without the compose file.
//
// appPage is the one place that knows which line a section or a row is on: the
// drawing, the hits, the cursor and the scroll all read it.

const (
	factW     = 12  // the label column of the facts
	factsTwoW = 110 // from here the facts are in two columns
	errMax    = 6   // the most lines of an error on the page
	errRowID  = "err"
	itemGap   = "     " // between two items of a line
)

// pageRow is a row the page's cursor stops on: the error, when the page does not show
// all of it (errRowID), a container (ctr:<name>), or a file or a seal of a draft
// (draftFileRow, draftSealRow).
type pageRow struct {
	id   string
	line int
}

// pageSec names a section of the page, in the order they are drawn. The compose
// file's text is one of its own, so that a line of it keeps its place whatever its
// title says above it.
type pageSec int

const (
	secStatus pageSec = iota
	secFacts
	secBlocked // the clashes of a preview: what stops its sync comes before the rest
	secError
	secWarnings
	secClashes // this one, secChanged, secFiles, secSeals and secEntry are a draft's
	secChanged
	secFiles
	secSeals
	secPending
	secContainers
	secEntry
	secCompose
	secFile
)

// pageSection is where a section of the page is: its first line, and top, the first
// of the blank lines above it.
type pageSection struct {
	sec       pageSec
	top, line int
}

// pagePos is a line of the page: its section and the line in it, below 0 in the
// blank lines above.
type pagePos struct {
	sec  pageSec
	line int
}

// appPage is an app's page with the lines its parts are on.
type appPage struct {
	body lazyBody
	rows []pageRow
	secs []pageSection
}

// at is the place of line y.
func (p appPage) at(y int) pagePos {
	s := p.secs[0]
	for _, next := range p.secs[1:] {
		if next.top > y {
			break
		}
		s = next
	}
	return pagePos{s.sec, y - s.line}
}

// lineOf is the line of a place. In a section that shrank it is the nearest one
// left; of a section that is gone, the start of the next.
func (p appPage) lineOf(at pagePos) int {
	for i, s := range p.secs {
		if s.sec > at.sec {
			return s.line
		}
		if s.sec == at.sec {
			end := p.body.len()
			if i+1 < len(p.secs) {
				end = p.secs[i+1].top
			}
			return clamp(s.line+at.line, s.top, end-1)
		}
	}
	return p.body.len()
}

// onePage reports whether the layout shows an app as one page, with no tab row.
func (m Model) onePage() bool {
	l := m.layout()
	return l == layoutPage || l == layoutWide
}

// pageShown reports whether main shows an app's sections: its page, or the
// Detail tab. The selection may be no app at all.
func (m Model) pageShown() bool {
	return m.tab == tabDetail && !m.dashboardShown() && m.currentApp() != nil
}

// composeOnPage reports whether main shows a page with the compose file in it.
func (m Model) composeOnPage() bool { return m.onePage() && m.pageShown() }

// sectionGap is the blank lines between two sections.
func (m Model) sectionGap() int {
	if m.height >= tallH {
		return 2
	}
	return 1
}

// appPage lays out the page of st, w cells wide.
func (m Model) appPage(st *model.AppStatus, w int) appPage {
	rl := r(m.opts.Theme)
	sty := newOvStyles(rl)
	p := appPage{secs: []pageSection{{sec: secStatus}}}
	var lines []string
	var hits []hit
	lead := make([]string, m.titleGap()) // under a title with no table
	title := func(s string) string { return lipgloss.NewStyle().Bold(true).Foreground(rl.Soft).Render(s) }
	next := func(sec pageSec) {
		top := len(lines)
		lines = append(lines, make([]string, m.sectionGap())...)
		p.secs = append(p.secs, pageSection{sec, top, len(lines)})
	}
	ids := m.pageRowIDs(st, w)
	sel := ""
	if i := m.pageCursor(ids, st.App); i >= 0 && m.focus == focusMain {
		sel = ids[i]
	}

	items, facts := m.statusItems(st, sty), []string(nil)
	draft, isDraft := m.draftInfo(st.App)
	preview, isPreview := m.previewInfo(st.App)
	switch {
	case isDraft:
		items, facts = m.draftStatusItems(st, draft, items, sty), m.draftFacts(st, draft, sty, w)
	case isPreview:
		items, facts = m.previewStatusItems(st, preview, items, sty), m.previewFacts(st, preview, sty, w)
	default:
		facts = m.factLines(st, sty, w)
	}
	// add puts the parts of a draft or a preview on the page.
	add := func(secs []draftSection) {
		for _, s := range secs {
			next(s.sec)
			at := len(lines)
			lines = append(lines, s.lines...)
			for _, part := range s.parts {
				part.line += at
				p.body.parts = append(p.body.parts, part)
			}
			for _, row := range s.rows {
				row.line += at
				p.rows = append(p.rows, row)
			}
		}
	}

	lines = append(lines, wrapItems(items, w)...)
	if len(facts) > 0 {
		next(secFacts)
		lines = append(lines, facts...)
	}
	if isPreview && len(preview.Clashes) > 0 {
		add([]draftSection{m.clashSection(secBlocked, preview.Clashes, "sync", m.previewClashNote(st), sty, w)})
	}

	if st.Error != "" {
		next(secError)
		lines = append(append(lines, title("ERROR")), lead...)
		top := len(lines)
		block, opens := m.errorLines(st, sty, w, sel == errRowID)
		lines = append(lines, block...)
		if opens {
			p.rows = append(p.rows, pageRow{id: errRowID, line: len(lines) - 1})
			hits = append(hits, hit{id: errRowID, x: 0, y: top, w: w, h: len(block)})
		}
	}
	if len(st.Warnings) > 0 {
		next(secWarnings)
		lines = append(lines, section(rl, "WARNINGS", len(st.Warnings)))
		lines = append(lines, m.warningRows(st.Warnings, w)...)
	}

	if isDraft {
		add(m.draftSections(draft, sty, sel, w))
	}

	n := countPending(st)
	if n > 0 || !isDraft {
		next(secPending)
	}
	if n == 0 && !isDraft {
		head, none := section(rl, "PENDING CHANGES", 0), sty.dim.Render("none")
		if st.Sync == model.SyncError {
			head, none = title("PENDING CHANGES"), sty.dim.Render("not known: the last "+m.failWord(st))
		}
		lines = append(append(lines, head), lead...)
		if st.Sync == model.SyncSynced && !m.hostKeyDown(st.Host) {
			none = sty.ok.Render(m.icons.Check + " What runs is what git says")
		}
		lines = append(lines, none)
	} else if n > 0 {
		lines = append(lines, title("PENDING CHANGES ")+sty.warn.Bold(true).Render(strconv.Itoa(n))+sty.dim.Render("  live now → what git says"))
		lines = append(lines, m.pendingTable(st, sty, w).lines...)
	}

	next(secContainers)
	newerShown := false
	switch {
	case liveUnknown(st):
		why := "not known: the last " + m.failWord(st)
		if st.Sync != model.SyncError {
			why = "not known: not checked yet"
		}
		lines = append(append(append(lines, title("CONTAINERS")), lead...), sty.dim.Render(why))
	case len(st.Live) == 0:
		lines = append(append(append(lines, section(rl, "CONTAINERS", 0)), lead...), sty.dim.Render("none"))
	default:
		lines = append(lines, section(rl, "CONTAINERS", len(st.Live)))
		at := len(lines)
		table := m.containersTable(st, sty, sel, w)
		lines = append(lines, table.lines...)
		newerShown = strings.Contains(ansi.Strip(table.lines[0]), newerHead)
		for i, c := range st.Live {
			p.rows = append(p.rows, pageRow{id: "ctr:" + c.Name, line: at + tableHead + i})
		}
		for _, h := range table.hits {
			h.y += at
			hits = append(hits, h)
		}
	}
	for _, u := range st.Updates {
		if newerShown && slices.ContainsFunc(st.Live, func(c model.Container) bool { return c.Service == u.Service }) {
			continue // its row has it
		}
		lines = append(lines, m.updateLine(u, sty))
	}

	if isDraft {
		add(m.draftEntrySection(draft, sty))
	}

	if m.onePage() {
		next(secCompose)
		file := m.composeBody(st, w)
		lines = append(lines, file.head...)
		if file.n > 0 {
			p.secs = append(p.secs, pageSection{secFile, len(lines), len(lines)})
		}
		p.body.n, p.body.item = file.n, file.item
	}
	p.body.head, p.body.hits = lines, hits
	return p
}

// wrapItems lays items on lines of w cells, itemGap apart.
func wrapItems(items []string, w int) []string {
	var out []string
	for _, it := range items {
		if n := len(out); n > 0 && ansi.StringWidth(out[n-1])+len(itemGap)+ansi.StringWidth(it) <= w {
			out[n-1] += itemGap + it
			continue
		}
		out = append(out, it)
	}
	return out
}

// opDoing is what a running operation, or a pass of the daemon, is doing, by its verb.
var opDoing = map[string]string{"sync": "syncing", "refresh": "refreshing", "check": "checking",
	"discard": "discarding", "preview-expire": "expiring", "stop": "stopping", "start": "starting",
	"restart": "restarting", "pause": "pausing", "unpause": "unpausing",
	"pause-reconcile": "holding auto-sync", "resume-reconcile": "resuming auto-sync"}

// passDoing is what the daemon does for the app, as it tells it, and for how long.
func (m Model) passDoing(st *model.AppStatus) string {
	doing := "working"
	if !st.InFlight {
		return doing
	}
	if word := opDoing[st.InFlightAction]; word != "" {
		doing = word
	}
	if age, ok := m.passAge(st.InFlightSince); ok {
		doing += ", " + ago(age)
	}
	return doing
}

// statusItems are the items of the page's first line: the sync state, then the
// health, the containers that run and the newest image.
func (m Model) statusItems(st *model.AppStatus, sty ovStyles) []string {
	down := m.hostKeyDown(st.Host)
	if m.appBusy(st.App) && !down {
		doing := m.passDoing(st)
		for i := len(m.ops) - 1; i >= 0; i-- {
			if op := m.ops[i]; op.app == st.App && op.state == opRunning && opDoing[op.verb] != "" {
				doing = opDoing[op.verb] + ", " + ago(m.opDur(op))
				break
			}
		}
		return []string{sty.info.Bold(true).Render(spinGlyph(m.spinFrame) + " " + doing), sty.dim.Render("s, r and a are off until it ends")}
	}
	n := countPending(st)
	var state string
	switch {
	case down:
		state = sty.danger.Bold(true).Render("last known state · " + m.downText(st.Host))
	case st.Sync == model.SyncError:
		text := m.icons.Err + " " + m.syncFailed(st)
		if st.Paused {
			text += " · paused"
		}
		state = sty.danger.Bold(true).Render(text)
	case st.Paused:
		state = sty.wait.Bold(true).Render(m.icons.Pause + " paused · P resumes")
	case n > 0 && st.AutoSync:
		state = sty.warn.Bold(true).Render(m.icons.Sync + " " + toApply(n))
	case n > 0:
		state = sty.warn.Bold(true).Render(m.icons.Sync + " " + waitsForYou(n))
	default:
		state = m.syncCell(sty, st, false)
	}
	known := st.Health
	if liveUnknown(st) && known == model.HealthMissing {
		known = model.HealthUnknown
	}
	health := healthCell(sty, known, false)
	if st.Health == model.HealthHealthy {
		health = sty.ok.Render(m.icons.Check+" ") + health
	}
	if down {
		health = sty.dim.Render(ansi.Strip(health))
	}
	items := []string{state, health}
	if len(st.Live) > 0 {
		items = append(items, containersCell(sty, []*model.AppStatus{st}, down))
	}
	if len(st.Updates) > 0 {
		items = append(items, sty.info.Render(m.icons.ImageUpdate+" newer image "+newerImage(st.Updates)))
	}
	return items
}

// downText says which host does not answer, and for how long when it is known.
func (m Model) downText(host string) string {
	state := m.downState(host)
	if !m.multi() && m.disconnected {
		return state // it names the daemon
	}
	return m.hostName(host) + " " + state
}

// downState is downText without the host's name.
func (m Model) downState(host string) string {
	if d, ok := m.daemonStatus(m.daemonOf(host)); ok && m.daemonDown(d.Name) {
		return m.silentText(d)
	}
	if !m.multi() && m.disconnected {
		return "daemon not answering"
	}
	return "unreachable"
}

// newerImage is the newest version of the first service that has one, and how
// many more services do. A moved floating tag has no version: its image shows.
func newerImage(us []model.ServiceUpdate) string {
	text := newerVersion(us[0])
	if us[0].Kind == "digest" {
		text = us[0].Image
	}
	if n := len(us) - 1; n > 0 {
		text += " +" + strconv.Itoa(n)
	}
	return text
}

// newerVersion is the version an update brings, and the newer major there is
// besides; the tag, when a floating one moved.
func newerVersion(u model.ServiceUpdate) string {
	switch {
	case u.Kind == "digest":
		return imageTag(u.Image)
	case u.Latest == "":
		return u.Major + " (major)"
	case u.Major != "":
		return u.Latest + ", " + u.Major + " (major)"
	}
	return u.Latest
}

// unchecked reports whether no pass has judged the app. An unsealed draft is one,
// though it has a time.
func unchecked(st *model.AppStatus) bool {
	return st.Sync != model.SyncSynced && st.Sync != model.SyncOutOfSync && st.Sync != model.SyncError
}

// liveUnknown reports whether no pass has said which containers there are, as the
// last one failed or none has run: that none is listed does not mean that none runs.
func liveUnknown(st *model.AppStatus) bool {
	return len(st.Live) == 0 && (st.Sync == model.SyncError || unchecked(st) && st.LastSync.IsZero())
}

// updateLine is one newer image on a line of its own: the service, the image and
// both versions.
func (m Model) updateLine(u model.ServiceUpdate, sty ovStyles) string {
	image, version := imageName(u.Image), newerVersion(u)
	if u.Kind == "digest" {
		image, version = u.Image, u.Latest // the tag stays the same
	}
	return sty.info.Render(m.icons.ImageUpdate) + " " + sty.bold.Render(oneSpaced(u.Service)) + "  " + sty.soft.Render(image) + " " +
		sty.info.Render(strings.TrimLeft(u.Current+" → "+version, " "))
}

// fact is one label and value of the page's facts.
type fact struct{ name, value string }

// factLines are the facts of an app that have a value, in two columns where they
// fit.
func (m Model) factLines(st *model.AppStatus, sty ovStyles, w int) []string {
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	var left, right []fact
	if st.Repo != "" {
		left = append(left, fact{"repo", text.Render(oneSpaced(st.Repo))})
	}
	if rev := st.Revision; rev != "" {
		value := text.Render(rev[:min(7, len(rev))])
		if st.Ref != "" {
			value += sty.dim.Render("  on " + oneSpaced(st.Ref))
		}
		left = append(left, fact{"commit", value})
	}
	if every := m.gitEvery(st); every != "" {
		left = append(left, fact{"git every", text.Render(every)})
	}
	if name := m.label(projectName(st)); name != m.label(st.App) {
		left = append(left, fact{"project", text.Render(name)})
	}
	if t := st.LastDeploy; !t.IsZero() {
		right = append(right, fact{"last sync", text.Render(m.stamp(t))})
	}
	if !st.LastSync.IsZero() && !unchecked(st) {
		right = append(right, fact{"checked", text.Render(m.timeOrDay(st.LastSync))})
	}
	right = append(right, fact{"auto-sync", autoSyncText(st, sty, text)})
	return factColumns(left, right, sty, w)
}

// stamp is a time as a fact shows it: when it was, and how long ago.
func (m Model) stamp(t time.Time) string {
	at := m.clockOrDay(t, "15:04:05")
	if !strings.Contains(at, ":") {
		at += " " + t.Local().Format("15:04")
	}
	return at + ", " + imageAge(m.now().Sub(t)) + " ago"
}

// factColumns are the facts of left and right beside each other, or one under
// another where they do not fit.
func factColumns(left, right []fact, sty ovStyles, w int) []string {
	half := w / 2
	two := w >= factsTwoW && len(left) > 0
	for _, f := range left { // a long value takes the whole width
		two = two && factW+ansi.StringWidth(f.value)+2 <= half
	}
	line := func(f fact) string { return col(sty.dim.Render(f.name), factW) + f.value }
	var out []string
	if two {
		for i := range max(len(left), len(right)) {
			ln := ""
			if i < len(left) {
				ln = line(left[i])
			}
			if i < len(right) {
				ln = col(ln, half) + line(right[i])
			}
			out = append(out, ln)
		}
		return out
	}
	return factRows(slices.Concat(left, right), sty, w)
}

// factRows are facts one under another, each value wrapped to w.
func factRows(facts []fact, sty ovStyles, w int) []string {
	out, _ := factRowsAt(facts, sty, w)
	return out
}

// factRowsAt is factRows with the line that each fact starts on.
func factRowsAt(facts []fact, sty ovStyles, w int) (out []string, starts []int) {
	for _, f := range facts {
		starts = append(starts, len(out))
		for i, part := range strings.Split(lipgloss.Wrap(f.value, max(1, w-factW), ""), "\n") {
			if i > 0 {
				f.name = ""
			}
			out = append(out, col(sty.dim.Render(f.name), factW)+part)
		}
	}
	return out, starts
}

// gitEvery is how often the app's git repo is read, "" when it is not known or
// the app has none.
func (m Model) gitEvery(st *model.AppStatus) string {
	switch {
	case m.isDraft(st.App):
		return ""
	case st.Interval != "":
		return st.Interval
	case m.multi():
		d, _ := m.daemonStatus(m.daemonOf(st.App))
		return d.GitInterval
	}
	return m.snap.GitInterval
}

// autoSyncText is whether seagull applies the app's changes, and what happens
// next when something waits.
func autoSyncText(st *model.AppStatus, sty ovStyles, text lipgloss.Style) string {
	n := countPending(st)
	switch {
	case st.AutoSync && st.Sync == model.SyncError && !st.Paused:
		return text.Render("on") + sty.dim.Render("  tries again by itself")
	case st.AutoSync:
		return text.Render("on")
	case n > 0 && !st.Paused:
		it := "change"
		if n > 1 {
			it = "changes"
		}
		return text.Render("off") + sty.dim.Render("  s applies the "+it)
	}
	return text.Render("off")
}

// pageError is the app's error as its page shows it. A draft's or a preview's may quote
// its files, so it goes without the values, in the event dialog too (eventText).
func (m Model) pageError(st *model.AppStatus) string {
	if m.isPreview(st.App) || m.isDraft(st.App) {
		return maskError(st.Error)
	}
	return st.Error
}

// errorText is an error wrapped to the page, and whether it is longer than the page
// shows. Of a command's output it then keeps the first line, what failed, and the
// end, where the cause is; of one long line the start. An ellipsis marks the cut.
func errorText(text string, w int) (lines []string, cut bool) {
	lines = wrapError(text, w)
	if len(lines) <= errMax {
		return lines, false
	}
	at := errMax - 1 // the line the cut comes after
	if strings.Contains(strings.TrimSpace(text), "\n") {
		at = 0
	}
	tail := lines[len(lines)-(errMax-1-at):]
	lines = append(slices.Clone(lines[:at+1]), tail...)
	lines[at] = ansi.Truncate(lines[at]+" …", max(1, w-2), "…")
	return lines, true
}

// wrapError is an error as the lines beside its bar (errorBar), w cells wide with it.
func wrapError(text string, w int) (lines []string) {
	for _, para := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.TrimSpace(para) != "" {
			lines = append(lines, wrapWords(para, max(1, w-2))...)
		}
	}
	return lines
}

// errorBar is the red bar beside each line of an error.
func errorBar(sty ovStyles) string { return sty.danger.Render("┃") + " " }

// errorOpens reports whether enter opens the error: the page has it cut.
func (m Model) errorOpens(st *model.AppStatus, w int) bool {
	_, cut := errorText(st.Error, w)
	return cut
}

// errorLines is the ERROR section under its title: the error, what it left
// undone and the keys that help. opens is errorOpens; the last line is then the
// cursor's row.
func (m Model) errorLines(st *model.AppStatus, sty ovStyles, w int, selected bool) (out []string, opens bool) {
	rl := r(m.opts.Theme)
	bar := errorBar(sty)
	lines, opens := errorText(st.Error, w)
	for _, ln := range lines {
		out = append(out, bar+lipgloss.NewStyle().Foreground(rl.Text).Render(ln))
	}
	if after := m.afterError(st); after != "" {
		for _, ln := range wrapWords(after, max(1, w-2)) {
			out = append(out, bar+sty.soft.Render(ln))
		}
	}
	var keys []string
	if !st.Paused && !m.appBusy(st.App) {
		keys = append(keys, hintText(rl, footerHint{key: "s", label: "syncs again"}))
	}
	if opens {
		keys = append(keys, hintText(rl, footerHint{key: "enter", label: "full output"}))
	}
	if len(keys) > 0 {
		out = append(out, bar+strings.Join(keys, itemGap))
	}
	if opens && selected {
		last := len(out) - 1
		out[last] = oneLineBar(w, out[last], "", lipgloss.NewStyle().Background(rl.Panel)).lines[0]
	}
	return out, opens
}

// stillPending is the count of the changes that a pass left, "" for none.
func stillPending(n int) string {
	switch {
	case n == 1:
		return "1 change is still pending"
	case n > 1:
		return plural(n, "change") + " are still pending"
	}
	return ""
}

// afterError says what a failed pass left: the changes still pending and that
// nothing runs, where the containers are known. "" when neither.
func (m Model) afterError(st *model.AppStatus) string {
	none := len(st.Live) > 0 && !m.hostKeyDown(st.Host) &&
		!slices.ContainsFunc(st.Live, func(c model.Container) bool { return c.State == "running" })
	text := stillPending(countPending(st))
	switch {
	case none && text == "":
		return "No container runs."
	case none:
		return text + " and no container runs."
	case text == "":
		return ""
	}
	return text + "."
}

// openError opens the event dialog on the whole error of the page's app.
func (m *Model) openError() {
	st := m.currentApp()
	if st == nil || st.Error == "" {
		return
	}
	m.eventModal = &eventModalState{ev: model.Event{Time: st.LastSync, App: st.App, Action: "sync", Result: string(model.SyncError), Summary: st.Error}}
}

// pendingRow is one field change in the cells of PENDING CHANGES.
type pendingRow struct {
	verb, target, field, live, git string
	c                              lipgloss.Style // the verb's
	bare                           bool           // git says only that something changed
}

// pendingRows are the rows of PENDING CHANGES: one per changed field, the verb
// and the container on the first of an item. Env and labels show their keys,
// never a value.
func (m Model) pendingRows(st *model.AppStatus) []pendingRow {
	var out []pendingRow
	for _, it := range st.Diff.Items {
		icon, c := m.opStyle(it.Type)
		row := pendingRow{verb: icon + " " + strings.ToLower(string(it.Type)), target: changeTarget(it), c: lipgloss.NewStyle().Foreground(c)}
		if len(it.Changes) == 0 {
			row.field, row.live = "service", oneSpaced(it.Reason)
			if it.Type == model.DiffCreate {
				row.live, row.git = "not running", oneSpaced(it.Image)
				if row.git == "" && st.Desired != nil {
					row.git = st.Desired.Services[it.Service].Image
				}
				if row.git == "" { // an older daemon does not send the image
					row.git, row.bare = "a new service", true
				}
			} else if row.live == "" {
				row.git, row.bare = "changed", true
			}
			out = append(out, row)
			continue
		}
		for _, ch := range it.Changes {
			row.field = ch.Field
			row.live, row.git, row.bare = changeValues(ch)
			out = append(out, row)
			row.verb, row.target = "", ""
		}
	}
	return out
}

// changedKeys are the keys of a change: "+ A, B" the ones the container does not have,
// "~ C" the others, which without the first (an older daemon) may be new too.
func changedKeys(ch model.FieldChange) (added, changed string) {
	if len(ch.Added) > 0 {
		added = "+ " + strings.Join(ch.Added, ", ")
	}
	var rest []string
	for _, k := range ch.Keys {
		if !slices.Contains(ch.Added, k) {
			rest = append(rest, k)
		}
	}
	if len(rest) > 0 {
		changed = "~ " + strings.Join(rest, ", ")
	}
	return added, changed
}

// changeValues are both sides of a field change as its row has them. bare is a change
// of which nothing more is known.
func changeValues(ch model.FieldChange) (live, git string, bare bool) {
	live, git = oneSpaced(ch.Old), oneSpaced(ch.New)
	if len(ch.Keys) > 0 || ch.Field == "env" || ch.Field == "labels" {
		live = ""
		added, changed := changedKeys(ch)
		git = strings.Join(slices.DeleteFunc([]string{added, changed}, func(s string) bool { return s == "" }), " · ")
	}
	if live == "" && git == "" {
		return "", "changed", true
	}
	return live, git, false
}

// pendingTable is PENDING CHANGES. On one page a long value goes on in the next lines,
// as nothing else shows it; on a tab it is cut, and the Diff tab has the whole of it.
func (m Model) pendingTable(st *model.AppStatus, sty ovStyles, w int) block {
	name := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text).Bold(true)
	var rows []valueRow
	for _, row := range m.pendingRows(st) {
		rows = append(rows, valueRow{lead: []string{row.c.Render(row.verb), name.Render(row.target), sty.soft.Render(row.field)},
			live: row.live, git: row.git, bare: row.bare})
	}
	wrap := wrapNone
	if m.onePage() {
		wrap = wrapValues
	}
	return m.valueTable([]column{
		{min: 9},
		{head: "container", min: 17, max: max(8, w/5)},
		{head: "field", min: 17, max: clamp(w/5, 8, 19)},
	}, []string{"live now", "in git"}, rows, sty, wrap, w)
}

// valueRow is a changed field in a table: the styled cells that name it, and its value
// on both sides. bare is changeValues's.
type valueRow struct {
	lead      []string
	live, git string
	bare      bool
}

// valueWrap is which cells of a valueTable go on in the next lines when they are too
// long; the others are cut.
type valueWrap int

const (
	wrapNone valueWrap = iota
	wrapValues
	wrapAll
)

// valueTable is a table of changed fields: the lead columns, then the values under
// heads: both sides, the second one alone, or none. The value columns share the width
// that the others leave.
func (m Model) valueTable(lead []column, heads []string, rows []valueRow, sty ovStyles, wrap valueWrap, w int) block {
	gap := 2
	if w < 60 {
		gap = 1
	}
	cols := slices.Clone(lead)
	for i, head := range heads {
		c := column{head: head}
		if i < len(heads)-1 {
			c.min = 53
		}
		cols = append(cols, c)
	}
	cols = ovColumns(cols, w)
	values := func(row valueRow) []string { return []string{row.live, row.git}[2-len(heads):] }
	need := make([]int, len(cols))
	for i, c := range cols {
		need[i] = len(c.head)
	}
	for _, row := range rows {
		for i, s := range slices.Concat(row.lead, values(row)) {
			need[i] = max(need[i], ansi.StringWidth(s))
		}
	}
	first := len(lead) // the first value column
	if len(heads) == 2 {
		room := w - (len(cols)-1)*gap
		for i, c := range cols[:first] {
			n := max(need[i], c.min)
			if c.max > 0 {
				n = min(n, c.max)
			}
			room -= n
		}
		cols[first].max = max(1, max(room/2, room-need[first+1]))
	}
	_, widths := fitColumns(cols, need, gap, w)

	// parts is a value as the lines of the cell of column i.
	parts := func(s string, i int) []string {
		if wrap == wrapNone || i >= len(widths) || ansi.StringWidth(s) <= widths[i] {
			return []string{s}
		}
		return wrapWords(s, widths[i])
	}
	var out []tableRow
	for _, row := range rows {
		vals, lines := make([][]string, len(heads)), 1
		leads := make([][]string, first)
		for i, s := range row.lead {
			leads[i] = []string{s}
			if wrap == wrapAll && i < len(widths) && ansi.StringWidth(s) > widths[i] {
				leads[i] = strings.Split(lipgloss.Wrap(s, widths[i], ""), "\n")
			}
			lines = max(lines, len(leads[i]))
		}
		for i, s := range values(row) {
			vals[i] = parts(s, first+i)
			lines = max(lines, len(vals[i]))
		}
		for y := range lines {
			cells := make([]string, len(cols))
			for i, lead := range leads {
				if y < len(lead) {
					cells[i] = lead[y]
				}
			}
			for i, val := range vals {
				if y >= len(val) {
					continue
				}
				switch {
				case i < len(heads)-1 || row.live == "" && row.git == "":
					cells[first+i] = sty.orDash(val[y])
				case row.bare:
					cells[first+i] = sty.dim.Render(val[y])
				default:
					cells[first+i] = sty.ok.Render(val[y])
				}
			}
			out = append(out, tableRow{cells: cells})
		}
	}
	return m.tableBlock(cols, out, gap, w)
}

// newerHead is the head of the column of CONTAINERS that goes first.
const newerHead = "newer image"

// containersTable is CONTAINERS, a row per live container. Rows are ctr:<name>
// hits. Of a host that does not answer the states are the last ones known.
func (m Model) containersTable(st *model.AppStatus, sty ovStyles, sel string, w int) block {
	rl := r(m.opts.Theme)
	down := m.hostKeyDown(st.Host)
	cols := []column{
		{head: "container", min: 23, max: max(12, w-20)},
		{head: "image", min: 33, max: max(20, w/3), drop: 4},
		{head: "state", min: 11},
		{head: "health", min: 11},
		{head: "ports", min: 29, max: max(20, w/4), drop: 3},
		{head: "up", min: 15, drop: 2},
	}
	newer := len(st.Updates) > 0 || w >= roomyW
	if newer {
		cols = append(cols, column{head: newerHead, drop: 1})
	}
	rows := make([]tableRow, len(st.Live))
	for i, c := range st.Live {
		state, health := lipgloss.NewStyle().Foreground(stateColor(rl, c.State)), sty.warn
		switch c.Health {
		case "":
			health = sty.dim
		case "healthy":
			health = sty.ok
		case "unhealthy":
			health = sty.danger
		}
		healthWord := orDash(c.Health)
		if c.Finished { // it ended on purpose: no alarm, and its last healthcheck is over
			state, health, healthWord = sty.dim, sty.dim, "finished"
		}
		up := ""
		if c.State == "running" && !c.StartedAt.IsZero() && !down {
			up = imageAge(m.now().Sub(c.StartedAt))
		}
		if down {
			state, health = sty.dim, sty.dim
		}
		id := "ctr:" + c.Name
		cells := []string{sty.bold.Render(c.Name), sty.soft.Render(c.Image), state.Render(c.State), health.Render(healthWord),
			sty.orDash(shortPorts(c.Ports)), sty.orDash(up)}
		if newer {
			cell := ""
			if j := slices.IndexFunc(st.Updates, func(u model.ServiceUpdate) bool { return u.Service == c.Service }); j >= 0 {
				cell = sty.info.Render(m.icons.ImageUpdate + " " + newerVersion(st.Updates[j]))
			}
			cells = append(cells, cell)
		}
		rows[i] = tableRow{cells: cells, hit: id, selected: id == sel}
	}
	return m.tableBlock(ovColumns(cols, w), rows, 2, w)
}

// shortPorts is portsText without the protocol where it is tcp.
func shortPorts(ports []model.Port) string {
	return strings.ReplaceAll(portsText(ports), "/tcp", "")
}

// ---- cursor and scroll ---------------------------------------------------

// pageRowIDs are the ids of the page's rows, top to bottom (appPage.rows).
func (m Model) pageRowIDs(st *model.AppStatus, w int) []string {
	var ids []string
	if st.Error != "" && m.errorOpens(st, w) {
		ids = append(ids, errRowID)
	}
	ids = append(ids, m.draftRowIDs(st.App)...)
	for _, c := range st.Live {
		ids = append(ids, "ctr:"+c.Name)
	}
	return ids
}

// pageCursor is the selected row of ids, -1 when there is none. The selection
// belongs to the page it was made on; another page starts at its first row. When
// the row is gone the one now at its place has the cursor. On a host's page none has:
// the rows are apps, and a key must not act on another one.
func (m Model) pageCursor(ids []string, owner string) int {
	if len(ids) == 0 {
		return -1
	}
	if m.pageApp != owner || m.pageSel == "" {
		return 0
	}
	if i := slices.Index(ids, m.pageSel); i >= 0 {
		return i
	}
	if strings.HasPrefix(owner, hostOwner) {
		return -1
	}
	return clamp(m.pageIdx, 0, len(ids)-1)
}

// scrollsPage reports whether main shows a page: an app's or a host's.
func (m Model) scrollsPage() bool { return m.pageShown() || m.hostShown() }

// pageOwner names whose page main shows, for the cursor: the app, or the host.
func (m Model) pageOwner() string {
	if m.hostShown() {
		return hostOwner + m.pageHost
	}
	return m.selectedApp()
}

// currentPage is the page that main shows.
func (m Model) currentPage() appPage {
	if m.hostShown() {
		return m.hostPage(m.pageHost, m.bodyWidth())
	}
	return m.appPage(m.currentApp(), m.bodyWidth())
}

// pageRowID is the id of the selected row, "" when there is none.
func (m Model) pageRowID() string {
	if !m.scrollsPage() {
		return ""
	}
	var ids []string
	if m.hostShown() {
		ids = m.currentPage().ids()
	} else {
		ids = m.pageRowIDs(m.currentApp(), m.bodyWidth())
	}
	if i := m.pageCursor(ids, m.pageOwner()); i >= 0 {
		return ids[i]
	}
	return ""
}

// containerCursor is the index of the selected container, -1 when the cursor is
// on none.
func (m Model) containerCursor() int {
	name, ok := strings.CutPrefix(m.pageRowID(), "ctr:")
	if !ok {
		return -1
	}
	return containerIndex(m.currentApp(), name)
}

// pageRowShown is the id of the selected row when its line is in the window, else
// "": the row that enter acts on.
func (m Model) pageRowShown() string {
	id := m.pageRowID()
	if id == "" {
		return ""
	}
	if m.pageKept.scope == m.mainScopeKey() { // settlePage has looked
		if !m.pageKept.shown {
			return ""
		}
		return id
	}
	p, off, bodyH := m.pageWindow()
	if row := p.rows[m.pageCursor(p.ids(), m.pageOwner())]; row.line >= off && row.line < off+bodyH {
		return row.id
	}
	return ""
}

// The scroll of the page is a place on it (pageAt), not a line number: what comes
// or goes above that place does not move what is on show. pageWindow looks its line
// up at every draw, so a section that a key went to is also on top once the compose
// file has loaded. What the user looks at stays on show even where the place alone
// would lose it (pageKeep).

// pageKeep is what was in the window after the last message and must stay in it.
type pageKeep struct {
	scope string // the mainScopeKey it belongs to
	row   bool   // the selected row
	match bool   // the compose file's line that the search is on
	shown bool   // whether the selected row is in the window, kept there or not
}

// pagePlace is the page's scroll: the place at the top of the window and the tab
// that the page stands for. A page not scrolled yet starts at the top.
func (m Model) pagePlace() (pagePos, mainTab) {
	if m.mainScope != m.mainScopeKey() {
		return pagePos{}, tabDetail
	}
	return m.pageAt, m.pageTab
}

// pageScroll is the first line on show of p in bodyH rows, and whether what must
// stay in the window moved it there.
func (m Model) pageScroll(p appPage, bodyH int) (off int, moved bool) {
	at, _ := m.pagePlace()
	n := p.body.len()
	place := scrollFit(p.lineOf(at), n, bodyH)
	off = place
	if m.pageKept.scope == m.mainScopeKey() {
		if i := m.pageCursor(p.ids(), m.pageOwner()); m.pageKept.row && i >= 0 {
			off = rowInWindow(off, p.rows[i].line, bodyH)
		}
		if y := m.matchLine(p); m.pageKept.match && y >= 0 {
			off = rowInWindow(off, y, bodyH)
		}
		off = scrollFit(off, n, bodyH)
	}
	return off, off != place
}

// matchLine is the line of p that the search is on, -1 without a search.
func (m Model) matchLine(p appPage) int {
	if m.cmpQuery == "" || p.body.n == 0 || p.body.item == nil {
		return -1
	}
	return len(p.body.head) + m.composeCursor()
}

// pageWindow is the page on show with the first line on show and the lines that fit.
func (m Model) pageWindow() (p appPage, off, bodyH int) {
	p = m.currentPage()
	bodyH = m.bodyRows(m.middleHeight())
	off, _ = m.pageScroll(p, bodyH)
	return p, off, bodyH
}

// settlePage runs after every update: it records the row that the focused page's
// cursor is on, so that the cursor stays on it as others come and go, and whether
// that row and the search's line are in the window, so that the next message keeps
// them there.
func (m *Model) settlePage() {
	rows := m.focus == focusMain && m.scrollsPage()
	if m.docker || !rows && !(m.cmpQuery != "" && m.composeOnPage()) {
		m.pageKept = pageKeep{}
		return
	}
	p := m.currentPage()
	bodyH := m.bodyRows(m.middleHeight())
	off, moved := m.pageScroll(p, bodyH)
	at, tab := m.pagePlace()
	// A place whose line went becomes what shows instead, so that the page does not
	// jump back when the line returns. The file's lines may still be loading.
	gone := at.sec != secCompose && at.sec != secFile && p.at(p.lineOf(at)) != at
	if moved || gone {
		m.setPage(p, off, -1)
		m.pageTab = tab
	}
	i := -1
	if rows {
		if i = m.pageCursor(p.ids(), m.pageOwner()); i >= 0 {
			m.pageApp, m.pageSel, m.pageIdx = m.pageOwner(), p.rows[i].id, i
		}
	}
	in := func(y int) bool { return y >= off && y < off+bodyH }
	shown := i >= 0 && in(p.rows[i].line)
	// The section a key went to is not on top yet while the file loads: nothing may
	// hold the page back.
	waits := !moved && tab != tabDetail && at.line == 0 && p.lineOf(at) > off
	// A draft's diff and a preview's clashes land above the first row: a page still at its
	// top stays there.
	top := off == 0 && i == 0 && (m.draftShown() != "" || m.isPreview(m.pageOwner()))
	m.pageKept = pageKeep{scope: m.mainScopeKey(), row: shown && !waits && !top, match: in(m.matchLine(p)) && !waits, shown: shown}
}

// setPage scrolls the page to off with row i selected (-1 = none).
func (m *Model) setPage(p appPage, off, i int) {
	m.goPlace(p.at(off), tabDetail)
	if i >= 0 && i < len(p.rows) {
		m.pageApp, m.pageSel, m.pageIdx = m.pageOwner(), p.rows[i].id, i
	}
}

// goPlace puts a place at the top of the window, as tab t on a smaller terminal.
func (m *Model) goPlace(at pagePos, t mainTab) {
	m.mainScope, m.pageAt, m.pageTab, m.pageKept = m.mainScopeKey(), at, t, pageKeep{}
}

// goSection scrolls the page to what a tab's key stands for there: PENDING
// CHANGES for Diff, COMPOSE for Compose, else the top.
func (m *Model) goSection(t mainTab) {
	at := pagePos{}
	switch t {
	case tabDiff:
		at.sec = secPending
	case tabCompose:
		at.sec = secCompose
	}
	m.goPlace(at, t)
	if !m.pageShown() {
		return
	}
	p, off, bodyH := m.pageWindow()
	m.pinPage(p, off, bodyH)
}

// pinPage moves the cursor the least that puts it in the window of bodyH lines at
// off. With no row in the window it is the last one above it, else the first.
func (m *Model) pinPage(p appPage, off, bodyH int) {
	i := m.pageCursor(p.ids(), m.pageOwner())
	if i < 0 {
		return
	}
	for i < len(p.rows)-1 && p.rows[i].line < off {
		i++
	}
	for i > 0 && p.rows[i].line >= off+bodyH {
		i--
	}
	m.pageApp, m.pageSel, m.pageIdx = m.pageOwner(), p.rows[i].id, i
}

func (p appPage) ids() []string {
	out := make([]string, len(p.rows))
	for i, row := range p.rows {
		out[i] = row.id
	}
	return out
}

// movePage is j (d = 1) and k (d = -1) on the page: the cursor goes to the next
// row when it is on show, else the page scrolls by a line toward it, or to the
// page's end. A cursor that is out of the window goes to the nearest row in it;
// with none there it waits, and the page scrolls.
func (m *Model) movePage(d int) {
	p, off, bodyH := m.pageWindow()
	i := m.pageCursor(p.ids(), m.pageOwner())
	if i < 0 && len(p.rows) > 0 { // the selected row is gone: go on from its place
		i = clamp(m.pageIdx, 0, len(p.rows)-1)
		m.setPage(p, scrollFit(rowInWindow(off, p.rows[i].line, bodyH), p.body.len(), bodyH), i)
		return
	}
	in := func(r int) bool {
		return r >= 0 && r < len(p.rows) && p.rows[r].line >= off && p.rows[r].line < off+bodyH
	}
	if i >= 0 && !in(i) {
		step := 1
		if p.rows[i].line >= off {
			step = -1
		}
		near := i + step
		for near >= 0 && near < len(p.rows) && !in(near) {
			near += step
		}
		if in(near) {
			m.setPage(p, off, near)
			return
		}
		m.setPage(p, scrollFit(off+d, p.body.len(), bodyH), -1)
		return
	}
	if !in(i + d) {
		off = scrollFit(off+d, p.body.len(), bodyH)
	}
	if in(i + d) {
		i += d
	}
	m.setPage(p, off, i)
}

// scrollPage scrolls the page by d lines; the cursor stays in the window.
func (m *Model) scrollPage(d int) {
	p, off, bodyH := m.pageWindow()
	off = scrollFit(off+d, p.body.len(), bodyH)
	m.setPage(p, off, -1)
	m.pinPage(p, off, bodyH)
}

// selectPageRow selects the row id and scrolls the least that shows it.
func (m *Model) selectPageRow(id string) {
	if !m.scrollsPage() {
		return
	}
	p, off, bodyH := m.pageWindow()
	if i := slices.Index(p.ids(), id); i >= 0 {
		m.setPage(p, scrollFit(rowInWindow(off, p.rows[i].line, bodyH), p.body.len(), bodyH), i)
	}
}

// resize runs change, which gives the screen another size. Between one page and the
// tabs it goes to the tab that the section on show stands for, and the reverse; the
// place on the page is kept as it is (pageScroll). ACTIVITY and LOGS become their
// tabs when they have the focus, and the reverse. A container's and a host's page stay.
func (m *Model) resize(change func()) {
	if m.tab == tabContainer || m.hostShown() {
		change()
		return
	}
	panel := m.focus
	was, from, line, bodyH := m.onePage(), tabDetail, 0, 0
	if m.width > 0 && was && m.pageShown() {
		var p appPage
		var top int
		p, top, bodyH = m.pageWindow()
		_, from = m.pagePlace()
		if at := p.at(top); at.sec >= secCompose {
			from = tabCompose
			if at.sec == secFile {
				line = at.line
			}
		}
	}
	if m.typingSearch() { // it goes on, on the tab of the file
		panel, from = focusMain, tabCompose
	}
	change()
	switch is := m.onePage(); {
	case is && !was && (m.tab == tabActivity || m.tab == tabLogs):
		panel = focusActivity
		if m.tab == tabLogs {
			panel = focusLogs
		}
		m.tab = tabDetail
		if m.focus == focusMain && !m.dashboardShown() && m.focusShown(panel) {
			m.focus = panel
		}
	case was && !is && panel == focusActivity:
		m.tab, m.focus = tabActivity, focusMain
	case was && !is && panel == focusLogs:
		m.tab, m.focus = tabLogs, focusMain
	case is && !was && (m.tab == tabDiff || m.tab == tabCompose):
		from = m.tab
		m.tab = tabDetail
		if m.dashboardShown() {
			return
		}
		m.goSection(from)
		if from == tabCompose && m.cmpCur > 0 {
			m.moveCompose(m.cmpCur)
		}
	case was && !is && from == tabDiff:
		m.tab = tabDiff
	case was && !is && from == tabCompose:
		m.tab = tabCompose
		m.moveCompose(clamp(m.cmpCur, line, line+max(0, bodyH-1)))
	}
}
