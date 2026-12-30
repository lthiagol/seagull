package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// tableHead is the lines above a table's first row: the heads and the rule.
const tableHead = 2

// column is one table column. It is as wide as the widest of its cells and its
// head, at least min and at most max (0 = no limit).
type column struct {
	head     string
	min, max int
	// drop is the column's turn to go when the row is too wide: 1 first, then
	// 2, … (of equal ones the last goes first); 0 = always shown.
	drop  int
	flex  bool // takes the width that is left, whatever its cells need; at most one column
	right bool // aligned right, for numbers
}

// tableRow is one table row: a styled cell per column. A selected row's
// background is the table's to draw: it goes under every cell that has none of
// its own.
type tableRow struct {
	cells    []string
	hit      string // the row's hit id; "" = none
	selected bool
	off      bool // out of the window: it counts for the widths, and its line stays empty
}

// tableBlock draws a table w cells wide: the heads, a rule, then the rows, with
// gap cells between columns. When the columns don't fit, whole ones go in their
// drop order; only then are the others cut, the last one first.
func (m Model) tableBlock(cols []column, rows []tableRow, gap, w int) block {
	w = max(0, w)
	rl := r(m.opts.Theme)
	head := lipgloss.NewStyle().Bold(true).Foreground(rl.Dim)
	selected := lipgloss.NewStyle().Background(rl.Panel)

	// Each cell is flattened and measured once, here.
	need := make([]int, len(cols))
	heads := make([]tableCell, len(cols))
	for i, c := range cols {
		heads[i] = newTableCell(head.Render(c.head))
		need[i] = heads[i].w
	}
	cells := make([][]tableCell, len(rows))
	for y, row := range rows {
		cells[y] = make([]tableCell, len(cols))
		for i := range min(len(cols), len(row.cells)) {
			cells[y][i] = newTableCell(row.cells[i])
			need[i] = max(need[i], cells[y][i].w)
		}
	}
	shown, widths := fitColumns(cols, need, gap, w)

	line := func(cells []tableCell) string {
		var b strings.Builder
		used := 0
		for n, i := range shown {
			if n > 0 {
				b.WriteString(strings.Repeat(" ", gap))
				used += gap
			}
			b.WriteString(cells[i].fill(widths[n], cols[i].right))
			used += widths[n]
		}
		b.WriteString(strings.Repeat(" ", w-used))
		return b.String()
	}
	out := block{w: w, exact: true, lines: []string{
		line(heads),
		lipgloss.NewStyle().Foreground(rl.Border).Render(strings.Repeat("─", w)),
	}}
	for y, row := range rows {
		if row.off {
			out.lines = append(out.lines, "")
			continue
		}
		ln := line(cells[y])
		if row.selected {
			ln = oneLineBar(w, ln, "", selected).lines[0]
		}
		if row.hit != "" {
			out.hits = append(out.hits, hit{id: row.hit, x: 0, y: len(out.lines), w: w, h: 1})
		}
		out.lines = append(out.lines, ln)
	}
	return out
}

// fitColumns is which columns a row of w cells shows, by index, and how wide
// each is. need is the widest content of each column, its head included.
func fitColumns(cols []column, need []int, gap, w int) (shown, widths []int) {
	total := -gap // no gap before the first
	for i, c := range cols {
		n := max(need[i], c.min)
		if c.max > 0 {
			n = min(n, c.max)
		}
		if c.flex {
			n = max(1, c.min)
		}
		shown, widths = append(shown, i), append(widths, n)
		total += n + gap
	}
	remove := func(n int) {
		total -= widths[n] + gap
		shown = append(shown[:n], shown[n+1:]...)
		widths = append(widths[:n], widths[n+1:]...)
	}
	for total > w {
		next := -1
		for n, i := range shown {
			if d := cols[i].drop; d > 0 && (next < 0 || d <= cols[shown[next]].drop) {
				next = n
			}
		}
		if next < 0 {
			break
		}
		remove(next)
	}
	// Nothing left to drop: cut from the last column on, each down to one cell,
	// and leave out the last ones that have no cell even then.
	for len(shown) > 0 {
		least := (len(shown) - 1) * gap
		for _, n := range widths {
			least += min(n, 1)
		}
		if least <= w {
			break
		}
		remove(len(shown) - 1)
	}
	for n := len(widths) - 1; n >= 0 && total > w; n-- {
		cut := min(total-w, max(0, widths[n]-1))
		widths[n] -= cut
		total -= cut
	}
	for n, i := range shown {
		if c := cols[i]; c.flex && total < w {
			widths[n] += w - total
			if c.max > 0 {
				widths[n] = min(widths[n], max(c.max, c.min))
			}
			break
		}
	}
	return shown, widths
}

// tableCell is a cell's text on one line and its width.
type tableCell struct {
	text string
	w    int
}

func newTableCell(s string) tableCell {
	s = oneLineText(s)
	return tableCell{text: s, w: ansi.StringWidth(s)}
}

// fill is the cell cut or padded to exactly w cells.
func (c tableCell) fill(w int, right bool) string {
	if w <= 0 {
		return ""
	}
	if c.w > w {
		c = newTableCell(ansi.Truncate(c.text, w, "…"))
	}
	pad := strings.Repeat(" ", w-c.w)
	if right {
		return pad + c.text
	}
	return c.text + pad
}
