package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The visual pass: rounded titled panels,
// host chips in the top bar, centered footer. Built ON TOP of the block engine: every visible control
// also registers its hit so clicks land on what is drawn.

// draw is the redesigned screen assembly: top bar → APPS + main
// panel → events, or the panels of the page on show (sidePanels), below them or in a
// right column on a wide terminal → footer,
// each panel a rounded titled block (pageBlock). A dialog is drawn over the dimmed
// page with its keys inside (modal.go).
func (m Model) draw() *frame {
	if m.width == 0 || m.height == 0 {
		return newFrame("loading…", nil)
	}
	need := "80×20"
	if m.narrow() {
		need = "40×16"
	}
	if m.tooSmall() {
		text := fmt.Sprintf("seagull: terminal too small (%d×%d, need %s)", m.width, m.height, need)
		return newFrame(text, nil)
	}

	m.memo = &frameMemo{}
	var root block
	switch m.activeOverlay() {
	case ovNone:
		root = m.pageBlock()
	default:
		d, _ := m.dialog()
		root = m.overPage(m.dialogBox(d))
	}
	root.lines = clampLines(root.lines, m.height)
	return newFrame(strings.Join(root.lines, "\n"), root.hits)
}

// pageBlock is the screen with no overlay: top bar, panels, footer and toasts. A
// dialog is drawn over it, dimmed.
func (m Model) pageBlock() block {
	top := m.topBar()
	if m.narrow() {
		return m.narrowScreen(top)
	}
	midH := max(1, m.middleHeight())
	appsW, mainW := m.appsWidth(), m.mainWidth()

	apps, main := m.appsPanel(appsW, midH), block{}
	switch {
	case m.dockDetailed():
		main = m.dockDetail(mainW, midH)
	case m.docker:
		main = m.dockMain(mainW, midH)
	default:
		main = m.mainPanel(mainW, midH)
	}
	foot := m.footerBlock(m.width)

	var root block
	if m.layout() == layoutWide {
		root = vstack(top, hstack(apps, main, m.sidePanels(m.sideWidth(), midH)), foot)
	} else {
		root = vstack(top, hstack(apps, main), m.sidePanels(m.width, m.eventsHeight()), foot)
	}
	if len(m.toasts) > 0 {
		// Toasts stack in the main panel's bottom-right corner.
		if stack, y := m.toastStack(m.toastFloor(midH)); len(stack.lines) > 0 {
			root = placeOver(root, stack, appsW+mainW-toastW-1, y)
		}
	}
	return root
}

// overlayKind names the overlay on top of the screen. draw shows it, and the
// key and wheel handlers route to it, through activeOverlay alone, so what is
// drawn and what takes input cannot disagree.
type overlayKind int

const (
	ovNone overlayKind = iota
	ovKeymap
	ovActions
	ovConfirm
	ovEvent
	ovPalette
	ovDraft
)

// activeOverlay is the overlay on top: the first open one in this order, or
// ovNone for the screen itself.
func (m Model) activeOverlay() overlayKind {
	switch {
	case m.keymap:
		return ovKeymap
	case m.actionsOpen:
		return ovActions
	case m.confirm != nil:
		return ovConfirm
	case m.eventModal != nil:
		return ovEvent
	case m.palette != nil:
		return ovPalette
	case m.draftUI != nil:
		return ovDraft
	}
	return ovNone
}

// keyHints are a dialog's keys as hints: the first keys outlast the later
// ones, and esc, or the last key where there is no esc, always stays.
func keyHints(keys [][2]string) []footerHint {
	hints := make([]footerHint, len(keys))
	always := len(keys) - 1
	for i, kv := range keys {
		hints[i] = footerHint{key: kv[0], label: kv[1], prio: len(keys) - i}
		if kv[0] == "esc" {
			always = i
		}
	}
	if len(hints) > 0 {
		hints[always].prio = prioAlways
	}
	return hints
}

// appsWidth resolves the sidebar column width responsively: the user's
// sidebarW preference clamped to the screen (main panel keeps ≥46 cols).
func (m Model) appsWidth() int {
	maxW := min(sidebarMaxW, max(24, m.width-46))
	return clamp(m.sidebarW, 20, maxW)
}

// topBar is the top bar of the current layout.
func (m Model) topBar() block {
	if m.narrow() {
		return m.narrowTopBar()
	}
	return m.topBarBlock(m.width)
}

// messageLeast is the least cells of the top bar for a message, or all of a shorter one.
const messageLeast = 16

// topBarBlock: logo chip, the view tabs (Apps, Docker), the screen chips
// (Overview, then one per host), the filter chip, the message centered in the
// free space and the live clock on the right. A message with no room takes that of the
// chips of the other screens, then is cut; a click on a cut one shows all of it. It keeps
// messageLeast cells: for them go, in this order, the chips' ‹ › marks, the clock, the end
// of the current chip's name and the filter chip. Each screen chip is a chip:<screen>
// hit, each tab a view:<name> hit.
func (m Model) topBarBlock(w int) block {
	rl := r(m.opts.Theme)
	logo := solidChip(rl, " "+m.icons.Logo+" seagull ", rl.Brand)
	right := m.topBarRight(true)

	tabs, tabHits := m.viewTabs()
	tabX := lipgloss.Width(logo) + 2
	x0 := tabX + lipgloss.Width(tabs) + 2
	for i := range tabHits {
		tabHits[i].x += tabX
	}
	room := w - x0 - lipgloss.Width(right) - 2
	flash := m.flash()
	need := lipgloss.Width(flash) + 1 // a cell before it
	chips, hits := m.chipRow(x0, room)
	if flash != "" && lipgloss.Width(chips)+need > room {
		chips, hits = m.chipRow(x0, room-need) // the current chip always stays
		least := min(lipgloss.Width(flash), messageLeast) + 2
		left := func() int { return w - x0 - lipgloss.Width(chips) - lipgloss.Width(right) }
		if left() < least {
			chips, hits = m.currentChip(x0, 0, true)
		}
		if left() < least {
			right = m.topBarRight(false)
		}
		if avail := w - x0 - lipgloss.Width(right) - least; left() < least {
			if chips, hits = m.currentChip(x0, avail, true); left() < least {
				chips, hits = m.currentChip(x0, avail, false)
			}
		}
	}
	mid := logo + "  " + tabs + "  " + chips
	hits = append(tabHits, hits...)
	// The message goes in the middle of what is left before the clock, or is cut to it.
	if space := w - lipgloss.Width(mid) - lipgloss.Width(right); flash != "" && space > 2 {
		cut := ansi.Truncate(flash, space-2, "…")
		x := (space - lipgloss.Width(cut)) / 2
		if cut != flash {
			hits = append(hits, hit{id: "msg", x: lipgloss.Width(mid) + x, y: 0, w: lipgloss.Width(cut), h: 1})
		}
		mid += strings.Repeat(" ", x) + cut
	}
	bar := oneLineBar(w, mid, right, m.sty().bar)
	bar.hits = hits
	return bar
}

