package tui

// The terminal's size picks one of four layouts. Every threshold that decides
// it, and the size of every panel that depends on it, is in this file.

// layoutKind is how the panels are placed on the screen.
type layoutKind int

const (
	layoutNarrow layoutKind = iota // one panel at a time over the full width (narrow.go)
	layoutTabs                     // sidebar and main, a few rows of events below
	layoutPage                     // the same on a tall terminal: events take a share of its height
	layoutWide                     // sidebar, main and a right column, all full height
)

const (
	narrowW = 80  // below: layoutNarrow
	pageW   = 120 // from here, on a tall terminal: layoutPage
	wideW   = 220 // from here, on a tall terminal: layoutWide
	tallH   = 50  // the least height of layoutPage and layoutWide

	// In layoutTabs, below shortH the events panel hides; below tightH it is
	// capped at tightEvH rows.
	shortH   = 22
	tightH   = 28
	tightEvH = 4

	sidePct = 37 // the right column's share of the width, in percent
	evParts = 8  // in layoutPage, one -/+ step is the height over evParts

	// Shares of the right column's height, in percent. ACTIVITY's is beside an app's
	// page; beside a container's it has what CONTAINER and IMAGE leave.
	activityPct = 31
	factsPct    = 20
	imagePct    = 25

	roomyW = 150 // from here, in a main panel's body: the Overview's columns stand apart
)

// evHeights are the events panel's heights in layoutTabs, cycled with -/+.
// layoutPage has as many steps (eventsHeight).
var evHeights = []int{0, 4, 6, 12}

// evHeightDefault is the step a session starts at: 6 rows, or a quarter of a tall
// screen.
const evHeightDefault = 2

// layout is the layout the terminal's size gives.
func (m Model) layout() layoutKind {
	switch {
	case m.width < narrowW:
		return layoutNarrow
	case m.width >= wideW && m.height >= tallH:
		return layoutWide
	case m.width >= pageW && m.height >= tallH:
		return layoutPage
	}
	return layoutTabs
}

// tooSmall reports whether the terminal has no room for the layout: a narrow one
// needs 40×16, the others 80×20.
func (m Model) tooSmall() bool {
	return m.width < 40 || m.height < 16 || !m.narrow() && m.height < 20
}

// narrow reports whether the screen shows one panel at a time, full width, the
// panel shown following focus.
func (m Model) narrow() bool {
	return m.layout() == layoutNarrow
}

// sideWidth is the right column's width: 0 in the layouts without one.
func (m Model) sideWidth() int {
	if m.layout() != layoutWide {
		return 0
	}
	return m.width * sidePct / 100
}

// activityHeight is ACTIVITY's rows in a right column of h, beside an app's page.
func activityHeight(h int) int { return h * activityPct / 100 }

// containerHeights are the rows of CONTAINER and IMAGE in a right column of h.
func containerHeights(h int) (facts, image int) { return h * factsPct / 100, h * imagePct / 100 }

// mainWidth is the main panel's width: what APPS and the right column leave,
// or the whole screen when narrow (the panel shown is the only one).
func (m Model) mainWidth() int {
	if m.narrow() {
		return m.width
	}
	return m.width - m.appsWidth() - m.sideWidth()
}

// panelBelow reports whether the layout has a place for EVENTS, or the panels of an
// app's page, below the others, so -/+ have a height to change.
func (m Model) panelBelow() bool {
	l := m.layout()
	return l == layoutPage || l == layoutTabs
}

// heightKeys reports whether -/+ change what shows: a very short terminal has no panel
// below at any step.
func (m Model) heightKeys() bool {
	return m.panelBelow() && (m.layout() != layoutTabs || m.height >= shortH)
}

// eventsHeight is the rows of what is below the other panels, at the step
// -/+ chose: 0 when it is hidden or the layout has none there. Very short
// terminals drop the panel, short ones cap it.
func (m Model) eventsHeight() int {
	switch m.layout() {
	case layoutPage:
		return m.height * m.evHeightIdx / evParts
	case layoutTabs:
		h := evHeights[m.evHeightIdx]
		switch {
		case m.height < shortH:
			return 0
		case m.height < tightH:
			return min(h, tightEvH)
		}
		return h
	}
	return 0
}

// eventsShown reports whether EVENTS, or what an app's page has in its place, can be
// on the screen. When narrow EVENTS is a screen of its own.
func (m Model) eventsShown() bool {
	return !m.panelBelow() || m.eventsHeight() > 0
}

// middleHeight is the rows between the top bar and what is below the panels:
// the events panel, if there, and the footer.
func (m Model) middleHeight() int {
	return m.height - 2 - m.eventsHeight()
}

// eventRows is the rows the events panel has for events, inside its borders.
func (m Model) eventRows() int {
	if m.panelBelow() {
		return max(0, m.eventsHeight()-2)
	}
	return max(0, m.middleHeight()-2)
}
