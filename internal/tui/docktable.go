package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The tables of the Docker view: the containers, images, volumes or networks of every
// host in one table, and under the containers what no container uses. One cursor moves
// over the rows of both.

type dockKind int

const (
	dkContainer dockKind = iota
	dkImage
	dkVolume
	dkNetwork
	dockKinds // how many there are
)

// dockKindNames are the tabs, as a host's page names its DOCKER rows too.
var dockKindNames = [dockKinds]string{"Containers", "Images", "Volumes", "Networks"}

// dockRow is a row: the item idx of its kind in inv, or a note above a host's items, or
// in their place, that says why they are old or not there.
type dockRow struct {
	id     string
	kind   dockKind
	host   string
	unused bool // a row of NOT USED BY ANY CONTAINER
	inv    *model.HostInventory
	idx    int
	note   string
	failed bool // the note is an error
}

// name is the item's name as the tables show it.
func (row dockRow) name() string {
	switch row.kind {
	case dkImage:
		return dockImageName(row.inv.Images[row.idx])
	case dkVolume:
		return row.inv.Volumes[row.idx].Name
	case dkNetwork:
		return row.inv.Networks[row.idx].Name
	}
	return row.inv.Containers[row.idx].Name
}

// created is when a volume or a network was made, zero when that is not known.
func (row dockRow) created() time.Time {
	switch row.kind {
	case dkVolume:
		return row.inv.Volumes[row.idx].Created
	case dkNetwork:
		return row.inv.Networks[row.idx].Created
	}
	return time.Time{}
}

// unusedItem reports whether no container uses the item.
func (row dockRow) unusedItem() bool {
	switch row.kind {
	case dkImage:
		return row.inv.Images[row.idx].Unused
	case dkVolume:
		return row.inv.Volumes[row.idx].Unused
	case dkNetwork:
		return row.inv.Networks[row.idx].Unused
	}
	return false
}

// dockList are the rows of a kind: the first main ones are its table, the others NOT
// USED BY ANY CONTAINER. need and under are the widest cells of each table.
type dockList struct {
	rows        []dockRow
	main        int
	need, under []int
	dated       bool // a volume or network tells when it was made; an older daemon's do not
}

// dockCache holds the lists of every kind, built once per change of what they are made
// of (dockCacheKey).
type dockCache struct {
	ok     bool
	key    dockCacheKey
	kinds  [dockKinds]dockList
	counts [dockKinds]int
}

type dockCacheKey struct {
	snapGen, reads int
	hosts          *model.HostPill
	nHosts         int
	apps           *model.AppStatus
	nApps          int
	hide           bool
	query          string
}

// dockLists are the lists as the search and the filter leave them. They are shared:
// callers must not change them.
func (m Model) dockLists() *dockCache {
	d := m.dock
	key := dockCacheKey{snapGen: m.snapGen, reads: d.reads, hosts: first(m.snap.Hosts), nHosts: len(m.snap.Hosts),
		apps: first(m.snap.Apps), nApps: len(m.snap.Apps), hide: d.hide, query: d.query}
	if !d.lists.ok || d.lists.key != key {
		d.lists = m.buildDockLists()
		d.lists.ok, d.lists.key = true, key
	}
	return &d.lists
}

func (m Model) dockList(kind dockKind) dockList { return m.dockLists().kinds[kind] }

