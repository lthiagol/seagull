// Package tui is the seagull terminal interface: a top bar, the APPS sidebar
// beside the main panel, EVENTS and a key bar. The main panel has tabs; from
// 120x50 on it is one page, with panels beside or below it. The package is a
// pure front-end over a client.Backend (the reconcile loop lives in
// internal/app, reached through internal/client/local); keys, footer and
// keymap derive from one shortcut table (shortcuts.go); the mouse clicks the
// same regions the renderer draws (mouse.go).
package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/theme"
)

type focus int

const (
	focusSidebar focus = iota
	focusMain
	focusEvents
	// focusActivity and focusLogs are the panels of an app's page (activity.go),
	// in the place of EVENTS.
	focusActivity
	focusLogs
	// focusFacts and focusImage are CONTAINER and IMAGE, the panels of a container's
	// page (container.go).
	focusFacts
	focusImage
)

type mainTab int

const (
	tabDetail mainTab = iota
	// tabActivity and tabLogs are panels beside the page where that is one
	// (activity.go).
	tabActivity
	tabLogs
	tabDiff
	tabHost
	// tabOps lists every operation; it is no app's.
	tabOps
	tabOrphans
	// tabContainer shows one container of the app (container.go).
	tabContainer
	// tabCompose shows the app's compose file (compose.go).
	tabCompose
)

type tickMsg time.Time

// changedMsg: the backend reported a change (Watch); the handler re-reads the
// snapshot and re-arms the watch.
type changedMsg struct{}

// changeReadMsg: the read a change waited for is due (changeRead).
type changeReadMsg struct{}

// readMsg asks Update for the first snapshot read. Init cannot set the read
// state on the model, so its read goes through Update like the others.
type readMsg struct{}

// spinMsg advances the in-flight spinner one frame.
type spinMsg struct{}

// refreshMsg carries everything a render needs after a backend read. op is
// the logged operation the read follows (0 = a plain re-read), done its
// success status.
type refreshMsg struct {
	snap   client.Snapshot
	events []model.Event
	app    string // app whose command finished ("" = a plain re-read)
	op     int
	done   string
}

// cmdReadErrMsg: a command succeeded but the read after it failed. The op
// finishes OK; the read failure shows as a read error.
type cmdReadErrMsg struct {
	err error
	app string
	op  int
}

// orphansMsg is the orphan scan's result: items and incomplete on success,
// err on failure. op is its logged operation.
type orphansMsg struct {
	op         int
	items      []model.Orphan
	incomplete bool
	err        error
}

// updatesMsg is the image update check's result: err on failure. op is its
// logged operation.
type updatesMsg struct {
	op  int
	err error
}

// errMsg is a failed command: op is its logged operation (0 = none, the error
// then shows in the top bar), app the app it ran on ("" = not a command).
type errMsg struct {
	err error
	app string
	op  int
}

// readErrMsg: the plain snapshot read failed. Only it ends that read
// (readDone); every other error is an errMsg and leaves the read slot alone.
type readErrMsg struct {
	err error
}

const (
	sidebarDefaultW = 28
	sidebarMinW     = 20
	sidebarMaxW     = 50
	evFetch         = 500
)

// Options are the TUI's look settings, read from the config by cmd/seagull.
type Options struct {
	Theme string // theme flavor name (macchiato default)
	Icons string // nerd (default) or unicode
	// Serious replaces the mascot's jokes (MINE!/SQUAWK! toasts, open beak)
	// with plain texts; the logo and the bird stay.
	Serious bool
}

// Model is the Bubble Tea model.
type Model struct {
	backend client.Backend
	ctx     context.Context
	opts    Options

	snap client.Snapshot // last snapshot from the backend; replace it with setSnap
	// snapGen counts snapshot replacements; rows caches sidebarRows (rowcache.go).
	snapGen int
	rows    *rowCache
	events  []model.Event // cached events tail (newest first), for the panel
	// Sidebar cursor indexes the flattened rows (host headers, app rows);
	// navigation and selection all go through sidebarRows(). -1 is no row:
	// a host with no app was opened (showBareHost), curRow names it, the selected
	// row went (selectNone), or it is awaited with no row to wait on (loseCursor).
	cursor int
	// curRow/curIdx anchor the cursor to its row's identity (anchorCursor):
	// clampCursor re-finds that row after the rows change, so keys keep
	// acting on the app the operator selected.
	curRow  sideRow
	curIdx  int
	curSet  bool
	curLost bool // the anchored row left the snapshot: no app is selected (loseCursor, regroupCursor)
	// curApp is the app the anchored row selects, curFilter the filter it was
	// anchored under (filterHidCursor).
	curApp    string
	curFilter string
	sidebarW  int
	collapsed map[string]bool // host -> collapsed
	focus     focus
	tab       mainTab
	// pageHost is the host whose page tabHost shows. Only the user changes it, by
	// opening a page or picking a row or a screen (pickHost): it does not follow the
	// sidebar's cursor when a filter or a snapshot moves that.
	pageHost string
	// screen is the top-bar chip picked: "" = Overview, else the host whose
	// apps and events show. chipOff is the chip row's scroll hint.
	screen  string
	chipOff int
	// dash: on the Overview screen, the main panel shows the Overview's sections
	// (overview.go) instead of an app's tabs. ovSel is the id of the row under
	// their cursor ("" before the first snapshot) and ovIdx its last index.
	dash  bool
	ovSel string
	ovIdx int
	// started is set once the first snapshot with data chose the panel in focus
	// (startFocus); touched by the first key or mouse message.
	started, touched bool

	// events panel
	evHeightIdx int
	evCursor    int // index into the rendered (oldest-first) event list
	evPaused    bool
	evBelow     int // rows the events window shows under the cursor (eventsStart)
	// Anchor for the paused events selection: identified by (app, time) so
	// new events arriving above it do not slide the selection.
	evAnchorApp  string
	evAnchorTime time.Time

	orphans     []model.Orphan
	orphansInc  bool // that scan could not reach every host
	orphansBusy bool
	orphansRead bool      // a scan has landed: orphans is what it found
	orphansAt   time.Time // when it landed
	// orphansOf are the hosts there were at that scan, and whether each answered from
	// its start (orphansUp) to its end.
	orphansOf   map[string]bool
	orphansUp   map[string]bool
	updatesBusy bool

	// ops is the session's operation log, oldest first (ops.go); opSeq numbers
	// it. opsSel is the id of the Ops tab's selected row and opsCur its last index,
	// newest first. toasts are the finished operations on screen, oldest first.
	ops    []opEntry
	opSeq  int
	opsSel string
	opsCur int
	toasts []toast

	// drafts is each draft's detail as the TUI last read it (drafts.go);
	// draftUI is the open draft modal (draftmodal.go), nil when closed.
	drafts  map[string]*draftState
	draftUI *draftUI
	// draftSeen is the draft whose page is on show and draftDiffBusy whether the read
	// of a draft's diff is out (draftDiffSync).
	draftSeen     string
	draftDiffBusy bool
	// editing is the path of the draft file that is being read for the editor or is open
	// in it, "" for none: one at a time. edits are the temp files made for it.
	editing string
	edits   *draftEdits
	// pendingUI is a draft modal a result asked for while another overlay was
	// open (openDraftUI); it opens once the overlays are closed.
	pendingUI *draftUI
	// setupSeen is set by the session's first snapshot (setupmodal.go): the
	// setup checklist opens by itself at most once.
	setupSeen bool

	actionsOpen bool
	actionsFor  string
	actionsCur  string // the highlighted action, "" for none (actionsmodal.go)
	confirm     *confirmState
	dlg         dialogScroll // the open dialog's scroll (modal.go)
	// palette is the open command palette (palette.go), nil when closed.
	palette *paletteState
	// docker is the Docker view (docker.go) on show instead of Apps; dock is
	// its state, kept by pointer as the rows and drafts are.
	docker bool
	dock   *dockState
	// eventModal is the open event modal (eventmodal.go), nil when closed.
	eventModal *eventModalState

	mouseOn bool
	icons   Icons
	msg     string
	msgAt   time.Time
	keymap  bool // the Keys dialog is open (keys.go)
	// keysQuery is the search in it and keysTyping whether it is being typed.
	keysQuery  string
	keysTyping bool

	// busy marks apps with a command in flight (sync, refresh, lifecycle,
	// pause): their action keys are disabled until it finishes.
	// An app the controller reports InFlight is busy too (appBusy).
	busy map[string]bool
	// changes is the backend's change feed (nil when it has none; the tick
	// is then the only refresh). reading is true while a snapshot read runs;
	// dirty means a request came in during it (requestRead, readDone).
	// spinning is true while a spinMsg loop runs; spinFrame indexes
	// spinnerFrames.
	changes <-chan struct{}
	reading bool
	dirty   bool
	// changeAt is when the last change-driven read started; changeWait is set
	// while the read that a change within changeEvery of it waits for is
	// scheduled (changeRead).
	changeAt   time.Time
	changeWait bool
	// snapTag is the tag of m.snap (client.Snapshot.Tag, set by setSnap).
	snapTag string
	// answered is when the last snapshot read succeeded, one that brought nothing
	// new too: snap.At stays then.
	answered time.Time
	// evRaw is the events the last read returned, before scrubEvents: the same
	// slice again means the backend answered unchanged (refreshMsg).
	evRaw            []model.Event
	evStale          bool      // the snapshot came without its events: they are of an older read
	heldSync         string    // the app whose s waits for the check that runs (holdSync), and
	heldSyncAt       time.Time // when it was pressed
	waitMsg, waitApp string    // the message that a key waits for a pass, and its app: gone with the pass
	spinning         bool
	spinFrame        int
	// spin is whether the last View showed a spinner glyph (showsSpinner). It
	// is a pointer so the value-receiver View and Update share it; New
	// allocates it.
	spin *atomic.Bool
	// mainOff scrolls the main panel's tab body by lines; mainScope is the
	// app and tab it belongs to, so a new app or tab starts at the top.
	mainOff   int
	mainScope string
	// pageSel is the id of the selected row of an app's page (apppage.go), pageIdx
	// its last index and pageApp the app it was selected on (pageOwner: a host's page
	// has rows too). pageAt is the place
	// at the top of the window (pageScroll) and pageTab the tab the page stands
	// for on a smaller terminal; both belong to mainScope. pageKept is what must
	// stay in the window.
	pageSel  string
	pageIdx  int
	pageApp  string
	pageAt   pagePos
	pageTab  mainTab
	pageKept pageKeep
	// hostInvOf is the host whose page is open, for the reads of its inventory
	// (hostInvSync); hostInvGen numbers the pages, so that the ticks of one that was
	// left end, and hostInvDue is a read to do once nothing is over the page.
	hostInvOf  string
	hostInvGen int
	hostInvDue bool
	// ctrApp and ctrName are the container the Container tab or LOGS
	// shows; its log is ctrLogs (ctrLogsErr when the read failed, ctrLoaded once
	// a read landed). ctrSeq numbers the reads, ctrBusy is one in flight and
	// ctrDirty a read asked for meanwhile. logFollow and logOff are its scroll.
	ctrApp     string
	ctrName    string
	ctrLogs    []model.LogLine
	ctrLogsErr string
	// ctrImage is the shown container's image metadata (ctrImageErr when the read
	// failed, ctrImageLoaded once one landed). ctrImageOf is the container's state
	// that was read last (imageSync), ctrImageBusy a read in flight and ctrImageSeq
	// numbers them.
	ctrImage       model.ImageInfo
	ctrImageErr    string
	ctrImageLoaded bool
	ctrImageOf     string
	ctrImageBusy   bool
	ctrImageSeq    int
	// ctrStats is the shown container's stats sample (ctrstats.go).
	ctrStats ctrStats

	// disconnected: the last read could not reach the backend (an attached
	// server went away); the last snapshot stays on screen.
	disconnected bool
	ctrLoaded    bool
	ctrSeq       int
	ctrBusy      bool
	ctrDirty     bool
	// ctrQuery is the search in the container page's log, ctrSearching the prompt
	// being typed and ctrMatch the log line it is on. factsOff and imageOff are the
	// first lines on show of CONTAINER and IMAGE.
	ctrQuery     string
	ctrSearching bool
	ctrMatch     int
	ctrHits      *atomic.Pointer[logHits] // the last answer of logMatches
	factsOff     int
	imageOff     int
	// ACTIVITY (activity.go): actSel is the id of the selected row, its operation's
	// where it has one, actEv that of its event, actIdx its last index and actOff the first row on show; they belong to the app actApp.
	actApp string
	actSel string
	actEv  string
	actIdx int
	actOff int
	// LOGS (activity.go) shows the log read last (ctrLogs) of the container ctrName.
	// logFollow pins it to the newest line, logOff is the first log line on show when
	// it does not: below 0 it is at logAt, in what stands above the log (logsHead).
	// logRest is the container that the selection rests on for a tick before its log
	// is read: logRestSeq numbers the waits, logRested says it is over. logAsked is
	// set by a key that opens the log, which does not wait; logSeen is whether the
	// log was on show after the last message.
	logFollow  bool
	logOff     int
	logAt      pagePos
	logRest    string
	logRestSeq int
	logRested  bool
	logAsked   bool
	logSeen    bool

	// Compose tab (compose.go): cmpView is the app cmpApp's file read for
	// state cmpKey (cmpErr when the read failed, cmpLoaded once one landed);
	// cmpSeq/cmpBusy/cmpDirty run one read at a time. cmpRaw shows the file
	// as committed, cmpCur is the cursor line, cmpQuery the search and
	// cmpSearching the prompt being typed.
	cmpApp       string
	cmpKey       string
	cmpView      model.ComposeView
	cmpErr       string
	cmpLoaded    bool
	cmpSeq       int
	cmpBusy      bool
	cmpDirty     bool
	cmpRaw       bool
	cmpCur       int
	cmpQuery     string
	cmpSearching bool
	strayUntil   time.Time // see strayKey
	enterUntil   time.Time // see holdEnter
	clickUntil   time.Time // a click that ran a palette row: the second of a double click does nothing until then
	// cmpRest is the app whose file is read once the selection has rested on it
	// for a tick: cmpRestSeq numbers the waits, cmpRested says it is over.
	cmpRest    string
	cmpRestSeq int
	cmpRested  bool

	width, height int
	filter        filterField
	memo          *frameMemo // set only while a frame or a dialog is built
	// status is the APPS status chip: "" all, problems, updates or paused (filter.go).
	status string
	now    func() time.Time // injectable clock (goldens)
}

