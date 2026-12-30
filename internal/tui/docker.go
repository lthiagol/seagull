package tui

import (
	"errors"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The Docker view (d) takes the place of main: a table of what every host holds, one
// kind at a time (docktable.go), with APPS beside it. The facts of the selected item,
// and the stats and the log of a container, are in panels beside or below it, or on a
// smaller terminal in the place of the table (dockpanels.go). It is read-only; enter on
// a seagull container opens its app in Apps. The data is client.Backend.Inventory, read
// for every host on entering and every dockEvery while the view is shown, one read per
// host at a time (the server caches it for 5s).

// dockEvery is the poll interval while the view is shown. A var so the tests
// can shrink it.
var dockEvery = 5 * time.Second

// dockState is the Docker view's state. It is shared by pointer across the
// model's copies.
type dockState struct {
	hosts map[string]*dockHost // by host name
	// gen numbers the poll: a tick of an older generation ends the poll. reads counts
	// the inventories that landed, for the rows' cache.
	gen, reads int
	lists      dockCache
	// kind is the kind on show, and at the cursor and the scroll of each.
	kind dockKind
	at   [dockKinds]dockPlace
	// hide leaves out what seagull manages; query is the search and typing its prompt.
	hide   bool
	query  string
	typing bool
	// soughtQuery and soughtHide are the search and the filter after the last message.
	soughtQuery string
	soughtHide  bool
	// back is the focus that Apps had, for when the view closes.
	back focus
	// detail is set when the detail replaces the table, on a terminal with no room
	// for both.
	detail bool
	// sel is the id of the row that was selected after the last message, and factsOff
	// the first line on show of its facts.
	sel      string
	factsOff int
	// ctr is the reads of the container under the cursor. asked reads the next one
	// without a rest; restSeq numbers the rests.
	ctr     dockCtr
	asked   bool
	restSeq int
}

// dockPlace is a table's cursor: the id of its row, what tells where that row belongs
// (its host, and whether it is in NOT USED), its last index, and the first line on show.
// It has no id until its table is on show.
type dockPlace struct {
	id, host string
	unused   bool
	idx, off int
}

// dockHost is what is known of one host: its last good read, if any (loaded), and the
// error text of a later one that failed, which a line above its rows shows. busy is a
// read in flight.
type dockHost struct {
	inv    model.HostInventory
	loaded bool
	err    string
	busy   bool
}

// dockReadMsg is one host's inventory read.
type dockReadMsg struct {
	host string
	inv  model.HostInventory
	err  error
}

// dockTickMsg is the poll's tick for generation gen.
type dockTickMsg struct{ gen int }

// dockCtr is the reads of the container under the cursor: its stats sample and
// its newest log lines. key is the host and ID of the container they are for;
// a reply for another container is dropped. They start once the cursor has rested on
// it for a tick (resting, rested, started). One read of each kind is in flight
// at a time. A cursor that moved while one ran (dirty) reads the new container
// when it lands; a tick that came meanwhile is skipped, not queued.
type dockCtr struct {
	key                      string
	resting, rested, started bool
	// stats is the last sample. statsErr is a failed read's text; statsStopped
	// is ErrNotRunning, a container that stopped since the inventory read.
	stats        model.ContainerStats
	statsLoaded  bool
	statsErr     string
	statsStopped bool
	statsBusy    bool
	statsDirty   bool
	// logs are the newest lines; logsErr is a failed read's text, beside the
	// lines it got.
	logs       []model.LogLine
	logsLoaded bool
	logsErr    string
	logsBusy   bool
	logsDirty  bool
	// follow pins the log to its newest line and reads it on; logOff is its first line
	// on show when it does not.
	follow bool
	logOff int
}

// dockRestMsg: the cursor has rested on a container for a tick (dockFollow).
type dockRestMsg struct{ seq int }

// dockStatsMsg and dockLogsMsg are the cursor container's reads, for key.
type dockStatsMsg struct {
	key   string
	stats model.ContainerStats
	err   error
}

type dockLogsMsg struct {
	key   string
	lines []model.LogLine
	err   error
}

func newDockState() *dockState {
	return &dockState{hosts: map[string]*dockHost{}}
}

// host is the entry of one host, made on first use.
func (d *dockState) host(name string) *dockHost {
	st := d.hosts[name]
	if st == nil {
		st = &dockHost{}
		d.hosts[name] = st
	}
	return st
}

// countWhere counts the items that satisfy pred.
func countWhere[T any](items []T, pred func(T) bool) int {
	n := 0
	for _, it := range items {
		if pred(it) {
			n++
		}
	}
	return n
}

// dockManaged: the owners seagull itself runs (apps, drafts and previews).
func dockManaged(o model.Owner) bool {
	return o == model.OwnerApp || o == model.OwnerDraft || o == model.OwnerPreview
}

// dockOpenApp leaves the Docker view for the page of the named app (or draft or
// preview) of a host. When APPS cannot list it there, the view stays and says so.
func (m *Model) dockOpenApp(name, host string) {
	was := *m
	st, ok := m.statusOf(name)
	if !ok || st.Host != host || !m.selectApp(name) && !m.revealApp(name, host) {
		*m = was
		m.setMsg(m.label(name)+" is not in the Apps list", true)
		return
	}
	m.leaveDocker()
	m.focus = focusMain
	m.showTab(tabDetail)
}

// revealApp selects the named app (or draft or preview) in Apps, first making
// its row listed: the APPS filter and a host scope are cleared, and its host
// and daemon are unfolded. It reports whether the sidebar lists the row.
func (m *Model) revealApp(name, host string) bool {
	m.resetFilters()
	m.setScreen("")
	m.dash = false
	hosts := []string{host}
	if p, ok := m.previewInfo(name); ok {
		if st, ok := m.statusOf(p.App); ok {
			hosts = append(hosts, st.Host) // its row is under its app's
		}
	}
	for _, h := range hosts {
		delete(m.collapsed, h)
		delete(m.collapsed, m.daemonOf(h))
	}
	for i, row := range m.sidebarRows() {
		if (row.kind == rowApp || row.kind == rowDraft || row.kind == rowPreview) && row.app == name {
			m.cursor = i
			m.anchorCursor()
			m.showTab(tabDetail)
			return true
		}
	}
	return false
}

// toggleDocker switches between the Apps and the Docker view (d). Entering
// reads every host now and starts the poll; leaving ends it.
func (m *Model) toggleDocker() tea.Cmd {
	if m.docker {
		m.leaveDocker()
		return nil
	}
	m.docker = true
	m.filter.Blur() // its prompt is not on show
	m.dock.back, m.focus = m.focus, focusMain
	m.dock.asked = true
	m.dock.gen++
	return tea.Batch(m.dockPoll(), dockTickCmd(m.dock.gen))
}

// openDock opens the view on a kind, on the first row of a host: of its images and
// volumes the first unused one, if any. The search and the filter end, so that the row
// is there.
func (m *Model) openDock(kind dockKind, host string) tea.Cmd {
	m.dock.query, m.dock.hide, m.dock.kind = "", false, kind
	rows := m.dockList(kind)
	of := func(unused bool) int {
		return slices.IndexFunc(rows.rows[:rows.main], func(row dockRow) bool {
			return row.host == host && row.note == "" && (!unused || row.unusedItem())
		})
	}
	i := -1
	if kind == dkImage || kind == dkVolume {
		i = of(true)
	}
	if i < 0 {
		i = of(false)
	}
	if i >= 0 {
		m.dockSetCursor(i)
	}
	return m.toggleDocker()
}

// setView shows the Docker view or the Apps view (the top bar's tabs).
func (m *Model) setView(docker bool) tea.Cmd {
	if docker == m.docker {
		return nil
	}
	return m.toggleDocker()
}

// leaveDocker shows Apps again. The poll's pending tick is of an older
// generation now, so it ends without a read.
func (m *Model) leaveDocker() {
	if !m.docker {
		return
	}
	m.docker = false
	m.focus = m.dock.back
	m.dock.gen++
	m.dock.detail, m.dock.typing = false, false
}

// dockPoll reads every host that has no read in flight.
func (m Model) dockPoll() tea.Cmd {
	var cmds []tea.Cmd
	for _, h := range m.snap.Hosts {
		st := m.dock.host(h.Name)
		if st.busy {
			continue
		}
		st.busy = true
		cmds = append(cmds, m.dockRead(h.Name))
	}
	return tea.Batch(cmds...)
}

// dockRead reads one host's inventory.
func (m Model) dockRead(host string) tea.Cmd {
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		inv, err := backend.Inventory(ctx, host)
		return dockReadMsg{host: host, inv: inv, err: err}
	}
}

