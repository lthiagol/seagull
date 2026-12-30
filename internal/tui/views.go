package tui

import (
	"fmt"
	"image/color"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The main panel's tab bodies are line builders: each returns the rows of one
// tab, fitted to the panel's inner width by mainBody. The events panel and
// the footer are drawn here too (viewEvents, eventRow, oneLineBar).

// col is s cut or padded to n cells, with no background.
func col(s string, n int) string {
	return cellFill(s, n, lipgloss.NewStyle())
}

// section is a section heading with its count: PENDING CHANGES 2.
func section(rl roles, title string, n int) string {
	return lipgloss.NewStyle().Bold(true).Foreground(rl.Soft).Render(fmt.Sprintf("%s %d", title, n))
}

// hint is one dim line of text (empty and "select…" states).
func (m Model) hint(text string) string {
	return lipgloss.NewStyle().Foreground(r(m.opts.Theme).Dim).Render(text)
}

// noAppText is what a view says with no app selected. An app that left the list
// under the cursor, as a discarded preview does, is named.
func (m Model) noAppText() string {
	const pick = "select an app in the sidebar"
	if app := m.curRow.app; app != "" && m.curLost && m.cursor == m.curIdx {
		if _, ok := m.statusOf(app); !ok {
			return m.label(app) + " is gone: " + pick
		}
	}
	return pick
}

// ago is a coarse age: 12s, 3m, 2h.
func ago(d time.Duration) string {
	secs := max(0, int(d.Round(time.Second).Seconds()))
	switch {
	case secs < 60:
		return fmt.Sprintf("%ds", secs)
	case secs < 3600:
		return fmt.Sprintf("%dm", secs/60)
	default:
		return fmt.Sprintf("%dh", secs/3600)
	}
}

// opStyle is the icon and colour of a pending-change type.
func (m Model) opStyle(t model.DiffType) (string, color.Color) {
	rl := r(m.opts.Theme)
	switch t {
	case model.DiffCreate:
		return m.icons.Create, rl.OK
	case model.DiffUpdate:
		return m.icons.Update, rl.Warn
	case model.DiffRemove:
		return m.icons.Remove, rl.Danger
	case model.DiffStart:
		return m.icons.Play, rl.Info
	}
	return m.icons.Diff, rl.Dim
}

// changeTarget is the container a change acts on, or its service when it
// creates one.
func changeTarget(it model.DiffItem) string {
	if it.Container != "" {
		return it.Container
	}
	return it.Service
}

// targetW is the target column of a change row: wider on wide panels, never
// under 16 cells.
func targetW(w int) int {
	return clamp((w-29)/2, 16, 30)
}

// orDash is s, or an em dash for an empty value.
func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// changeTable is an update's field changes as a table under its target:
// FIELD, then CURRENT → DESIRED with the current value in Danger and the
// desired one in OK. Env and label rows list their keys only: the new ones in
// OK, the changed ones in Warn. The value columns split the width left after the field column.
func (m Model) changeTable(changes []model.FieldChange, w int) []string {
	rl := r(m.opts.Theme)
	const indent = 6
	fw := 5 // "FIELD"
	for _, ch := range changes {
		fw = max(fw, lipgloss.Width(ch.Field))
	}
	fw = min(fw, 18)
	rest := w - indent - fw - 2 - 3 // gap after the field, the " → " arrow
	cur := max(8, rest/2)
	des := max(8, rest-cur)
	pad := strings.Repeat(" ", indent)
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	// value is a value as lines of at most n cells: a long one goes on below.
	value := func(s string, n int, c color.Color) []string {
		if strings.TrimSpace(s) == "" {
			return []string{dim.Render("—")}
		}
		out := wrapWords(s, n)
		for i := range out {
			out[i] = lipgloss.NewStyle().Foreground(c).Render(out[i])
		}
		return out
	}
	at := func(ls []string, i int) string {
		if i < len(ls) {
			return ls[i]
		}
		return ""
	}
	lines := []string{pad + col(dim.Bold(true).Render("FIELD"), fw) + "  " +
		col(dim.Bold(true).Render("CURRENT"), cur) + dim.Render(" → ") + dim.Bold(true).Render("DESIRED")}
	for _, ch := range changes {
		name, arrow := col(dim.Render(ch.Field), fw)+"  ", dim.Render(" → ")
		next := func() { name, arrow = strings.Repeat(" ", fw+2), "   " } // after the first line
		if len(ch.Keys) > 0 {
			added, changed := changedKeys(ch)
			for _, part := range []struct {
				keys string
				c    color.Color
			}{{added, rl.OK}, {changed, rl.Warn}} {
				if part.keys == "" {
					continue
				}
				for _, ln := range value(part.keys, cur+3+des, part.c) {
					lines = append(lines, pad+name+col(ln, cur+3+des))
					next()
				}
			}
			continue
		}
		olds, news := value(ch.Old, cur, rl.Danger), value(ch.New, des, rl.OK)
		for i := range max(len(olds), len(news)) {
			lines = append(lines, pad+name+col(at(olds, i), cur)+arrow+col(at(news, i), des))
			next()
		}
	}
	return lines
}

// stateColor colours a container state: running OK, exited Danger, paused
// Info, anything else Dim.
func stateColor(rl roles, state string) color.Color {
	switch state {
	case "running":
		return rl.OK
	case "exited", "dead":
		return rl.Danger
	case "paused":
		return rl.Info
	}
	return rl.Dim
}

// projectName is the compose project the app runs as: the compose file's
// name: when set, else the app name (effectiveProject in internal/sync).
func projectName(st *model.AppStatus) string {
	if st.Desired != nil && st.Desired.Name != "" {
		return st.Desired.Name
	}
	return st.App
}

// imageName is an image reference without its tag.
func imageName(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

// imageTag is the tag of an image reference ("latest" when it names none).
func imageTag(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[i+1:]
	}
	return "latest"
}

// warningRows is the WARNINGS list: each warning wrapped to the panel's width
// in Warn, its icon on the first row and the wrapped rows indented under it.
func (m Model) warningRows(ws []string, w int) []string {
	style := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Warn)
	lead := style.Render(m.icons.Warn) + " "
	pad := strings.Repeat(" ", lipgloss.Width(lead))
	var out []string
	for _, text := range ws {
		text = lipgloss.NewStyle().Width(max(1, w-2-lipgloss.Width(lead))).Render(text)
		for i, ln := range strings.Split(text, "\n") {
			pre := pad
			if i == 0 {
				pre = lead
			}
			out = append(out, "  "+pre+style.Render(ln))
		}
	}
	return out
}

