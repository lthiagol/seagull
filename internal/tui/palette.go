package tui

import (
	"cmp"
	"image/color"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/theme"
)

// The palette (ctrl+p or :): a dialog that goes to an app or a host, or runs a
// command. Its rows are in groups; the query ranks the rows in each and the groups by
// their best row. The commands come from the shortcut table, so a row runs what its key
// runs. Those of the selected app act on the one that was selected when it opened.

// paletteState is the open palette: the query, the cursor and the first line shown.
// The cursor is anchored by the id of its row: an update that moves rows moves it with
// its row, and when that row goes the cursor is on none until a key moves it.
type paletteState struct {
	query string
	// settled is set at the end of the message that opened it (settlePalette). app is
	// the selected app then, and tall the lines of the whole list, which keep the
	// dialog's height while the query changes.
	settled bool
	app     string
	tall    int

	anchor string
	label  string // the anchored row's
	onApp  bool   // it acts on app
	cur    int    // its last index
	off    int
}

// paletteList is the most lines of the list.
const paletteList = 24

// paletteGroup is a group of rows, in the order the groups of equal rank have.
type paletteGroup int

const (
	palGo paletteGroup = iota
	palOn
	palNew
	palSeagull
	palScreen
	palGroups
)

// paletteItem is one row. label and state are what it shows and the query matches.
type paletteItem struct {
	id           string // stable: it anchors the cursor
	group        paletteGroup
	label, state string
	key          string // the key that does the same from here, "" for none
	only         string // tells it from a row of the same name where there is no state column
	mark         string
	markColor    color.Color
	onApp        bool // it acts on the selected app
	run          func(*Model) tea.Cmd
}

// paletteRow is one matched item and the label runes the query matched.
type paletteRow struct {
	item  paletteItem
	hits  []int
	score int
}

// paletteApp is the app that the keys act on now: actionable, or the app of the
// sidebar's row where only its own keys work. "" for none.
func (m Model) paletteApp() string {
	if m.docker {
		return ""
	}
	if app := m.actionable(); app != "" {
		return app
	}
	if m.focus != focusEvents && onAppRow(m) {
		return m.rowApp()
	}
	return ""
}

// onPage is m with main focused when a panel beside or below an app's page is: the
// keys of the app are for all of the page.
func (m Model) onPage() Model {
	if m.focus != focusSidebar && !m.docker && !m.dashboardShown() && !m.hostShown() {
		m.focus = focusMain
	}
	return m
}

// keyActs reports whether s runs now, with the panel in focus, and does more than say
// why it cannot.
func (m Model) keyActs(s *shortcut) bool {
	if !s.handles(m.focus) || s.enabled != nil && !s.enabled(m) || s.works != nil && !s.works(m) {
		return false
	}
	return s.run == nil || !m.docker || m.dockKeyRuns(s.id)
}

// paletteTarget is the app the rows act on: the one that was selected when the palette
// opened, "" once it is not any more.
func (m Model) paletteTarget() string {
	app := m.onPage().paletteApp()
	if m.palette != nil && m.palette.settled && m.palette.app != app {
		return ""
	}
	if _, ok := m.statusOf(app); !ok {
		return ""
	}
	return app
}

// paletteItems lists every row, group by group. Over the Docker view only the
// commands that run there are listed, and going to an app or a host leaves it.
func (m Model) paletteItems() []paletteItem {
	out := append(m.goItems(), m.commandItems()...)
	slices.SortStableFunc(out, func(a, b paletteItem) int { return cmp.Compare(a.group, b.group) })
	return out
}