// dockTickCmd is the poll's next tick, of generation gen.
func dockTickCmd(gen int) tea.Cmd {
	return tea.Tick(dockEvery, func(time.Time) tea.Msg { return dockTickMsg{gen: gen} })
}

// dockLanded records one host's read. One that failed leaves the last list as it was.
func (m *Model) dockLanded(msg dockReadMsg) {
	st := m.dock.host(msg.host)
	m.dock.reads++
	st.busy = false
	if msg.err != nil {
		st.err = dockErrText(msg.err)
		return
	}
	st.inv, st.loaded, st.err = scrubbed(msg.inv), true, ""
}

// dockErrText is a read's error as the host's line shows it: one line, its
// white space collapsed.
func dockErrText(err error) string {
	if errors.Is(err, model.ErrInventoryUnsupported) {
		return "inventory not supported by this host's runtime"
	}
	return strings.Join(strings.Fields(wireErr(err)), " ")
}

// dockCtrKey is a container row's identity for its reads: its host and ID.
func dockCtrKey(row dockRow) string {
	return row.host + "\x00" + row.inv.Containers[row.idx].ID
}

// dockPlaced reports whether the screen has a place for the facts, the stats and the
// log of the selected item. A dialog may be over it (dockOnShow).
func (m Model) dockPlaced() bool {
	return m.dockSide() || m.dockDetailed()
}