// diffLines is the pending list of the app grouped by op, with the apply hint.
func (m Model) diffLines(st *model.AppStatus, w int) []string {
	if st == nil {
		return []string{m.hint(m.noAppText())}
	}
	rl := r(m.opts.Theme)
	if st.Diff.Empty() {
		return []string{lipgloss.NewStyle().Foreground(rl.OK).Render(m.icons.Check + " synced — nothing to apply")}
	}
	byOp := map[model.DiffType][]model.DiffItem{}
	for _, it := range st.Diff.Items {
		byOp[it.Type] = append(byOp[it.Type], it)
	}
	lines := []string{section(rl, "PENDING CHANGES", len(st.Diff.Items)), ""}
	for _, op := range []model.DiffType{model.DiffCreate, model.DiffUpdate, model.DiffRemove, model.DiffStart} {
		items := byOp[op]
		if len(items) == 0 {
			continue
		}
		icon, c := m.opStyle(op)
		lines = append(lines, icon+" "+lipgloss.NewStyle().Bold(true).Foreground(c).Render(
			fmt.Sprintf("%s %d", strings.ToLower(string(op)), len(items))))
		for _, it := range items {
			if len(it.Changes) > 0 {
				lines = append(lines, "    "+lipgloss.NewStyle().Foreground(rl.Text).Bold(true).Render(changeTarget(it)))
				lines = append(lines, m.changeTable(it.Changes, w)...)
				continue
			}
			name := lipgloss.NewStyle().Foreground(rl.Text).Render(changeTarget(it))
			for i, why := range append(wrapWords(it.Reason, max(1, w-5-targetW(w))), "") {
				if i > 0 && why == "" {
					break
				}
				lines = append(lines, "    "+col(name, targetW(w))+" "+lipgloss.NewStyle().Foreground(rl.Soft).Render(why))
				name = ""
			}
		}
		lines = append(lines, "")
	}
	if m.rowApp() == st.App { // on a header s does nothing
		lines = append(lines, m.hint("s to apply"))
	}
	return lines
}