func (m Model) buildDockLists() dockCache {
	var out dockCache
	var unused []dockRow
	q := strings.ToLower(strings.TrimSpace(m.dock.query))
	for _, h := range m.snap.Hosts {
		if why := m.dockerNote(h.Name); why != "" {
			st := m.dock.hosts[h.Name]
			row := dockRow{id: "note\x00" + h.Name, host: h.Name, note: why, failed: st != nil && st.err != ""}
			for k := range out.kinds {
				row.kind = dockKind(k)
				out.kinds[k].rows = append(out.kinds[k].rows, row)
			}
			if st == nil || !st.loaded {
				continue
			}
		}
		inv := &m.dock.hosts[h.Name].inv
		managed := func(dockRow) bool { return false }
		if m.dock.hide {
			managed = m.dockManagedItems(h.Name, inv)
		}
		seen := map[string]int{} // two networks can have one name
		add := func(kind dockKind, i int, key string) {
			row := dockRow{kind: kind, host: h.Name, inv: inv, idx: i}
			if managed(row) || !row.holds(q) {
				return
			}
			row.id = strconv.Itoa(int(kind)) + "\x00" + h.Name + "\x00" + key
			if kind == dkNetwork {
				if seen[key]++; seen[key] > 1 {
					row.id += "\x00" + strconv.Itoa(seen[key])
				}
			}
			l := &out.kinds[kind]
			l.rows = append(l.rows, row)
			l.dated = l.dated || !row.created().IsZero()
			out.counts[kind]++
			if row.unusedItem() {
				row.unused, row.id = true, "unused\x00"+row.id
				unused = append(unused, row)
			}
		}
		for i := range inv.Containers {
			add(dkContainer, i, inv.Containers[i].ID)
		}
		for i := range inv.Images {
			add(dkImage, i, inv.Images[i].ID)
		}
		for i := range inv.Volumes {
			add(dkVolume, i, inv.Volumes[i].Name)
		}
		for i := range inv.Networks {
			add(dkNetwork, i, inv.Networks[i].Name)
		}
	}
	widest := func(rows []dockRow) []int {
		var need []int
		for _, row := range rows {
			if row.note != "" {
				need = widen(need, 0, m.hostName(row.host))
				continue
			}
			for i, s := range m.dockCells(row) {
				need = widen(need, i, s)
			}
		}
		return need
	}
	for k := range out.kinds {
		l := &out.kinds[k]
		l.main, l.need = len(l.rows), widest(l.rows)
	}
	l := &out.kinds[dkContainer]
	l.rows, l.under = append(l.rows, unused...), widest(unused)
	return out
}

// widen makes need[i] at least the width of s.
func widen(need []int, i int, s string) []int {
	for len(need) <= i {
		need = append(need, 0)
	}
	if len(s) > need[i] { // the bytes are never fewer than the cells
		need[i] = max(need[i], ansi.StringWidth(oneLineText(s)))
	}
	return need
}

// holds reports whether the row passes the search q (lower case): it is in the item's
// name, its owner or its image.
func (row dockRow) holds(q string) bool {
	if q == "" {
		return true
	}
	var in []string
	switch row.kind {
	case dkContainer:
		c := row.inv.Containers[row.idx]
		in = []string{c.Name, dockOwner(c), c.Image}
	case dkImage:
		in = append([]string{row.name()}, row.inv.Images[row.idx].Tags...)
	case dkVolume:
		in = []string{row.name(), row.inv.Volumes[row.idx].Project}
	case dkNetwork:
		in = []string{row.name(), row.inv.Networks[row.idx].Project}
	}
	return slices.ContainsFunc(in, func(s string) bool { return strings.Contains(strings.ToLower(s), q) })
}

// dockManagedItems reports which items of a host seagull manages: the containers of its
// apps, drafts and previews, the volumes and networks of their projects, and what only
// those containers use.
func (m Model) dockManagedItems(host string, inv *model.HostInventory) func(dockRow) bool {
	projects, containers := map[string]bool{}, map[string]bool{}
	for i := range m.snap.Apps {
		if st := &m.snap.Apps[i]; st.Host == host {
			projects[m.label(projectName(st))] = true
		}
	}
	for _, c := range inv.Containers {
		if dockManaged(c.Owner) {
			containers[c.Name] = true
			if c.Project != "" {
				projects[c.Project] = true
			}
		}
	}
	only := func(users []string) bool {
		return len(users) > 0 && !slices.ContainsFunc(users, func(name string) bool { return !containers[name] })
	}
	return func(row dockRow) bool {
		switch row.kind {
		case dkImage:
			return only(inv.Images[row.idx].UsedBy)
		case dkVolume:
			v := inv.Volumes[row.idx]
			return projects[v.Project] || only(v.UsedBy)
		case dkNetwork:
			n := inv.Networks[row.idx]
			return !n.Builtin && (projects[n.Project] || only(n.UsedBy))
		}
		return dockManaged(inv.Containers[row.idx].Owner)
	}
}

