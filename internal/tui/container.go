package tui

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The container page: enter on a CONTAINERS row of the app's page opens it. It is
// LOGS (activity.go) grown to the main panel, with the same lines, follow and place.
// The container's facts and its image are boxes beside it, or below it; on the
// layouts with tabs they are above the log and scroll with it. The log is read
// through the backend from tea commands (requestLogs), never from a view.

const (
	logsTail = 200 // how many log lines are read: the newest
	ctrTwoW  = 80  // from here CONTAINER and IMAGE stand side by side above the log
)

// ctrLogsMsg is a log read's reply. seq numbers the reads: only the newest one
// lands, so an older reply never overwrites a newer one.
type ctrLogsMsg struct {
	seq       int
	app       string
	container string
	lines     []model.LogLine
	err       error
}

// inContainer reports whether the Container tab is on screen (its keys are read).
func inContainer(m Model) bool {
	return m.tab == tabContainer && !m.dashboardShown()
}

// containerShown reports whether the container view is on screen: the
// Container tab, on the app the view was opened on. Its log reads and follow
// ticks run only then.
func (m Model) containerShown() bool {
	return inContainer(m) && m.selectedApp() == m.ctrApp
}

// containerIndex is the CONTAINERS row of the named container, -1 when the app
// has no container by that name.
func containerIndex(st *model.AppStatus, name string) int {
	if st == nil {
		return -1
	}
	for i, c := range st.Live {
		if c.Name == name {
			return i
		}
	}
	return -1
}

// bodyWidth is the main panel's tab body width.
func (m Model) bodyWidth() int {
	return max(0, m.mainWidth()-4)
}

// openContainer shows the named container's page. A log that LOGS has stays as it is,
// paused or not; another one opens on its newest line.
func (m *Model) openContainer(name string) tea.Cmd {
	m.dash = false
	m.tab = tabContainer
	m.focus = focusMain
	m.setLogContainer(m.selectedApp(), name)
	m.factsOff, m.imageOff = 0, 0
	m.ctrImage, m.ctrImageErr, m.ctrImageLoaded, m.ctrImageOf = model.ImageInfo{}, "", false, "" // imageSync reads it
	if m.ctrLoaded && !m.logFollow {
		return nil
	}
	return m.requestLogs()
}

// setLogContainer makes the named container the one whose log is read. The lines of
// the one it was already stay; another one's log starts followed.
func (m *Model) setLogContainer(app, name string) {
	if app != m.ctrApp || name != m.ctrName {
		m.ctrApp, m.ctrName = app, name
		m.ctrLogs, m.ctrLogsErr, m.ctrLoaded = nil, "", false
		m.logFollow, m.logOff = true, 0
	}
}

// closeContainer returns to the app's Detail tab, on the container's row.
func (m *Model) closeContainer() {
	m.tab = tabDetail
	m.selectPageRow("ctr:" + m.ctrName)
}

// leaveContainer runs after every update: once the overview is shown, or the
// selection has moved to another app, the view is left, so the tab goes back
// to Detail. The search ends with it.
func (m *Model) leaveContainer() {
	if m.tab == tabContainer && !m.containerShown() {
		m.tab = tabDetail
	}
	if !inContainer(*m) {
		m.ctrQuery, m.ctrSearching = "", false
	}
}

// requestLogs starts a read of the container's newest logsTail lines. One read
// runs at a time: a request made while one is in flight marks the view dirty,
// and logsLanded starts one more read when it lands.
func (m *Model) requestLogs() tea.Cmd {
	if m.ctrBusy {
		m.ctrDirty = true
		return nil
	}
	m.ctrSeq++
	m.ctrBusy, m.ctrDirty = true, false
	backend, ctx := m.backend, m.ctx
	app, name, seq := m.ctrApp, m.ctrName, m.ctrSeq
	return func() tea.Msg {
		lines, err := backend.Logs(ctx, app, name, logsTail)
		return ctrLogsMsg{seq: seq, app: app, container: name, lines: lines, err: err}
	}
}