// goItems are the apps, the drafts, the previews and the hosts.
func (m Model) goItems() []paletteItem {
	rl := r(m.opts.Theme)
	st := newOvStyles(rl)
	var out []paletteItem
	down, seen := map[string]bool{}, map[string]bool{}
	for _, h := range m.snap.Hosts {
		down[h.Name] = m.hostDown(h)
	}
	for i := range m.snap.Apps {
		a := &m.snap.Apps[i]
		if seen[a.App] {
			continue
		}
		seen[a.App] = true
		c, icon, words := m.syncWords(st, a, down[a.Host])
		if !down[a.Host] && a.Health == model.HealthDegraded {
			words += ", degraded"
		}
		if len(a.Updates) > 0 {
			words += ", newer image"
		}
		name, host := m.label(a.App), visible(m.hostName(a.Host))
		only := host
		if p, ok := m.previewInfo(a.App); ok {
			name, only = p.Branch, visible(m.label(p.App))+" · "+host
			words += ", preview of " + visible(m.label(p.App))
		} else if m.isDraft(a.App) {
			words += ", draft"
		}
		app := a.App
		out = append(out, paletteItem{id: "app:" + app, group: palGo, label: visible(name), state: host + " · " + words, only: only,
			mark: icon, markColor: c.GetForeground(),
			run: func(m *Model) tea.Cmd {
				m.leaveDocker()
				m.openApp(app, tabDetail)
				return nil
			}})
	}
	for _, h := range m.snap.Hosts {
		host := h.Name
		mark, c, state := "●", rl.OK, "host · connected"
		if down[host] {
			mark, c, state = "○", rl.Danger, "host · "+m.downState(host)
		}
		out = append(out, paletteItem{id: "host:" + host, group: palGo, label: visible(m.hostName(host)), state: state, only: "host",
			mark: mark, markColor: c,
			run: func(m *Model) tea.Cmd {
				m.leaveDocker()
				m.openHostPage(host)
				return nil
			}})
	}
	return out
}

// paletteGroupOf is the palette's group of a shortcut.
func paletteGroupOf(s *shortcut) paletteGroup {
	switch {
	case s.id == "git-interval":
		return palSeagull // it is every app's too
	case s.group == groupNew:
		return palNew
	case s.app:
		return palOn
	case s.group == groupScreen:
		return palScreen
	}
	return palSeagull
}

// commandItems are the titled shortcuts that work now, on the selected app or in APPS or
// main, and the commands that have no key: the screens, the last message and the look.
func (m Model) commandItems() []paletteItem {
	rl := r(m.opts.Theme)
	app := m.paletteTarget()
	apps, page := m, m.onPage()
	if !m.docker {
		apps.focus = focusSidebar
	}
	var out []paletteItem
	add := func(it paletteItem) {
		it.mark, it.markColor = "·", rl.Dim
		it.label, it.state = visible(it.label), visible(it.state)
		out = append(out, it)
	}
	for i := range keymap {
		s := &keymap[i]
		if s.title == "" || s.app && app == "" || !page.keyActs(s) && (s.app || !apps.keyActs(s)) {
			continue
		}
		it := paletteItem{id: "cmd:" + s.id + ":" + s.keys[0], group: paletteGroupOf(s), label: s.title, state: m.commandState(s.id, app), onApp: s.app, run: s.run}
		if m.shortcutFor(s.keys[0]) == s {
			it.key = s.keys[0]
		}
		add(it)
	}
	for _, id := range m.screenIDs()[1:] {
		screen, state := id, ""
		if m.screen == id {
			state = "on now"
		}
		add(paletteItem{id: "screen:" + id, group: palSeagull, label: "Show only " + id, state: state, run: func(m *Model) tea.Cmd {
			m.leaveDocker()
			m.setScreen(screen)
			return nil
		}})
	}
	if m.msg != "" {
		add(paletteItem{id: "message", group: palSeagull, label: "Read the last message", state: ansi.Strip(m.msg),
			run: func(m *Model) tea.Cmd { m.openMessage(); return nil }})
	}
	add(paletteItem{id: "serious", group: palScreen, label: "Turn serious mode on or off", state: onOff(m.opts.Serious), run: func(m *Model) tea.Cmd {
		m.opts.Serious = !m.opts.Serious
		m.setMsg("serious mode "+onOff(m.opts.Serious), false)
		return nil
	}})
	for _, name := range theme.Names() {
		flavor, state := name, ""
		if name == m.opts.Theme {
			state = "on now"
		}
		add(paletteItem{id: "theme:" + name, group: palScreen, label: "Use theme " + name, state: state, run: func(m *Model) tea.Cmd {
			m.opts.Theme = flavor
			m.setMsg("theme "+flavor, false)
			return nil
		}})
	}
	return out
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// commandState is what the snapshot says of what a command changes, "" for nothing.
func (m Model) commandState(id, app string) string {
	st, _ := m.statusOf(app)
	switch id {
	case "autosync", "draft-autosync":
		return onOff(st != nil && st.AutoSync)
	case "pause":
		if m.isPaused(app) {
			return "paused"
		}
	case "draft-from-app", "preview-new":
		return "of " + m.titled(app)
	case "git-interval":
		if every := m.gitEvery(st); st.Interval != "" {
			return m.label(app) + ": " + every
		} else if every != "" {
			return m.hostName(st.Host) + ": " + every
		}
	case "orphans":
		switch {
		case m.orphansBusy:
			return "scanning"
		case m.orphansRead:
			return strconv.Itoa(len(m.orphans)) + " found"
		}
	case "updates":
		n := 0
		for i := range m.snap.Apps {
			n += len(m.snap.Apps[i].Updates)
		}
		if n > 0 {
			return plural(n, "newer image")
		}
	case "status-filter":
		return statusName(m.status)
	case "theme":
		return m.opts.Theme
	case "mouse":
		return onOff(m.mouseOn)
	}
	return ""
}

// paletteMatch ranks an item for the query: a match in its name first, by its fuzzy
// score, then one of every word of the query somewhere in its name and state.
func paletteMatch(q string, it paletteItem) (paletteRow, bool) {
	row := paletteRow{item: it}
	if q == "" {
		return row, true
	}
	if score, idx, ok := fuzzyMatch(q, it.label); ok {
		row.score, row.hits = fuzzyPrefix+score, idx
		return row, true
	}
	text := strings.ToLower(it.label + " " + it.state)
	for _, word := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(text, word) {
			return row, false
		}
	}
	return row, true
}