// viewTabs are the top bar's view tabs, Apps then Docker: the view on show is
// a solid chip. The hits start at the tabs' own column.
func (m Model) viewTabs() (string, []hit) {
	rl := r(m.opts.Theme)
	apps, dock := chipSelected, chipIdle
	if m.docker {
		apps, dock = chipIdle, chipSelected
	}
	a := screenChip(rl, "Apps", 0, false, apps)
	d := screenChip(rl, "Docker", 0, false, dock)
	return a + " " + d, []hit{
		{id: "view:apps", x: 0, y: 0, w: lipgloss.Width(a), h: 1},
		{id: "view:docker", x: lipgloss.Width(a) + 1, y: 0, w: lipgloss.Width(d), h: 1},
	}
}

// flash is the message the top bar shows: the last one set, for 30 seconds.
// Empty when there is none, or it has expired.
func (m Model) flash() string {
	if m.msg != "" && time.Since(m.msgAt) < 30*time.Second {
		return m.msg
	}
	return ""
}

// topBarRight: the disconnected chip, the paused note (events tail, Warn) and, with
// clock, the live clock.
func (m Model) topBarRight(clock bool) string {
	rl := r(m.opts.Theme)
	var s string
	if m.disconnected {
		s = m.disconnectedChip()
		if m.evPaused || clock {
			s += " "
		}
	}
	if m.evPaused {
		s += m.sty().warn.Render("paused")
	}
	if !clock {
		return s
	}
	if m.evPaused {
		s += m.sty().dim.Render(" · ")
	}
	s += lipgloss.NewStyle().Foreground(rl.OK).Render(m.icons.Live) + m.sty().dim.Render(" live")
	if m.width >= 55 {
		s += m.sty().dim.Render(" · " + m.now().Format("15:04"))
	}
	return s
}

// disconnectedChip is the solid Danger chip shown while the backend cannot
// be reached.
func (m Model) disconnectedChip() string {
	rl := r(m.opts.Theme)
	return solidChip(rl, " disconnected ", rl.Danger)
}

// chipSpan is one top-bar chip and its hit id. cut draws a screen's chip w cells wide,
// its name cut.
type chipSpan struct {
	id, s string
	cut   func(w int) string
}

// screenChips lists the screen chips: Overview, then one per host. Wide
// terminals (≥ 100 cols) add the host's transport to its label. appW (the
// narrow top bar) names the open app on the current chip instead, when an app
// panel is open and the dashboard is hidden; the name is cut to fit appW cells
// (0: no app label). In the Docker view no screen is on show: every chip is idle.
func (m Model) screenChips(rl roles, appW int) []chipSpan {
	app := ""
	if appW > 0 && !m.dashboardShown() {
		app = m.selectedApp()
	}
	overview := m.icons.Overview + " Overview"
	mode := chipIdle
	switch {
	case m.docker:
	case m.dashboardShown():
		mode = chipSelected
	case m.screen == "":
		// The all-hosts scope with an app open: not the screen on show.
		mode = chipScope
	}
	if app != "" && m.screen == "" {
		overview = m.fitChipLabel(rl, m.icons.App, app, appW, 0, false, mode)
	}
	out := []chipSpan{{id: "chip:overview", s: screenChip(rl, overview, 0, false, mode), cut: func(w int) string {
		return screenChip(rl, m.fitChipLabel(rl, m.icons.Overview, "Overview", w, 0, false, mode), 0, false, mode)
	}}}
	for _, u := range m.screenUnits() {
		pending := m.pendingOn(u.name)
		mode := chipIdle
		var label string
		if m.screen == u.name {
			if !m.docker {
				mode = chipSelected
			}
			if app != "" {
				label = m.fitChipLabel(rl, m.icons.App, app, appW, pending, u.down, mode)
			} else if appW > 0 {
				label = m.fitChipLabel(rl, m.icons.Host, u.text, appW, pending, u.down, mode)
			}
		}
		if label == "" {
			label = m.icons.Host + " " + u.text
		}
		out = append(out, chipSpan{
			id: "chip:host:" + u.name,
			s:  screenChip(rl, label, pending, u.down, mode),
			cut: func(w int) string {
				return screenChip(rl, m.fitChipLabel(rl, m.icons.Host, u.text, w, pending, u.down, mode), pending, u.down, mode)
			},
		})
	}
	return out
}

// screenUnit is one screen chip after Overview: a host, or with several
// daemons a daemon (its state is in the text). text is the chip's name, down
// whether it marks the chip unreachable.
type screenUnit struct {
	name, text string
	down       bool
}