// appEvents is the app's events, newest first.
func (m Model) appEvents(st *model.AppStatus) []model.Event {
	if st == nil {
		return nil
	}
	var events []model.Event
	for _, ev := range m.events {
		if ev.App == st.App {
			events = append(events, ev)
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Time.After(events[j].Time) })
	return events
}

// orphanLines is the orphan report: notes first, then one row per resource.
func (m Model) orphanLines(w int) []string {
	rl := r(m.opts.Theme)
	var lines []string
	for _, note := range m.orphanNotes() {
		lines = append(lines, lipgloss.NewStyle().Foreground(rl.Warn).Render(note), "")
	}
	if m.orphansBusy {
		return append(lines, m.hint("scanning hosts…"))
	}
	if len(m.orphans) == 0 {
		lines = append(lines, m.hint("no orphaned resources"))
		if m.orphansRead {
			lines = append(lines, m.hint("scanned "+m.scannedAt()))
		}
		return lines
	}
	lines = append(lines, m.hint("scanned "+m.scannedAt()), "")
	head := lipgloss.NewStyle().Bold(true).Foreground(rl.Dim)
	nameW := clamp(w-26, 12, 40)
	lines = append(lines, col(head.Render("HOST"), 12)+" "+col(head.Render("KIND"), 9)+" "+
		col(head.Render("NAME"), nameW)+" "+head.Render("PROJECT"))
	for _, o := range m.orphans {
		icon := m.icons.Net
		if o.Kind == "volume" || o.Kind == "checkout" {
			icon = m.icons.Vol
		}
		lines = append(lines, col(lipgloss.NewStyle().Foreground(rl.Soft).Render(m.label(o.Host)), 12)+" "+
			col(lipgloss.NewStyle().Foreground(rl.Info).Render(o.Kind), 9)+" "+
			col(lipgloss.NewStyle().Foreground(rl.Info).Render(icon+" "+o.Name), nameW)+" "+
			lipgloss.NewStyle().Foreground(rl.Dim).Render(o.Project))
	}
	return lines
}

// eventHitID names an events-tail row by its event, not its position, so the
// hit still means the same event when new ones arrive before the click.
func eventHitID(ev model.Event) string {
	return fmt.Sprintf("ev:%d|%s|%s", ev.Time.UnixNano(), ev.App, ev.Action)
}

// eventRowOf is the cursor index of the events-tail row a hit id names, -1
// when that event has left the tail.
func (m Model) eventRowOf(id string) int {
	events := m.visibleEvents()
	for idx, ev := range events {
		if eventHitID(ev) == id {
			return len(events) - 1 - idx
		}
	}
	return -1
}

// viewEvents: the all-environments tail, exactly h rows, the newest event at
// the bottom. evCursor (into the oldest-first list) picks the window: the
// tail keeps the newest rows, scrolling up moves it back in time. Each drawn
// row carries an eventHitID hit for its event.
func (m Model) viewEvents(w, h int) block {
	out := block{w: w}
	events := m.visibleEvents()
	if len(events) == 0 {
		out.lines = append(out.lines, fit(lipgloss.NewStyle().Foreground(r(m.opts.Theme).Dim).Render("  (no events yet)"), w))
		return below(out, h)
	}
	cursor := clamp(m.evCursor, 0, len(events)-1)
	sel := m.selectedApp()
	start := m.eventsStart(len(events), h)
	end := min(len(events), start+h)
	names, appW := m.eventNames(events[len(events)-end:len(events)-start], w)
	for i := start; i < end; i++ {
		ev := events[len(events)-1-i]
		y := len(out.lines)
		out.lines = append(out.lines, m.eventRow(ev, names[end-1-i], m.focus == focusEvents && i == cursor, sel, appW, w))
		out.hits = append(out.hits, hit{id: eventHitID(ev), x: 0, y: y, w: w, h: 1})
	}
	return below(out, h)
}

// configLabel is the app column of an app-less event: a config reload, which
// is no app's.
const configLabel = "config"

const (
	eventAppW    = 12 // the app column of an event row, the least one
	eventAppMaxW = 28 // the widest one, for host/app
)