// followTick re-reads the log on a tick while it is followed and no read is
// in flight. A tick skipped for an in-flight read is not queued: the next one
// comes after the reply.
func (m *Model) followTick() tea.Cmd {
	if m.ctrBusy || !m.logsOnShow() || !m.logRead() || !m.logFollow {
		return nil
	}
	return m.requestLogs()
}

// logsLanded applies a read's reply when it is the newest read and its
// container is still shown, on its page or in LOGS. A read asked for while
// this one ran is started now, once, while the view follows or has no lines for its
// container yet. A failed read keeps the lines it got (a timed-out read) beside the
// error. A paused log keeps the lines it has.
func (m *Model) logsLanded(msg ctrLogsMsg) tea.Cmd {
	if msg.seq != m.ctrSeq {
		return nil
	}
	m.ctrBusy = false
	dirty := m.ctrDirty
	m.ctrDirty = false
	wanted := m.logsPlaced() && m.logRead() && (m.logFollow || !m.ctrLoaded)
	if wanted && msg.app == m.ctrApp && msg.container == m.ctrName {
		was := m.ctrLogs
		m.ctrLoaded, m.ctrLogs, m.ctrLogsErr = true, cleanLog(msg.lines), ""
		m.keepMatch(was)
		if msg.err != nil {
			m.ctrLogsErr = wireErr(msg.err)
		}
	}
	if dirty && m.logsOnShow() && m.logRead() && (m.logFollow || !m.ctrLoaded) {
		return m.requestLogs()
	}
	return nil
}

// ctrImageMsg is an image metadata read's reply, numbered like ctrLogsMsg.
type ctrImageMsg struct {
	seq       int
	app       string
	container string
	info      model.ImageInfo
	err       error
}

// imageSync runs after every update: with the page on show it reads the image of a
// container just opened, and again once the container was recreated, restarted or got
// another image. The facts of the last read stay until the new ones land. One read
// runs at a time: what changed meanwhile is read when it lands.
func (m *Model) imageSync() tea.Cmd {
	if !m.containerShown() || !m.logsOnShow() || m.ctrImageBusy {
		return nil
	}
	c := m.shownContainer()
	of := fmt.Sprintf("%s|%s|%s|%d", m.ctrApp, m.ctrName, c.Image, c.StartedAt.UnixNano())
	if of == m.ctrImageOf {
		return nil
	}
	m.ctrImageSeq++
	m.ctrImageOf, m.ctrImageBusy = of, true
	backend, ctx := m.backend, m.ctx
	app, name, seq := m.ctrApp, m.ctrName, m.ctrImageSeq
	return func() tea.Msg {
		info, err := backend.Image(ctx, app, name)
		return ctrImageMsg{seq: seq, app: app, container: name, info: info, err: err}
	}
}

// imageLanded applies the newest image read for the open container.
func (m *Model) imageLanded(msg ctrImageMsg) {
	if msg.seq != m.ctrImageSeq {
		return
	}
	m.ctrImageBusy = false
	if msg.app != m.ctrApp || msg.container != m.ctrName {
		return
	}
	m.ctrImageLoaded, m.ctrImageErr = true, ""
	switch {
	case errors.Is(msg.err, model.ErrImageUnsupported):
		m.ctrImageErr = model.ErrImageUnsupported.Error()
	case msg.err != nil:
		m.ctrImageErr = wireErr(msg.err)
	default:
		m.ctrImage = scrubbed(msg.info)
	}
}

// ---- facts and image -----------------------------------------------------

// containerSide reports whether CONTAINER and IMAGE are panels, in the place of
// EVENTS: a container's page is on show on a layout with one page.
func (m Model) containerSide() bool { return !m.docker && m.onePage() && m.containerShown() }

// shownContainer is the container of the page, nil when the app has it no more.
func (m Model) shownContainer() *model.Container {
	st := m.currentApp()
	if i := containerIndex(st, m.ctrName); i >= 0 {
		return &st.Live[i]
	}
	return nil
}