// screenUnits lists the chips after Overview, in screenIDs order.
func (m Model) screenUnits() []screenUnit {
	var out []screenUnit
	if m.multi() {
		for _, d := range m.snap.Daemons {
			out = append(out, screenUnit{name: d.Name, text: m.daemonChipLabel(d), down: d.State != client.DaemonConnected})
		}
		return out
	}
	for _, p := range m.snap.Hosts {
		text := p.Name
		if m.width >= 100 {
			text += "·" + p.Transport
		}
		out = append(out, screenUnit{name: p.Name, text: text, down: p.Unreachable})
	}
	return out
}

// fitChipLabel is a chip label of icon and name on a chip that is w cells wide
// with its padding, pending count and ! marks: the name is cut with an ellipsis
// to the room left.
func (m Model) fitChipLabel(rl roles, icon, name string, w, pending int, unreachable bool, mode chipMode) string {
	pre := icon + " "
	room := w - lipgloss.Width(screenChip(rl, pre, pending, unreachable, mode))
	return pre + ansi.Truncate(name, max(0, room), "…")
}

// chipMode is how a screen chip is drawn.
type chipMode int

const (
	chipIdle     chipMode = iota // Soft text
	chipSelected                 // solid Accent: the screen on show
	chipScope                    // Accent bold text, no fill: the all-hosts scope with an app open
)

// screenChip renders one screen chip with a cell of padding, in the given
// mode. A pending count (Warn) and a red ! (Danger) follow the label.
func screenChip(rl roles, label string, pending int, unreachable bool, mode chipMode) string {
	text := lipgloss.NewStyle().Foreground(rl.Soft)
	pend, bad := lipgloss.NewStyle().Foreground(rl.Warn), lipgloss.NewStyle().Foreground(rl.Danger)
	switch mode {
	case chipSelected:
		text = lipgloss.NewStyle().Bold(true).Foreground(rl.Bg).Background(rl.Accent)
		pend, bad = text, text
	case chipScope:
		text = lipgloss.NewStyle().Bold(true).Foreground(rl.Accent)
	}
	s := text.Render(" " + label)
	if pending > 0 {
		s += pend.Render(fmt.Sprintf(" %d", pending))
	}
	if unreachable {
		s += bad.Render(" !")
	}
	return s + text.Render(" ")
}

// chipRow lays the screen chips from x0 within avail cells: the window that
// fits (‹ and › mark hidden chips on either side), then the filter chip. It
// returns the row and the chip hits, at their columns in the bar.
func (m Model) chipRow(x0, avail int) (string, []hit) {
	rl := r(m.opts.Theme)
	chips := m.screenChips(rl, 0)
	widths := make([]int, len(chips))
	for i, c := range chips {
		widths[i] = lipgloss.Width(c.s) + 1 // + the gap after it
	}
	filter := m.filterChip(rl)
	if filter != "" {
		avail -= lipgloss.Width(filter) + 1
	}
	start, end := chipWindow(widths, m.screenIndex(), m.chipOff, avail)

	mute := lipgloss.NewStyle().Foreground(rl.Dim)
	var b strings.Builder
	var hits []hit
	x := x0
	if start > 0 {
		b.WriteString(mute.Render("‹") + " ")
		x += 2
	}
	for i := start; i < end; i++ {
		hits = append(hits, hit{id: chips[i].id, x: x, y: 0, w: lipgloss.Width(chips[i].s), h: 1})
		b.WriteString(chips[i].s + " ")
		x += widths[i]
	}
	if end < len(chips) {
		b.WriteString(mute.Render("›") + " ")
	}
	if filter != "" {
		b.WriteString(filter + " ")
	}
	return b.String(), hits
}

// currentChip is the row of chipRow with the current screen's chip alone, and no mark for
// the others: whole, or with avail over 0 cut to it. filter keeps the filter chip.
func (m Model) currentChip(x0, avail int, filter bool) (string, []hit) {
	rl := r(m.opts.Theme)
	chip, tail := m.screenChips(rl, 0)[m.screenIndex()], ""
	if f := m.filterChip(rl); filter && f != "" {
		tail = f + " "
	}
	s := chip.s
	if room := avail - 1 - lipgloss.Width(tail); avail > 0 && lipgloss.Width(s) > room {
		s = chip.cut(room)
	}
	return s + " " + tail, []hit{{id: chip.id, x: x0, y: 0, w: lipgloss.Width(s), h: 1}}
}

// filterChip is the ⌕ filter as a chip (Info) while the filter is open or set.
func (m Model) filterChip(rl roles) string {
	if !m.filter.Focused() && !m.filtering() {
		return ""
	}
	var parts []string
	if v := m.filter.Value(); v != "" {
		parts = append(parts, v)
	}
	if m.status != "" {
		parts = append(parts, m.status)
	}
	label := strings.Join(parts, " · ")
	if label == "" {
		label = "filter"
	}
	return lipgloss.NewStyle().Bold(true).Foreground(rl.Bg).Background(rl.Info).
		Render(" " + m.icons.Search + " " + label + " ")
}

// solidChip renders a solid-background chip.
func solidChip(rl roles, label string, bg color.Color) string {
	return lipgloss.NewStyle().Bold(true).
		Foreground(rl.Bg).Background(bg).
		Render(label)
}

