package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// What the Docker view shows of the selected item: its facts, and the stats and the log
// of a container. On layouts with one page they are panels beside the table, or below
// it; on the others enter opens them as the detail, in the place of the table.

const (
	dockFactsPct  = 22 // the least share of the right column's height for the facts, in percent
	dockDetailLog = 5  // the least rows that the facts leave the log in the detail, its heading with them
)

// dockSide reports whether the panels are on the screen, in the place of EVENTS.
func (m Model) dockSide() bool { return m.docker && m.onePage() && m.eventsShown() }

// dockDetailed reports whether the detail has the place of the table. On a narrow screen
// EVENTS is a screen of its own over it.
func (m Model) dockDetailed() bool {
	return m.docker && m.dock.detail && !m.dockSide() && !(m.narrow() && m.focus == focusEvents)
}

// dockFocusShown is focusShown in the Docker view: APPS is there to look at and to click.
func (m Model) dockFocusShown(f focus) bool {
	switch f {
	case focusMain:
		return true
	case focusEvents:
		return m.eventsShown() && !m.onePage()
	case focusLogs:
		_, ctr := m.dockContainer()
		return ctr && m.dockSide()
	case focusFacts:
		if !m.dockSide() {
			return false
		}
		w, h := m.dockFactsRoom()
		return len(m.dockFacts(w)) > h
	}
	return false
}

// ---- rooms ---------------------------------------------------------------

// dockFactsHeight is the rows of the facts of a container in the right column, for n
// lines of them: a share of its height, so that the log stays where it is from one
// container to the next, and up to half of it for the ones that need more.
func (m Model) dockFactsHeight(n int) int {
	h := m.middleHeight()
	return clamp(n+2+m.sideLead(), h*dockFactsPct/100, h/2)
}

// dockFactsRoom and dockLogsRoom are the cells that the facts and the log have.
func (m Model) dockFactsRoom() (w, h int) {
	_, ctr := m.dockContainer()
	switch {
	case !m.dockSide():
		return m.bodyWidth(), max(0, m.middleHeight()-2)
	case m.layout() == layoutWide:
		w, h = m.sideWidth()-4, m.middleHeight()
		if ctr {
			h = m.dockFactsHeight(len(m.dockFacts(w)))
		}
		return w, max(0, h-2-m.sideLead())
	case ctr:
		return m.width/2 - 4, max(0, m.eventsHeight()-2)
	}
	return m.width - 4, max(0, m.eventsHeight()-2)
}

func (m Model) dockLogsRoom() (w, h int) {
	switch {
	case !m.dockSide():
		w, h = m.bodyWidth(), max(0, m.middleHeight()-2)
		return w, max(0, h-len(m.dockDetailHead(w, h)))
	case m.layout() == layoutWide:
		w = m.sideWidth() - 4
		facts := m.dockFactsHeight(len(m.dockFacts(w)))
		return w, max(0, m.middleHeight()-facts-2-m.sideLead())
	}
	return m.width - m.width/2 - 4, max(0, m.eventsHeight()-2)
}

// ---- panels --------------------------------------------------------------

// dockPanels are the panels of the selected item, in w by h cells.
func (m Model) dockPanels(w, h int) block {
	if _, ctr := m.dockContainer(); !ctr {
		return m.dockFactsPanel(w, h)
	}
	if m.layout() == layoutWide {
		facts := m.dockFactsHeight(len(m.dockFacts(w - 4)))
		return vstack(m.dockFactsPanel(w, facts), m.dockLogsPanel(w, h-facts))
	}
	return hstack(m.dockFactsPanel(w/2, h), m.dockLogsPanel(w-w/2, h))
}

// dockTitle names the selected item and its host.
func (m Model) dockTitle() string {
	row, ok := m.dockCursorRow()
	switch {
	case !ok:
		return "nothing selected"
	case row.note != "":
		return m.hostName(row.host)
	}
	return row.name() + " · " + m.hostName(row.host)
}