// goneText says that the page's container is not there.
func (m Model) goneText() string {
	return m.hint(m.ctrName + " is not in this app any more — esc goes back")
}

// containerFacts are the lines of CONTAINER, w cells wide at most, and the line that
// each fact starts on: what the snapshot has of it, its command and, while it runs, its
// stats.
func (m Model) containerFacts(w int) (lines []string, starts []int) {
	c := m.shownContainer()
	if c == nil {
		return strings.Split(lipgloss.Wrap(m.goneText(), max(1, w), ""), "\n"), nil
	}
	rl := r(m.opts.Theme)
	sty := newOvStyles(rl)
	text := lipgloss.NewStyle().Foreground(rl.Text)
	list := func(ss []string, sep string) string {
		if len(ss) == 0 {
			return sty.dim.Render("none")
		}
		out := make([]string, len(ss))
		for i, s := range ss {
			out[i] = text.Render(oneLineText(s))
		}
		return strings.Join(out, sep)
	}
	state := lipgloss.NewStyle().Foreground(stateColor(rl, c.State)).Render(orDash(c.State))
	if c.Finished {
		state = sty.dim.Render(c.State + "  finished")
	}
	if t := c.StartedAt; !t.IsZero() {
		at := m.clockOrDay(t, "15:04:05")
		if !strings.Contains(at, ":") {
			at += t.Local().Format(" 15:04")
		}
		if c.State == "running" {
			state += sty.dim.Render("  since " + at + ", " + imageAge(m.now().Sub(t)))
		} else {
			state += sty.dim.Render("  started " + at)
		}
	}
	restart := c.RestartPolicy
	if restart == "" {
		restart = "no"
	}
	ports := make([]string, len(c.Ports))
	for i, p := range c.Ports {
		ports[i] = text.Render(portsText([]model.Port{p}))
		if p.Host == 0 {
			ports[i] += sty.dim.Render("  not published")
		}
	}
	if len(ports) == 0 {
		ports = []string{sty.dim.Render("none")}
	}
	health := m.healthText(c.Health)
	if c.Finished && c.Health != "" { // its last healthcheck is over
		health = sty.dim.Render(c.Health)
	}
	facts := []fact{
		{"state", state},
		{"health", health},
		{"restart", text.Render(restart)},
		{"ports", strings.Join(ports, "\n")},
		{"volumes", list(c.Volumes, "\n")},
		{"networks", list(c.Networks, ", ")},
	}
	switch {
	case !m.ctrImageLoaded:
		facts = append(facts, fact{"command", sty.dim.Render("…")}) // it comes with the image
	case m.ctrImageErr == "" && len(m.ctrImage.Command) > 0:
		facts = append(facts, fact{"command", text.Render(oneLineText(strings.Join(m.ctrImage.Command, " ")))})
	}
	stats := m.ctrStatFacts(sty)
	if len(stats) == 0 {
		return factRowsAt(facts, sty, w)
	}
	facts = append(append(facts, fact{}), stats...)
	lines, starts = factRowsAt(facts, sty, w)
	if m.onePage() {
		return lines, starts
	}
	// Above the log the facts, with their title, leave it dockDetailLog rows of a screen:
	// block goes first, then net.
	room := m.bodyRows(m.middleHeight()) - 1 - dockDetailLog
	for range 2 {
		if len(lines) <= room {
			break
		}
		facts = facts[:len(facts)-1]
		lines, starts = factRowsAt(facts, sty, w)
	}
	return lines, starts
}