// paletteRows is the rows the query matches, in the order shown: the group with the best
// match first and the best match first in it. With no query the selected app's
// commands come first.
func (m Model) paletteRows() []paletteRow {
	q := ""
	if m.palette != nil {
		q = strings.TrimSpace(m.palette.query)
	}
	var rows []paletteRow
	var best [palGroups]int
	for _, it := range m.paletteItems() {
		if row, ok := paletteMatch(q, it); ok {
			rows = append(rows, row)
			best[it.group] = max(best[it.group], row.score)
		}
	}
	if q == "" {
		best[palOn] = 1
	}
	slices.SortStableFunc(rows, func(a, b paletteRow) int {
		return cmp.Or(cmp.Compare(best[b.item.group], best[a.item.group]), cmp.Compare(a.item.group, b.item.group), cmp.Compare(b.score, a.score))
	})
	return rows
}

// paletteLine is a line of the list: a row, or with row -1 a group's name or a blank.
type paletteLine struct {
	head string
	row  int
}

// paletteLines lays the rows out under the names of their groups.
func (m Model) paletteLines(rows []paletteRow) []paletteLine {
	var out []paletteLine
	for i, row := range rows {
		if g := row.item.group; i == 0 || rows[i-1].item.group != g {
			if i > 0 {
				out = append(out, paletteLine{row: -1})
			}
			out = append(out, paletteLine{head: m.paletteHeading(g), row: -1})
		}
		out = append(out, paletteLine{row: i})
	}
	return out
}

func (m Model) paletteHeading(g paletteGroup) string {
	switch g {
	case palGo:
		return "GO TO"
	case palOn:
		return "ON " + visible(m.titled(m.paletteTarget())) + ", THE SELECTED APP"
	case palNew:
		return "NEW"
	case palSeagull:
		return "SEAGULL"
	}
	return "SCREEN"
}

// paletteHead is the rows above the list: the field, and a blank one.
func (m Model) paletteHead() *modalBody {
	rl := r(m.opts.Theme)
	mb := m.dialogBody(paletteW, "Go to or run")
	prompt := lipgloss.NewStyle().Bold(true).Foreground(rl.Accent).Render("› ")
	mb.row(prompt + valueCells(rl, mb.w-2, true, func(seg lipgloss.Style, w int) string {
		return inputCells(rl, seg, visible(m.palette.query), "", true, w)
	}))
	mb.gap()
	return mb
}

// paletteShown is the lines the list has: those it opened with, up to paletteList and as
// far as the screen has room.
func (m Model) paletteShown() int {
	return clamp(m.palette.tall, 1, min(paletteList, m.listRoom(m.paletteHead())))
}