// appsPanel: the left column, a rounded panel of the host groups and app rows.
func (m Model) appsPanel(w, h int) block {
	rl := r(m.opts.Theme)
	focused := m.focus == focusSidebar
	bs, ts := panelStyles(rl, focused)
	inner := max(0, h-2)
	// The status chips take the first rows of APPS while the filter shows.
	var chips block
	if m.filterShown() && inner > 0 {
		chips = m.statusChips(w - 4)
	}
	chipH := len(chips.lines)
	rowsH := max(0, inner-chipH)

	rows := m.sidebarRows()
	cursor := m.clampedCursor()
	start := clamp(cursor-rowsH+1, 0, max(0, len(rows)-rowsH))
	end := min(len(rows), start+rowsH)

	body := block{w: w - 4}
	down := map[string]bool{} // the hosts that do not answer
	for _, p := range m.snap.Hosts {
		down[p.Name] = m.hostDown(p)
	}
	// stateIcon is an app's state; on a host that is down it is the last one known.
	stateIcon := func(st *model.AppStatus, seg lipgloss.Style) string {
		switch {
		case down[st.Host]:
			return seg.Foreground(rl.Dim).Render(m.statusIcon(st.Sync, st.Health))
		case m.appBusy(st.App):
			return seg.Foreground(rl.Info).Render(spinGlyph(m.spinFrame))
		}
		return seg.Foreground(statusColor(rl, st.Sync, st.Health)).Render(m.statusIcon(st.Sync, st.Health))
	}
	for i := start; i < end; i++ {
		r := rows[i]
		selected := focused && cursor == i
		seg := lipgloss.NewStyle()
		if selected {
			seg = seg.Background(rl.Panel)
		}
		mark := seg.Render("  ")
		if selected {
			mark = seg.Foreground(rl.Accent).Render(m.icons.Sel) + seg.Render(" ")
		}
		// Under a daemon header, the hosts and what they hold sit one step in.
		if m.nested() && r.kind != rowDaemon && !m.soleHost(r.host) {
			mark = seg.Render("  ") + mark
		}
		y := len(body.lines)
		switch r.kind {
		case rowDaemon:
			caret := "▾"
			if m.collapsed[r.daemon] {
				caret = "▸"
			}
			d, _ := m.daemonStatus(r.daemon)
			state := seg.Foreground(rl.OK).Render(m.daemonState(d))
			switch d.State {
			case client.DaemonUnreachable:
				state = seg.Foreground(rl.Danger).Render(m.daemonState(d))
			case client.DaemonReconnecting:
				state = seg.Foreground(rl.Warn).Render(m.daemonState(d))
			}
			line := mark + seg.Foreground(rl.Dim).Render(caret+" ") + seg.Foreground(rl.Soft).Bold(true).Render(r.daemon+"·"+d.Transport) + seg.Render(" ") + state
			if d.Warning != "" {
				line += seg.Render(" ") + seg.Foreground(rl.Warn).Render(m.icons.Warn+" API "+fmt.Sprint(d.API))
			}
			body.lines = append(body.lines, cellFill(line, w-4, seg))
			body.hits = append(body.hits, hit{id: "daemon:" + r.daemon, x: 0, y: y, w: w - 4, h: 1})
		case rowHost:
			caret := "▾"
			if m.folded(r) {
				caret = "▸"
			}
			body.lines = append(body.lines, m.hostLine(r.host, mark+seg.Foreground(rl.Dim).Render(caret+" "+m.icons.Host+" "), w-4, seg))
			body.hits = append(body.hits, hit{id: "host:" + r.host, x: 0, y: y, w: w - 4, h: 1})
		case rowDraftHead:
			n := len(m.hostDrafts(r.host))
			line := mark + seg.Foreground(rl.Dim).Render(m.icons.Draft+" DRAFTS "+fmt.Sprint(n))
			body.lines = append(body.lines, cellFill(line, w-4, seg))
			body.hits = append(body.hits, hit{id: "drafts:" + r.host, x: 0, y: y, w: w - 4, h: 1})
		case rowPreview:
			p, ok := m.previewInfo(r.app)
			if !ok {
				continue
			}
			st, ok := m.statusOf(r.app)
			if !ok {
				continue
			}
			icon := stateIcon(st, seg)
			label := seg.Foreground(rl.Soft).Render(m.icons.Preview + " " + p.Branch)
			left := mark + icon + seg.Render(" ") + label
			right := ""
			if !p.ExpiresAt.IsZero() { // the branch needs the room more than "no expiry"
				right = seg.Foreground(rl.Dim).Render(previewLeft(p, m.now()))
			}
			body.lines = append(body.lines, spread(left, right, w-4, seg))
			body.hits = append(body.hits, hit{id: "app:" + r.app, x: 0, y: y, w: w - 4, h: 1})
		case rowApp, rowDraft:
			st, ok := m.statusOf(r.app)
			if !ok {
				continue
			}
			icon := stateIcon(st, seg)
			name := m.appName(m.label(st.App), seg, selected, rl)
			var badges []string
			if r.kind == rowDraft {
				if info, ok := m.draftInfo(st.App); ok && info.HandedOver {
					// An app owns the draft's containers now: greyed, read-only.
					icon = seg.Foreground(rl.Dim).Render(m.statusIcon(st.Sync, st.Health))
					name = seg.Foreground(rl.Dim).Render(m.label(st.App))
					badges = append(badges, seg.Foreground(rl.Dim).Render("now app "+m.label(st.App)))
				} else {
					badges = append(badges, seg.Foreground(rl.Accent).Render("draft"))
				}
			}
			if st.Diff != nil && len(st.Diff.Items) > 0 {
				badges = append(badges, seg.Foreground(rl.Warn).Render(fmt.Sprint(len(st.Diff.Items))))
			}
			if st.Paused {
				badges = append(badges, seg.Foreground(rl.Info).Render(m.icons.Pause))
			}
			if st.Sync == model.SyncError {
				badges = append(badges, seg.Foreground(rl.Danger).Render("err"))
			}
			if len(st.Warnings) > 0 {
				badges = append(badges, seg.Foreground(rl.Warn).Render(m.icons.Warn))
			}
			if len(st.Updates) > 0 {
				badges = append(badges, seg.Foreground(rl.Info).Render(m.icons.ImageUpdate))
			}
			left := mark + icon + seg.Render(" ") + name
			body.lines = append(body.lines, spread(left, strings.Join(badges, seg.Render(" ")), w-4, seg))
			body.hits = append(body.hits, hit{id: "app:" + r.app, x: 0, y: y, w: w - 4, h: 1})
		}
	}
	if m.noAppMatch() {
		body.lines = append(body.lines, noAppsLine(rl, w-4))
	}
	// The mascot takes the free rows under the list, at the bottom; never in
	// the narrow layout.
	if !m.narrow() {
		if g := m.mascotRows(rowsH-len(body.lines), w-4); g != nil {
			body = below(body, rowsH-len(g))
			body.lines = append(body.lines, g...)
		}
	}
	body = below(body, rowsH)
	if chipH > 0 {
		body = vstack(chips, body)
	}

	match, all := m.appCounts()
	title := fmt.Sprintf("APPS %d", all)
	if m.filtering() {
		title = fmt.Sprintf("APPS %d of %d", match, all)
	}
	parts := []block{
		{w: w, lines: []string{borderRow("╭", "╮", title, "", w, bs, ts)}},
		panelRows(body, w, inner, bs),
		{w: w, lines: []string{borderRow("╰", "╯", "", m.paneKeys(focusSidebar, w), w, bs, bs)}},
	}
	out := vstack(parts...)
	out.lines = clampLines(out.lines, h)
	out.hits = clampHits(out.hits, h)
	return out
}

