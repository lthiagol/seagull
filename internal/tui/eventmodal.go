package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The event dialog: one event or one operation in full. It opens from EVENTS, ACTIVITY
// and the Ops tab (enter on a row, or a click), and n and p go on in the list it came
// from. enter opens the app's page, s syncs again after a failed sync.

// eventList is the list the dialog was opened from.
type eventList int

const (
	listNone eventList = iota // the error of an app's page
	listEvents
	listActivity
	listOps
)

// eventModalState is the open dialog: a copy of what it shows, so that events
// arriving do not shift it.
type eventModalState struct {
	ev model.Event
	// op is set when the dialog shows an operation, not an event. It
	// is the operation as it was when the dialog opened, kept for when the log
	// has dropped it; the live state is the log entry opID names (modalOp).
	op   *opEntry
	opID int
	took string // an event's: how long the operation of its row in ACTIVITY took
	// published is what that operation published, nil for any other.
	published *model.PublishResult

	from  eventList
	owner string // listActivity: whose rows they are (activityOwner)
	nth   int    // of the rows that have its id, how many are above it
}

// modalOp is the operation the open modal shows, nil for an event. The log
// entry is read live, so a modal opened on a running operation shows its
// outcome once it ends.
func (m Model) modalOp() *opEntry {
	em := m.eventModal
	if em == nil || em.op == nil {
		return nil
	}
	if op := m.opByID(em.opID); op != nil {
		return op
	}
	return em.op
}

// openRow opens the dialog on row i of a list.
func (m *Model) openRow(from eventList, owner string, rows []activity, i int) {
	if i < 0 || i >= len(rows) {
		return
	}
	a := rows[i]
	em := &eventModalState{from: from, owner: owner}
	if a.ev != nil {
		em.ev = *a.ev
		if a.op != nil {
			em.took, em.published = m.opTook(*a.op), a.op.published
		}
	} else {
		op := *a.op
		em.op, em.opID, em.ev = &op, op.id, model.Event{Time: op.start, App: op.app, Action: op.verb}
	}
	for _, b := range rows[:i] {
		if b.id() == a.id() {
			em.nth++
		}
	}
	m.eventModal = em
}

// passEventSlack is how far an event's own start (its time less what it took) may be from
// the start of the pass that left it: both are of the daemon's clock.
const passEventSlack = 100 * time.Millisecond

// settleEvent runs after every update. A dialog on a pass of the daemon (daemonPass) goes
// on with what the pass left, once: the events are read after the snapshot that says that
// it is over, so a later one is of another pass.
func (m *Model) settleEvent() {
	if m.eventModal == nil || m.eventModal.op == nil || m.eventModal.opID != 0 || m.evStale {
		return
	}
	em, op := *m.eventModal, *m.eventModal.op
	st, ok := m.statusOf(op.app)
	if ok && st.InFlight && st.InFlightSince.Equal(op.start) {
		return
	}
	em.op = nil
	if ev, ok := m.passEvent(op); ok {
		em.ev = ev
	} else {
		em.ev = m.quietPass(op, st)
	}
	m.eventModal = &em
}

// passEvent is the event that a pass of the daemon left.
func (m Model) passEvent(op opEntry) (best model.Event, ok bool) {
	off := passEventSlack
	for _, ev := range m.events {
		if ev.App != op.app || ev.TookMs <= 0 || !slices.Contains(op.actions(), ev.Action) {
			continue
		}
		began := ev.Time.Add(-time.Duration(ev.TookMs) * time.Millisecond)
		if d := began.Sub(op.start).Abs(); d <= off {
			best, ok, off = ev, true, d
		}
	}
	return best, ok
}

// quietPass is a pass that left no event, as one: a poll that found what the one before
// it found, a failure too, records none. Its outcome is the app's status (st, nil when the
// app is gone), unless the pass did not set it: it was cut short, or was no sync or check.
func (m Model) quietPass(op opEntry, st *model.AppStatus) model.Event {
	ev := model.Event{Time: op.start, App: op.app, Action: op.verb, Result: string(model.SyncUnknown), Summary: "its result is not known"}
	if st == nil || st.LastSync.Before(op.start) || op.verb != "sync" && op.verb != "check" {
		return ev
	}
	switch st.Sync {
	case model.SyncError:
		ev.Result, ev.Summary = string(st.Sync), st.Error
	case model.SyncOutOfSync:
		ev.Result, ev.Summary = string(st.Sync), stillPending(countPending(st))
	case model.SyncSynced:
		ev.Result, ev.Summary = string(st.Sync), "nothing new"
		if slices.ContainsFunc(m.events, func(e model.Event) bool { return e.App == op.app && e.Time.After(op.start) }) {
			ev.Summary = "" // something was, since
		}
	}
	return ev
}