// New builds the TUI model over a backend. ctx is the program context: its
// requests end with it. An embedded controller's syncs stop at quit; over
// --attach the server finishes a command whose client left. Theme and icon
// set come from opts.
func New(backend client.Backend, ctx context.Context, opts Options) Model {
	if _, err := theme.ByName(opts.Theme); err != nil {
		// Config validation already rejects unknown themes; this is a
		// belt-and-braces fallback to the default flavor.
		opts.Theme = theme.Default().Name
	}
	// A backend without a change feed returns an error: the tick covers it.
	changes, _ := backend.Watch(ctx)
	return Model{
		backend:     backend,
		ctx:         ctx,
		opts:        opts,
		collapsed:   map[string]bool{},
		rows:        &rowCache{},
		drafts:      map[string]*draftState{},
		edits:       &draftEdits{},
		sidebarW:    sidebarDefaultW,
		evHeightIdx: evHeightDefault,
		focus:       focusSidebar,
		dash:        true,
		mouseOn:     true,
		icons:       PickIcons(opts.Icons),
		now:         time.Now,
		changes:     changes,
		dock:        newDockState(),
		spin:        new(atomic.Bool),
		ctrHits:     new(atomic.Pointer[logHits]),
	}
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(tickCmd(), m.watchCmd(), func() tea.Msg { return readMsg{} })
}

// Timer intervals. Vars so TestMain can shrink them: drainCmd runs timer
// commands for real, so a long tick would sleep in every test.
var (
	// tickEvery is the fallback refresh and clock; changes arrive through
	// the watch and redraw at once.
	tickEvery = 2 * time.Second
	spinEvery = 250 * time.Millisecond
	// changeEvery is the least gap between two change-driven reads: a pass
	// notifies several times, and each notice re-reads the whole snapshot.
	changeEvery = 500 * time.Millisecond
)

func tickCmd() tea.Cmd {
	return tea.Tick(tickEvery, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// watchCmd waits for one backend change and returns changedMsg. It returns
// nil when the feed is closed (shutdown) or there is none, so the loop ends.
func (m Model) watchCmd() tea.Cmd {
	if m.changes == nil {
		return nil
	}
	changes, ctx := m.changes, m.ctx
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-changes:
			if !ok {
				return nil
			}
			return changedMsg{}
		}
	}
}

func spinCmd() tea.Cmd {
	return tea.Tick(spinEvery, func(time.Time) tea.Msg { return spinMsg{} })
}

// showsSpinner reports whether a drawn frame has a spinner glyph on screen.
// It reads the final text, not the draw calls: the Docker view builds the app
// rows and the title behind its own frame, and those glyphs are not shown.
func showsSpinner(text string) bool {
	for _, g := range spinnerFrames {
		if strings.Contains(text, g) {
			return true
		}
	}
	return false
}

// spinDrawn reports whether the last View drew a spinner glyph (spin).
func (m Model) spinDrawn() bool { return m.spin != nil && m.spin.Load() }

// sameEvents reports whether a read returned the slice the last one did: the
// remote client hands its cached slice back on a 304, so the same backing
// array means nothing changed. An empty slice is never the same (nothing to
// skip).
func sameEvents(a, b []model.Event) bool {
	return len(a) > 0 && len(a) == len(b) && &a[0] == &b[0]
}

// changeRead starts the read for a backend change. A change within changeEvery
// of the last such read waits for one read at that mark, which covers every
// change that arrives meanwhile: the final state is never dropped.
func (m *Model) changeRead() tea.Cmd {
	now := time.Now()
	if wait := changeEvery - now.Sub(m.changeAt); wait > 0 {
		if m.changeWait {
			return nil
		}
		m.changeWait = true
		return tea.Tick(wait, func(time.Time) tea.Msg { return changeReadMsg{} })
	}
	m.changeAt = now
	return m.requestRead()
}

