package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// The Keys dialog (?): every line of the shortcut table, in groups, with what works on
// the page behind it bright and the rest dimmed.

// keyGroups are the groups in the order they fill the columns.
var keyGroups = []string{groupMove, groupFind, groupApp, groupPage, groupNew, groupDraft, groupDocker, groupSeagull, groupScreen}

// The columns, in cells: the keys and what they do. keysCol is a column with the gap
// after it, and keysMinCol the least one that has whole lines.
const (
	keysKeyW   = 10
	keysCol    = 46
	keysMinCol = 42
	keysGap    = 2
	keysCols   = 4
)

// keyLine is one line: the shortcuts of a group that have one text.
type keyLine struct {
	keys []string
	desc string
	from []*shortcut
}

// keyLines are a group's lines, in the table's order.
func keyLines(group string) []keyLine {
	var out []keyLine
	for i := range keymap {
		s := &keymap[i]
		if s.group != group {
			continue
		}
		at := slices.IndexFunc(out, func(l keyLine) bool { return l.desc == s.desc })
		if at < 0 {
			out, at = append(out, keyLine{desc: s.desc}), len(out)
		}
		out[at].from = append(out[at].from, s)
		for _, k := range s.keys {
			if !slices.Contains(out[at].keys, k) {
				out[at].keys = append(out[at].keys, k)
			}
		}
	}
	return out
}

// keysShown are the lines whose keys are not written one after the other.
var keysShown = map[string]string{
	"up/k/down/j":    "↑/↓ j/k",
	"left/h/right/l": "←/→ h/l",
	"tab/shift+tab":  "tab",
	"[/]":            "[ ]",
	"q/ctrl+c":       "q",
}

var keyNames = map[string]string{"left": "←", "right": "→", "pgdown": "pgdn", "ctrl+p": "^p"}

// shown is the line's keys as they are written.
func (l keyLine) shown() string {
	if s, ok := keysShown[strings.Join(l.keys, "/")]; ok {
		return s
	}
	names := make([]string, len(l.keys))
	for i, k := range l.keys {
		names[i] = k
		if n := keyNames[k]; n != "" {
			names[i] = n
		}
	}
	return strings.Join(names, "/")
}

// keyWorks reports whether s does something on the page on show, from any panel of it. A
// key of the selected app must act on that one.
func (m Model) keyWorks(s *shortcut) bool {
	app := m.onPage().paletteApp()
	for _, f := range []focus{focusSidebar, focusMain, focusFacts, focusImage, focusActivity, focusLogs, focusEvents} {
		at := m
		if at.focus = f; !m.focusShown(f) || s.app && (app == "" || at.paletteApp() != app) || !at.keyActs(s) {
			continue
		}
		if s.run == nil || slices.ContainsFunc(s.keys, func(k string) bool { return at.shortcutFor(k) == s }) {
			return true
		}
	}
	return false
}

// openKeys opens the dialog at its top, with no search.
func (m *Model) openKeys() { m.keymap, m.keysQuery, m.keysTyping = true, "", false }

// searchKeys sets the search; what matches shows from the top.
func (m *Model) searchKeys(q string) { m.keysQuery, m.dlg.off = q, 0 }

// handleKeysKey: j/k scroll, / searches, esc clears the search, then closes; q and ? close.
// While the search is typed it takes the other keys. The rest do nothing.
func (m Model) handleKeysKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	key := msg.String()
	if m.keysTyping {
		switch key {
		case "enter":
			m.keysTyping = false
		case "esc":
			m.keysTyping = false
			m.searchKeys("")
		case "up":
			m.nudgeDialog(-1)
		case "down":
			m.nudgeDialog(1)
		default:
			if q := editText(m.keysQuery, msg); q != m.keysQuery {
				m.searchKeys(q)
			}
		}
		return m, nil
	}
	switch key {
	case "up", "k":
		m.nudgeDialog(-1)
	case "down", "j":
		m.nudgeDialog(1)
	case "/":
		m.keysTyping = true
		m.searchKeys("")
	case "esc":
		if m.keysQuery != "" {
			m.searchKeys("")
			return m, nil
		}
		m.keymap = false
	case "q", "?":
		m.keymap = false
	}
	return m, nil
}

// keysColumns is how many columns the terminal has room for, and the dialog's width.
func (m Model) keysColumns() (n, w int) {
	n = clamp((m.width-dialogMargin-2*dialogEdge+keysGap)/keysMinCol, 1, keysCols)
	if n == 1 {
		return 1, dialogW
	}
	return n, n*keysCol - keysGap + 2*dialogEdge
}