// openEventAt opens the dialog on the events-tail row i (the cursor evCursor
// indexes the rows).
func (m *Model) openEventAt(i int) {
	m.openRow(listEvents, "", m.listRows(listEvents, ""), i)
}

// listRows are the rows of a list, top to bottom as it is shown and filtered.
func (m Model) listRows(from eventList, owner string) []activity {
	var rows []activity
	switch from {
	case listEvents:
		evs := m.visibleEvents()
		for i := range slices.Backward(evs) { // the newest is at the bottom
			rows = append(rows, activity{ev: &evs[i]})
		}
	case listActivity:
		if host, ok := strings.CutPrefix(owner, hostOwner); ok {
			return m.hostActivities(host)
		}
		if st, ok := m.statusOf(owner); ok {
			return m.activities(st)
		}
	case listOps:
		for i := range slices.Backward(m.ops) {
			rows = append(rows, activity{op: &m.ops[i]})
		}
	}
	return rows
}

// eventID names what the dialog shows, as its row in a list does.
func (em *eventModalState) eventID() string {
	if em.op != nil {
		return opID(*em.op)
	}
	return eventHitID(em.ev)
}

// eventBeside is the row below (d 1) or above (d -1) the open one in its list, -1 at an
// end. When the open one has left the list, they are those around its time.
func (m Model) eventBeside(rows []activity, d int) int {
	em := m.eventModal
	at, nth := -1, 0
	for i, a := range rows {
		if a.is(em.eventID()) {
			if at = i; nth == em.nth {
				break
			}
			nth++
		}
	}
	to := at + d
	if at < 0 {
		above := func(a activity) bool { // it stands above the place of the open one
			if em.from == listEvents {
				return a.at().Before(em.ev.Time)
			}
			return a.at().After(em.ev.Time)
		}
		for to = 0; to < len(rows) && above(rows[to]); {
			to++
		}
		if d < 0 {
			to--
		}
	}
	if to >= len(rows) {
		return -1
	}
	return to
}

// eventMove goes to the row below or above in the list the dialog came from.
func (m *Model) eventMove(d int) {
	em := m.eventModal
	rows := m.listRows(em.from, em.owner)
	m.openRow(em.from, em.owner, rows, m.eventBeside(rows, d))
}

// eventSync is the sync state whose colour an event's result takes. Events that
// are no sync (a pause, a config reload) end in ok or error.
func eventSync(result string) model.SyncStatus {
	switch result {
	case "ok":
		return model.SyncSynced
	case "error":
		return model.SyncError
	}
	return model.SyncStatus(result)
}

// eventApp is the app the open dialog is about, nil when the snapshot has none of that
// name: the app is gone, or it is a config event or a git host's operation.
func (m Model) eventApp() *model.AppStatus {
	if op := m.modalOp(); op != nil && op.noApp || m.eventModal.ev.App == "" {
		return nil
	}
	st, ok := m.statusOf(m.eventModal.ev.App)
	if !ok {
		return nil
	}
	return st
}

// canSyncAgain reports whether s runs: the sync the dialog shows failed, and s on the
// app's page would sync it now.
func (m Model) canSyncAgain() bool {
	st := m.eventApp()
	return st != nil && m.eventModal.ev.Action == "sync" && m.eventModalFailed() &&
		!st.Paused && !m.appBusy(st.App) && !m.hostKeyDown(st.Host)
}

// openEventApp closes the dialog and opens the page of its app. It reports whether that
// page is on show: an app may have no row to open.
func (m *Model) openEventApp(app string) bool {
	m.eventModal = nil
	m.leaveDocker()
	m.openApp(app, tabDetail)
	st := m.currentApp()
	return st != nil && st.App == app
}

// handleEventModalKey runs the keys of the key line; j/k scroll (dialogPage takes the
// paging keys). Other keys do nothing, so the dialog stays open until it is closed.
func (m Model) handleEventModalKey(key string) (Model, tea.Cmd) {
	switch key {
	case "esc", "q":
		m.eventModal = nil
	case "up", "k":
		m.nudgeDialog(-1)
	case "down", "j":
		m.nudgeDialog(1)
	case "n":
		m.eventMove(1)
	case "p":
		m.eventMove(-1)
	case "enter":
		if st := m.eventApp(); st != nil {
			m.openEventApp(st.App)
		}
	case "s":
		if m.canSyncAgain() {
			// On its app's page first: a second s would else act on the app selected behind.
			if app := m.eventModal.ev.App; m.openEventApp(app) {
				cmd := m.syncApp(app, true)
				return m, cmd
			}
		}
	}
	return m, nil
}

// eventModalFailed is whether the open modal shows a failure: a failed
// operation, or an Error event.
func (m Model) eventModalFailed() bool {
	if op := m.modalOp(); op != nil {
		return op.state == opFailed
	}
	return eventSync(m.eventModal.ev.Result) == model.SyncError
}