// ---- cursor --------------------------------------------------------------

// dockCursor is the selected row of the kind on show, -1 when there is none.
func (m Model) dockCursor() int { return m.dockCursorOf(m.dock.kind) }

// dockCursorOf is the selected row of a kind, a note as well as an item. When its row is
// gone the next one has it, on the same host if that has one. A host that failed or has
// not answered keeps what it had, so nothing of it is gone.
func (m Model) dockCursorOf(kind dockKind) int {
	rows, at := m.dockList(kind).rows, m.dock.at[kind]
	if at.id == "" { // the first row, but for the error of a host with no list
		return max(min(0, len(rows)-1), slices.IndexFunc(rows, func(row dockRow) bool { return row.note == "" || !row.failed }))
	}
	if i := slices.IndexFunc(rows, func(row dockRow) bool { return row.id == at.id }); i >= 0 {
		return i
	}
	for _, ok := range []func(dockRow) bool{
		func(row dockRow) bool { return row.host == at.host && row.note == "" && row.unused == at.unused },
		func(row dockRow) bool { return row.host == at.host && row.note == "" },
		func(row dockRow) bool { return row.host == at.host },
		func(dockRow) bool { return true },
	} {
		if i := nearRow(rows, at.idx, ok); i >= 0 {
			return i
		}
	}
	return -1
}

// nearRow is the row nearest to i that is ok, those after it first, -1 for none.
func nearRow(rows []dockRow, i int, ok func(dockRow) bool) int {
	i = clamp(i, 0, len(rows))
	if j := slices.IndexFunc(rows[i:], ok); j >= 0 {
		return i + j
	}
	for j := i - 1; j >= 0; j-- {
		if ok(rows[j]) {
			return j
		}
	}
	return -1
}

// dockCursorRow is the row under the cursor.
func (m Model) dockCursorRow() (dockRow, bool) {
	if !m.docker {
		return dockRow{}, false
	}
	if i := m.dockCursor(); i >= 0 {
		return m.dockList(m.dock.kind).rows[i], true
	}
	return dockRow{}, false
}

// dockSelected is the row under the cursor, if it is an item.
func (m Model) dockSelected() (dockRow, bool) {
	if row, ok := m.dockCursorRow(); ok && row.note == "" {
		return row, true
	}
	return dockRow{}, false
}

// dockContainer is the row under the cursor, if it is a container.
func (m Model) dockContainer() (dockRow, bool) {
	row, ok := m.dockSelected()
	return row, ok && row.kind == dkContainer
}

// dockSetCursor selects row i and scrolls the least that shows it, the first row of a
// table with its title and heads.
func (m *Model) dockSetCursor(i int) {
	m.dockPin(m.dock.kind, i)
	m.dock.at[m.dock.kind].off = m.dockOffset()
}

// dockPin gives the cursor of a kind the identity of row i.
func (m *Model) dockPin(kind dockKind, i int) {
	row, at := m.dockList(kind).rows[i], &m.dock.at[kind]
	at.id, at.host, at.unused, at.idx = row.id, row.host, row.unused, i
}

// dockMove moves the cursor by d rows. The notes are rows too, so that each can be read.
func (m *Model) dockMove(d int) {
	i := m.dockCursor()
	if i < 0 {
		return
	}
	m.dock.asked = false
	m.dockSetCursor(clamp(i+d, 0, len(m.dockList(m.dock.kind).rows)-1))
}