// paletteOffset is the first line shown: the last one, moved the least that shows the
// cursor's row, the first of a group with the group's name.
func (m Model) paletteOffset(lines []paletteLine, cur, shown int) int {
	off := m.palette.off
	if y := slices.IndexFunc(lines, func(l paletteLine) bool { return l.row == cur }); cur >= 0 && y >= 0 {
		if y > 0 && lines[y-1].head != "" {
			off = rowInWindow(off, y-1, shown)
		}
		off = rowInWindow(off, y, shown)
	}
	return scrollFit(off, len(lines), shown)
}

// paletteCursor is the matched row the cursor is on, -1 when it is not listed.
func (m Model) paletteCursor(rows []paletteRow) int {
	return slices.IndexFunc(rows, func(row paletteRow) bool { return row.item.id == m.palette.anchor })
}

// paletteSelect puts the cursor on row i of rows, anchors it there and scrolls to it.
func (m *Model) paletteSelect(rows []paletteRow, i int) {
	ps, it := *m.palette, rows[i].item
	ps.cur, ps.anchor, ps.label, ps.onApp = i, it.id, it.label, it.onApp
	m.palette = &ps
	ps.off = m.paletteOffset(m.paletteLines(rows), i, m.paletteShown())
}

// openPalette opens the palette with an empty query. settlePalette, at the end of this
// Update, does the rest: the keymap's run closures reach this function, so it may not
// reach the keymap, and the selection may still settle.
func (m *Model) openPalette() {
	m.palette = &paletteState{}
}

// settlePalette runs after every message. It fixes the app and the height of a palette
// that just opened, with the cursor on the first row, and keeps the cursor on its row.
// Where nothing matched, the first row that comes gets the cursor.
func (m *Model) settlePalette() {
	if m.palette == nil {
		return
	}
	i := 0
	if !m.palette.settled {
		ps := *m.palette
		ps.settled, ps.app = true, m.onPage().paletteApp()
		m.palette = &ps
		ps.tall = len(m.paletteLines(m.paletteRows()))
	} else if m.palette.anchor != "" {
		i = m.paletteCursor(m.paletteRows())
	}
	if rows := m.paletteRows(); i >= 0 && i < len(rows) {
		m.paletteSelect(rows, i)
	}
}

// paletteMove moves the cursor by d matched rows, kept in range. From none it takes the
// row at its old place.
func (m *Model) paletteMove(d int) {
	rows := m.paletteRows()
	if len(rows) == 0 {
		return
	}
	to := m.palette.cur
	if i := m.paletteCursor(rows); i >= 0 {
		to = i + d
	}
	m.paletteSelect(rows, clamp(to, 0, len(rows)-1))
}

// setPaletteQuery replaces the query; the matches change, so the cursor goes back to the
// top.
func (m *Model) setPaletteQuery(q string) {
	ps := *m.palette
	ps.query, ps.anchor, ps.cur, ps.off = q, "", 0, 0
	m.palette = &ps
	if rows := m.paletteRows(); len(rows) > 0 {
		m.paletteSelect(rows, 0)
	}
}

// runPalette closes the palette and runs matched row i, for enter and for a click.
func (m Model) runPalette(i int) (Model, tea.Cmd) {
	rows := m.paletteRows()
	if i < 0 || i >= len(rows) {
		return m, nil
	}
	run := rows[i].item.run
	m.palette = nil
	m.holdEnter()
	cmd := run(&m)
	return m, cmd
}

// enterPalette runs the cursor's row. One that went since the last key runs nothing, and
// a message says so.
func (m Model) enterPalette() (Model, tea.Cmd) {
	ps := m.palette
	if i := m.paletteCursor(m.paletteRows()); i >= 0 || ps.anchor == "" {
		return m.runPalette(i)
	}
	text := ps.label + " cannot run now: nothing was run"
	if ps.onApp && m.paletteTarget() == "" {
		text = m.label(ps.app) + " is not the selected app any more: nothing was run"
	}
	m.palette = nil
	m.holdEnter()
	m.setMsg(text, true)
	return m, nil
}

// handlePaletteKey: esc closes; enter runs the cursor's row; up/down (ctrl+p, ctrl+n)
// move; typing edits the query. Other keys do nothing.
func (m Model) handlePaletteKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch key := msg.String(); key {
	case "esc":
		m.palette = nil
	case "enter":
		return m.enterPalette()
	case "up", "ctrl+p":
		m.paletteMove(-1)
	case "down", "ctrl+n":
		m.paletteMove(1)
	case "pgup":
		m.paletteMove(-m.paletteShown())
	case "pgdown":
		m.paletteMove(m.paletteShown())
	default:
		if q := editText(m.palette.query, msg); q != m.palette.query {
			m.setPaletteQuery(q)
		}
	}
	return m, nil
}