// hostLine is a host's sidebar row, w cells wide, after lead: its name, with a mark
// when it does not answer. The only host of a daemon stands for the daemon: its
// name, its state and its API warning. The name is cut first.
func (m Model) hostLine(host, lead string, w int, seg lipgloss.Style) string {
	rl := r(m.opts.Theme)
	down := seg.Render(" ") + seg.Foreground(rl.Danger).Render("○ !")
	unreachable := false
	if i := m.hostIndex(host); i >= 0 {
		unreachable = m.snap.Hosts[i].Unreachable
	}
	name, style, state := m.label(host), seg.Foreground(rl.Dim), ""
	if unreachable {
		state = down
	}
	if m.soleHost(host) {
		name, style = m.daemonOf(host), seg.Foreground(rl.Soft).Bold(true)
		d, _ := m.daemonStatus(name)
		switch {
		case d.State == client.DaemonReconnecting:
			state = seg.Render(" ") + seg.Foreground(rl.Warn).Render("○")
		case d.State == client.DaemonUnreachable, unreachable:
			style, state = seg.Foreground(rl.Danger).Bold(true), down
		default:
			state = seg.Render(" ") + seg.Foreground(rl.OK).Render("●")
		}
		if d.Warning != "" {
			state += seg.Render(" ") + seg.Foreground(rl.Warn).Render(m.icons.Warn+" API "+fmt.Sprint(d.API))
		}
	}
	room := max(1, w-lipgloss.Width(lead)-lipgloss.Width(state))
	return cellFill(lead+style.Render(ansi.Truncate(name, room, "…"))+state, w, seg)
}

// mainPanel: a rounded titled panel. Its inner rows are the tab chips and a blank
// row, then the body, scrolled by mainOffset. The Overview and an app's page have
// no tabs: they start with the blank row. Every tab hit is registered from the same
// chip strings that are drawn, so a click lands on what is shown. pane:main is last,
// so the wheel scrolls the body and the chips in it take their own hits.
func (m Model) mainPanel(w, h int) block {
	rl := r(m.opts.Theme)
	head := block{w: w - 4, lines: []string{""}}
	if m.tabsShown() {
		tabs, tabHits := m.tabRow(m.tabChips(m.currentApp()), w-4)
		head = block{w: w - 4, lines: []string{tabs, ""}, hits: tabHits}
	}

	st := m.currentApp()
	innerW, bodyH := w-4, m.bodyRows(h)
	var window block
	if m.scrollsPage() {
		p, off, _ := m.pageWindow()
		window = blockWindow(p.body.rows(innerW, off, off+bodyH), off, innerW, bodyH)
	} else if m.tab == tabActivity && m.tabsShown() {
		window = m.activityBlock(innerW, bodyH)
	} else if m.logsInMain() {
		window = m.logsBlock(innerW, bodyH)
	} else if lb, ok := m.lazyBodyOf(st, innerW); ok {
		off := scrollFit(m.bodyOffset(bodyH), lb.len(), bodyH)
		window = blockWindow(lb.rows(innerW, off, off+bodyH), off, innerW, bodyH)
	} else {
		body := m.mainBody(st, innerW)
		window = blockWindow(body, scrollFit(m.bodyOffset(bodyH), len(body.lines), bodyH), innerW, bodyH)
	}

	inner := vstack(head, window)
	focused := m.focus == focusMain
	border, name := panelStyles(rl, focused)
	tag := ""
	if m.composeOnPage() {
		tag = m.searchText() // the line that has it too may be off the window
	} else if m.tab == tabActivity && m.tabsShown() {
		tag = m.hint("newest first")
	} else if m.logsInMain() {
		tag = m.logsTag()
		if q := m.logSearchText(); q != "" {
			tag = q + "  " + tag
		}
	}
	out := framedPanel(m.mainTitle(name, w-6-lipgloss.Width(tag)), tag, m.paneKeys(focusMain, w), inner, w, h, border, lipgloss.NewStyle())
	out.hits = append(out.hits, hit{id: "pane:main", x: 0, y: 0, w: w, h: h})
	return out
}