// clampDock runs after every message: the cursor stays on its row as the rows change, on
// every kind that has been on show. When the selection changes the detail closes, and
// LOGS and the facts lose the focus: they do not turn into another item's.
func (m *Model) clampDock() {
	if !m.docker {
		return
	}
	d := m.dock
	if d.detail && m.dockSide() {
		d.detail = false // the panels show it
	}
	sought := d.query != d.soughtQuery || d.hide != d.soughtHide
	d.soughtQuery, d.soughtHide = d.query, d.hide
	for k := range dockKinds {
		if k == d.kind || d.at[k].id != "" {
			if i := m.dockCursorOf(k); i >= 0 {
				// Another search or filter goes to what it finds, not to a host's note.
				if rows := m.dockList(k).rows; sought && rows[i].note != "" {
					if j := nearRow(rows, i, func(row dockRow) bool { return row.note == "" }); j >= 0 {
						i = j
					}
				}
				m.dockPin(k, i)
			}
		}
	}
	d.at[d.kind].off = m.dockOffset()
	if row, _ := m.dockCursorRow(); row.id != d.sel {
		d.sel, d.factsOff = row.id, 0
		d.detail = false
		if m.focus == focusLogs || m.focus == focusFacts {
			m.focus = focusMain
		}
	}
}

// dockShow shows the table of a kind.
func (m *Model) dockShow(kind dockKind) {
	m.dock.kind, m.dock.detail, m.dock.asked = kind, false, false
}

// dockEnter acts on the row under the cursor: a seagull container opens its app, a row
// of NOT USED its kind's table on that item, and any other item its detail, where that
// is not beside the table already.
func (m *Model) dockEnter() {
	row, ok := m.dockSelected()
	switch {
	case !ok:
	case row.unused:
		m.dockShow(row.kind)
		id := strings.TrimPrefix(row.id, "unused\x00")
		if i := slices.IndexFunc(m.dockList(row.kind).rows, func(r dockRow) bool { return r.id == id }); i >= 0 {
			m.dockSetCursor(i)
		}
	case row.kind == dkContainer && dockManaged(row.inv.Containers[row.idx].Owner):
		// The sidebar names an app by its daemon too, with several daemons.
		m.dockOpenApp(client.Key(m.daemonOf(row.host), row.inv.Containers[row.idx].OwnerName), row.host)
	case !m.dockSide():
		m.dock.detail, m.dock.asked = true, true
	}
}

// dockEnterDoes is what dockEnter does on the cursor row, for the key bar.
func (m Model) dockEnterDoes() string {
	row, ok := m.dockSelected()
	switch {
	case !ok || m.dockPart() != dockInTable:
		return ""
	case row.unused:
		return "show in " + dockKindNames[row.kind]
	case row.kind == dkContainer && dockManaged(row.inv.Containers[row.idx].Owner):
		return "open app"
	case !m.dockSide():
		return "open"
	}
	return ""
}

// dockClick selects the row id. A click on the selected row acts on it as enter does.
func (m *Model) dockClick(id string) {
	rows := m.dockList(m.dock.kind).rows
	i := slices.IndexFunc(rows, func(row dockRow) bool { return row.id == id })
	if i < 0 {
		return
	}
	if m.focus == focusMain && m.dockCursor() == i {
		m.dockEnter()
		return
	}
	m.focus, m.dock.asked = focusMain, false
	m.dockSetCursor(i)
}

// dockMoveDoes is what j/k do, for the key bar.
func (m Model) dockMoveDoes() string {
	switch m.dockPart() {
	case dockInLogs:
		if _, h := m.dockLogsRoom(); m.dockLogBody().len() > h {
			return "scroll"
		}
		return ""
	case dockInFacts:
		if w, h := m.dockFactsRoom(); len(m.dockFacts(w)) > h {
			return "scroll"
		}
		return ""
	}
	if len(m.dockList(m.dock.kind).rows) < 2 {
		return ""
	}
	return "move"
}

// ---- place of the rows ---------------------------------------------------

// dockLead is the blank rows above the tabs, on a tall screen.
func (m Model) dockLead() int {
	if m.height >= tallH {
		return 1
	}
	return 0
}

// dockBodyRows is the rows that the tables have: what the borders, the tabs and the
// blank row under them leave.
func (m Model) dockBodyRows() int {
	return max(0, m.middleHeight()-4-m.dockLead())
}

// unusedTop is the line of the title of NOT USED BY ANY CONTAINER.
func (m Model) unusedTop(l dockList) int {
	if l.main == 0 {
		return 1 + m.sectionGap() // under "no containers"
	}
	return tableHead + l.main + m.sectionGap()
}