// requestRead starts a snapshot read. At most one runs: a request made while
// one is in flight marks the model dirty, and readDone starts exactly one
// more when it lands, so an older snapshot never lands after a newer one.
func (m *Model) requestRead() tea.Cmd {
	if m.reading {
		m.dirty = true
		return nil
	}
	m.reading, m.dirty = true, false
	return m.refreshData()
}

// readDone ends the plain read that just landed (or failed) and starts the
// one a request asked for while it ran.
func (m *Model) readDone() tea.Cmd {
	m.reading = false
	if !m.dirty {
		return nil
	}
	return m.requestRead()
}

// refreshData reads the snapshot and the events tail from the backend.
func (m Model) refreshData() tea.Cmd {
	backend := m.backend
	return func() tea.Msg {
		snap, err := backend.Snapshot(m.ctx)
		if err != nil {
			return readErrMsg{err: err}
		}
		events, _, err := backend.Events(m.ctx, client.EventQuery{Limit: evFetch})
		if err != nil {
			return readErrMsg{err: err}
		}
		return refreshMsg{snap: snap, events: events}
	}
}

// focusShown reports whether the panel f is on the screen (eventsShown), so it can
// have the focus: ACTIVITY and LOGS on an app's page, ACTIVITY on a host's, on a container's page ACTIVITY
// and the boxes that have more than they show, EVENTS elsewhere.
func (m Model) focusShown(f focus) bool {
	if m.docker {
		return m.dockFocusShown(f)
	}
	switch f {
	case focusEvents:
		return m.eventsShown() && !m.appSide() && !m.containerSide() && !m.hostSide()
	case focusActivity:
		return m.eventsShown() && (m.appSide() || m.hostSide()) || m.containerSide() && m.layout() == layoutWide
	case focusLogs:
		return m.eventsShown() && m.appSide()
	case focusFacts, focusImage:
		if !m.containerSide() || !m.eventsShown() {
			return false
		}
		lines, h, _ := m.ctrBox(f)
		return len(lines) > h
	}
	return true
}

// leaveMain gives APPS the focus when what main showed has left the config. Over it the
// Docker view keeps the focus, and APPS has it once that closes.
func (m *Model) leaveMain() {
	f := &m.focus
	if m.docker {
		f = &m.dock.back
	}
	if *f != focusEvents {
		*f = focusSidebar
	}
}

// cycleFocus moves the focus ring over the *visible* panels only (focusShown). On a
// narrow screen every panel is one screen, so the ring is APPS, main and EVENTS.
func (m Model) cycleFocus(d int) focus {
	var panels []focus
	for _, p := range []focus{focusSidebar, focusMain, focusFacts, focusImage, focusActivity, focusLogs, focusEvents} {
		if m.focusShown(p) {
			panels = append(panels, p)
		}
	}
	idx := 0
	for i, p := range panels {
		if p == m.focus {
			idx = i
			break
		}
	}
	return panels[(idx+d+len(panels))%len(panels)]
}

// coerceFocus drops focus that points at a panel the screen no longer renders:
// after a resize, - or a change of page (called after every update).
func (m *Model) coerceFocus() {
	if !m.focusShown(m.focus) {
		m.focus = focusMain
	}
}

// cycleTheme moves to the next flavor (T) and flashes its name in the top bar.
// The choice is not persisted: the config's theme stays the startup default.
func (m *Model) cycleTheme() {
	m.opts.Theme = theme.Next(m.opts.Theme)
	m.setMsg("theme "+m.opts.Theme, false)
}

// setMsg sets the top bar's transient message (pointer receiver: called
// from value-receiver handlers on the addressable local model).
func (m *Model) setMsg(s string, isErr bool) {
	s = visible(oneSpaced(s))
	if isErr {
		s = m.sty().err.Render("✗ " + s)
	}
	m.msg = s
	m.msgAt = time.Now()
}

// selectApp moves the sidebar cursor onto the row of the named app, draft or
// preview and opens detail. It reports whether the sidebar lists it.
func (m *Model) selectApp(name string) bool {
	for i, r := range m.sidebarRows() {
		if r.app == name && name != "" { // only their rows have an app
			m.cursor = i
			m.anchorCursor()
			m.showTab(tabDetail)
			return true
		}
	}
	return false
}

// leaveHeader goes from a header of the sidebar to the first app under it, unfolding it:
// that app's page is being opened, and the keys of an app work on its own row only.
func (m *Model) leaveHeader() {
	r := m.rowAt(m.clampedCursor())
	if r == nil || r.app != "" || m.curLost && m.cursor == m.curIdx {
		return
	}
	app := m.appOfRow(*r)
	if app == "" {
		return
	}
	delete(m.collapsed, r.collapseKey())
	if r.kind == rowHost && m.soleHost(r.host) {
		delete(m.collapsed, m.daemonOf(r.host))
	}
	if i := slices.IndexFunc(m.sidebarRows(), func(r sideRow) bool { return r.app == app }); i >= 0 {
		m.cursor = i
		m.anchorCursor()
	}
}

// settleHeader runs after every update: when the user goes to an app's page or a panel of
// it, the sidebar is on that app (leaveHeader). A read never moves it.
func (m *Model) settleHeader(msg tea.Msg) {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseClickMsg:
	default:
		return
	}
	if m.docker || m.focus == focusSidebar || m.focus == focusEvents || m.dashboardShown() || m.hostShown() || m.currentApp() == nil {
		return
	}
	m.leaveHeader()
}

// selectNone leaves the sidebar with no row selected, so that no key acts on an
// app. host is the one the host page then shows ("" for none).
func (m *Model) selectNone(host string) {
	m.cursor, m.curRow, m.curSet, m.curLost = -1, sideRow{kind: rowHost, host: host}, false, false
}

// showTab opens a main tab on the selected app, leaving the dashboard. On one page
// Detail, Diff and Compose are its sections, and Activity and Log the panels
// beside it.
func (m *Model) showTab(t mainTab) {
	if t == tabHost && !m.hostShown() {
		m.pageHost = ""
	}
	switch t {
	case tabHost:
		m.pickHost()
	case tabOrphans, tabOps:
	default:
		m.leaveHeader()
	}
	m.tab = t
	m.dash = false
	m.logAsked = t == tabLogs
	if !m.onePage() {
		return
	}
	switch t {
	case tabDetail, tabDiff, tabCompose:
		m.tab = tabDetail
		m.goSection(t)
	case tabActivity:
		m.tab = tabDetail
		m.openPanel(focusActivity)
	case tabLogs:
		m.tab = tabDetail
		m.openPanel(focusLogs)
	}
}

// showBareHost shows a host with no app on its page. The screen has no row for
// a host: none is selected, so that no key acts on the app of another host of the
// daemon.
func (m *Model) showBareHost(host string) {
	m.selectNone(host)
	m.showTab(tabHost)
	if m.narrow() && m.focus == focusSidebar {
		m.focus = focusMain // one panel at a time: APPS has nothing to show
	}
}

// openSelection reacts to enter: on the EVENTS panel it opens the event under
// the cursor, on ACTIVITY the selected row; on an app's page the
// selected container or the whole error; on the Overview the selected row, otherwise the
// current sidebar row. It returns the command a container log read needs.
func (m *Model) openSelection() tea.Cmd {
	if m.focus == focusEvents {
		m.openEventAt(m.evCursor)
		return nil
	}
	if m.activityFocused() {
		if rows := m.activityRows(); len(rows) > 0 {
			m.openActivity(rows, m.activityCursor(rows))
		}
		return nil
	}
	if m.logsFocused() || m.boxFocused() {
		return nil // nothing to open there
	}
	if m.focus == focusMain && m.tab == tabOps && !m.dashboardShown() {
		m.openOp(m.opsTabCursor())
		return nil
	}
	if m.focus == focusMain && composeTab(*m) {
		m.composeEnter()
		return nil
	}
	if m.focus == focusMain && m.hostShown() {
		return m.openHostRow()
	}
	if m.focus == focusMain {
		id := m.pageRowShown()
		if id == "" && m.pageRowID() != "" {
			return nil // the selected row is out of the window
		}
		if name, ok := strings.CutPrefix(id, "ctr:"); ok {
			return m.openContainer(name)
		}
		if id == errRowID {
			m.openError()
			return nil
		}
		if id != "" {
			return nil // a draft's file or seal: e and R act on it
		}
	}
	if m.dashboardShown() && m.focus == focusMain {
		if rows := m.overviewRows(); m.overviewIndex(rows) >= 0 {
			m.openOverview(rows[m.overviewIndex(rows)].id)
		}
		return nil
	}
	r := m.rowAt(m.clampedCursor())
	if r == nil {
		return nil
	}
	if r.kind == rowDaemon {
		// A daemon header opens and closes its hosts; the main panel stays.
		if m.collapsed[r.daemon] {
			delete(m.collapsed, r.daemon)
		} else {
			m.collapsed[r.daemon] = true
		}
		return nil
	}
	m.dash = false
	switch r.kind {
	case rowApp, rowDraft, rowDraftHead, rowPreview:
		m.tab = tabDetail
		m.focus = focusMain
	case rowHost:
		m.showTab(tabHost)
		m.focus = focusMain
	}
	return nil
}