// mainTitle is main's title, w cells at most: the Overview, or the host and the
// app that the page acts on. name is the style of what it names. Without a tab row
// it also says which of the other pages is on show.
func (m Model) mainTitle(name lipgloss.Style, w int) string {
	if m.dashboardShown() {
		title := m.icons.Overview + " Overview"
		if m.overviewFiltered() {
			title += " · filtered"
		}
		return name.Render(title)
	}
	if m.tab == tabOps {
		return name.Render(m.icons.Ops + " Operations")
	}
	host, app := m.selectedHost(), m.selectedApp()
	if m.hostShown() {
		host = m.pageHost
	}
	before, after := "", ""
	if m.tab == tabContainer {
		before, after = "LOGS  ", " / "+m.ctrName
	} else if _, ctr := m.logTarget(); m.tab == tabLogs && ctr != "" {
		after = " · " + m.icons.Container + " " + ctr
	} else if m.onePage() && m.tab != tabDetail {
		after = " · " + tabName(m.tab)
	}
	if app == "" || m.tab == tabHost {
		return name.Render(m.icons.Host + " " + oneLineText(m.titled(host)))
	}
	if m.appBusy(app) {
		after += " " + spinGlyph(m.spinFrame) + " working"
	}
	dim := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Dim)
	if p, ok := m.previewInfo(app); ok && m.tab != tabContainer {
		const note = "  preview"
		return m.previewTitle(p, name, dim, w-lipgloss.Width(note+after)) + dim.Render(note) + name.Render(after)
	}
	// The host is cut before the app.
	draft := ""
	if m.isDraft(app) && m.tab != tabContainer {
		draft = "  draft"
	}
	title := cutHost(m.hostName(host)+"/"+m.label(app), w-2-lipgloss.Width(before+draft+after))
	where := ""
	if i := strings.LastIndex(title, "/"); i >= 0 {
		where, title = title[:i]+" / ", title[i+1:]
	}
	return name.Render(before) + dim.Render(where) + name.Render(title) + dim.Render(draft) + name.Render(after)
}

// tabsShown reports whether main has a row of tabs.
func (m Model) tabsShown() bool { return !m.dashboardShown() && !m.onePage() }

// bodyRows is the main panel's body rows in a panel h rows high: what the borders,
// the blank row above the body and the tab row leave.
func (m Model) bodyRows(h int) int {
	h -= 3
	if m.tabsShown() {
		h--
	}
	return max(0, h)
}

// mainBody is the selected tab's body, one line per row, fitted to w. On the
// Overview it is its sections.
func (m Model) mainBody(st *model.AppStatus, w int) block {
	if lb, ok := m.lazyBodyOf(st, w); ok {
		return lb.all(w)
	}
	if m.dashboardShown() {
		return m.overviewBlock(w)
	}
	var lines []string
	switch m.tab {
	case tabDiff:
		lines = m.diffLines(st, w)
	case tabHost:
		lines = []string{m.hint("select a host in the sidebar")} // else lazyBodyOf has its page
	case tabOrphans:
		lines = m.orphanLines(w)
	case tabOps:
		return m.opsBlock(w)
	default:
		lines = []string{m.hint(m.noAppText())}
	}
	out := block{w: w, exact: true}
	for _, ln := range lines {
		out.lines = append(out.lines, fit(ln, w))
	}
	return out
}

// lazyBodyOf is the body as a lazyBody, for those that grow long (an app's page, a
// host's, Compose); ok is false for the others.
func (m Model) lazyBodyOf(st *model.AppStatus, w int) (lazyBody, bool) {
	if m.dashboardShown() {
		return lazyBody{}, false
	}
	switch m.tab {
	case tabDetail:
		if st != nil {
			return m.appPage(st, w).body, true
		}
	case tabHost:
		if m.hostShown() {
			return m.hostPage(m.pageHost, w).body, true
		}
	case tabCompose:
		return m.composeBody(st, w), true
	}
	return lazyBody{}, false
}

// mainBodyLen is the line count of mainBody, without drawing a long body.
func (m Model) mainBodyLen(st *model.AppStatus, w int) int {
	if lb, ok := m.lazyBodyOf(st, w); ok {
		return lb.len()
	}
	if m.dashboardShown() {
		return m.overviewLen()
	}
	return len(m.mainBody(st, w).lines)
}

// mainOffset is the tab body's scroll: it applies only to the app and tab it
// was set on, so selecting another one starts at the top. An app's and a
// host's page keep a place instead of a line (pageScroll).
func (m Model) mainOffset() int {
	if m.scrollsPage() {
		_, off, _ := m.pageWindow()
		return off
	}
	if m.mainScope != m.mainScopeKey() {
		return 0
	}
	return m.mainOff
}

// bodyOffset is the tab body's drawn scroll in a bodyH-row window. On the Ops
// tab it also keeps the selected row in the window, so a row that a new operation
// pushed past the window's end is drawn again; the Overview and Compose do the
// same.
func (m Model) bodyOffset(bodyH int) int {
	off := m.mainOffset()
	if m.dashboardShown() {
		return m.overviewOffset(off, bodyH)
	}
	if m.tab == tabOps {
		off = rowInWindow(off, m.opsTabCursor()+tableHead, bodyH)
	}
	if composeTab(m) {
		off = rowInWindow(off, m.composeHead()+m.composeCursor(), bodyH)
	}
	return off
}

// mainScopeKey names what the main panel shows, for the scroll reset. The
// dashboard has its own scope, so an app tab's offset does not carry over.
func (m Model) mainScopeKey() string {
	if m.dashboardShown() {
		if m.overviewFiltered() {
			return "dash|" + m.filterKey()
		}
		return "dash"
	}
	if m.hostShown() {
		return "host|" + m.pageHost // whichever row the sidebar is on
	}
	return fmt.Sprintf("%s|%s|%d", m.selectedHost(), m.selectedApp(), m.tab)
}