// dockLine is the line of row i, and the first one to show with it.
func (m Model) dockLine(l dockList, i int) (line, top int) {
	switch {
	case i == 0 && l.main > 0:
		return tableHead, 0
	case i < l.main:
		return tableHead + i, tableHead + i
	}
	at := m.unusedTop(l)
	line = at + 1 + tableHead + i - l.main
	switch {
	case i == l.main && l.main == 0:
		return line, 0
	case i == l.main:
		return line, at
	}
	return line, line
}

// dockLen is the line count of the tables.
func (m Model) dockLen(l dockList) int {
	if len(l.rows) > l.main {
		return m.unusedTop(l) + 1 + tableHead + len(l.rows) - l.main
	}
	return max(1, tableHead+l.main)
}

// dockOffset is the first line on show: the last one, moved the least that shows the
// selected row.
func (m Model) dockOffset() int {
	l, h := m.dockList(m.dock.kind), m.dockBodyRows()
	off := m.dock.at[m.dock.kind].off
	if i := m.dockCursor(); i >= 0 {
		line, top := m.dockLine(l, i)
		if countWhere(l.rows[:i], func(row dockRow) bool { return row.note == "" }) == 0 {
			top = 0 // only notes above it
		}
		off = rowInWindow(rowInWindow(off, top, h), line, h)
	}
	return scrollFit(off, m.dockLen(l), h)
}

// ---- drawing -------------------------------------------------------------