func (m Model) dockOnShow() bool {
	return m.dockPlaced() && !m.tooSmall() && m.activeOverlay() == ovNone
}

// dockFollow runs after every message: the container reads follow the cursor. On a
// container that is on show they start once the cursor has rested on it for a tick, or
// at once when the view or the detail was just opened. Off it the old reads stop and
// their late replies are dropped.
func (m *Model) dockFollow() tea.Cmd {
	key := ""
	if row, ok := m.dockContainer(); ok && m.dockPlaced() {
		key = dockCtrKey(row)
	}
	c := &m.dock.ctr
	if key != c.key {
		*c = dockCtr{key: key, follow: true, statsBusy: c.statsBusy, logsBusy: c.logsBusy}
	}
	if key == "" || c.started || !m.dockOnShow() {
		return nil
	}
	if !m.dock.asked && !c.rested {
		if c.resting {
			return nil
		}
		c.resting = true
		m.dock.restSeq++
		seq := m.dock.restSeq
		return tea.Tick(tickEvery, func(time.Time) tea.Msg { return dockRestMsg{seq} })
	}
	m.dock.asked, c.started = false, true
	return tea.Batch(m.dockStatsRead(true), m.dockLogsRead(true))
}

// dockRested ends the rest numbered seq, if the cursor is still there.
func (m *Model) dockRested(seq int) {
	if seq == m.dock.restSeq && m.dock.ctr.resting {
		m.dock.ctr.rested = true
	}
}

// dockTick is the poll: every host, and the container on show.
func (m *Model) dockTick(gen int) tea.Cmd {
	if !m.docker || gen != m.dock.gen {
		return nil // only the newest poll goes on, and only while the view is shown
	}
	return tea.Batch(m.dockPoll(), m.dockStatsRead(false), m.dockLogsRead(false), dockTickCmd(gen))
}

// dockStatsRead starts the cursor container's stats read, if it runs and none
// is in flight. A request while one is in flight is run when it lands if queue
// (the cursor moved), or dropped (a tick).
func (m *Model) dockStatsRead(queue bool) tea.Cmd {
	c := &m.dock.ctr
	row, ok := m.dockContainer()
	if !ok || !c.started || !m.dockOnShow() || row.inv.Containers[row.idx].State != "running" {
		return nil
	}
	if c.statsBusy {
		c.statsDirty = c.statsDirty || queue
		return nil
	}
	c.statsBusy, c.statsDirty = true, false
	backend, ctx := m.backend, m.ctx
	host, id, key := row.host, row.inv.Containers[row.idx].ID, dockCtrKey(row)
	return func() tea.Msg {
		st, err := backend.HostContainerStats(ctx, host, id)
		return dockStatsMsg{key: key, stats: st, err: err}
	}
}

// dockStatsLanded applies a stats read: for the cursor container only, and a
// queued request for the cursor's container is started now.
func (m *Model) dockStatsLanded(msg dockStatsMsg) tea.Cmd {
	c := &m.dock.ctr
	c.statsBusy = false
	if msg.key == c.key {
		c.statsLoaded, c.statsErr, c.statsStopped = true, "", false
		switch {
		case errors.Is(msg.err, model.ErrNotRunning):
			c.statsStopped = true
		case msg.err != nil:
			c.statsErr = wireErr(msg.err)
		default:
			c.stats = msg.stats
		}
	}
	if c.statsDirty {
		return m.dockStatsRead(false)
	}
	return nil
}

// dockLogsRead starts the cursor container's log read, if none is in flight and the log
// is not paused.
// A stopped container has logs too, so it is read like a running one.
func (m *Model) dockLogsRead(queue bool) tea.Cmd {
	c := &m.dock.ctr
	row, ok := m.dockContainer()
	if !ok || !c.started || !m.dockOnShow() || !c.follow && c.logsLoaded {
		return nil
	}
	if c.logsBusy {
		c.logsDirty = c.logsDirty || queue
		return nil
	}
	c.logsBusy, c.logsDirty = true, false
	backend, ctx := m.backend, m.ctx
	host, id, key := row.host, row.inv.Containers[row.idx].ID, dockCtrKey(row)
	return func() tea.Msg {
		lines, err := backend.HostContainerLogs(ctx, host, id, logsTail)
		return dockLogsMsg{key: key, lines: lines, err: err}
	}
}