// Update handles messages. The spinner loop is started here, after any
// message, so every path that makes an app busy gets its frames.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseClickMsg, tea.MouseWheelMsg, tea.PasteMsg:
		m.touched = true
	}
	typing := m.typingSearch()
	upd, cmd := m.update(msg)
	// Every message ends here, so whatever changed the rows (a read, the
	// filter, a reply), the cursor re-finds its anchored row in one place.
	upd.clampCursor()
	upd.startFocus()
	upd.trackOverview()
	upd.clampDock()
	follow := upd.dockFollow()
	upd.leaveContainer()
	upd.coerceFocus()
	upd.settleHeader(msg)
	upd.settleSearch(typing, msg)
	upd.openPendingUI()
	upd.settleActions()
	upd.settlePalette()
	upd.dialogFollow(msg)
	upd.settlePage()
	upd.settleActivity()
	upd.settleEvent()
	read := tea.Batch(upd.composeSync(), upd.logSync(), upd.imageSync(), upd.ctrStatsSync(), upd.hostInvSync(), upd.draftDiffSync())
	kick := upd.spinKick() // before upd is returned: it sets spinning
	return upd, tea.Batch(cmd, follow, read, kick)
}

// spinKick starts the spinner loop when an app is busy, a spinner is on screen
// and no loop runs. A busy app that scrolls into view gets its loop at the
// next message: the glyph shows at once, the animation starts then.
func (m *Model) spinKick() tea.Cmd {
	if m.spinning || !m.anyBusy() || !m.spinDrawn() {
		return nil
	}
	m.spinning = true
	return spinCmd()
}

func (m Model) update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(func() { m.width, m.height = msg.Width, msg.Height })
		m.coerceFocus()
		return m, nil

	case readMsg:
		cmd := m.requestRead()
		return m, cmd

	case tickMsg:
		cmd := m.requestRead()
		dcmd := m.draftTick()
		fcmd := m.followTick()
		return m, tea.Batch(tickCmd(), cmd, fcmd, dcmd)

	case draftDetailMsg, draftDiffMsg, draftPreviewMsg, draftEditReadyMsg, draftEditDoneMsg, draftSaveFailedMsg, draftPublishDoneMsg, draftCreatedMsg:
		return m.draftMsg(msg)

	case appCheckedMsg, appSavedMsg, appRemovedMsg:
		return m.appMsg(msg)

	case credListMsg, credCheckMsg, credSaveMsg, credRemoveMsg:
		return m.credMsg(msg)

	case setupProbeMsg:
		return m.setupProbed(msg)

	case previewRefusedMsg:
		return m.previewRefused(msg)

	case previewCreatedMsg:
		return m.previewCreated(msg)

	case ctrLogsMsg:
		cmd := m.logsLanded(msg)
		return m, cmd

	case logRestMsg:
		m.logRested = m.logRested || msg.seq == m.logRestSeq
		return m, nil // logSync reads the log

	case ctrImageMsg:
		m.imageLanded(msg)
		return m, nil

	case ctrStatsMsg:
		cmd := m.ctrStatsLanded(msg)
		return m, cmd

	case ctrStatsTickMsg:
		m.ctrStatsTick(msg.gen)
		return m, nil // ctrStatsSync reads

	case composeMsg:
		cmd := m.composeLanded(msg)
		return m, cmd

	case composeRestMsg:
		m.cmpRested = m.cmpRested || msg.seq == m.cmpRestSeq
		return m, nil // composeSync reads the file

	case changedMsg:
		cmd := m.changeRead()
		return m, tea.Batch(cmd, m.watchCmd())

	case changeReadMsg:
		m.changeWait = false
		m.changeAt = time.Now()
		cmd := m.requestRead()
		return m, cmd

	case dockReadMsg:
		m.dockLanded(msg)
		return m, nil

	case hostInvTickMsg:
		cmd := m.hostInvTick(msg.gen)
		return m, cmd // hostInvSync reads

	case dockStatsMsg:
		cmd := m.dockStatsLanded(msg)
		return m, cmd

	case dockLogsMsg:
		cmd := m.dockLogsLanded(msg)
		return m, cmd

	case dockTickMsg:
		cmd := m.dockTick(msg.gen)
		return m, cmd

	case dockRestMsg:
		m.dockRested(msg.seq)
		return m, nil // dockFollow reads

	case spinMsg:
		// The loop ends when nothing is busy or no spinner is on screen (the
		// last View drew none); spinKick restarts it once one is.
		if !m.anyBusy() || !m.spinDrawn() {
			m.spinning = false
			return m, nil
		}
		m.spinFrame++
		return m, spinCmd()

	case refreshMsg:
		delete(m.busy, msg.app)
		drifted := m.syncOpOnDrifted(msg.op, msg.app)
		// A read with the tag of the snapshot held (remote 304) is the same
		// state: keep it and skip the scrub and the row rebuild. Tags are compared
		// with the snapshot the TUI holds, not with the remote's cache, which can
		// move on for a read the TUI never took.
		if msg.snap.Tag == "" || msg.snap.Tag != m.snapTag {
			m.setSnap(scrubSnapshot(msg.snap))
		}
		m.answered = m.now()
		probe := m.firstSnapshot()
		if m.waitMsg != "" && !m.appBusy(m.waitApp) {
			if m.msg == m.waitMsg { // "wait for it to end": it ended
				m.setMsg("", false)
			}
			m.waitMsg, m.waitApp = "", ""
		}
		held := m.heldSyncDue()
		m.evStale = false
		if !sameEvents(msg.events, m.evRaw) {
			m.events = m.maskEvents(scrubEvents(msg.events))
			m.evRaw = msg.events
		}
		m.invalidateDraft(msg.app)
		m.disconnected = allDown(msg.snap.Daemons)
		if m.screen != "" && !m.screenShown(m.screen) {
			// The host left the config (an attached server reloaded), and the
			// selected app with it. No key acts on what the Overview shows instead.
			m.setScreen("")
			m.selectNone("")
			m.leaveMain()
		}
		m.coerceFocus()
		m.clampCursor()
		if !m.evPaused {
			m.evCursor = len(m.visibleEvents()) - 1
		} else {
			m.reanchorEvents()
		}
		var done tea.Cmd
		if msg.op != 0 {
			done = m.finishOp(msg.op, msg.done, nil)
			if st, ok := m.statusOf(msg.app); drifted && ok && st.Sync == model.SyncSynced && len(m.toasts) > 0 && m.toasts[len(m.toasts)-1].id == msg.op {
				m.toasts[len(m.toasts)-1].heal = true
			}
		}
		if msg.app != "" {
			// A command's own read does not hold the read slot, but a read
			// still in flight may be older than it: follow that one with a re-read.
			m.dirty = m.dirty || m.reading
			return m, tea.Batch(done, probe, held)
		}
		cmd := m.readDone()
		return m, tea.Batch(cmd, done, probe, held)

	case updatesMsg:
		m.updatesBusy = false
		if msg.err != nil {
			cmd := m.finishOp(msg.op, "", msg.err)
			return m, cmd
		}
		cmd := m.finishOp(msg.op, "image update check done", nil)
		return m, cmd

	case orphansMsg:
		m.orphansBusy = false
		if msg.err != nil {
			// The report keeps its last good scan; the failure is a toast.
			cmd := m.finishOp(msg.op, "", msg.err)
			return m, cmd
		}
		m.orphans = scrubOrphans(msg.items)
		m.orphansInc, m.orphansRead, m.orphansAt = msg.incomplete, true, m.now()
		m.orphansOf = m.hostsUp()
		for host := range m.orphansOf {
			m.orphansOf[host] = m.orphansOf[host] && m.orphansUp[host]
		}
		cmd := m.finishOp(msg.op, orphanSummary(msg.items, msg.incomplete), nil)
		return m, cmd

	case toastExpiredMsg:
		m.dismissToast(msg.id)
		return m, nil

	case errMsg:
		delete(m.busy, msg.app)
		if msg.op != 0 {
			cmd := m.finishOp(msg.op, "", msg.err)
			return m, cmd
		}
		m.setMsg(wireErr(msg.err), true)
		return m, nil

	case cmdReadErrMsg:
		// The snapshot is left to the next tick or watch; the read slot is
		// not this read's.
		delete(m.busy, msg.app)
		done := m.finishOp(msg.op, "done (status not read)", nil)
		m.setMsg(wireErr(msg.err), true)
		return m, done

	case readErrMsg:
		// The last snapshot stays on screen; an unreachable backend shows
		// as disconnected until a read succeeds.
		m.disconnected = m.disconnected || errors.Is(msg.err, client.ErrUnreachable)
		m.setMsg(wireErr(msg.err), true)
		cmd := m.readDone()
		return m, cmd

	case tea.MouseClickMsg:
		m.strayUntil = time.Time{} // the typing is over
		if m.mouseOn {
			return m.handleMouse(msg)
		}
		return m, nil

	case tea.MouseWheelMsg:
		if m.mouseOn {
			return m.handleMouse(msg)
		}
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.PasteMsg:
		return m.handlePaste(msg)
	}
	return m, nil
}

// holdEnter starts the pause in which enter does nothing: an enter that opened something
// may be a held or doubled one, and the next must not act on what nobody read. Each
// one dropped starts the pause again; any other key ends it.
func (m *Model) holdEnter() { m.enterUntil = m.now().Add(settlePause) }