// doneWords say that an action is done, for the results that name no sync state.
var doneWords = map[string]string{
	"check": "checked", "sync": "synced", "stop": "stopped", "start": "started", "restart": "restarted",
	"pause": "paused", "unpause": "unpaused",
	"pause-reconcile": "auto-sync held", "resume-reconcile": "auto-sync resumed", "autosync": "auto-sync changed",
	"create": "created", "draft-create": "draft created", "edit": "edited", "seal": "sealed", "rollback": "rolled back",
	"publish": "published", "handover": "handed over", "discard": "discarded",
	"preview": "preview created", "preview-create": "preview created", "expiry": "expiry changed",
	"preview-expiry": "expiry changed", "preview-expire": "preview expired", "preview-discard": "preview discarded",
	"add": "added", "remove": "removed", "save": "saved", "interval": "git interval changed", "orphans": "scanned",
	"update": "newer image", "updates": "images checked", "reload": "reloaded", "credential": "credentials changed",
}

// syncWord is a sync state in the words of the pages.
func syncWord(s model.SyncStatus) string {
	switch s {
	case model.SyncSynced:
		return "synced"
	case model.SyncOutOfSync:
		return "out of sync"
	case model.SyncError:
		return "failed"
	case model.SyncUnknown, "":
		return "unknown"
	}
	return visible(string(s))
}

// eventAction is what the dialog calls an action; a refresh is a check, as in ACTIVITY.
func eventAction(action string) string {
	if action == "refresh" {
		return "check"
	}
	return visible(strings.ReplaceAll(action, "-", " "))
}

// eventState is what came of an action, by its result: a sync state for a pass, what
// was done for the others.
func eventState(action, result string) string {
	switch {
	case eventSync(result) == model.SyncError:
		return eventAction(action) + " failed"
	case result != "ok":
		return syncWord(model.SyncStatus(result))
	}
	if action == "refresh" {
		action = "check"
	}
	if word, ok := doneWords[action]; ok {
		return word
	}
	return eventAction(action) + " done"
}

// eventOutcome is the open dialog's result (as an event's), its state in words and its
// text. A successful operation's text is the state it left the app in.
func (m Model) eventOutcome() (result, state, text string) {
	ev, op := m.eventModal.ev, m.modalOp()
	if op == nil {
		return ev.Result, eventState(ev.Action, ev.Result), ev.Summary
	}
	switch op.state {
	case opRunning:
		return "", eventAction(op.verb) + " running", "in progress"
	case opFailed:
		return "error", eventState(op.verb, "error"), op.text
	}
	result, text = "ok", op.text
	if sync, health, ok := strings.Cut(op.text, " / "); ok {
		text = strings.ToLower(health)
		if op.verb == "sync" || op.verb == "refresh" {
			result = sync
		} else {
			text = "the app is now: " + strings.Replace(syncWord(model.SyncStatus(sync)), "failed", "sync failed", 1) + ", " + text
			if op.text == noStatus { // the action removed it, or nothing has read it yet
				text = ""
			}
		}
	}
	return result, eventState(op.verb, result), text
}

// eventText is the dialog's text as lines, control characters shown. An error about a
// draft or a preview may quote its files, so it goes without the values, as on their
// pages (pageError); so does that of an app the snapshot no longer has, which may have
// been one.
func (m Model) eventText(text string) []string {
	app := m.eventModal.ev.App
	op := m.modalOp()
	if m.eventModalFailed() && app != "" && (op == nil || !op.noApp) &&
		(m.isDraft(app) || m.isPreview(app) || m.eventApp() == nil) {
		text = maskError(text)
	}
	var out []string
	for _, ln := range strings.Split(strings.TrimSpace(text), "\n") {
		if ln = strings.TrimRight(ln, " \t\r"); ln != "" {
			out = append(out, visible(ln))
		}
	}
	return out
}