// dockFactsPanel is the facts, w by h cells. One that has more than it shows says which
// lines are on show.
func (m Model) dockFactsPanel(w, h int) block {
	lines := m.dockFacts(w - 4)
	_, rows := m.dockFactsRoom()
	off := scrollFit(m.dock.factsOff, len(lines), rows)
	tag := ""
	if rows > 0 && len(lines) > rows {
		tag = m.hint(fmt.Sprintf("%d-%d of %d", off+1, off+rows, len(lines)))
	}
	lead := 0
	if m.dockSide() {
		lead = m.sideLead()
	}
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusFacts || m.dockDetailed() && m.focus == focusMain)
	body := vstack(blank(w-4, lead), blockWindow(block{w: w - 4, lines: lines}, off, w-4, rows))
	on := focusFacts
	if m.dockDetailed() {
		on = focusMain
	}
	out := framedPanel(oneLineText(m.dockTitle()), tag, m.paneKeys(on, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:container", x: 0, y: 0, w: w, h: h})
	return out
}

func (m Model) dockLogsPanel(w, h int) block {
	row, _ := m.dockSelected()
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusLogs)
	bw, bh := m.dockLogsRoom()
	body := vstack(blank(bw, m.sideLead()), m.dockLogs(bw, bh))
	out := framedPanel("LOGS · "+oneLineText(row.name()), m.followTag(m.dock.ctr.follow), m.paneKeys(focusLogs, w), body, w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:logs", x: 0, y: 0, w: w, h: h})
	return out
}

// dockDetail is the detail in the place of the table, w by h cells: the facts, and
// under those of a container its log.
func (m Model) dockDetail(w, h int) block {
	if _, ctr := m.dockContainer(); !ctr {
		return m.dockFactsPanel(w, h)
	}
	bw, bh := m.dockLogsRoom()
	head := block{w: bw, lines: m.dockDetailHead(bw, max(0, h-2))}
	border, name := panelStyles(r(m.opts.Theme), m.focus == focusMain)
	out := framedPanel(oneLineText(m.dockTitle()), "", m.paneKeys(focusMain, w), vstack(head, m.dockLogs(bw, bh)), w, h, border, name)
	out.hits = append(out.hits, hit{id: "pane:logs", x: 0, y: 0, w: w, h: h})
	return out
}

// dockDetailHead is what stands above the log in the detail of a container: its facts,
// its stats in a few lines, and the heading of the log. What does not fit in h rows
// beside dockDetailLog of the log is cut, and the last line says so.
func (m Model) dockDetailHead(w, h int) []string {
	row, ok := m.dockContainer()
	if !ok {
		return nil
	}
	sty := newOvStyles(r(m.opts.Theme))
	lines := m.dockItemFacts(row, sty, w)
	stats := m.dockStats(row, sty)
	items := make([]string, len(stats))
	for i, f := range stats {
		items[i] = sty.dim.Render(f.name) + " " + f.value
	}
	lines = append(append(lines, ""), wrapItems(items, w)...)
	if room := max(1, h-dockDetailLog-1); len(lines) > room {
		n := len(lines) - room + 1
		lines = append(lines[:room-1:room-1], m.hint(fmt.Sprintf("… %d more", n)))
	}
	return append(lines, "", section(r(m.opts.Theme), "LOGS", len(m.dock.ctr.logs))+"  "+m.followTag(m.dock.ctr.follow))
}

// ---- facts ---------------------------------------------------------------

// dockFacts are the lines of the facts of the selected item, w cells wide, with the
// stats of a container, or the whole text of a note.
func (m Model) dockFacts(w int) []string {
	row, ok := m.dockCursorRow()
	if !ok {
		return nil
	}
	sty := newOvStyles(r(m.opts.Theme))
	if row.note != "" {
		lines := wrapWords(row.note, w)
		for i, ln := range lines {
			lines[i] = sty.dim.Render(ln)
			if row.failed {
				lines[i] = sty.danger.Render(ln)
			}
		}
		return lines
	}
	lines := m.dockItemFacts(row, sty, w)
	if row.kind == dkContainer {
		lines = append(append(lines, ""), factRows(m.dockStats(row, sty), sty, w)...)
	}
	return lines
}

func (m Model) dockItemFacts(row dockRow, sty ovStyles, w int) []string {
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	val := func(s string) string {
		if s == "" || s == "—" {
			return sty.dim.Render("—")
		}
		return text.Render(oneLineText(s))
	}
	list := func(names []string) string { return val(strings.Join(names, ", ")) }
	used := func(names []string, unused bool) string {
		if unused {
			return sty.warn.Render("no container")
		}
		return list(names)
	}
	made := func(t time.Time) string {
		return text.Render(t.Local().Format("2006-01-02")) + sty.dim.Render("  "+imageAge(m.now().Sub(t))+" ago")
	}
	var facts []fact
	switch row.kind {
	case dkContainer:
		c := row.inv.Containers[row.idx]
		owner := text.Render("standalone")
		switch {
		case dockManaged(c.Owner):
			owner = text.Render("seagull " + string(c.Owner) + " " + oneLineText(c.OwnerName))
			if !m.dockDetailed() {
				owner += sty.dim.Render("  enter opens it")
			}
		case c.Owner == model.OwnerCompose:
			owner = val("compose " + c.OwnerName)
		}
		state := lipgloss.NewStyle().Foreground(stateColor(r(m.opts.Theme), c.State)).Render(orDash(c.State))
		if !c.StartedAt.IsZero() {
			if c.State == "running" {
				state += sty.dim.Render("  " + imageAge(m.now().Sub(c.StartedAt)))
			} else {
				state += sty.dim.Render("  started " + m.stamp(c.StartedAt))
			}
		}
		image := val(c.Image)
		if c.ImageID != "" {
			image += sty.dim.Render("  " + shortImageID(c.ImageID))
		}
		facts = []fact{{"owner", owner}, {"state", state}, {"health", m.healthText(c.Health)}, {"image", image},
			{"ports", val(portsText(c.Ports))}, {"volumes", list(c.Volumes)}, {"networks", list(c.Networks)}}
	case dkImage:
		img := row.inv.Images[row.idx]
		created := val("")
		if !img.Created.IsZero() {
			created = made(img.Created)
		}
		facts = []fact{{"tags", list(img.Tags)}, {"id", val(shortImageID(img.ID))}, {"size", val(dockSize(img.Size))},
			{"created", created}, {"used by", used(img.UsedBy, img.Unused)}}
		if img.Update {
			facts = append(facts, fact{"newer", sty.info.Render(m.icons.ImageUpdate + " available")})
		}
	case dkVolume:
		v := row.inv.Volumes[row.idx]
		facts = []fact{{"driver", val(v.Driver)}, {"project", val(v.Project)}, {"size", val(dockSize(v.Size))}}
		if !v.Created.IsZero() {
			facts = append(facts, fact{"created", made(v.Created)})
		}
		facts = append(facts, fact{"used by", used(v.UsedBy, v.Unused)})
	case dkNetwork:
		n := row.inv.Networks[row.idx]
		facts = []fact{{"driver", val(n.Driver)}, {"project", val(n.Project)}}
		if !n.Created.IsZero() {
			facts = append(facts, fact{"created", made(n.Created)})
		}
		facts = append(facts, fact{"used by", used(n.UsedBy, n.Unused)})
		if n.Builtin {
			facts = append(facts, fact{"built in", text.Render("yes") + sty.dim.Render("  Docker keeps it")})
		}
	}
	if why := m.dockerNote(row.host); why != "" { // the table that says so may not be on show
		facts = slices.Insert(facts, 0, fact{"host", sty.danger.Render(why)})
	}
	return factRows(facts, sty, w)
}

// dockStats are the stats of the selected container: its sample, or why there is none.
// A stopped container has no sample to read.
func (m Model) dockStats(row dockRow, sty ovStyles) []fact {
	c := &m.dock.ctr
	switch {
	case row.inv.Containers[row.idx].State != "running", c.statsStopped:
		return []fact{{"stats", sty.dim.Render("not running")}}
	case c.statsErr != "":
		return []fact{{"stats", sty.danger.Render("unavailable: " + oneSpaced(c.statsErr))}}
	case !c.statsLoaded:
		return []fact{{"stats", sty.dim.Render("reading…")}}
	}
	pids := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text).Render(strconv.FormatUint(c.stats.PIDs, 10))
	return slices.Insert(m.statFacts(c.stats, sty), 2, fact{"pids", pids})
}