// dialogStep names the dialog on show, and the step it is on.
type dialogStep struct {
	overlay overlayKind
	draft   draftKind
}

func (m Model) dialogStep() dialogStep {
	s := dialogStep{overlay: m.activeOverlay()}
	if s.overlay == ovDraft {
		s.draft = m.draftUI.kind
	}
	return s
}

// handleKey runs a key. An enter that opens a dialog, or another step of one, holds the
// next enter (holdEnter); a palette row does so for whatever it runs (runPalette).
func (m Model) handleKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	if msg.String() != "enter" {
		m.enterUntil = time.Time{}
		return m.dispatchKey(msg)
	}
	if stray(&m.enterUntil, m.now(), settlePause) {
		return m, nil
	}
	was := m.dialogStep()
	out, cmd := m.dispatchKey(msg)
	if is := out.dialogStep(); is != was && is.overlay != ovNone {
		out.holdEnter()
	}
	return out, cmd
}

// dispatchKey dispatches through the shortcut table (shortcuts.go). Overlays
// and the filter own their keys before the table runs.
func (m Model) dispatchKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	key := msg.String()

	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.strayKey(key) {
		return m, nil
	}
	if m.tooSmall() { // nobody sees what a key would act on
		switch key {
		case "q":
			return m, tea.Quit
		case "enter":
			m.holdEnter() // still held when the screen grows, it must not act there
		}
		return m, nil
	}
	if m.dialogPage(key) {
		return m, nil
	}
	// The overlay on top takes the key: the same one draw shows (activeOverlay).
	switch m.activeOverlay() {
	case ovKeymap:
		return m.handleKeysKey(msg)
	case ovActions:
		return m.handleActionsKey(key)
	case ovConfirm:
		return m.handleConfirm(msg)
	case ovEvent:
		return m.handleEventModalKey(key)
	case ovPalette:
		return m.handlePaletteKey(msg)
	case ovDraft:
		return m.handleDraftKey(msg)
	}
	if m.filter.Focused() {
		switch key {
		case "esc":
			m.filter.Reset()
			m.filter.Blur()
			return m, nil
		case "enter":
			// Keep the filter and hand the keys back to APPS.
			m.filter.Blur()
			m.focus = focusSidebar
			return m, nil
		}
		m.filter.SetValue(editText(m.filter.Value(), msg))
		m.clampCursor()
		return m, nil
	}
	if m.typingSearch() {
		return m.handleSearchKey(msg)
	}
	if m.docker && m.focus != focusEvents {
		if handled, cmd := m.handleDockerKey(key); handled {
			return m, cmd
		}
	}
	if m.docker && key == "esc" {
		// Over the Docker view esc never reaches the hidden Apps view: from
		// the events panel it goes back to the table.
		m.focus = focusMain
		return m, nil
	}
	if key == "esc" {
		if m.besidePage() {
			m.focus = focusMain
			return m, nil
		}
		if m.focus == focusMain && inCompose(m) && m.cmpQuery != "" {
			m.cmpQuery = ""
			return m, nil
		}
		if m.focus == focusMain && inContainer(m) && m.ctrQuery != "" {
			m.ctrQuery = ""
			return m, nil
		}
		if m.clearFilter() {
			return m, nil
		}
		if m.escLeavesHost() {
			m.leaveHostPage()
			return m, nil
		}
		if m.tab == tabContainer {
			if m.narrow() && m.focus == focusEvents {
				m.focus = focusMain // the page is behind EVENTS
				return m, nil
			}
			m.closeContainer()
			return m, nil
		}
		if m.narrow() && m.focus != focusSidebar {
			m.focus = focusSidebar // back to the APPS list
			return m, nil
		}
		if m.escToPage() {
			m.tab = tabDetail
		} else if m.screen == "" {
			m.dash = true
		}
		return m, nil
	}
	if s := m.shortcutFor(key); s != nil {
		if m.docker && !m.dockKeyRuns(s.id) {
			return m, nil // the Apps view's keys do nothing over the Docker view
		}
		cmd := s.run(&m) // mutate first, then return the updated copy
		return m, cmd
	}
	m.busyNotice(key)
	return m, nil
}

// escToPage reports whether esc goes from the tab on show back to the app's: from
// the orphan report and the operation log.
func (m Model) escToPage() bool { return m.tab == tabOrphans || m.tab == tabOps }

// escLeavesHost reports whether esc goes from a host's page to the Overview. On a
// narrow screen EVENTS is a screen of its own over it.
func (m Model) escLeavesHost() bool {
	return m.hostShown() && !(m.narrow() && m.focus == focusEvents)
}

// escNameMax is the most cells of an app's name in the key bar.
const escNameMax = 30

// escDoes is what esc does now with no overlay open, in the order of
// handleKey: "" when nothing on the screen would change.
func (m Model) escDoes() string {
	switch {
	case m.filter.Focused(), m.typingSearch():
		return "clear it"
	case m.docker && m.focus == focusEvents:
		return "back"
	case m.docker:
		return m.dockEscDoes()
	case m.besidePage():
		return "back"
	case m.focus == focusMain && (inCompose(m) && m.cmpQuery != "" || inContainer(m) && m.ctrQuery != ""):
		return "clear search"
	case m.filter.Value() != "" || m.status != "":
		return "clear filter"
	case m.escLeavesHost():
		return "overview"
	case m.tab == tabContainer && m.narrow():
		return "back"
	case m.tab == tabContainer:
		return "back to " + ansi.Truncate(m.label(m.ctrApp), escNameMax, "…")
	case m.narrow() && m.focus != focusSidebar:
		return "back"
	case m.dashboardShown():
		return "" // the tab under the Overview may change, but it is not on show
	case m.escToPage():
		return "back"
	case m.screen == "":
		return "overview"
	}
	return ""
}

// handlePaste puts pasted text into the field that has focus, as typed text
// would. Bubble Tea sends a paste as one PasteMsg, not as keys, so every text
// field takes it here; the text is one line, so a pasted newline cannot split
// a name or a URL. Overlays without a text field ignore it.
func (m Model) handlePaste(msg tea.PasteMsg) (Model, tea.Cmd) {
	m.enterUntil = time.Time{} // it is input, as a key is
	if m.tooSmall() {
		return m, nil
	}
	text := pasteLine(msg.Content)
	switch m.activeOverlay() {
	case ovDraft:
		if field := m.draftUI.textField(); field != nil {
			*field += text
			if text != "" {
				m.draftUI.edited()
			}
		}
		return m, nil
	case ovPalette:
		m.setPaletteQuery(m.palette.query + text)
		return m, nil
	case ovKeymap:
		if m.keysTyping {
			m.searchKeys(m.keysQuery + text)
		}
		return m, nil
	case ovNone:
	default:
		return m, nil
	}
	if m.filter.Focused() {
		m.filter.SetValue(m.filter.Value() + text)
		m.clampCursor()
		return m, nil
	}
	if m.typingSearch() {
		m.typeSearch(text)
	}
	return m, nil
}

// pasteLine is pasted text as one line for a single-line field: newlines and
// tabs become spaces, other control characters are dropped.
func pasteLine(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\n', c == '\r', c == '\t':
			return ' '
		case unicode.IsControl(c):
			return -1
		}
		return c
	}, s)
}

// ---- table run helpers -------------------------------------------------

// actionable is the app an action can run on: on the Overview with main focused
// the app of the selected row, on a host's page the app that the cursor in focus is on,
// else the one whose row is selected in the sidebar ("" on the Overview, in the orphan
// tab, or on a header, which stands for no one app). The Docker view acts on no app.
func (m Model) actionable() string {
	if m.docker {
		return ""
	}
	if m.dashboardShown() {
		return m.overviewApp()
	}
	if m.tab == tabOrphans {
		return ""
	}
	if m.hostShown() && m.focus != focusSidebar {
		return m.hostPageApp()
	}
	return m.rowApp()
}

// canAct reports whether an app action can run now: an actionable app with
// no command in flight. The sync, refresh, actions and pause keys share
// this gate.
func (m Model) canAct() bool {
	name := m.actionable()
	return name != "" && !m.appBusy(name)
}

// appBusy reports whether app has a command of ours in flight, or a
// reconcile running on the controller (the snapshot's InFlight).
func (m Model) appBusy(app string) bool {
	if m.busy[app] {
		return true
	}
	st, ok := m.statusOf(app)
	return ok && st.InFlight
}

// anyBusy reports whether any app is busy (the spinner runs while it is).
func (m Model) anyBusy() bool {
	if len(m.busy) > 0 {
		return true
	}
	for i := range m.snap.Apps {
		if m.snap.Apps[i].InFlight {
			return true
		}
	}
	return false
}

// markBusy records a command in flight for app; its result clears it.
func (m *Model) markBusy(app string) {
	if m.busy == nil {
		m.busy = map[string]bool{}
	}
	m.busy[app] = true
}

