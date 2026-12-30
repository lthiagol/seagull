package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Narrow screens: below narrowW the layout is one
// panel at a time over the full width. The top bar keeps the logo chip and
// the current screen chip; the body is the APPS list, the main panel or the
// EVENTS panel, whichever has focus; the footer stays. The panel builders are
// the wide ones, given the narrow width.

// narrowScreen is the narrow layout: top bar, the focused panel over the
// whole body, footer. Toasts stack over the body's bottom rows.
func (m Model) narrowScreen(top block) block {
	h := m.middleHeight()
	var body block
	switch {
	case m.docker && m.focus != focusEvents:
		if body = m.dockMain(m.width, h); m.dockDetailed() {
			body = m.dockDetail(m.width, h)
		}
	case m.focus == focusMain:
		body = m.mainPanel(m.width, h)
	case m.focus == focusEvents:
		body = m.eventsPanel(m.width, h)
	default:
		body = m.appsPanel(m.width, h)
	}
	root := vstack(top, body, m.footerBlock(m.width))
	if len(m.toasts) > 0 {
		if stack, y := m.toastStack(m.toastFloor(h)); len(stack.lines) > 0 {
			root = placeOver(root, stack, m.width-toastW-1, y)
		}
	}
	return root
}

// narrowTopBar is the logo chip and the current screen chip (and the
// disconnected chip on the right while the backend is unreachable).
// The Docker view shows its own chip instead.
// The chip keeps its hit, so a click on it lands on the screen it shows. A
// fresh flash message takes the chip's place until it expires (flash).
func (m Model) narrowTopBar() block {
	rl := r(m.opts.Theme)
	logo := solidChip(rl, " "+m.icons.Logo+" seagull ", rl.Brand)
	right := ""
	if m.disconnected {
		right = m.disconnectedChip()
	}
	if flash := m.flash(); flash != "" {
		text := ansi.Truncate(flash, max(0, m.width-lipgloss.Width(logo)-lipgloss.Width(right)-3), "…")
		bar := oneLineBar(m.width, logo+"  "+text, right, m.sty().bar)
		if text != flash {
			bar.hits = []hit{{id: "msg", x: lipgloss.Width(logo) + 2, y: 0, w: lipgloss.Width(text), h: 1}}
		}
		return bar
	}
	// The open app's name takes the room the logo, the right chip and the gap leave.
	room := m.width - lipgloss.Width(logo) - 2 - lipgloss.Width(right)
	chip := chipSpan{id: "view:docker", s: screenChip(rl, m.icons.Docker+" Docker", 0, false, chipSelected)}
	if !m.docker {
		chip = m.screenChips(rl, max(1, room))[m.screenIndex()]
	}
	bar := oneLineBar(m.width, logo+"  "+chip.s, right, m.sty().bar)
	bar.hits = []hit{{id: chip.id, x: lipgloss.Width(logo) + 2, y: 0, w: lipgloss.Width(chip.s), h: 1}}
	return bar
}

// toggleEvents shows the EVENTS panel in place of the current one, or the
// APPS list again when EVENTS is shown (e).
func (m *Model) toggleEvents() {
	if m.focus == focusEvents {
		m.focus = focusSidebar
		return
	}
	m.focus = focusEvents
}

// scrollRow lays the items in their icon and label form, gap cells apart, as
// the widest window of them that fits w cells around the active one (on).
// ‹ and › mark the tabs cut off on either side. It returns the row and one hit
// per shown item, at its column.
func scrollRow(items []barItem, gap, w int, mute lipgloss.Style) (string, []hit) {
	n := len(items)
	widths := make([]int, n)
	active := 0
	for i, it := range items {
		widths[i] = lipgloss.Width(it.chip(0))
		if it.on {
			active = i
		}
	}
	// fits reports whether items s..e-1 and their markers fit w.
	fits := func(s, e int) bool {
		total := 0
		if s > 0 {
			total += 2 // "‹ "
		}
		if e < n {
			total += 2 // " ›"
		}
		for i := s; i < e; i++ {
			total += widths[i]
			if i > s {
				total += gap
			}
		}
		return total <= w
	}
	s, e := active, active+1
	for grew := true; grew; {
		grew = false
		if e < n && fits(s, e+1) {
			e++
			grew = true
		}
		if s > 0 && fits(s-1, e) {
			s--
			grew = true
		}
	}

	var row strings.Builder
	var hits []hit
	x := 0
	if s > 0 {
		row.WriteString(mute.Render("‹") + " ")
		x += 2
	}
	for i := s; i < e; i++ {
		if i > s {
			row.WriteString(strings.Repeat(" ", gap))
			x += gap
		}
		hits = append(hits, hit{id: items[i].id, x: x, y: 0, w: widths[i], h: 1})
		row.WriteString(items[i].chip(0))
		x += widths[i]
	}
	if e < n {
		row.WriteString(" " + mute.Render("›"))
	}
	return row.String(), hits
}