// eventNames are the events' app column on the current screen, and its width in a
// panel w cells wide inside. With several hosts on the screen an app is host/app:
// the same name may run on two of them. An app the snapshot no longer has is its
// key.
func (m Model) eventNames(evs []model.Event, w int) (names []string, appW int) {
	hosts := 0
	for _, p := range m.snap.Hosts {
		if m.inScope(p.Name) {
			hosts++
		}
	}
	names, appW = make([]string, len(evs)), eventAppW
	for i, ev := range evs {
		names[i] = ev.App
		if st, ok := m.statusOf(ev.App); ok {
			names[i] = m.label(ev.App)
			switch {
			case hosts < 2:
			case m.hostIndex(st.Host) < 0: // it left the config
				names[i] = st.Host + "/" + names[i]
			default:
				names[i] = m.hostName(st.Host) + "/" + names[i]
			}
		}
		if hosts > 1 {
			appW = max(appW, lipgloss.Width(names[i]))
		}
	}
	if hosts > 1 {
		appW = min(min(appW, eventAppMaxW), w/3)
		for i := range names {
			names[i] = cutHost(names[i], appW)
		}
	}
	return names, appW
}

// cutHost is a host/app name in w cells: the host is cut before the app, and left
// out when two cells of it do not fit.
func cutHost(name string, w int) string {
	i := strings.LastIndex(name, "/")
	if i < 0 || lipgloss.Width(name) <= w {
		return name
	}
	host, app := name[:i], name[i+1:]
	if room := w - 1 - lipgloss.Width(app); room >= 2 {
		return ansi.Truncate(host, room, "…") + "/" + app
	}
	return app
}

// eventRow is one tail row in fixed columns: time (the day, when it is not
// today) · action · app · result · summary. Each column is cut to its width; the
// summary takes the rest. name is what the app column, appW cells wide, shows.
// sel is the selected app (its rows are bold), passed in: it costs a row lookup.
func (m Model) eventRow(ev model.Event, name string, selected bool, sel string, appW, w int) string {
	rl := r(m.opts.Theme)
	seg := lipgloss.NewStyle()
	if selected {
		seg = seg.Background(rl.Panel)
	}
	result := rl.Dim
	switch eventSync(ev.Result) {
	case model.SyncSynced:
		result = rl.OK
	case model.SyncOutOfSync:
		result = rl.Warn
	case model.SyncError:
		result = rl.Danger
	}
	app := seg.Foreground(rl.Text).Render(name)
	if selected || (sel != "" && ev.App == sel) {
		app = seg.Foreground(rl.Text).Bold(true).Render(name)
	}
	if ev.App == "" {
		app = seg.Foreground(rl.Dim).Render(configLabel)
	}
	const timeW, actW, resW = 8, 7, 9
	gap := seg.Render(" ")
	cells := []string{
		cellFill(seg.Foreground(rl.Dim).Render(m.clockOrDay(ev.Time, "15:04:05")), timeW, seg),
		cellFill(seg.Foreground(rl.Soft).Render(shortVerb(ev.Action)), actW, seg),
		cellFill(app, appW, seg),
		cellFill(seg.Foreground(result).Render(ev.Result), resW, seg),
		cellFill(seg.Foreground(rl.Soft).Render(ev.Summary), max(0, w-timeW-actW-appW-resW-4), seg),
	}
	return strings.Join(cells, gap)
}

// oneLineBar is a single-row bar: left and right content, spaces between,
// truncated (never wrapped) to w. The style covers every cell: each reset in
// the content (the end of a styled span) is followed by the style's own opening
// sequence, so the bar's background goes on after it.
func oneLineBar(w int, left, right string, style lipgloss.Style) block {
	left, right = oneLineText(left), oneLineText(right)
	line := fit(truncateW(left, w), w)
	if gap := w - lipgloss.Width(left) - lipgloss.Width(right); gap >= 0 {
		line = left + strings.Repeat(" ", gap) + right
	}
	open, _, _ := strings.Cut(style.Render("x"), "x")
	line = strings.NewReplacer("\x1b[m", "\x1b[m"+open, "\x1b[0m", "\x1b[0m"+open).Replace(line)
	return block{w: w, lines: []string{fit(style.Render(line), w)}}
}