// move moves the sidebar cursor, or scrolls the events panel when it has
// focus.
func (m *Model) move(d int) {
	if m.focus == focusEvents {
		m.scrollEventsBy(d)
		return
	}
	if m.activityFocused() {
		m.moveActivity(m.activityCursor(m.activityRows()) + d)
		return
	}
	if m.logsFocused() {
		m.scrollLogs(d)
		return
	}
	if m.focus == focusMain && m.dashboardShown() {
		m.moveOverview(d)
		return
	}
	if m.boxFocused() {
		m.scrollBox(m.focus, d)
		return
	}
	if m.focus == focusMain && composeTab(*m) {
		m.moveCompose(m.composeCursor() + d)
		return
	}
	if m.focus == focusMain && m.scrollsPage() {
		m.movePage(d)
		return
	}
	if m.focus == focusMain && m.tab == tabOps && !m.dashboardShown() {
		m.moveOps(m.opsTabCursor() + d)
		return
	}
	if rows := len(m.sidebarRows()); rows > 0 {
		before := m.selectedApp()
		to := clamp(m.cursor+d, 0, rows-1)
		if m.narrow() && m.focus != focusSidebar && m.currentApp() != nil {
			to = m.appRowFrom(to, d) // APPS is not on show: from app to app
		}
		m.cursor = to
		m.anchorCursor()
		m.pickHost()
		// Landing on an app selects it: the main panel shows its tabs.
		if r := m.rowAt(m.cursor); r != nil && (r.kind == rowApp || r.kind == rowDraft || r.kind == rowPreview) {
			m.dash = false
			if m.onePage() && m.tab == tabHost && m.focus == focusSidebar || m.tab == tabOps {
				m.tab = tabDetail // no tab row says that this is the host's; Ops is no app's
			}
		} else if r != nil && r.app == "" && m.currentApp() != nil && !(m.narrow() && m.focus != focusSidebar) {
			m.focus = focusSidebar // else settleHeader takes the header for a way to its app
		}
		// A container belongs to its app: moving to another app leaves it.
		if m.tab == tabContainer && m.selectedApp() != before {
			m.tab = tabDetail
		}
	}
}

// appRowFrom is the nearest row of an app to i in the direction of d, or the cursor's
// when there is none.
func (m Model) appRowFrom(i, d int) int {
	rows, step := m.sidebarRows(), 1
	if d < 0 {
		step = -1
	}
	for ; i >= 0 && i < len(rows); i += step {
		if rows[i].app != "" {
			return i
		}
	}
	return m.cursor
}

// eventsTop jumps to the oldest event and pauses the tail.
func (m *Model) eventsTop() {
	if events := m.visibleEvents(); len(events) > 0 {
		m.evCursor = 0
		m.evPaused = true
		m.anchorEvents(events)
	}
}

// eventsEnd jumps to the newest event and resumes the tail.
func (m *Model) eventsEnd() {
	m.evCursor = len(m.visibleEvents()) - 1
	m.evPaused = false
	m.clearEventAnchor()
}

// page pages the focused scrollable: events when focused, else the sidebar.
func (m *Model) page(d int) {
	switch m.focus {
	case focusEvents:
		m.scrollEventsBy(d * max(5, m.eventRows()/2))
	case focusActivity:
		_, h := m.activityRoom()
		m.scrollActivity(d * max(1, h/2))
	case focusLogs:
		_, h := m.logsRoom()
		m.scrollLogs(d * max(1, h/2))
	case focusFacts, focusImage:
		_, h, _ := m.ctrBox(m.focus)
		m.scrollBox(m.focus, d*max(1, h/2))
	case focusMain:
		if composeTab(*m) {
			m.moveCompose(m.composeCursor() + d*max(1, m.bodyRows(m.middleHeight())/2))
			return
		}
		m.scrollMain(d * max(1, m.bodyRows(m.middleHeight())/2))
	default:
		m.move(d * max(1, m.middleHeight()/2))
	}
}

func (m *Model) stepEventsHeight(d int) {
	if d < 0 {
		if m.evHeightIdx > 0 {
			m.evHeightIdx--
		}
		m.coerceFocus() // the last step hides the panel
		return
	}
	if m.evHeightIdx < len(evHeights)-1 {
		m.evHeightIdx++
	}
}

func (m *Model) stepSidebar(d int) {
	m.sidebarW = clamp(m.sidebarW+d, sidebarMinW, sidebarMaxW)
}

func (m *Model) setCollapsed(collapsed bool) {
	if r := m.rowAt(m.clampedCursor()); r != nil && (r.kind == rowHost || r.kind == rowDaemon) {
		if collapsed {
			m.collapsed[r.collapseKey()] = true
		} else {
			delete(m.collapsed, r.collapseKey())
			if r.kind == rowHost && m.soleHost(r.host) {
				delete(m.collapsed, m.daemonOf(r.host))
			}
		}
	}
}

// folded reports whether a header row's rows are folded away. The row of a
// daemon's only host stands for both, so a daemon folded while it had more hosts
// stays folded.
func (m Model) folded(r sideRow) bool {
	return m.collapsed[r.collapseKey()] || r.kind == rowHost && m.soleHost(r.host) && m.collapsed[m.daemonOf(r.host)]
}

// hostRow is the header that h and l fold: nil with none selected, where APPS is not on
// the screen, and while a filter shows every row.
func (m *Model) hostRow() *sideRow {
	if m.focus == focusEvents || m.besidePage() || m.narrow() && m.focus != focusSidebar || m.filtering() {
		return nil
	}
	if r := m.rowAt(m.clampedCursor()); r != nil && (r.kind == rowHost || r.kind == rowDaemon) {
		return r
	}
	return nil
}

// syncSelected runs sync or refresh for the selected app, with the paused
// and busy guards.
func (m *Model) syncSelected(doSync bool) tea.Cmd {
	name := m.actionable()
	if name == "" {
		return nil
	}
	if m.isPaused(name) {
		m.setMsg(name+": reconciliation paused — press P to resume", true)
		return nil
	}
	return m.syncApp(name, doSync)
}

// syncApp runs sync or refresh on app as a logged operation.
func (m *Model) syncApp(name string, doSync bool) tea.Cmd {
	m.markBusy(name)
	verb := "refresh"
	if doSync {
		verb = "sync"
	}
	op := m.startOp(verb, name)
	return m.actionCmd(op, name, func(ctx context.Context) error {
		if doSync {
			return m.backend.Sync(ctx, name)
		}
		return m.backend.Refresh(ctx, name)
	})
}

// holdSyncMax is how long an s waits for a check. A later sync would come as a surprise.
const holdSyncMax = 15 * time.Second

// holdSync keeps an s pressed during the check of app that runs by itself, and reports
// whether it did: a check is short and comes often, so the key is not refused.
func (m *Model) holdSync(app string) bool {
	st, ok := m.statusOf(app)
	if !ok || m.busy[app] || st.InFlightAction != "check" || m.isPaused(app) {
		return false
	}
	m.heldSync, m.heldSyncAt = app, m.now()
	m.setMsg(app+": syncs when the check that runs now ends", false)
	return true
}

// heldSyncDue starts the sync that holdSync kept once the check is over. It is dropped,
// and says so, when the check takes long or the app is not free after it.
func (m *Model) heldSyncDue() tea.Cmd {
	app := m.heldSync
	if app == "" {
		return nil
	}
	st, ok := m.statusOf(app)
	late := m.now().Sub(m.heldSyncAt) > holdSyncMax
	if ok && !late && st.InFlight && st.InFlightAction == "check" {
		return nil
	}
	m.heldSync = ""
	if !ok || late || m.appBusy(app) || m.isPaused(app) {
		m.setMsg(app+": not synced, the app was not free — press s again", false)
		return nil
	}
	return m.syncApp(app, true)
}

func (m *Model) togglePause() tea.Cmd {
	name := m.actionable()
	if name == "" {
		return nil
	}
	paused := m.isPaused(name)
	verb := "pause-reconcile" // as its event; pause is the containers'
	if paused {
		verb = "resume-reconcile"
	}
	m.markBusy(name)
	op := m.startOp(verb, name)
	return m.actionCmd(op, name, func(ctx context.Context) error {
		return m.backend.SetPaused(ctx, name, !paused)
	})
}

// openOrphans scans the hosts again (o). It opens the report of all of them, but on a
// host's page, which has its own.
func (m *Model) openOrphans() tea.Cmd {
	if !m.hostShown() {
		m.showTab(tabOrphans)
	}
	if m.orphansBusy {
		return nil
	}
	m.orphansBusy, m.orphansUp = true, m.hostsUp()
	return m.orphansCmd(m.startHostOp("orphans", "all hosts"))
}

// checkUpdates runs the image update check now, host-wide (U).
func (m *Model) checkUpdates() tea.Cmd {
	if m.updatesBusy {
		return nil
	}
	m.updatesBusy = true
	return m.updatesCmd(m.startHostOp("updates", "all hosts"))
}

func (m Model) updatesCmd(op int) tea.Cmd {
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		return updatesMsg{op: op, err: backend.CheckUpdates(ctx)}
	}
}

func (m *Model) toggleMouse() {
	m.mouseOn = !m.mouseOn
	if m.mouseOn {
		m.setMsg("mouse on", false)
	} else {
		m.setMsg("mouse off: the terminal selects text; m turns it back on", false)
	}
}

// ---- commands ----------------------------------------------------------

// actionCmd runs one backend command as logged operation op, then re-reads the
// snapshot and the events tail so the UI reflects the outcome immediately: the
// refreshed app status is the operation's success text. Failures surface as
// errMsg, which finishes the operation with its error (a toast).
func (m Model) actionCmd(op int, name string, run func(context.Context) error) tea.Cmd {
	return m.actionCmdText(op, name, run, "")
}

