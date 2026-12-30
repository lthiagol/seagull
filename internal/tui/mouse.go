package tui

import (
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// Mouse via the layout engine: the renderer builds the root block with
// hits, and a click/wheel is resolved by the hit at (x, y) in a freshly
// drawn frame — render and hit-test can no longer disagree.

// handleMouse dispatches clicks and wheel events.
func (m Model) handleMouse(msg tea.MouseMsg) (Model, tea.Cmd) {
	if !m.mouseOn || m.tooSmall() {
		return m, nil
	}
	mouse := msg.Mouse()
	switch msg.(type) {
	case tea.MouseClickMsg:
		if mouse.Button != tea.MouseLeft {
			return m, nil
		}
		if m.now().Before(m.clickUntil) {
			return m, nil
		}
		f := m.draw() // fresh frame: clicks act on what is drawn now
		id := f.hitAt(mouse.X, mouse.Y)
		if strings.HasPrefix(id, "palette:") || m.palette != nil && id == "dlgkey:enter" {
			m.clickUntil = m.now().Add(settlePause)
		}
		return m.clickHit(id)
	case tea.MouseWheelMsg:
		d := 0
		switch mouse.Button {
		case tea.MouseWheelUp:
			d = -3
		case tea.MouseWheelDown:
			d = 3
		}
		if d == 0 {
			return m, nil
		}
		// An open modal owns the wheel: a list's cursor moves, the others
		// scroll, and the sidebar underneath stays put.
		switch m.activeOverlay() {
		case ovPalette:
			if d < 0 {
				m.paletteMove(-1)
			} else {
				m.paletteMove(1)
			}
			return m, nil
		case ovActions, ovConfirm, ovEvent, ovDraft, ovKeymap:
			if d < 0 {
				m.scrollDialog(-1, false)
			} else {
				m.scrollDialog(1, false)
			}
			return m, nil
		}
		// Wheel scrolls the pane under the pointer (the events tail or one
		// of its rows); outside a pane it moves the sidebar selection.
		id := m.draw().hitAt(mouse.X, mouse.Y) // only now: a modal needs no frame
		if id == "pane:events" || strings.HasPrefix(id, "ev:") {
			m.scrollEventsBy(d)
			return m, nil
		}
		if m.docker {
			switch kind, _, _ := strings.Cut(id, ":"); {
			case id == "pane:logs":
				m.dockScroll(dockInLogs, d)
			case id == "pane:container":
				m.dockScroll(dockInFacts, d)
			case id == "pane:docker", kind == "dock", kind == "dockkind":
				m.dockScroll(dockInTable, d)
			}
			return m, nil
		}
		if id == "pane:activity" || strings.HasPrefix(id, "act:") {
			m.scrollActivity(d)
			return m, nil
		}
		if id == "pane:logs" {
			m.scrollLogs(d)
			return m, nil
		}
		if id == "pane:container" || id == "pane:image" {
			box := focusFacts
			if id == "pane:image" {
				box = focusImage
			}
			m.scrollBox(box, d)
			return m, nil
		}
		if id == "pane:main" || strings.HasPrefix(id, "tab:") || strings.HasPrefix(id, "ov:") || strings.HasPrefix(id, "op:") || strings.HasPrefix(id, "ctr:") || strings.HasPrefix(id, "hp:") || id == errRowID {
			m.scrollMain(d)
			return m, nil
		}
		m.move(d)
		return m, nil
	}
	return m, nil
}

// clickHit dispatches a hit id from the drawn frame.
func (m Model) clickHit(id string) (Model, tea.Cmd) {
	if m.docker && m.activeOverlay() == ovNone {
		// APPS and the screens of the top bar are there to leave the view by.
		switch kind, _, _ := strings.Cut(id, ":"); kind {
		case "app":
			m.leaveDocker()
			m.openApp(strings.TrimPrefix(id, "app:"), tabDetail)
			return m, nil
		case "host":
			m.leaveDocker()
			m.openHostPage(strings.TrimPrefix(id, "host:"))
			return m, nil
		case "daemon", "drafts", "chip":
			m.leaveDocker()
		}
	}
	switch {
	case strings.HasPrefix(id, "app:"):
		name := strings.TrimPrefix(id, "app:")
		m.dash = false
		if m.selectedApp() == name {
			m.tab = tabDetail
			m.focus = focusMain
		} else {
			m.selectApp(name)
		}
		if m.narrow() {
			m.focus = focusMain // one panel at a time: the app's panel opens
		}
		return m, nil
	case strings.HasPrefix(id, "ov:"):
		// A row of the Overview: select and open it, as enter does.
		m.openOverview(strings.TrimPrefix(id, "ov:"))
		return m, nil
	case strings.HasPrefix(id, "host:"):
		m.clickHeader(sideRow{kind: rowHost, host: strings.TrimPrefix(id, "host:")})
		m.pickHost()
		return m, nil
	case strings.HasPrefix(id, "daemon:"):
		m.clickHeader(sideRow{kind: rowDaemon, daemon: strings.TrimPrefix(id, "daemon:")})
		return m, nil
	case strings.HasPrefix(id, "drafts:"):
		m.clickHeader(sideRow{kind: rowDraftHead, host: strings.TrimPrefix(id, "drafts:")})
		m.pickHost()
		return m, nil
	case strings.HasPrefix(id, "chip:"):
		// chip:overview or chip:host:<name> (top bar screen chips).
		if name := strings.TrimPrefix(id, "chip:"); name == "overview" {
			m.setScreen("")
			m.dash = true
		} else {
			m.setScreen(strings.TrimPrefix(name, "host:"))
		}
		return m, nil
	case strings.HasPrefix(id, "filter:"):
		// An APPS status chip sets the status filter.
		m.setStatus(strings.TrimPrefix(id, "filter:"))
		return m, nil
	case id == "view:apps" || id == "view:docker":
		// The top bar's view tabs.
		cmd := m.setView(id == "view:docker")
		return m, cmd
	case strings.HasPrefix(id, "dock:"):
		// A row of the Docker view selects it; the selected row acts as enter does.
		m.dockClick(strings.TrimPrefix(id, "dock:"))
		return m, nil
	case strings.HasPrefix(id, "dockkind:"):
		if i, err := strconv.Atoi(strings.TrimPrefix(id, "dockkind:")); err == nil {
			m.focus = focusMain
			m.dockShow(dockKind(i))
		}
		return m, nil
	case id == "tab:container":
		return m, nil // the open container's own chip: already on screen
	case strings.HasPrefix(id, "tab:"):
		m.showTab(tabByName(strings.TrimPrefix(id, "tab:")))
		m.focus = focusMain
		return m, nil
	case strings.HasPrefix(id, "ctr:"):
		// A CONTAINERS row selects its container; a click on the selected row
		// opens its page.
		name := strings.TrimPrefix(id, "ctr:")
		i := containerIndex(m.currentApp(), name)
		if i < 0 {
			return m, nil
		}
		if m.focus == focusMain && m.containerCursor() == i {
			cmd := m.openContainer(name)
			return m, cmd
		}
		m.focus = focusMain
		m.selectPageRow(id)
		return m, nil
	case strings.HasPrefix(id, "hp:"):
		// A row of a host's page: a click selects it, one on the selected row opens it.
		id = strings.TrimPrefix(id, "hp:")
		if m.focus == focusMain && m.hostShown() && m.pageRowShown() == id {
			cmd := m.openHostRow()
			return m, cmd
		}
		m.focus = focusMain
		m.selectPageRow(id)
		return m, nil
	case id == errRowID:
		// The error on an app's page: the whole of it.
		m.focus = focusMain
		m.selectPageRow(id)
		m.openError()
		return m, nil
	case id == "confirm:yes":
		return m.confirmYes()
	case id == "confirm:no":
		return m.confirmNo()
	case strings.HasPrefix(id, "action:"):
		// A row of the actions: a click selects it, one on the selected row runs it.
		return m.clickAction(strings.TrimPrefix(id, "action:"))
	case strings.HasPrefix(id, "dlgkey:"):
		// A key on a dialog's key line does what the key does.
		return m.dialogKey(strings.TrimPrefix(id, "dlgkey:"))
	case id == "modal:close":
		m.eventModal = nil
		return m, nil
	case strings.HasPrefix(id, "toast:"):
		if n, err := strconv.Atoi(strings.TrimPrefix(id, "toast:")); err == nil {
			m.dismissToast(n)
		}
		return m, nil
	case strings.HasPrefix(id, "op:"):
		// An Ops row selects and opens its operation.
		i := m.opRowOf(id)
		if i < 0 {
			return m, nil // the operation left the log before the click
		}
		m.focus = focusMain
		m.moveOps(i)
		m.openOp(i)
		return m, nil
	case strings.HasPrefix(id, "ev:"):
		// An EVENTS row: the first click selects its app and the row and
		// focuses the panel; a click on the selected row opens its event modal.
		i := m.eventRowOf(id)
		if i < 0 {
			return m, nil // the event left the tail before the click
		}
		if m.focus == focusEvents && i == m.evCursor {
			m.openEventAt(i)
			return m, nil
		}
		events := m.visibleEvents()
		if app := events[len(events)-1-i].App; app != "" { // a config event has no app row
			m.selectEventApp(app)
			i = m.eventRowOf(id) // its screen may have changed
		}
		m.tab = tabDetail
		if m.appSide() {
			m.dash = true // the app's page would take EVENTS away from under the pointer
		}
		m.focus = focusEvents
		m.moveEventsBy(i - m.evCursor)
		return m, nil
	case id == "bar:palette":
		m.openPalette()
		return m, nil
	case id == "bar:keys":
		m.openKeys()
		return m, nil
	case id == "msg":
		m.openMessage()
		return m, nil
	case strings.HasPrefix(id, "palette:"):
		// A palette row runs its command.
		if i, err := strconv.Atoi(strings.TrimPrefix(id, "palette:")); err == nil {
			return m.runPalette(i)
		}
		return m, nil
	case strings.HasPrefix(id, "act:"):
		// A row of ACTIVITY selects and opens what it shows; a hit whose row has left
		// the list does nothing.
		id = strings.TrimPrefix(id, "act:")
		rows := m.activityRows()
		i := slices.IndexFunc(rows, func(a activity) bool { return a.is(id) })
		if i < 0 {
			return m, nil
		}
		m.focus = focusMain
		if m.focusShown(focusActivity) {
			m.focus = focusActivity
		}
		m.moveActivity(i)
		m.openActivity(rows, i)
		return m, nil
	}
	return m, nil
}

// rowIndexOfHost finds the sidebar row index of a host header.
func (m Model) rowIndexOfHost(host string) int {
	for i, r := range m.sidebarRows() {
		if r.kind == rowHost && r.host == host {
			return i
		}
	}
	return m.clampedCursor()
}

// clickHeader selects a header of the sidebar and gives APPS the focus: the user looks at
// the header, and does not go to the page of the first app under it (settleHeader).
func (m *Model) clickHeader(row sideRow) {
	m.focus = focusSidebar
	if i := slices.Index(m.sidebarRows(), row); i >= 0 {
		m.cursor = i
		m.anchorCursor()
	}
}

// selectEventApp selects a clicked event's app, unfolding or unfiltering its row
// when it is hidden. With no row to show, nothing stays selected: a key must not
// act on another app than the event's.
func (m *Model) selectEventApp(app string) {
	if m.selectApp(app) {
		return
	}
	was := *m
	if st, ok := m.statusOf(app); ok && m.revealApp(app, st.Host) {
		return
	}
	*m = was
	m.selectNone("")
}