// statFacts are cpu, memory, net and block of a sample, here and on a container's page.
func (m Model) statFacts(st model.ContainerStats, sty ovStyles) []fact {
	text := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text)
	size := func(n uint64) string { return sizeText(int64(n)) }
	limit := sty.dim.Render("  no limit")
	if st.MemLimit > 0 {
		limit = sty.dim.Render(fmt.Sprintf("  of %s, %.1f%%", size(st.MemLimit), st.MemPercent))
	}
	return []fact{
		{"cpu", text.Render(fmt.Sprintf("%.1f%%", st.CPUPercent))},
		{"memory", text.Render(size(st.MemUsage)) + limit},
		{"net", text.Render("↓ " + size(st.NetRx) + "  ↑ " + size(st.NetTx))},
		{"block", text.Render("r " + size(st.BlockRead) + "  w " + size(st.BlockWrite))},
	}
}

func (m *Model) scrollDockFacts(d int) {
	w, h := m.dockFactsRoom()
	n := len(m.dockFacts(w))
	m.dock.factsOff = scrollFit(scrollFit(m.dock.factsOff, n, h)+d, n, h)
}

// ---- log -----------------------------------------------------------------

func (m Model) dockLogBody() lazyBody {
	c, rl := &m.dock.ctr, r(m.opts.Theme)
	return m.logLines(c.logsLoaded, c.logsErr, len(c.logs), func(i int) string { return logLine(rl, c.logs[i], "", false, m.width) })
}