// noStatus is the status text of an app that the snapshot does not have, or has not
// checked yet.
const noStatus = string(model.SyncUnknown) + " / " + string(model.HealthMissing)

// actionCmdText is actionCmd with its success text: text when set, else the
// app's status. A setting with no status of its own (autoSync) names itself.
func (m Model) actionCmdText(op int, name string, run func(context.Context) error, text string) tea.Cmd {
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		if err := run(ctx); err != nil {
			// The preview may still have the refusal of an older sync: err must be one.
			if strings.Contains(err.Error(), refusedText) {
				if snap, serr := backend.Snapshot(ctx); serr == nil && refusedPreview(snap, name) {
					return previewRefusedMsg{op: op, app: name, err: err, snap: snap}
				}
			}
			return errMsg{err: fmt.Errorf("%s: %s", name, err), app: name, op: op}
		}
		// The command succeeded: a failed follow-up read is a read error,
		// not the command's failure (re-running a restart is an outage).
		snap, err := backend.Snapshot(ctx)
		if err != nil {
			return cmdReadErrMsg{err: err, app: name, op: op}
		}
		events, _, err := backend.Events(ctx, client.EventQuery{Limit: evFetch})
		if err != nil {
			return cmdReadErrMsg{err: err, app: name, op: op}
		}
		status := noStatus
		for i := range snap.Apps {
			if st := &snap.Apps[i]; st.App == name {
				status = fmt.Sprintf("%s / %s", st.Sync, st.Health)
			}
		}
		if text != "" {
			status = text
		}
		return refreshMsg{snap: snap, events: events, app: name, op: op, done: status}
	}
}

// orphansCmd runs the orphan scan as logged operation op.
func (m Model) orphansCmd(op int) tea.Cmd {
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		items, incomplete, err := backend.Orphans(ctx)
		return orphansMsg{op: op, items: items, incomplete: incomplete, err: err}
	}
}

// orphanSummary is the orphan scan's success text for its toast and log.
func orphanSummary(items []model.Orphan, incomplete bool) string {
	text := "no orphaned resources"
	if len(items) > 0 {
		text = fmt.Sprintf("%d orphaned resource(s)", len(items))
	}
	if incomplete {
		text += ", some hosts not scanned"
	}
	return text
}

// ---- selection / rows -------------------------------------------------

type rowKind int

const (
	rowHost rowKind = iota
	rowApp
	rowDraftHead // the DRAFTS group under a host
	rowDraft     // a draft in that group (an app to the rest of seagull)
	rowPreview   // a branch preview, under its app (or under its host when the app is not shown)
	rowDaemon    // a daemon's header over its hosts (several daemons on Overview)
)

type sideRow struct {
	kind   rowKind
	host   string
	app    string
	daemon string // the daemon (rowDaemon)
}

// same reports whether r and o are one row, before and after a snapshot. A preview's goes
// to another host's rows when its app leaves the list.
func (r sideRow) same(o sideRow) bool {
	return r == o || r.kind == rowPreview && o.kind == rowPreview && r.app == o.app
}

// collapseKey is what collapsing a header row records: the host or the daemon.
func (r sideRow) collapseKey() string {
	if r.kind == rowDaemon {
		return r.daemon
	}
	return r.host
}

// hostRows appends the sidebar rows of one host to rows: its header (not on a
// scoped screen, which has none to collapse), its apps with their previews,
// its orphans and its drafts.
func (m Model) hostRows(rows []sideRow, pill model.HostPill) []sideRow {
	if !m.inScope(pill.Name) {
		return rows
	}
	apps := m.hostApps(pill.Name)
	drafts := m.hostDrafts(pill.Name)
	orphans := m.orphanPreviewRows(pill.Name)
	if m.screen == "" && (len(apps) > 0 || len(drafts) > 0 || len(orphans) > 0 || !m.filtering()) {
		head := sideRow{kind: rowHost, host: pill.Name}
		rows = append(rows, head)
		if m.folded(head) && !m.filtering() {
			return rows
		}
	}
	for _, st := range apps {
		rows = append(rows, sideRow{kind: rowApp, host: pill.Name, app: st.App})
		rows = append(rows, m.previewRowsOf(pill.Name, st.App)...)
	}
	rows = append(rows, orphans...)
	if len(drafts) > 0 {
		rows = append(rows, sideRow{kind: rowDraftHead, host: pill.Name})
		for _, name := range drafts {
			rows = append(rows, sideRow{kind: rowDraft, host: pill.Name, app: name})
		}
	}
	return rows
}

// sidebarRows flattens the sidebar: host headers + their (filtered) app
// rows. A filter hides the header of a host with no match and shows matches
// under a collapsed host. With several daemons, each daemon's header comes over
// its hosts (nested); a daemon with one host has that host's row alone.
// sidebarRows (rowcache.go) caches it.
func (m Model) buildSidebarRows() []sideRow {
	var rows []sideRow
	if !m.nested() {
		for _, pill := range m.snap.Hosts {
			rows = m.hostRows(rows, pill)
		}
	} else {
		for _, d := range m.snap.Daemons {
			var sub []sideRow
			hosts := 0
			for _, pill := range m.snap.Hosts {
				if m.daemonOf(pill.Name) == d.Name {
					sub = m.hostRows(sub, pill)
					hosts++
				}
			}
			if hosts == 1 {
				rows = append(rows, sub...)
				continue
			}
			if len(sub) == 0 && m.filtering() {
				continue
			}
			rows = append(rows, sideRow{kind: rowDaemon, daemon: d.Name})
			if m.collapsed[d.Name] && !m.filtering() {
				continue
			}
			rows = append(rows, sub...)
		}
	}
	return rows
}

func (m Model) rowAt(i int) *sideRow {
	rows := m.sidebarRows()
	if i < 0 || i >= len(rows) {
		return nil
	}
	r := rows[i] // a copy: the rows are shared (rowCache)
	return &r
}

// clampedCursor is the cursor bounded to the current row count — the raw
// cursor only clamps on the tick, and a filter change can shrink the list
// between keystrokes. No row (-1) stays none.
func (m Model) clampedCursor() int {
	if m.cursor < 0 {
		return -1
	}
	return clamp(m.cursor, 0, len(m.sidebarRows())-1)
}

// clampCursor bounds the cursor in place (pointer receiver: the tick and
// filter paths mutate the model).
func (m *Model) clampCursor() {
	// A row of a host that left the config takes the selection with it: no other
	// app may get it.
	host := m.hostOfRow(m.curRow)
	gone := host != "" && m.hostIndex(host) < 0
	rows := m.sidebarRows()
	if m.cursor < 0 {
		if gone {
			m.selectNone("")
		} else if i := slices.IndexFunc(rows, m.curRow.same); m.curLost && i >= 0 { // the app is back
			m.cursor = i
			m.anchorRows(rows)
		}
		return
	}
	// The anchor holds only while the cursor still sits where it was
	// anchored; a cursor set some other way is taken as is.
	if m.curSet && m.cursor == m.curIdx {
		for i, r := range rows {
			if r.same(m.curRow) {
				if m.filterHidCursor(true) {
					m.selectNone("")
					return
				}
				if m.headerAppChanged() {
					// It waits on the header with no app selected.
					m.cursor, m.curIdx, m.curLost = i, i, true
					return
				}
				m.cursor = i
				m.anchorRows(rows)
				return
			}
		}
		if gone {
			m.selectNone("")
			return
		}
		if m.loseCursor(rows) || m.regroupCursor(rows) {
			return
		}
		// Nothing takes the place of a row that a snapshot took, folded away with its
		// daemon too, nor beside a host's page, where the user looks at the page.
		if m.hostShown() {
			m.selectNone(m.pageHost)
			return
		}
		if m.filterHidCursor(false) || m.appOfRow(m.curRow) == m.curRow.app && m.curRow.app != "" && m.curFilter == m.filterKey() {
			m.selectNone("")
			return
		}
	}
	if !m.curSet && len(rows) > 0 && m.filtering() && m.curFilter == m.filterKey() {
		// The filter listed nothing: what a snapshot brings is not the user's pick.
		m.selectNone("")
		return
	}
	if n := len(rows); n > 0 {
		m.cursor = clamp(m.cursor, 0, n-1)
	} else {
		m.cursor = 0
	}
	m.anchorRows(rows)
}

// loseCursor handles a selected app that the snapshot no longer lists, such as
// while its daemon restarts and has not reconciled it yet. The cursor waits on
// the app's host (or daemon) row with no app selected, so that a key cannot act
// on whatever app took the row, and goes back when the app returns. Where the
// sidebar has no such row, as on a host's screen, it waits on none. It reports
// false when the app is only filtered out or folded away.
func (m *Model) loseCursor(rows []sideRow) bool {
	lost := m.curRow
	if lost.kind != rowApp && lost.kind != rowDraft && lost.kind != rowPreview {
		return false
	}
	if _, ok := m.statusOf(lost.app); ok {
		return false
	}
	at := -1
	for i, r := range rows {
		if r.kind == rowHost && r.host == lost.host {
			at = i
			break
		}
		if r.kind == rowDaemon && at < 0 && r.daemon == m.scopeOf(lost.host) {
			at = i
		}
	}
	m.cursor, m.curIdx, m.curLost = at, at, true
	return true
}

