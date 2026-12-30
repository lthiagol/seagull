package tui

import (
	"slices"

	"github.com/lthiagol/seagull/internal/model"
)

// Screens: the top-bar chips choose what APPS and EVENTS show. The screen ""
// is Overview (every host); a host name scopes both panels to that host. With
// several daemons the chips are the daemons, and a daemon name scopes both
// panels to the hosts of that daemon (scopeOf).

// screenIDs lists the screens in chip order: Overview, then the hosts (the
// daemons with several of them).
func (m Model) screenIDs() []string {
	ids := []string{""}
	if m.multi() {
		for _, d := range m.snap.Daemons {
			ids = append(ids, d.Name)
		}
		return ids
	}
	for _, p := range m.snap.Hosts {
		ids = append(ids, p.Name)
	}
	return ids
}

// screenShown reports whether the snapshot has the screen (a host, or a
// daemon with several).
func (m Model) screenShown(screen string) bool {
	for _, id := range m.screenIDs() {
		if id == screen {
			return true
		}
	}
	return false
}

// screenIndex is the chip position of the current screen (0 = Overview).
func (m Model) screenIndex() int {
	for i, id := range m.screenIDs() {
		if id == m.screen {
			return i
		}
	}
	return 0
}

// cycleScreen moves to the next (d = 1) or previous (d = -1) screen, wrapping.
func (m *Model) cycleScreen(d int) {
	ids := m.screenIDs()
	m.setScreen(ids[(m.screenIndex()+d+len(ids))%len(ids)])
}

// setScreen scopes APPS and EVENTS to one screen ("" = Overview). The selected
// app stays selected when the new scope still lists it, else the cursor moves
// to the first app of the scope; a host's screen with no app shows the host
// (showBareHost), and leaving it shows apps again. The events tail resumes at the newest event,
// since its rows changed, and the chip row scrolls back to the chip.
func (m *Model) setScreen(screen string) {
	if screen == m.screen {
		return
	}
	prev := m.selectedApp()
	if m.cursor < 0 && m.tab == tabHost && len(m.sidebarRows()) == 0 {
		m.tab = tabDetail
	}
	m.screen = screen
	m.dash = screen == ""
	m.cursor = m.appRowIndex(prev)
	m.anchorCursor()
	if i := slices.IndexFunc(m.snap.Hosts, func(p model.HostPill) bool { return m.inScope(p.Name) }); screen != "" && i >= 0 && len(m.sidebarRows()) == 0 {
		m.showBareHost(m.snap.Hosts[i].Name)
	}
	m.pickHost()
	m.chipOff = max(0, m.screenIndex()-1)
	m.evPaused = false
	m.clearEventAnchor()
	m.evCursor = len(m.visibleEvents()) - 1
}

// appRowIndex is the sidebar row of app, else of the first app row, else 0.
func (m Model) appRowIndex(app string) int {
	first := -1
	for i, r := range m.sidebarRows() {
		if r.kind != rowApp && r.kind != rowDraft && r.kind != rowPreview {
			continue
		}
		if r.app == app {
			return i
		}
		if first < 0 {
			first = i
		}
	}
	return max(first, 0)
}

// inScope reports whether a row of host shows on the current screen. Overview
// shows every host; problems with no host always show.
func (m Model) inScope(host string) bool {
	return m.screen == "" || host == "" || m.scopeOf(host) == m.screen
}

// appCounts counts the apps on the current screen: those that pass the filters,
// and all.
func (m Model) appCounts() (match, all int) {
	for i := range m.snap.Apps {
		st := &m.snap.Apps[i]
		if !m.inScope(st.Host) || m.isDraft(st.App) {
			continue
		}
		all++
		if m.matches(st) {
			match++
		}
	}
	return match, all
}

// pendingOn counts the pending changes of every app on a screen's hosts (the
// chip badge).
func (m Model) pendingOn(screen string) int {
	n := 0
	for i := range m.snap.Apps {
		if m.scopeOf(m.snap.Apps[i].Host) == screen {
			n += countPending(&m.snap.Apps[i])
		}
	}
	return n
}

// visibleEvents is the events tail on the current screen, oldest first like
// m.events. An event belongs to the host of its app; events of apps the
// snapshot no longer lists show only on Overview.
func (m Model) visibleEvents() []model.Event {
	if m.screen == "" {
		return m.events
	}
	var out []model.Event
	for _, ev := range m.events {
		if st, ok := m.statusOf(ev.App); ok && m.scopeOf(st.Host) == m.screen {
			out = append(out, ev)
		}
	}
	return out
}

// chipWindow picks the run of chips [start, end) that fits in avail cells.
// widths include each chip's trailing gap. The run starts at the scroll hint
// off, moves forward until the selected chip fits, and reserves two cells per
// hidden side for the ‹ and › markers. The selected chip is always kept.
func chipWindow(widths []int, sel, off, avail int) (start, end int) {
	n := len(widths)
	if sumWidths(widths, 0, n) <= avail {
		return 0, n
	}
	sel = clamp(sel, 0, n-1)
	need := func(a, b int) int {
		w := sumWidths(widths, a, b)
		if a > 0 {
			w += 2
		}
		if b < n {
			w += 2
		}
		return w
	}
	start = clamp(off, 0, sel)
	for start < sel && need(start, sel+1) > avail {
		start++
	}
	end = sel + 1
	for end < n && need(start, end+1) <= avail {
		end++
	}
	return start, end
}

// sumWidths adds widths[a:b].
func sumWidths(widths []int, a, b int) int {
	total := 0
	for _, w := range widths[a:b] {
		total += w
	}
	return total
}