// imageFacts are the lines of IMAGE, w cells wide at most: the image that the
// container runs and, once they are read, its metadata, labels last (OCI ones first).
// starts is the line that each fact starts on; a note stands for the second.
func (m Model) imageFacts(w int) (lines []string, starts []int) {
	rl := r(m.opts.Theme)
	sty := newOvStyles(rl)
	text := lipgloss.NewStyle().Foreground(rl.Text)
	one := func(s string) string { return text.Render(orDash(oneLineText(s))) }
	name := ""
	if c := m.shownContainer(); c != nil {
		name = c.Image
	}
	facts := []fact{{"image", one(name)}}
	note := ""
	switch {
	case !m.ctrImageLoaded:
		note = m.hint("loading image info…")
	case m.ctrImageErr == model.ErrImageUnsupported.Error():
		note = m.hint(m.ctrImageErr)
	case m.ctrImageErr != "":
		note = sty.danger.Render("image info unavailable: " + oneLineText(m.ctrImageErr))
	}
	if note != "" {
		lines, starts = factRowsAt(facts, sty, w)
		return append(lines, strings.Split(lipgloss.Wrap(note, max(1, w), ""), "\n")...), append(starts, len(lines))
	}
	im := m.ctrImage
	created := "—"
	if !im.Created.IsZero() {
		created = im.Created.Local().Format("2006-01-02 15:04") + ", " + imageAge(m.now().Sub(im.Created)) + " ago"
	}
	labels := []string{one("")}
	if keys := imageLabelKeys(im.Labels); len(keys) > 0 {
		labels = labels[:0]
		for _, k := range keys {
			labels = append(labels, sty.dim.Render(oneLineText(k)+"=")+text.Render(oneLineText(im.Labels[k])))
		}
	}
	return factRowsAt(append(facts,
		fact{"digest", one(im.Digest)},
		fact{"created", one(created)},
		fact{"size", one(sizeText(im.Size))},
		fact{"entrypoint", one(strings.Join(im.Entrypoint, " "))},
		fact{"exposes", one(strings.Join(im.ExposedPorts, ", "))},
		fact{"env names", one(strings.Join(im.EnvNames, " "))},
		fact{},
		fact{"labels", strings.Join(labels, "\n")},
	), sty, w)
}

// The sections of what stands above the log: the titles, each fact after its title,
// and the log's heading.
const (
	secCtrFacts pageSec = 100
	secCtrImage pageSec = 200
	secCtrLog   pageSec = 300
)

// ctrHead is what stands above the log on the layouts with tabs. Its places are found
// as those of an app's page (appPage), so that facts that change length do not move what
// is on show. Side by side each column has sections of its own.
type ctrHead struct {
	lines []string
	left  appPage // CONTAINER, and IMAGE when that is below it
	right appPage // IMAGE beside it
	split int     // how many lines CONTAINER has beside IMAGE, 0 when they are not side by side
}

// at is the place of line y: beside IMAGE that of CONTAINER, as far as it goes.
func (h ctrHead) at(y int) pagePos {
	if h.split > 0 && y >= h.split {
		return h.right.at(y)
	}
	return h.left.at(y)
}

func (h ctrHead) lineOf(at pagePos) int {
	if h.split > 0 && at.sec >= secCtrImage {
		return h.right.lineOf(at)
	}
	return h.left.lineOf(at)
}

// containerHead is CONTAINER and IMAGE, side by side where they fit, and the log's
// heading.
func (m Model) containerHead() ctrHead {
	w := m.bodyWidth()
	factsW, imageW := w, w
	if w >= ctrTwoW {
		factsW, imageW = w/2-2, w-w/2
	}
	// part is a titled block that starts on line y, under gap blank lines.
	part := func(name string, sec pageSec, y, gap int, lines []string, starts []int) ([]string, []pageSection) {
		secs := []pageSection{{sec, y - gap, y}}
		for i, s := range starts {
			secs = append(secs, pageSection{sec + 1 + pageSec(i), y + 1 + s, y + 1 + s})
		}
		title := lipgloss.NewStyle().Bold(true).Foreground(r(m.opts.Theme).Soft).Render(name)
		return append([]string{title}, lines...), secs
	}
	lines, starts := m.containerFacts(factsW)
	left, secs := part("CONTAINER", secCtrFacts, 0, 0, lines, starts)
	lines, starts = m.imageFacts(imageW)
	var h ctrHead
	if w >= ctrTwoW {
		right, imageSecs := part("IMAGE", secCtrImage, 0, 0, lines, starts)
		h.split, h.right.secs = len(left), imageSecs
		for i := range max(len(left), len(right)) {
			ln := ""
			if i < len(left) {
				ln = left[i]
			}
			if i < len(right) {
				ln = col(ln, w/2) + right[i]
			}
			h.lines = append(h.lines, ln)
		}
	} else {
		image, imageSecs := part("IMAGE", secCtrImage, len(left)+1, 1, lines, starts)
		h.lines = append(append(left, ""), image...)
		secs = append(secs, imageSecs...)
	}
	h.left.secs = secs
	log := pageSection{secCtrLog, len(h.lines), len(h.lines) + 1}
	h.lines = append(h.lines, "", m.logHeading())
	for _, p := range []*appPage{&h.left, &h.right} {
		p.secs, p.body.n = append(p.secs, log), len(h.lines)
	}
	return h
}