func (m Model) dockLogs(w, h int) block {
	body := m.dockLogBody()
	off := m.dockLogOffset(body.len(), h)
	return blockWindow(body.rows(w, off, off+h), off, w, h)
}

// dockLogOffset is the first line on show of n in h rows: following pins the view to
// the newest.
func (m Model) dockLogOffset(n, h int) int {
	if m.dock.ctr.follow {
		return scrollFit(n, n, h)
	}
	return scrollFit(m.dock.ctr.logOff, n, h)
}

// scrollDockLogs scrolls the log by d lines; scrolling up leaves the newest lines.
func (m *Model) scrollDockLogs(d int) {
	c := &m.dock.ctr
	_, h := m.dockLogsRoom()
	n := m.dockLogBody().len()
	was := m.dockLogOffset(n, h)
	c.logOff = scrollFit(was+d, n, h)
	c.follow = c.follow && c.logOff == was
}

// toggleDockLogs turns the follow of the log off, with the view where it is, or on.
func (m *Model) toggleDockLogs() tea.Cmd {
	c := &m.dock.ctr
	if !m.dockPlaced() || !c.logsLoaded {
		return nil // it follows once it is read
	}
	if c.follow {
		_, h := m.dockLogsRoom()
		c.logOff, c.follow = m.dockLogOffset(m.dockLogBody().len(), h), false
		return nil
	}
	return m.followDockLogs()
}

// followDockLogs goes to the newest line and stays on it.
func (m *Model) followDockLogs() tea.Cmd {
	m.dock.ctr.follow = true
	return m.dockLogsRead(true)
}

// dockFollowDoes is what L does, for the key bar.
func (m Model) dockFollowDoes() string {
	switch c := &m.dock.ctr; {
	case m.dockPart() != dockInLogs || !c.logsLoaded:
		return ""
	case c.follow:
		return "pause"
	}
	return "follow"
}