// eventDialog draws the dialog: when, what and how long; what came of it; and what a
// sync changed.
func (m Model) eventDialog() dialog {
	rl := r(m.opts.Theme)
	sty := newOvStyles(rl)
	em := m.eventModal
	ev, op := em.ev, m.modalOp()
	result, state, text := m.eventOutcome()
	name := configLabel
	switch {
	case op != nil && op.noApp:
		name = visible(op.app)
	case ev.App != "":
		name = m.onHost(ev.App)
	}
	mb := m.dialogBody(reportW, name+" · "+state)

	var facts []string
	if !ev.Time.IsZero() {
		layout := "Jan 02 15:04:05"
		if ev.Time.Local().Year() != m.now().Local().Year() {
			layout = "Jan 02 2006 15:04:05"
		}
		facts = append(facts, ev.Time.Local().Format(layout))
	}
	facts = append(facts, eventAction(ev.Action))
	took := em.took
	if t := eventTook(ev); t != "" {
		took = t
	}
	if op != nil {
		took = m.opTook(*op)
	}
	if took != "" {
		facts = append(facts, "took "+took)
	}
	if ev.Revision != "" {
		facts = append(facts, "commit "+visible(shortHash(ev.Revision)))
	}
	switch ev.By {
	case model.ByRequest:
		facts = append(facts, "by hand")
	case model.ByDaemon:
		facts = append(facts, "by seagull")
	}
	mb.text(strings.Join(facts, " · "), sty.dim)
	mb.gap()

	lines := m.eventText(text)
	if m.eventModalFailed() {
		if len(lines) == 0 {
			lines = []string{"no error text"}
		}
		for _, ln := range wrapError(strings.Join(lines, "\n"), mb.w) {
			mb.row(errorBar(sty) + lipgloss.NewStyle().Foreground(rl.Text).Render(ln))
		}
	} else {
		icon, c := m.resultGlyph(result)
		if op != nil && op.state == opRunning {
			icon, c = spinGlyph(m.spinFrame), rl.Wait
		}
		lead := lipgloss.NewStyle().Foreground(c).Render(icon+" "+state) + "  "
		leadW := lipgloss.Width(lead)
		if mb.w-leadW < eventTextW { // the text goes under the state
			mb.row(lead)
			lead, leadW = "  ", 2
		}
		n := 0
		for _, ln := range lines {
			for _, part := range wrapWords(ln, max(1, mb.w-leadW)) {
				if n > 0 {
					lead = strings.Repeat(" ", leadW)
				}
				mb.row(lead + sty.soft.Render(part))
				n++
			}
		}
		if n == 0 && leadW > 2 {
			mb.row(lead)
		}
	}
	published := em.published
	if op != nil {
		published = op.published
	}
	if published != nil {
		publishedEntry(mb, rl, published)
	}
	if len(ev.Changes) > 0 {
		mb.gap()
		mb.add(m.eventChanges(ev, sty, mb.w))
	}
	if ev.ChangesMore > 0 {
		mb.row(sty.dim.Render(fmt.Sprintf("+%d more", ev.ChangesMore)))
	}
	return dialog{id: fmt.Sprintf("%s|%d", em.eventID(), em.nth), body: mb, keys: m.eventKeys(mb)}
}

const (
	eventTextW = 20 // the least cells for a text beside its state
	beforeMinW = 40 // from here the changes have what was there before
	eventKeysW = 60 // from here the key line has its labels in full
)

// eventKeys is the key line: only what a key can do now.
func (m Model) eventKeys(mb *modalBody) [][2]string {
	prev, open := "previous", "open"
	if mb.w >= eventKeysW {
		prev, open = "previous event", "open the app"
	}
	var keys [][2]string
	if m.canSyncAgain() {
		keys = append(keys, [2]string{"s", "sync again"})
	}
	rows := m.listRows(m.eventModal.from, m.eventModal.owner)
	below, above := m.eventBeside(rows, 1) >= 0, m.eventBeside(rows, -1) >= 0
	switch {
	case below && above:
		keys = append(keys, [2]string{nextPrev, "next, " + prev})
	case below:
		keys = append(keys, [2]string{"n", strings.Replace(prev, "previous", "next", 1)})
	case above:
		keys = append(keys, [2]string{"p", prev})
	}
	if m.eventApp() != nil {
		keys = append(keys, [2]string{"enter", open})
	}
	if mb.solid() > m.dialogRoom() {
		keys = append(keys, [2]string{"j/k", "scroll"})
	}
	return append(keys, [2]string{"esc", "close"})
}

// eventChanges is the table of what a sync applied. A check applies nothing: its
// columns say what runs and what git has. A narrow table leaves out what was before.
func (m Model) eventChanges(ev model.Event, sty ovStyles, w int) block {
	heads := []string{"before", "after"}
	if ev.Action != "sync" {
		heads = []string{"live now", "in git"}
	}
	if w < beforeMinW {
		heads = heads[1:]
	}
	valued := false
	rows := make([]valueRow, 0, len(ev.Changes))
	for i, ch := range ev.Changes {
		service := visible(ch.Service)
		if i > 0 && ev.Changes[i-1].Service == ch.Service {
			service = ""
		}
		row := valueRow{lead: []string{lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text).Render(service), sty.soft.Render(visible(ch.Field))}}
		if ch.Field != "created" && ch.Field != "removed" && ch.Field != "started" {
			row.live, row.git, row.bare = changeValues(ch.FieldChange)
			row.live, row.git = visible(row.live), visible(row.git)
			valued = true
		}
		rows = append(rows, row)
	}
	if !valued {
		heads = nil
	}
	return m.valueTable([]column{{head: "container", max: max(9, w/3)}, {head: "field", max: max(8, w/5)}}, heads, rows, sty, wrapAll, w)
}