// dockLogsLanded applies a log read, as dockStatsLanded does for stats. A paused log
// keeps the lines it has.
func (m *Model) dockLogsLanded(msg dockLogsMsg) tea.Cmd {
	c := &m.dock.ctr
	c.logsBusy = false
	if msg.key == c.key && (c.follow || !c.logsLoaded) {
		c.logsLoaded, c.logs, c.logsErr = true, cleanLog(msg.lines), ""
		if msg.err != nil {
			c.logsErr = wireErr(msg.err)
		}
	}
	if c.logsDirty {
		return m.dockLogsRead(false)
	}
	return nil
}

// dockPart is the part of the view that the moving keys act on.
type dockPart int

const (
	dockInTable dockPart = iota
	dockInFacts
	dockInLogs
)

func (m Model) dockPart() dockPart {
	_, ctr := m.dockContainer()
	switch {
	case m.focus == focusLogs, m.dockDetailed() && ctr:
		return dockInLogs
	case m.focus == focusFacts, m.dockDetailed():
		return dockInFacts
	}
	return dockInTable
}

// dockScroll moves what the keys act on by d rows or lines.
func (m *Model) dockScroll(part dockPart, d int) {
	switch part {
	case dockInLogs:
		m.scrollDockLogs(d)
	case dockInFacts:
		m.scrollDockFacts(d)
	default:
		m.dockMove(d)
	}
}

// dockPage is half the rows that a part shows.
func (m Model) dockPage(part dockPart) int {
	h := m.dockBodyRows()
	switch part {
	case dockInLogs:
		_, h = m.dockLogsRoom()
	case dockInFacts:
		_, h = m.dockFactsRoom()
	}
	return max(1, h/2)
}

// dockFar is more rows than any list has: g and G go to the ends.
const dockFar = 1 << 30

// handleDockerKey runs the keys the Docker view reads. handled is false for a
// key the shortcut table keeps.
func (m *Model) handleDockerKey(key string) (handled bool, cmd tea.Cmd) {
	d, part := m.dock, m.dockPart()
	switch key {
	case "j", "down":
		m.dockScroll(part, 1)
	case "k", "up":
		m.dockScroll(part, -1)
	case "pgdown":
		m.dockScroll(part, m.dockPage(part))
	case "pgup":
		m.dockScroll(part, -m.dockPage(part))
	case "g":
		m.dockScroll(part, -dockFar)
	case "G":
		if part == dockInLogs {
			return true, m.followDockLogs()
		}
		m.dockScroll(part, dockFar)
	case "enter":
		if part == dockInTable {
			m.dockEnter()
		}
	case "h", "left":
		m.dockShow((d.kind + dockKinds - 1) % dockKinds)
	case "l", "right":
		m.dockShow((d.kind + 1) % dockKinds)
	case "f":
		d.hide, d.detail = !d.hide, false
	case "/":
		m.focus = focusMain
		d.typing, d.query, d.detail = true, "", false
	case "L":
		return true, m.toggleDockLogs()
	case "esc":
		switch {
		case d.detail:
			d.detail = false
		case m.focus != focusMain:
			m.focus = focusMain
		case d.query != "":
			d.query = ""
		default:
			d.hide = false
		}
	default:
		return false, nil
	}
	return true, nil
}

// dockEscDoes is what esc does in the view, for the key bar.
func (m Model) dockEscDoes() string {
	switch {
	case m.focus != focusMain || m.dockDetailed():
		return "back"
	case m.dock.query != "":
		return "clear search"
	case m.dock.hide:
		return "clear filter"
	}
	return ""
}

// dockShortcuts are the table entries the Docker view keeps: the global ones
// and the events panel's height, the sidebar width and the top bar's. Every
// other shortcut reads the Apps view, so it does nothing here.
var dockShortcuts = map[string]bool{
	"view-docker": true, "keymap": true, "palette": true, "quit": true, "theme": true,
	"mouse": true, "focus": true, "narrow-events": true, "toast-dismiss": true,
	"events-shorter": true, "events-taller": true, "sidebar-narrower": true, "sidebar-wider": true,
}

// dockEventsShortcuts are the events panel's own keys: they work over the
// Docker view while the panel has focus: the smaller terminals show it there.
var dockEventsShortcuts = map[string]bool{
	"events-up": true, "events-down": true, "events-oldest": true, "events-newest": true,
	"page-up": true, "page-down": true, "open": true,
}

// dockKeyRuns is whether the shortcut id runs over the Docker view: the view's
// own set, and with focus on EVENTS the events panel's.
func (m Model) dockKeyRuns(id string) bool {
	return dockShortcuts[id] || (m.focus == focusEvents && dockEventsShortcuts[id])
}