// keysHead says what is bright, naming the selected app.
func (m Model) keysHead(mb *modalBody) {
	rl := r(m.opts.Theme)
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	app := m.onPage().paletteApp()
	st, ok := m.statusOf(app)
	if !ok {
		mb.text("What works here is bright. The rest is dimmed.", soft)
		return
	}
	before, after := "What works on the selected app, ", ", is bright. The rest is dimmed."
	name := visible(m.hostName(st.Host) + " / " + m.label(app))
	if lipgloss.Width(before+name+after) > mb.w {
		mb.text(before+name+after, soft)
		return
	}
	mb.row(soft.Render(before) + soft.Bold(true).Foreground(rl.Text).Render(name) + soft.Render(after))
}

// keysGroup is a group w cells wide: its name, a blank row if airy, and its lines that
// match the search. It has no line when none does.
func (m Model) keysGroup(group string, w int, airy bool) block {
	rl := r(m.opts.Theme)
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	q := strings.ToLower(strings.TrimSpace(m.keysQuery))
	out, any := block{w: w}, false
	for _, l := range keyLines(group) {
		if !strings.Contains(strings.ToLower(l.shown()), q) && !strings.Contains(strings.ToLower(l.desc), q) {
			continue
		}
		key, text := dim, dim
		if slices.ContainsFunc(l.from, m.keyWorks) {
			key, text, any = dim.Foreground(rl.Accent).Bold(true), dim.Foreground(rl.Text), true
		}
		out.lines = append(out.lines, fit(key.Render(l.shown()), keysKeyW)+fit(text.Render(l.desc), w-keysKeyW))
	}
	if len(out.lines) == 0 {
		return out
	}
	head := dim
	if any {
		head = head.Foreground(rl.Soft).Bold(true)
	}
	top := block{w: w, lines: []string{fit(head.Render(group), w)}}
	if airy {
		top = vstack(top, blank(w, 1))
	}
	return vstack(top, out)
}

// columnsOf splits the groups, kept in order, over n columns so that the tallest is as
// short as it can be. A blank row is between two groups.
func columnsOf(groups []block, n int) (cols [][]block, tall int) {
	if n <= 1 || len(groups) <= 1 {
		for i, g := range groups {
			tall += len(g.lines) + btoi(i > 0)
		}
		return [][]block{groups}, tall
	}
	tall = -1
	for k, h := 1, 0; k <= len(groups); k++ {
		h += len(groups[k-1].lines) + btoi(k > 1)
		rest, restTall := columnsOf(groups[k:], n-1)
		if t := max(h, restTall); tall < 0 || t < tall {
			cols, tall = append([][]block{groups[:k]}, rest...), t
		}
	}
	return cols, tall
}

// keysBody is the groups in n columns of w cells in all.
func (m Model) keysBody(n, w int, airy bool) block {
	colW := (w - (n-1)*keysGap) / n
	var groups []block
	for _, g := range keyGroups {
		if b := m.keysGroup(g, colW, airy); len(b.lines) > 0 {
			groups = append(groups, b)
		}
	}
	cols, tall := columnsOf(groups, n)
	var parts []block
	for i, col := range cols {
		if i > 0 {
			parts = append(parts, blank(keysGap, tall))
		}
		b := block{w: colW}
		for j, g := range col {
			if j > 0 {
				b = vstack(b, blank(colW, 1))
			}
			b = vstack(b, g)
		}
		parts = append(parts, b)
	}
	return hstack(parts...)
}

// keysDialog is the dialog: what is bright, then the groups; the search stays above the
// key line.
func (m Model) keysDialog() dialog {
	rl := r(m.opts.Theme)
	n, w := m.keysColumns()
	mb := m.dialogBody(w, "Keys")
	m.keysHead(mb)
	mb.gap()
	body := m.keysBody(n, mb.w, true)
	if len(mb.b.lines)+len(body.lines)+2 > m.dialogRoom() {
		body = m.keysBody(n, mb.w, false)
	}
	if len(body.lines) == 0 {
		mb.text("no key matches", lipgloss.NewStyle().Foreground(rl.Dim))
	}
	mb.add(block{w: mb.w, lines: body.lines})
	d := dialog{body: mb, keys: [][2]string{{"/", "search"}, {"esc", "close"}}}
	if m.keysQuery != "" || m.keysTyping {
		d.foot = newDialogBody(m.dialogWidth(w))
		d.foot.row(lipgloss.NewStyle().Bold(true).Foreground(rl.Accent).Render("/ ") +
			valueCells(rl, max(1, mb.w-2), m.keysTyping, func(seg lipgloss.Style, w int) string {
				return inputCells(rl, seg, visible(m.keysQuery), "", m.keysTyping, w)
			}))
		d.keys = [][2]string{{"/", "search again"}, {"esc", "clear it"}}
		if m.keysTyping {
			d.keys = [][2]string{{"enter", "keep the search"}, {"esc", "clear it"}}
		}
	}
	return d
}