// scrollMain moves the tab body by d lines, clamped to its length. On the
// Activity and Ops tabs and the Overview the selected row stays inside the window.
func (m *Model) scrollMain(d int) {
	if m.scrollsPage() {
		m.scrollPage(d)
		return
	}
	if m.tabsShown() && m.tab == tabActivity {
		m.scrollActivity(d)
		return
	}
	if m.logsInMain() {
		m.scrollLogs(d)
		return
	}
	h := m.middleHeight()
	bodyH := m.bodyRows(h)
	n := m.mainBodyLen(m.currentApp(), m.bodyWidth())
	m.mainOff = scrollFit(scrollFit(m.bodyOffset(bodyH), n, bodyH)+d, n, bodyH)
	m.mainScope = m.mainScopeKey()
	if m.dashboardShown() {
		m.pinOverview(m.mainOff, bodyH)
		return
	}
	if composeTab(*m) {
		head := m.composeHead()
		m.cmpCur = clamp(clamp(head+m.composeCursor(), m.mainOff, m.mainOff+bodyH-1)-head, 0, max(0, len(m.composeText())-1))
	}
	if m.tab == tabOps {
		row := clamp(m.opsTabCursor()+tableHead, m.mainOff, m.mainOff+bodyH-1) - tableHead
		m.pinOps(row)
	}
}

// rowInWindow is the window start for a bodyH-row window that starts at off,
// moved the least that keeps row cur in it.
func rowInWindow(off, cur, bodyH int) int {
	switch {
	case cur < off:
		return cur
	case cur >= off+bodyH:
		return cur - bodyH + 1
	}
	return off
}

// scrollFit is an offset into an n-line body shown in h rows, clamped so the
// window never starts past the last line that fills it. A body that shrank
// after a scroll still shows its end.
func scrollFit(off, n, h int) int {
	return clamp(off, 0, max(0, n-h))
}

// tabChips are the main tabs: Detail, Diff with its pending count, Compose,
// Activity, Log and Host, and Ops, Orphans or Container while it is open. The active
// tab is a solid Accent chip.
func (m Model) tabChips(st *model.AppStatus) []barItem {
	rl := r(m.opts.Theme)
	diff := "Diff"
	if st != nil && countPending(st) > 0 {
		diff = fmt.Sprintf("Diff %d", countPending(st))
	}
	tabs := []barItem{
		{id: "tab:detail", icon: m.icons.Detail, label: "Detail"},
		{id: "tab:diff", icon: m.icons.Diff, label: diff},
		{id: "tab:compose", icon: m.icons.Compose, label: "Compose"},
		{id: "tab:activity", icon: m.icons.Events, label: "Activity"},
		{id: "tab:logs", icon: m.icons.Follow, label: "Log"},
		{id: "tab:host", icon: m.icons.Host, label: "Host"},
	}
	ids := []mainTab{tabDetail, tabDiff, tabCompose, tabActivity, tabLogs, tabHost}
	if m.tab == tabOps {
		tabs = append(tabs, barItem{id: "tab:ops", icon: m.icons.Ops, label: "Ops"})
		ids = append(ids, tabOps)
	}
	if m.tab == tabOrphans {
		tabs = append(tabs, barItem{id: "tab:orphans", icon: m.icons.Orphan, label: "Orphans"})
		ids = append(ids, tabOrphans)
	}
	if m.tab == tabContainer {
		tabs = append(tabs, barItem{id: "tab:container", icon: m.icons.Container, label: "Container"})
		ids = append(ids, tabContainer)
	}
	out := make([]barItem, 0, len(tabs))
	for i, it := range tabs {
		it.pad, it.bg, it.fg = 1, rl.Panel, rl.Soft
		if ids[i] == m.tab {
			it.bg, it.fg, it.bold, it.on = rl.Accent, rl.Bg, true, true
		}
		out = append(out, it)
	}
	return out
}

// disabledReason says why a key is off: no app is selected, or
// its app has a command in flight.
func (m Model) disabledReason() string {
	name := m.actionable()
	if name == "" {
		return "select an app in the sidebar first"
	}
	doing := "working on it"
	if st, ok := m.statusOf(name); ok && st.InFlight {
		if word := opDoing[st.InFlightAction]; word != "" {
			doing = word
		}
	}
	return name + ": seagull is " + doing + " now — wait for it to end"
}

// barItem is one chip of a bar row: an icon and a label on a solid background
// (fg text), padded pad cells each side.
type barItem struct {
	id, icon, label string
	bg, fg          color.Color
	bold, on        bool // on marks the active tab
	pad             int
}

// chip renders the item at a width tier: 0 icon and label, 1 label only,
// 2 icon only (an item without an icon keeps its label).
func (it barItem) chip(tier int) string {
	text := it.label
	switch {
	case tier == 0 && it.icon != "":
		text = it.icon + " " + it.label
	case tier == 2 && it.icon != "":
		text = it.icon
	}
	pad := strings.Repeat(" ", it.pad)
	style := lipgloss.NewStyle().Background(it.bg).Foreground(it.fg).Bold(it.bold)
	return style.Render(pad + text + pad)
}

// tabRow lays the main tabs in w cells. Wide screens use barRow; a narrow
// screen keeps each tab's icon and label and scrolls the row from the active
// tab (scrollRow).
//
// On a wide screen the full labelled row is drawn when it fits; else the
// active tab keeps its icon and label and the others go icon-only; when even
// that does not fit, the row scrolls like the narrow one.
func (m Model) tabRow(items []barItem, w int) (string, []hit) {
	mute := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Dim)
	if m.narrow() {
		return scrollRow(items, 1, w, mute)
	}
	tiers := make([]int, len(items))
	if rowWidth(items, tiers, 1) <= w {
		return tieredRow(items, tiers)
	}
	for i, it := range items {
		if !it.on {
			tiers[i] = 2
		}
	}
	if rowWidth(items, tiers, 1) <= w {
		return tieredRow(items, tiers)
	}
	return scrollRow(items, 1, w, mute)
}

