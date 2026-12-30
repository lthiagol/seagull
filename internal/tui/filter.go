package tui

import (
	"slices"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The APPS filters: a fuzzy text match on the app name (or its host) set with
// `/`, and a status chip set with `f` or a click. Both narrow the sidebar, and the
// Overview where it has an APPS table (overviewFiltered); the events tail is not
// filtered.

// filterField is the text of the APPS filter and whether it is being typed. The top
// bar shows it (filterChip).
type filterField struct {
	text  string
	typed bool
}

func (f filterField) Value() string      { return f.text }
func (f filterField) Focused() bool      { return f.typed }
func (f *filterField) SetValue(s string) { f.text = s }
func (f *filterField) Reset()            { f.text = "" }
func (f *filterField) Focus()            { f.typed = true }
func (f *filterField) Blur()             { f.typed = false }

// statusFilters are the status chips in cycle order. "" is all.
var statusFilters = []string{"", "problems", "updates", "paused"}

// statusName is a status filter's chip label.
func statusName(s string) string {
	if s == "" {
		return "all"
	}
	return s
}

// statusMatches reports whether st passes the status filter: problems is what
// NEEDS ATTENTION lists above its notes, updates is an app with a newer image,
// paused is a paused app.
func (m Model) statusMatches(st *model.AppStatus) bool {
	switch m.status {
	case "problems":
		return m.hasProblem(st)
	case "updates":
		return len(st.Updates) > 0
	case "paused":
		return st.Paused
	}
	return true
}

// query is the text filter, trimmed.
func (m Model) query() string {
	return strings.TrimSpace(m.filter.Value())
}

// filtering reports whether a text or status filter narrows the APPS panel.
func (m Model) filtering() bool {
	return m.query() != "" || m.status != ""
}

// filterKey tells one filter from another.
func (m Model) filterKey() string { return m.status + "\x00" + m.query() }

// filterShown is whether the APPS status chips show: the filter is open or set.
func (m Model) filterShown() bool {
	return m.filter.Focused() || m.filtering()
}

// matches reports whether an app passes both filters. The text matches the
// app name, or else its host name.
func (m Model) matches(st *model.AppStatus) bool {
	if !m.statusMatches(st) {
		return false
	}
	q := m.query()
	if q == "" {
		return true
	}
	_, _, byName := fuzzyMatch(q, st.App)
	_, _, byHost := fuzzyMatch(q, st.Host)
	return byName || byHost
}

// hostApps lists the apps of host that pass the filters, in snapshot order.
// While the text filter is set they are ranked best match first, ties by name.
func (m Model) hostApps(host string) []*model.AppStatus {
	var out []*model.AppStatus
	for i := range m.snap.Apps {
		st := &m.snap.Apps[i]
		if st.Host == host && !m.isDraft(st.App) && !m.isPreview(st.App) && m.matches(st) {
			out = append(out, st)
		}
	}
	if q := m.query(); q != "" {
		sort.SliceStable(out, func(i, j int) bool {
			si, sj := nameScore(q, out[i].App), nameScore(q, out[j].App)
			if si != sj {
				return si > sj
			}
			return out[i].App < out[j].App
		})
	}
	return out
}

// nameScore ranks app by the fuzzy score of its name; 0 when the name does
// not match (a host-only match ranks last).
func nameScore(q, app string) int {
	score, _, ok := fuzzyMatch(q, app)
	if !ok {
		return 0
	}
	return score
}

// appRowCount counts the app rows in the sidebar.
func (m Model) appRowCount() int {
	n := 0
	for _, r := range m.sidebarRows() {
		if r.kind == rowApp {
			n++
		}
	}
	return n
}

// noAppMatch is a filter that hides every app: nothing is selected then.
func (m Model) noAppMatch() bool {
	return m.filtering() && m.appRowCount() == 0
}

// setStatus sets the status filter by chip name ("all" clears it) and keeps
// the cursor in range.
func (m *Model) setStatus(name string) {
	if name == "all" {
		name = ""
	}
	m.status = name
	m.clampCursor()
}

// cycleStatus steps the status filter by d through statusFilters.
func (m *Model) cycleStatus(d int) {
	i := slices.Index(statusFilters, m.status)
	m.setStatus(statusName(statusFilters[(i+d+len(statusFilters))%len(statusFilters)]))
}

// clearFilter is esc's share of the filter: the text first, then the status.
// It reports whether it cleared anything, so the esc press stops there.
func (m *Model) clearFilter() bool {
	switch {
	case m.filter.Value() != "":
		m.filter.Reset()
	case m.status != "":
		m.status = ""
	default:
		return false
	}
	m.clampCursor()
	return true
}

// statusChips is the APPS status row: all, problems, updates and paused. The
// active chip is a solid Accent chip, the others Panel with Soft text, like
// the main tabs. Chips that don't fit w go on a second line. Its hits are
// filter:<name>.
func (m Model) statusChips(w int) block {
	rl := r(m.opts.Theme)
	items := func(pad int) []barItem {
		out := make([]barItem, 0, len(statusFilters))
		for _, s := range statusFilters {
			it := barItem{id: "filter:" + statusName(s), label: statusName(s), pad: pad, bg: rl.Panel, fg: rl.Soft}
			if s == m.status {
				it.bg, it.fg, it.bold = rl.Accent, rl.Bg, true
			}
			out = append(out, it)
		}
		return out
	}
	row, hits := barRow(items(1), w)
	if lipgloss.Width(row) <= w {
		return block{w: w, lines: []string{fit(row, w)}, hits: hits}
	}
	chips := items(0)
	n := len(chips)
	for n > 1 && rowWidth(chips[:n], make([]int, n), 1) > w {
		n--
	}
	out := block{w: w}
	for _, part := range [][]barItem{chips[:n], chips[n:]} {
		if len(part) > 0 {
			row, hits := barRow(part, w)
			out = vstack(out, block{w: w, lines: []string{fit(row, w)}, hits: hits})
		}
	}
	return out
}

// appName draws an app's name in the sidebar and the APPS table. The characters the text filter
// matched are bold Accent; the rest are Text, bold on the selected row.
func (m Model) appName(app string, seg lipgloss.Style, selected bool, rl roles) string {
	base := seg.Foreground(rl.Text).Bold(selected)
	_, idx, _ := fuzzyMatch(m.query(), app)
	if len(idx) == 0 {
		return base.Render(app)
	}
	hot := seg.Foreground(rl.Accent).Bold(true)
	marked := make(map[int]bool, len(idx))
	for _, i := range idx {
		marked[i] = true
	}
	var b strings.Builder
	for i, c := range []rune(app) {
		style := base
		if marked[i] {
			style = hot
		}
		b.WriteString(style.Render(string(c)))
	}
	return b.String()
}

// noAppsLine is the APPS row shown when the filter hides every app.
func noAppsLine(rl roles, w int) string {
	return fit(rl.styles().dim.Render("  no apps match"), w)
}