// dockMain is the panel of the tables, w by h cells: the tabs, then the rows.
func (m Model) dockMain(w, h int) block {
	head := vstack(blank(w-4, m.dockLead()), m.dockTabs(w-4), blank(w-4, 1))
	body := vstack(head, m.dockWindow(w-4, m.dockBodyRows()))
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusMain)
	title := m.icons.Docker + " Docker · " + plural(len(m.snap.Hosts), "host")
	if n := countWhere(m.snap.Hosts, func(h model.HostPill) bool { return m.dock.host(h.Name).err != "" }); n > 0 {
		title += fmt.Sprintf(" · %d failed", n)
	}
	if m.dock.hide {
		title += " · without seagull's"
	}
	out := framedPanel(title, m.dockSearchText(), m.paneKeys(focusMain, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:docker", x: 0, y: 0, w: w, h: h})
	return out
}

// dockSearchText is the search being typed or kept and how many items it finds.
func (m Model) dockSearchText() string {
	n := 0
	for _, c := range m.dockLists().counts {
		n += c
	}
	return m.searchLabel(m.dock.query, m.dock.typing, n)
}

// dockTabs are the kinds with how many the tables show, and beside them what the keys
// do, where there is room.
func (m Model) dockTabs(w int) block {
	rl := r(m.opts.Theme)
	counts := m.dockLists().counts
	items := make([]barItem, dockKinds)
	for k := range items {
		items[k] = barItem{id: "dockkind:" + strconv.Itoa(k), label: fmt.Sprintf("%s %d", dockKindNames[k], counts[k]), pad: 1,
			bg: lipgloss.NoColor{}, fg: rl.Soft}
		if dockKind(k) == m.dock.kind {
			items[k].bg, items[k].fg, items[k].bold, items[k].on = rl.Accent, rl.Bg, true, true
		}
	}
	gap := 2
	if rowWidth(items, make([]int, len(items)), gap) > w {
		gap = 1
	}
	row, hits := scrollRow(items, gap, w, lipgloss.NewStyle().Foreground(rl.Dim))
	keys := "←/→ switches · f hides what seagull manages"
	if m.dock.hide {
		keys = "←/→ switches · f shows what seagull manages too"
	}
	if x := lipgloss.Width(row); x+10+lipgloss.Width(keys) <= w {
		row += strings.Repeat(" ", 10) + m.hint(keys)
	}
	return block{w: w, lines: []string{fit(row, w)}, hits: hits}
}

// dockWindow is the h lines of the tables on show, w cells wide. Only the rows in it are
// drawn; each has a dock:<id> hit.
func (m Model) dockWindow(w, h int) block {
	l, off := m.dockList(m.dock.kind), m.dockOffset()
	st := newOvStyles(r(m.opts.Theme))
	out := blank(w, h)
	// place puts lines of b, from its line y0 on, at the line at of the tables.
	place := func(b block, y0, at int) {
		for i := y0; i < len(b.lines); i++ {
			if y := at + i - y0 - off; y >= 0 && y < h {
				out.lines[y] = fit(b.lines[i], w)
			}
		}
		for _, hh := range b.hits {
			if y := at + hh.y - y0 - off; hh.y >= y0 && y >= 0 && y < h {
				hh.y = y
				out.hits = append(out.hits, hh)
			}
		}
	}
	cur := m.dockCursor()
	// table draws the rows from lo to hi of l that are on show, whose heads are at line at.
	table := func(cols []column, need []int, lo, hi, at int) {
		first := at + tableHead
		from, to := max(lo, lo+off-first), min(hi, lo+off+h-first)
		if at+tableHead <= off && from >= to {
			return
		}
		cols = dockFit(cols, need, w)
		to = max(from, to)
		rows := make([]tableRow, 0, to-from)
		for i := from; i < to; i++ {
			row := l.rows[i]
			host := i == from || l.rows[i-1].host != row.host
			if row.note != "" {
				rows = append(rows, tableRow{hit: "dock:" + row.id})
				continue
			}
			cells := m.dockStyled(row, m.dockCells(row), st)
			if !host {
				cells[0] = ""
			}
			rows = append(rows, tableRow{cells: cells, hit: "dock:" + row.id, selected: i == cur})
		}
		b := m.tableBlock(cols, rows, 2, w)
		for i := from; i < to; i++ {
			row := l.rows[i]
			if row.note == "" {
				continue
			}
			hostW := max(cols[0].min, ansi.StringWidth(cols[0].head))
			hostW = min(hostW, cols[0].max)
			note := st.dim
			if row.failed {
				note = st.danger
			}
			ln := fit(col(st.dim.Render(m.hostName(row.host)), hostW)+"  "+note.Render(row.note), w)
			if i == cur {
				ln = oneLineBar(w, ln, "", lipgloss.NewStyle().Background(r(m.opts.Theme).Panel)).lines[0]
			}
			b.lines[tableHead+i-from] = ln
		}
		heads := b
		heads.lines, heads.hits = b.lines[:tableHead], nil
		place(heads, 0, at)
		place(b, tableHead, first+from-lo)
	}

	if l.main > 0 {
		table(m.dockColumns(m.dock.kind, w, l.dated), l.need, 0, l.main, 0)
	} else {
		text := "no " + strings.ToLower(dockKindNames[m.dock.kind])
		switch {
		case len(m.snap.Hosts) == 0:
			text = "no hosts"
		case m.dock.query != "":
			text += " match the search"
		case m.dock.hide:
			text += " but seagull's"
		}
		place(block{w: w, lines: []string{st.dim.Render(text)}}, 0, 0)
	}
	if n := len(l.rows) - l.main; n > 0 {
		at := m.unusedTop(l)
		title := lipgloss.NewStyle().Bold(true).Foreground(r(m.opts.Theme).Soft).Render("NOT USED BY ANY CONTAINER ") +
			st.warn.Bold(true).Render(strconv.Itoa(n)) + st.dim.Render("  images, volumes and networks · seagull never removes these by itself")
		place(block{w: w, lines: []string{title}}, 0, at)
		table(dockUnusedColumns(w), l.under, l.main, len(l.rows), at+1)
	}
	return out
}

// dockHostMax and dockNameMax are the most cells of the first two columns: they leave
// room for rest cells more, so that what always stays on a row fits.
func dockHostMax(w int) int { return max(8, (w-14)/3) }

func dockNameMax(w, rest int) int {
	return max(8, min(w-dockHostMax(w)-2-rest, max(24, w*2/5)))
}

// dockFit gives the columns their widths in w cells, by the widest cell of each of all
// rows, so that scrolling moves no column. The least widths that keep the columns apart
// give way before a column does, and what is left over goes to the columns that are cut.
func dockFit(cols []column, need []int, w int) []column {
	sizes := func(least bool) []int {
		out := make([]int, len(cols))
		for i, c := range cols {
			out[i] = ansi.StringWidth(c.head)
			if i < len(need) {
				out[i] = max(out[i], need[i])
			}
			if least {
				out[i] = max(out[i], c.min)
			}
		}
		return out
	}
	bare := slices.Clone(cols)
	for i := range bare {
		bare[i].min = 0
	}
	want := sizes(true)
	if shown, _ := fitColumns(cols, want, 2, w); len(shown) < len(cols) {
		want = sizes(false)
	}
	shown, widths := fitColumns(bare, want, 2, w)
	left := w + 2
	for _, n := range widths {
		left -= n + 2
	}
	out := slices.Clone(bare)
	for i := range out {
		out[i].min = want[i]
	}
	for n, i := range shown {
		if more := min(left, want[i]-widths[n]); more > 0 {
			out[i].max, left = widths[n]+more, left-more
		}
	}
	return out
}

// dockColumns are the columns of a kind's table, w cells wide. dated is whether the
// volumes and networks have a created column; dockCells gives its cell in any case, last.
func (m Model) dockColumns(kind dockKind, w int, dated bool) []column {
	host := column{head: "host", min: 11, max: dockHostMax(w)}
	var cols []column
	switch kind {
	case dkImage:
		cols = []column{host, {head: "image", min: 45, max: dockNameMax(w, 0)}, {head: "size", min: 11, drop: 4},
			{head: "used by", min: 30, max: max(16, w/4), drop: 3}, {head: "created", min: 11, drop: 1}, {head: "newer", drop: 2}}
	case dkVolume:
		cols = []column{host, {head: "volume", min: 45, max: dockNameMax(w, 0)}, {head: "driver", min: 11, max: 16, drop: 2},
			{head: "project", min: 22, max: max(12, w/6), drop: 3}, {head: "size", min: 11, drop: 5}, {head: "used by", max: max(16, w/4), drop: 4}}
	case dkNetwork:
		cols = []column{host, {head: "network", min: 45, max: dockNameMax(w, 0)}, {head: "driver", min: 11, max: 16, drop: 2},
			{head: "project", min: 22, max: max(12, w/6), drop: 3}, {head: "used by", max: max(16, w/3), drop: 4}}
	default:
		cols = []column{host, {head: "container", min: 23, max: dockNameMax(w, 12)}, {head: "owner", min: 17, max: max(14, w/6), drop: 5},
			{head: "state", min: 9, max: 10}, {head: "health", min: 9, max: 10, drop: 4}, {head: "image", min: 45, max: max(20, w/3), drop: 3},
			{head: "published", min: 19, max: max(14, w/6), drop: 1}, {head: "up", min: 3, drop: 2}}
	}
	if dated {
		cols[len(cols)-1].min = 30
		cols = append(cols, column{head: "created", drop: 1})
	}
	return cols
}

func dockUnusedColumns(w int) []column {
	return []column{{head: "host", min: 11, max: dockHostMax(w)}, {head: "kind", min: 11}, {head: "name", min: 58, max: dockNameMax(w, 9)},
		{head: "size", min: 13, drop: 3}, {head: "project", min: 29, max: max(12, w/6), drop: 1}, {head: "age", drop: 2}}
}

// dockCells are the texts of a row, one per column; "—" is what an item has not.
func (m Model) dockCells(row dockRow) []string {
	age := func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return imageAge(m.now().Sub(t))
	}
	created := func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return age(t) + " ago"
	}
	host := m.hostName(row.host)
	users := func(names []string, builtin bool) string {
		switch {
		case len(names) > 0:
			return strings.Join(names, ", ")
		case builtin:
			return "built in"
		}
		return "—"
	}
	if row.unused {
		switch row.kind {
		case dkImage:
			img := row.inv.Images[row.idx]
			return []string{host, "image", row.name(), dockSize(img.Size), "—", age(img.Created)}
		case dkVolume:
			v := row.inv.Volumes[row.idx]
			return []string{host, "volume", row.name(), dockSize(v.Size), orDash(v.Project), age(v.Created)}
		}
		n := row.inv.Networks[row.idx]
		return []string{host, "network", row.name(), "—", orDash(n.Project), age(n.Created)}
	}
	switch row.kind {
	case dkImage:
		img := row.inv.Images[row.idx]
		newer := "—"
		if img.Update {
			newer = m.icons.ImageUpdate + " available"
		}
		return []string{host, row.name(), dockSize(img.Size), users(img.UsedBy, false), created(img.Created), newer}
	case dkVolume:
		v := row.inv.Volumes[row.idx]
		return []string{host, row.name(), orDash(v.Driver), orDash(v.Project), dockSize(v.Size), users(v.UsedBy, false), created(v.Created)}
	case dkNetwork:
		n := row.inv.Networks[row.idx]
		return []string{host, row.name(), orDash(n.Driver), orDash(n.Project), users(n.UsedBy, n.Builtin), created(n.Created)}
	}
	c := row.inv.Containers[row.idx]
	up := "—"
	if c.State == "running" {
		up = age(c.StartedAt)
	}
	return []string{host, row.name(), dockOwner(c), orDash(c.State), orDash(c.Health), orDash(c.Image), orDash(publishedPorts(c.Ports)), up}
}