// rowWidth is the cells items take at their tiers, gap cells apart.
func rowWidth(items []barItem, tiers []int, gap int) int {
	total := 0
	for i, it := range items {
		total += lipgloss.Width(it.chip(tiers[i]))
		if i > 0 {
			total += gap
		}
	}
	return total
}

// tieredRow lays the items at their own tiers, one cell apart, with one hit
// per item at its drawn columns.
func tieredRow(items []barItem, tiers []int) (string, []hit) {
	var row strings.Builder
	var hits []hit
	x := 0
	for i, it := range items {
		s := it.chip(tiers[i])
		if i > 0 {
			row.WriteString(" ")
			x++
		}
		hits = append(hits, hit{id: it.id, x: x, y: 0, w: lipgloss.Width(s), h: 1})
		row.WriteString(s)
		x += lipgloss.Width(s)
	}
	return row.String(), hits
}

// barRow lays the items left to right, one cell apart, in the fullest form
// that fits w (icon and label, then label, then icon). It returns the row and
// one hit per item at the columns it is drawn in.
func barRow(items []barItem, w int) (string, []hit) {
	var tiers []int
	for tier := range 3 {
		tiers = slices.Repeat([]int{tier}, len(items))
		if rowWidth(items, tiers, 1) <= w {
			break
		}
	}
	return tieredRow(items, tiers)
}

// eventsPanel: the all-environments tail in a rounded panel. The title
// names the scope and total; tail (OK) or paused (Warn) sits at the right of
// the top border. Rows are the panel's inner height; ev: hits sit on them.
func (m Model) eventsPanel(w, h int) block {
	if h <= 0 {
		return block{w: w}
	}
	rl := r(m.opts.Theme)
	bs, ts := panelStyles(rl, m.focus == focusEvents)
	tag := lipgloss.NewStyle().Foreground(rl.OK).Render("tail")
	if m.evPaused {
		tag = lipgloss.NewStyle().Foreground(rl.Warn).Render("paused")
	}
	scope, total := "all", m.snap.EventTotal
	if m.screen != "" {
		scope, total = m.screen, len(m.visibleEvents())
	}
	title := fmt.Sprintf("%s EVENTS · %s · %d", m.icons.Events, scope, total)
	top := block{w: w, lines: []string{borderRow("╭", "╮", title, tag, w, bs, ts)}}
	bottom := block{w: w, lines: []string{borderRow("╰", "╯", "", m.paneKeys(focusEvents, w), w, bs, bs)}}
	out := vstack(top, panelRows(m.viewEvents(w-4, max(0, h-2)), w, max(0, h-2), bs), bottom)
	out.hits = append(out.hits, hit{id: "pane:events", x: 0, y: 0, w: w, h: h})
	out.lines = clampLines(out.lines, h)
	out.hits = clampHits(out.hits, h)
	return out
}

// clampHits drops hits below the visible height (ghost hits over other
// panels would steal wheel events).
func clampHits(hits []hit, h int) []hit {
	var out []hit
	for _, hh := range hits {
		if hh.y < h {
			out = append(out, hh)
		}
	}
	return out
}

// footerBlock: the screen's footer, the keys that act on the whole screen.
func (m Model) footerBlock(w int) block {
	return m.hintBar(w, m.footerHints())
}

// hintBar: centered key hints, fitted (fitHints) with at least two cells of
// margin on each side. Those with a hit id take clicks: the palette has every command, so
// the mouse reaches them all.
func (m Model) hintBar(w int, hints []footerHint) block {
	rl := r(m.opts.Theme)
	hints = fitHints(rl, hints, w-4, hintGap)
	line := lipgloss.PlaceHorizontal(w, lipgloss.Center, hintLine(rl, hints, hintGap))
	bar := oneLineBar(w, line, "", m.sty().bar)
	plain := ansi.Strip(line)
	x := lipgloss.Width(plain) - lipgloss.Width(strings.TrimLeft(plain, " "))
	for _, h := range hints {
		hw := lipgloss.Width(hintText(rl, h))
		if h.hit != "" {
			bar.hits = append(bar.hits, hit{id: h.hit, x: x, y: 0, w: hw, h: 1})
		}
		x += hw + len(hintGap)
	}
	return bar
}

// hintGap is the space between two key hints of the key bar and of a dialog, paneGap that
// of a pane: APPS is narrow.
const (
	hintGap = "   "
	paneGap = "  "
)

// hintText is one key hint: bold accent key and soft label.
func hintText(rl roles, h footerHint) string {
	return lipgloss.NewStyle().Bold(true).Foreground(rl.Accent).Render(h.key) +
		" " + lipgloss.NewStyle().Foreground(rl.Soft).Render(h.label)
}

// hintLine is the hints on one line, gap between them.
func hintLine(rl roles, hints []footerHint, gap string) string {
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = hintText(rl, h)
	}
	return strings.Join(parts, gap)
}

// fitHints are the hints that fit w cells: the lowest-priority ones go first,
// the always-kept ones (prioAlways) stay.
func fitHints(rl roles, hints []footerHint, w int, gap string) []footerHint {
	for lipgloss.Width(hintLine(rl, hints, gap)) > w {
		drop := -1
		for i, h := range hints {
			if h.prio < prioAlways && (drop < 0 || h.prio < hints[drop].prio) {
				drop = i
			}
		}
		if drop < 0 {
			break
		}
		hints = append(hints[:drop], hints[drop+1:]...)
	}
	return hints
}