// ctrBox is CONTAINER (focusFacts) or IMAGE (focusImage): its lines, the rows it has
// for them, and the first one on show.
func (m Model) ctrBox(f focus) (lines []string, h, off int) {
	w, h := m.width/2-4, m.eventsHeight()
	if f == focusImage {
		w = m.width - m.width/2 - 4
	}
	if m.layout() == layoutWide {
		facts, image := containerHeights(m.middleHeight())
		if w, h = m.sideWidth()-4, facts; f == focusImage {
			h = image
		}
	}
	h = max(0, h-2-m.sideLead())
	if f == focusImage {
		lines, _ = m.imageFacts(w)
		off = m.imageOff
	} else {
		lines, _ = m.containerFacts(w)
		off = m.factsOff
	}
	return lines, h, scrollFit(off, len(lines), h)
}

// boxFocused reports whether the focus is on CONTAINER or IMAGE.
func (m Model) boxFocused() bool { return m.focus == focusFacts || m.focus == focusImage }

// scrollBox scrolls CONTAINER or IMAGE by d lines.
func (m *Model) scrollBox(f focus, d int) {
	lines, h, off := m.ctrBox(f)
	off = scrollFit(off+d, len(lines), h)
	if f == focusImage {
		m.imageOff = off
	} else {
		m.factsOff = off
	}
}

// ctrPanel draws CONTAINER or IMAGE as a panel of w by h cells. One that has more
// than it shows says which lines are on show.
func (m Model) ctrPanel(f focus, w, h int) block {
	title, id := "CONTAINER", "pane:container"
	if f == focusImage {
		title, id = "IMAGE", "pane:image"
	}
	lines, rows, off := m.ctrBox(f)
	tag := ""
	if rows > 0 && len(lines) > rows {
		tag = m.hint(fmt.Sprintf("%d-%d of %d", off+1, off+rows, len(lines)))
	}
	border, name := panelStyles(r(m.opts.Theme), m.focus == f)
	body := vstack(blank(w-4, m.sideLead()), blockWindow(block{w: w - 4, lines: lines}, off, w-4, rows))
	out := framedPanel(title, tag, m.paneKeys(f, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: id, x: 0, y: 0, w: w, h: h})
	return out
}

// imageLabelKeys orders label keys: org.opencontainers.image.* first, then
// the rest, each group sorted.
func imageLabelKeys(labels map[string]string) []string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	const oci = "org.opencontainers.image."
	sort.Slice(keys, func(i, j int) bool {
		oi, oj := strings.HasPrefix(keys[i], oci), strings.HasPrefix(keys[j], oci)
		if oi != oj {
			return oi
		}
		return keys[i] < keys[j]
	})
	return keys
}

// shortImageID is an image ID without its algorithm, cut to 12 characters.
func shortImageID(id string) string {
	if _, h, ok := strings.Cut(id, ":"); ok {
		id = h
	}
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}

// imageAge is an image's age: like ago, with days past two days.
func imageAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
	return ago(d)
}