// filterHidCursor reports whether the anchored row, or the app that a header
// selects, stopped passing the filter by itself: a snapshot or a command changed
// the app, not the user the filter. No other app may get the selection then.
// listed is whether the row is still there.
func (m Model) filterHidCursor(listed bool) bool {
	if !m.filtering() || m.curFilter != m.filterKey() {
		return false
	}
	if !listed {
		return true
	}
	if m.curRow.kind != rowHost && m.curRow.kind != rowDraftHead {
		return false
	}
	st, ok := m.statusOf(m.curApp)
	return ok && !m.matches(st)
}

// headerAppChanged reports whether the anchored header now selects another app than
// it did, because apps came, went or changed under it and not because the user
// changed the filter. Before the user's first key it may: the apps are arriving.
func (m Model) headerAppChanged() bool {
	if m.curRow.kind != rowHost && m.curRow.kind != rowDraftHead {
		return false
	}
	return m.touched && m.curApp != "" && m.curFilter == m.filterKey() && m.appOfRow(m.curRow) != m.curApp
}

// regroupCursor keeps the cursor on a daemon whose header and host became one row,
// or the reverse, as a host came or went: it waits on the row that stands for the
// anchored one, with no app selected, and goes back with it.
func (m *Model) regroupCursor(rows []sideRow) bool {
	cur := m.curRow
	at := -1
	switch {
	case cur.kind == rowDaemon:
		at = slices.IndexFunc(rows, func(r sideRow) bool { return r.kind == rowHost && m.daemonOf(r.host) == cur.daemon })
	case cur.kind == rowHost && !m.filtering():
		at = slices.IndexFunc(rows, func(r sideRow) bool { return r.kind == rowDaemon && r.daemon == m.daemonOf(cur.host) })
	}
	if at < 0 {
		return false
	}
	m.cursor, m.curIdx, m.curLost = at, at, true
	return true
}

// anchorCursor records the identity of the row under the cursor; call it
// wherever the cursor moves.
func (m *Model) anchorCursor() { m.anchorRows(m.sidebarRows()) }

func (m *Model) anchorRows(rows []sideRow) {
	m.curLost, m.curFilter = false, m.filterKey()
	if m.cursor < 0 || m.cursor >= len(rows) {
		m.curSet = false
		return
	}
	m.curRow, m.curIdx, m.curSet = rows[m.cursor], m.cursor, true
	m.curApp = m.appOfRow(m.curRow)
}

// selectedApp returns the app implied by the sidebar cursor: the app row's
// app, or the first app under a selected host header. Empty in the orphan
// tab and in the list of operations, which are no app's.
func (m Model) selectedApp() string {
	if m.tab == tabOrphans || m.tab == tabOps && !m.dashboardShown() || m.curLost && m.cursor == m.curIdx {
		return ""
	}
	if r := m.rowAt(m.clampedCursor()); r != nil {
		return m.appOfRow(*r)
	}
	return ""
}

// rowApp is the app, draft or preview whose own row the sidebar's cursor is on, "" on a
// header: the one that the keys of an app act on. selectedApp also has the first one
// under a header.
func (m Model) rowApp() string {
	if r := m.rowAt(m.clampedCursor()); r != nil && r.app != "" {
		return m.selectedApp()
	}
	return ""
}

// appOfRow is the app a sidebar row selects, "" for none.
func (m Model) appOfRow(r sideRow) string {
	if r.kind == rowApp || r.kind == rowDraft || r.kind == rowPreview {
		return r.app
	}
	if r.kind == rowHost {
		if apps := m.hostApps(r.host); len(apps) > 0 {
			return apps[0].App
		}
	}
	if r.kind == rowDraftHead {
		if names := m.hostDrafts(r.host); len(names) > 0 {
			return names[0]
		}
	}
	return ""
}

// selectedHost returns the host under the cursor (host rows, or the app's
// host), or the host opened with no row of its own.
func (m Model) selectedHost() string {
	if m.cursor < 0 {
		return m.hostOfRow(m.curRow)
	}
	if r := m.rowAt(m.clampedCursor()); r != nil {
		return m.hostOfRow(*r)
	}
	return ""
}

// hostOfRow is the host that a row is of. A preview's row is listed under its app, and
// has that one's host; the preview may run on another.
func (m Model) hostOfRow(r sideRow) string {
	if r.kind == rowPreview {
		if p, ok := m.previewInfo(r.app); ok && p.Host != "" {
			return p.Host
		}
	}
	return r.host
}

// syncOpOnDrifted reports whether op is a sync of app while the snapshot
// still shows app OutOfSync or with pending changes (a heal candidate).
func (m Model) syncOpOnDrifted(op int, app string) bool {
	e := m.opByID(op)
	if op == 0 || e == nil || e.verb != "sync" {
		return false
	}
	st, ok := m.statusOf(app)
	return ok && (st.Sync == model.SyncOutOfSync || st.Diff != nil && len(st.Diff.Items) > 0)
}

// statusOf returns the app status in the current snapshot.
func (m Model) statusOf(app string) (*model.AppStatus, bool) {
	for i := range m.snap.Apps {
		if m.snap.Apps[i].App == app {
			return &m.snap.Apps[i], true
		}
	}
	return nil, false
}

// isPaused reads the app's paused flag from the snapshot.
func (m Model) isPaused(app string) bool {
	st, ok := m.statusOf(app)
	return ok && st.Paused
}

// ---- events anchor ------------------------------------------------------

// anchorEvents remembers the event under the cursor (newest-first index
// len-1-evCursor) so paused scrolling survives new events arriving.
func (m *Model) anchorEvents(events []model.Event) {
	idx := len(events) - 1 - m.evCursor
	if idx >= 0 && idx < len(events) {
		m.evAnchorApp = events[idx].App
		m.evAnchorTime = events[idx].Time
	}
}

func (m *Model) clearEventAnchor() {
	m.evAnchorApp, m.evAnchorTime = "", time.Time{}
}

// reanchorEvents re-resolves the anchored event's position after new events
// arrived. Falls back to the positional cursor when the anchor left the
// fetched window.
func (m *Model) reanchorEvents() {
	if m.evAnchorApp == "" && m.evAnchorTime.IsZero() {
		return
	}
	events := m.visibleEvents()
	for idx, ev := range events {
		if ev.App == m.evAnchorApp && ev.Time.Equal(m.evAnchorTime) {
			m.evCursor = len(events) - 1 - idx
			return
		}
	}
	if m.evCursor > len(events)-1 {
		m.evCursor = len(events) - 1
	}
}

// eventsStart is the first event row drawn when h of n fit. The cursor is
// always in the window, with evBelow rows under it where the list allows.
func (m Model) eventsStart(n, h int) int {
	cursor := clamp(m.evCursor, 0, max(0, n-1))
	return scrollFit(rowInWindow(cursor-h+1+m.evBelow, cursor, h), n, h)
}

// settleEvents makes evBelow what is drawn. After a jump to the tail or a
// resize the window shows other rows than evBelow asks for: every move starts
// from the rows on the screen and ends with them.
func (m *Model) settleEvents() {
	n, h := len(m.visibleEvents()), max(1, m.eventRows())
	m.evBelow = m.eventsStart(n, h) + h - 1 - clamp(m.evCursor, 0, max(0, n-1))
}

// moveEventsBy moves the events cursor by d rows. The window moves only when
// the cursor would leave it, so a clicked row stays under the pointer.
func (m *Model) moveEventsBy(d int) {
	n, h := len(m.visibleEvents()), max(1, m.eventRows())
	start := m.eventsStart(n, h)
	m.scrollEventsBy(d)
	m.evBelow = rowInWindow(start, m.evCursor, h) + h - 1 - m.evCursor
}

// scrollEventsBy scrolls the events by d rows, the cursor with them, and
// updates the pause/anchor state (tail resumes at the newest event).
func (m *Model) scrollEventsBy(d int) {
	events := m.visibleEvents()
	if len(events) == 0 {
		return
	}
	m.settleEvents()
	m.evCursor = clamp(m.evCursor+d, 0, len(events)-1)
	m.settleEvents()
	m.evPaused = m.evCursor != len(events)-1
	if m.evPaused {
		m.anchorEvents(events)
	} else {
		m.clearEventAnchor()
	}
}

// ---- small helpers ------------------------------------------------------

func clamp(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// tabByName maps a tab id to its value.
func tabByName(name string) mainTab {
	switch name {
	case "activity":
		return tabActivity
	case "logs":
		return tabLogs
	case "diff":
		return tabDiff
	case "host":
		return tabHost
	case "orphans":
		return tabOrphans
	case "ops":
		return tabOps
	case "compose":
		return tabCompose
	default:
		return tabDetail
	}
}

// tabName names a main tab for its chip.
func tabName(t mainTab) string {
	switch t {
	case tabActivity:
		return "activity"
	case tabLogs:
		return "logs"
	case tabDiff:
		return "diff"
	case tabHost:
		return "host"
	case tabOrphans:
		return "orphans"
	case tabOps:
		return "ops"
	case tabCompose:
		return "compose"
	default:
		return "detail"
	}
}