// resetFilters clears the APPS text and status filters, so a palette jump
// lands on a row that is shown.
func (m *Model) resetFilters() {
	m.filter.Reset()
	m.filter.Blur()
	m.status = ""
}

// The columns of a palette row, in cells.
const (
	palNameW  = 34 // a name and the gap after it
	palStateW = 18 // the state column's least width: with less it is left out
	palKeyW   = 4  // the key, and the blank cells at its sides
)

// paletteDialog is the palette: the field, then the list in a window of paletteShown
// lines. The border counts the rows when some are not shown.
func (m Model) paletteDialog() dialog {
	rl := r(m.opts.Theme)
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	mb := m.paletteHead()
	rows := m.paletteRows()
	lines, cur, shown := m.paletteLines(rows), m.paletteCursor(rows), m.paletteShown()
	names := map[string]int{}
	for _, row := range rows {
		names[row.item.label]++
	}
	off := m.paletteOffset(lines, cur, shown)
	first, last := -1, -1
	for y := off; y < off+shown; y++ {
		switch {
		case len(rows) == 0 && y == 0:
			mb.row(dim.Render("nothing matches"))
		case y >= len(lines) || lines[y].row < 0 && lines[y].head == "":
			mb.add(blank(mb.w, 1))
		case lines[y].row < 0:
			mb.row(dim.Render(lines[y].head))
		default:
			i := lines[y].row
			if last = i; first < 0 {
				first = i
			}
			mb.add(block{w: mb.w, lines: []string{m.paletteRowLine(rows[i], names[rows[i].item.label] > 1, i == cur, mb.w)},
				hits: []hit{{id: "palette:" + strconv.Itoa(i), x: 0, y: 0, w: mb.w, h: 1}}})
		}
	}
	d := dialog{body: mb, keys: [][2]string{{"↑/↓", "move"}, {"enter", "run"}, {"esc", "close"}}}
	if keysWidth(d.keys) > mb.w {
		d.keys = d.keys[1:] // what enter does says more than how to move
	}
	if first >= 0 && len(lines) > shown {
		d.tag = m.rangeTag(first, last+1, len(rows))
	}
	return d
}

// paletteRowLine is one row, w cells wide: the cursor, the mark, the name with the
// matched runes in Accent, the state and the key. Where there is no room for the state a
// name that another row has too (twice) says which one it is.
func (m Model) paletteRowLine(row paletteRow, twice, selected bool, w int) string {
	rl := r(m.opts.Theme)
	seg, cur := lipgloss.NewStyle(), "  "
	if selected {
		seg, cur = seg.Background(rl.Panel), m.icons.Sel+" "
	}
	it := row.item
	head := seg.Foreground(rl.Accent).Render(cur) + seg.Foreground(it.markColor).Render(it.mark) + seg.Render(" ")
	headW := lipgloss.Width(head)
	nameW, stateW := palNameW, w-headW-palNameW-palKeyW
	if stateW < palStateW {
		nameW, stateW = max(1, w-headW-palKeyW), 0
	}

	marked := make(map[int]bool, len(row.hits))
	for _, i := range row.hits {
		marked[i] = true
	}
	var label strings.Builder
	for i, c := range []rune(it.label) {
		st := seg.Foreground(rl.Text).Bold(selected)
		if marked[i] {
			st = seg.Foreground(rl.Accent).Bold(true)
		}
		label.WriteString(st.Render(string(c)))
	}
	name, only := label.String(), ""
	if stateW == 0 && twice && it.only != "" {
		only = ansi.Truncate("  "+it.only, max(0, nameW-2), "…")
	}
	name = ansi.Truncate(name, max(1, nameW-1-lipgloss.Width(only)), "…") + seg.Foreground(rl.Soft).Render(only)

	out := head + cellFill(name, nameW, seg)
	if stateW > 0 {
		out += cellFill(seg.Foreground(rl.Soft).Render(ansi.Truncate(it.state, stateW-1, "…")), stateW, seg)
	}
	return cellFill(out+seg.Foreground(rl.Accent).Render(it.key), w, seg)
}