// sizeText is a byte count in binary units: 512 B, 12.3 MiB.
func sizeText(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v, unit := float64(n), ""
	for _, u := range []string{"KiB", "MiB", "GiB", "TiB"} {
		v, unit = v/1024, u
		if v < 1024 {
			break
		}
	}
	return fmt.Sprintf("%.1f %s", v, unit)
}

// healthText is the container's docker healthcheck state in its colour.
func (m Model) healthText(health string) string {
	rl := r(m.opts.Theme)
	switch health {
	case "":
		return m.hint("no healthcheck")
	case "healthy":
		return lipgloss.NewStyle().Foreground(rl.OK).Render(health)
	case "unhealthy":
		return lipgloss.NewStyle().Foreground(rl.Danger).Render(health)
	}
	return lipgloss.NewStyle().Foreground(rl.Warn).Render(health)
}

// portsText lists the ports as they are published: 127.0.0.1:8080->80/tcp, or
// 80/tcp when unpublished.
func portsText(ports []model.Port) string {
	parts := make([]string, 0, len(ports))
	for _, p := range ports {
		proto := p.Proto
		if proto == "" {
			proto = "tcp"
		}
		s := fmt.Sprintf("%d/%s", p.Ctl, proto)
		if p.Host != 0 {
			s = fmt.Sprintf("%d->%s", p.Host, s)
			if p.HostIP != "" {
				s = p.HostIP + ":" + s
			}
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// logHeading is the LOGS heading above the log on the layouts with tabs: the line
// count, the tail size and whether the view follows.
func (m Model) logHeading() string {
	rl := r(m.opts.Theme)
	state := lipgloss.NewStyle().Foreground(rl.OK).Render("following")
	if !m.logFollow {
		state = lipgloss.NewStyle().Foreground(rl.Info).Render("paused · L follows")
	}
	return section(rl, "LOGS", len(m.ctrLogs)) + "  " + m.hint(fmt.Sprintf("last %d", logsTail)) + " · " + state
}

// logBody is the log, one row per line (logLine). A failed read shows why on the
// first row, above any lines it got; a pending or empty read shows a one-line note.
func (m Model) logBody() lazyBody {
	rl := r(m.opts.Theme)
	logs, q := m.ctrLogs, strings.ToLower(m.ctrQuery)
	return m.logLines(m.ctrLoaded, m.ctrLogsErr, len(logs), func(i int) string {
		return logLine(rl, logs[i], q, i == m.ctrMatch && !m.logFollow && lineHolds(logs[i], q), m.width)
	})
}

// logLines is a log of n lines, each drawn by line, or the note that stands for it.
func (m Model) logLines(loaded bool, err string, n int, line func(i int) string) lazyBody {
	var out []string
	if err != "" {
		out = append(out, lipgloss.NewStyle().Foreground(r(m.opts.Theme).Danger).Render("logs unavailable: "+err))
		if n == 0 {
			return lazyBody{head: out}
		}
	}
	switch {
	case !loaded:
		return lazyBody{head: []string{m.hint("loading logs…")}}
	case n == 0:
		return lazyBody{head: []string{m.hint("no log lines yet")}}
	}
	return lazyBody{head: out, n: n, item: line}
}

// logLine is one log line as the log draws it: its time in Dim, a Danger bar
// on a stderr line, then the text, with what matches the search q (lower case)
// marked. The time of the match that the search is on (cur) is in Accent. The text is cut
// to what a panel in a terminal w cells wide can show of it (cutLine): the panel cuts the rest.
func logLine(rl roles, ln model.LogLine, q string, cur bool, w int) string {
	ts := "--:--:--"
	if !ln.Time.IsZero() {
		ts = ln.Time.Local().Format("15:04:05")
	}
	bar := " "
	if ln.Stream == "stderr" {
		bar = lipgloss.NewStyle().Foreground(rl.Danger).Render("┃")
	}
	at := lipgloss.NewStyle().Foreground(rl.Dim)
	if q != "" && cur {
		at = lipgloss.NewStyle().Foreground(rl.Accent).Bold(true)
	}
	return at.Render(ts) + " " + bar + " " + markMatches(rl, cutLine(ln.Text, w+len(q)), q)
}

// cutLine is the start of s that is at least n cells wide, or all of s. Only ASCII counts,
// a cell each: what else a cell holds may be more than one character. With the
// length of a search in n, a match that starts in view is whole.
func cutLine(s string, n int) string {
	for i := 0; i < len(s); i++ {
		if s[i] < utf8.RuneSelf {
			if n--; n < 0 {
				return s[:i]
			}
		}
	}
	return s
}

// markMatches is text with every match of q (lower case) drawn on Warn.
func markMatches(rl roles, text, q string) string {
	plain := lipgloss.NewStyle().Foreground(rl.Text)
	rs, lower, qr := []rune(text), []rune(strings.ToLower(text)), []rune(q)
	if q == "" || len(lower) != len(rs) {
		return plain.Render(text)
	}
	found := lipgloss.NewStyle().Background(rl.Warn).Foreground(rl.Bg)
	var b strings.Builder
	from := 0
	upTo := func(i int) { // the text since the last match
		if i > from {
			b.WriteString(plain.Render(string(rs[from:i])))
		}
	}
	for i := 0; i+len(qr) <= len(rs); {
		if string(lower[i:i+len(qr)]) != q {
			i++
			continue
		}
		upTo(i)
		b.WriteString(found.Render(string(rs[i : i+len(qr)])))
		i += len(qr)
		from = i
	}
	upTo(len(rs))
	return b.String()
}

// ---- search --------------------------------------------------------------

// logHits is the answer of logMatches for a query and the lines of one read. They are
// known by their first one: a read brings new ones (cleanLog), and nothing changes them.
type logHits struct {
	q    string
	line *model.LogLine
	hits []int
}

// logMatches are the loaded log lines that hold the query, case-insensitive. Every frame
// asks, so the lines are searched once for each query and read. The result is shared:
// callers must not modify it.
func (m Model) logMatches() []int {
	if m.ctrQuery == "" {
		return nil
	}
	q, line := strings.ToLower(m.ctrQuery), first(m.ctrLogs)
	if c := m.ctrHits.Load(); c != nil && c.q == q && c.line == line {
		return c.hits
	}
	var out []int
	for i, ln := range m.ctrLogs {
		if lineHolds(ln, q) {
			out = append(out, i)
		}
	}
	m.ctrHits.Store(&logHits{q: q, line: line, hits: out})
	return out
}

// lineHolds reports whether a log line has q (lower case) in its text.
func lineHolds(ln model.LogLine, q string) bool {
	return strings.Contains(strings.ToLower(ln.Text), q)
}

// keepMatch runs when new lines have taken the place of was: the search stays on its
// line, which moved up. When that line is gone, or holds the query no more, it goes to
// the match nearest to where it was.
func (m *Model) keepMatch(was []model.LogLine) {
	if m.ctrQuery == "" && !m.ctrSearching || len(m.ctrLogs) == 0 {
		return
	}
	if len(was) > 0 {
		m.ctrMatch = movedTo(was, m.ctrLogs, min(m.ctrMatch, len(was)-1))
	}
	hits := m.logMatches()
	if len(hits) == 0 {
		return
	}
	apart := func(h int) int { return max(h-m.ctrMatch, m.ctrMatch-h) }
	m.ctrMatch = slices.MinFunc(hits, func(a, b int) int { return apart(a) - apart(b) })
}

// movedTo is where line i of was is in now, a later read of the same log: of a line
// that is gone, where the first one after it is that is still there, else the start.
func movedTo(was, now []model.LogLine, i int) int {
	for ; i < len(was); i++ {
		for j := min(i, len(now)-1); j >= 0; j-- { // a log only moves up
			if a, b := was[i], now[j]; a.Time.Equal(b.Time) && a.Text == b.Text && a.Stream == b.Stream {
				return j
			}
		}
	}
	return 0
}

// logKeys reports whether the keys of the log act on the one of the container's page:
// they do from its boxes and from EVENTS too, but not from APPS, which has its own.
func logKeys(m Model) bool {
	return inContainer(m) && !m.docker && m.focus != focusSidebar && (!m.narrow() || m.focus == focusMain)
}

// startLogSearch opens the search prompt with an empty query, on the log. It starts
// at the first log line on show.
func (m *Model) startLogSearch() {
	m.focus = focusMain
	first, _ := m.logLinesShown()
	m.ctrSearching, m.ctrQuery, m.ctrMatch = true, "", max(0, first)
}

// logLinesShown are the first and the last log line that the window has room for.
func (m Model) logLinesShown() (first, last int) {
	_, h := m.logsRoom()
	body := m.logsBody()
	first = m.logsOffset(body.len(), h) - len(body.head)
	return first, first + h - 1
}

// searchLogs goes to the next (d = 1) or previous (d = -1) match, wrapping, and
// pauses the log there: a new line must not take it away. from starts at the match
// it is on; else a log scrolled away from that one starts at what is on show, and a
// followed one at its end.
func (m *Model) searchLogs(d int, from bool) {
	hits := m.logMatches()
	if len(hits) == 0 || !m.logRead() {
		return
	}
	if !from {
		first, last := m.logLinesShown()
		if m.ctrMatch = clamp(m.ctrMatch, first-1, last+1); m.logFollow {
			m.ctrMatch = len(m.ctrLogs)
		}
	}
	m.ctrMatch = nextMatch(hits, m.ctrMatch, d, from)
	_, h := m.logsRoom()
	body := m.logsBody()
	off := rowInWindow(m.logsOffset(body.len(), h), len(body.head)+m.ctrMatch, h)
	m.placeLogs(scrollFit(off, body.len(), h))
	m.logFollow = false
}

// typingSearch reports whether a search prompt takes the keys: only while the page of
// what it searches, the compose file, the log or the Docker view, is on show with no dialog over it.
func (m Model) typingSearch() bool {
	if m.docker {
		return m.dock.typing && m.activeOverlay() == ovNone && m.focus == focusMain
	}
	if m.activeOverlay() != ovNone || m.currentApp() == nil {
		return false
	}
	return m.cmpSearching && inCompose(m) || m.ctrSearching && inContainer(m)
}

// settleSearch runs after every update: leaving what a prompt searches ends the
// typing, as enter does. When the user did not leave it (the app went away), what they
// type on is still meant for the prompt: strayKey drops it. typing is whether a prompt
// took the keys before the update.
func (m *Model) settleSearch(typing bool, msg tea.Msg) {
	if m.typingSearch() {
		return
	}
	if typing {
		switch msg.(type) {
		case tea.KeyPressMsg, tea.MouseClickMsg:
		default:
			m.strayUntil = m.now().Add(strayPause)
		}
	}
	m.cmpSearching, m.ctrSearching, m.dock.typing = false, false, false
}

// strayPause is the pause in the typing after which a key is a command again.
const strayPause = 1500 * time.Millisecond

// strayKey reports whether the key was typed for a prompt that closed by itself, and
// so runs nothing. A pause, or the enter or esc that ends the typing, ends that.
func (m *Model) strayKey(key string) bool {
	if !stray(&m.strayUntil, m.now(), strayPause) {
		return false
	}
	if key == "enter" || key == "esc" {
		m.strayUntil = time.Time{}
	}
	return true
}

// stray reports whether a key pressed now comes before until. Each one that does moves
// until to a pause from now, so a held key never gets through.
func stray(until *time.Time, now time.Time, pause time.Duration) bool {
	if !now.Before(*until) {
		return false
	}
	*until = now.Add(pause)
	return true
}

// cleanLog is a copy of lines, as a read brought them, with each text as it may be drawn
// (logText). The lines may be the backend's own.
func cleanLog(lines []model.LogLine) []model.LogLine {
	out := slices.Clone(lines)
	for i := range out {
		if s := out[i].Text; !wireClean(s) || strings.Contains(s, "\n") {
			out[i].Text = logText(s)
		}
	}
	return out
}