// dockStyled are a row's cells in their colours.
func (m Model) dockStyled(row dockRow, cells []string, st ovStyles) []string {
	out := make([]string, len(cells))
	for i, s := range cells {
		style := st.soft
		if s == "—" || i == 0 {
			style = st.dim
		}
		out[i] = style.Render(s)
	}
	switch {
	case row.unused:
		out[2] = st.bold.Bold(false).Render(cells[2])
	case row.kind == dkContainer:
		c := row.inv.Containers[row.idx]
		out[1] = st.bold.Render(cells[1])
		out[3] = lipgloss.NewStyle().Foreground(stateColor(r(m.opts.Theme), c.State)).Render(cells[3])
		switch c.Health {
		case "":
		case "healthy":
			out[4] = st.ok.Render(cells[4])
		case "unhealthy":
			out[4] = st.danger.Render(cells[4])
		default:
			out[4] = st.warn.Render(cells[4])
		}
	default:
		out[1] = st.bold.Render(cells[1])
		if row.kind == dkImage && row.inv.Images[row.idx].Update {
			out[5] = st.info.Render(cells[5])
		}
	}
	return out
}

// dockOwner is whose a container is, as the table says it: the app, draft or preview,
// another compose project, or no one's.
func dockOwner(c model.InvContainer) string {
	switch c.Owner {
	case model.OwnerStandalone:
		return "—"
	case model.OwnerCompose:
		return "compose " + c.OwnerName
	}
	return orDash(c.OwnerName)
}

// publishedPorts are the ports of the host that lead to the container, each once: IPv4
// and IPv6 publish the same one twice.
func publishedPorts(ports []model.Port) string {
	var out []string
	for _, p := range ports {
		if p.Host == 0 {
			continue
		}
		s := strconv.Itoa(int(p.Host))
		switch p.HostIP {
		case "", "0.0.0.0", "::":
		default:
			ip := p.HostIP
			if strings.Contains(ip, ":") {
				ip = "[" + ip + "]"
			}
			s = ip + ":" + s
		}
		if p.Proto != "" && p.Proto != "tcp" {
			s += "/" + p.Proto
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return strings.Join(out, ", ")
}

// dockSize is a size, "—" when the daemon gives none.
func dockSize(n int64) string {
	if n < 0 {
		return "—"
	}
	return sizeText(n)
}

// dockImageName is an image's first tag and how many more it has, else its short ID.
func dockImageName(img model.InvImage) string {
	switch n := len(img.Tags); n {
	case 0:
		return "<untagged> " + shortImageID(img.ID)
	case 1:
		return img.Tags[0]
	default:
		return fmt.Sprintf("%s +%d", img.Tags[0], n-1)
	}
}
