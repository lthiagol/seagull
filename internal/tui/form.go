package tui

import (
	"cmp"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The parts the forms and the lists of the dialogs share: a labelled field, a choice, the
// name to type, a picked row and a marked line.

const (
	formLabelW = 12 // the labels' column
	minFieldW  = 16 // under this the name to type goes above its field
	pickNameW  = 18 // the names' column of a list, with the gap after it
)

// input adds a text field to a form: empty stands in it, dim, while it has no text.
func (mb *modalBody) input(rl roles, label, text, empty string, on bool) {
	mb.fieldRow(rl, label, on, func(seg lipgloss.Style, w int) string {
		return inputCells(rl, seg, visible(text), visible(empty), on, w)
	})
}

// choice adds a field that ←/→ changes: its value, then the other choices.
func (mb *modalBody) choice(rl roles, label, value string, others []string, on bool) {
	mb.fieldRow(rl, label, on, func(seg lipgloss.Style, _ int) string {
		s := seg.Foreground(rl.Text).Render(visible(value))
		if len(others) > 0 {
			s += seg.Foreground(rl.Dim).Render("  ←/→ " + visible(strings.Join(others, ", ")))
		}
		return s
	})
}

// fieldRow adds a form's row: the label, and the value that draw makes in w cells. The
// field that has the focus is a filled strip.
func (mb *modalBody) fieldRow(rl roles, label string, on bool, draw func(seg lipgloss.Style, w int) string) {
	lw := max(formLabelW, mb.labelW)
	mb.field(block{w: mb.w, lines: []string{labelCells(rl, label, lw, on) + valueCells(rl, max(1, mb.w-lw), on, draw)}}, on)
}

// labelCells is a label in w cells, the last one blank.
func labelCells(rl roles, label string, w int, on bool) string {
	st := lipgloss.NewStyle().Foreground(rl.Dim)
	if on {
		st = lipgloss.NewStyle().Foreground(rl.Accent).Bold(true)
	}
	return cellFill(st.Render(ansi.Truncate(visible(label), w-1, "…")), w, lipgloss.NewStyle())
}

func valueCells(rl roles, w int, on bool, draw func(seg lipgloss.Style, w int) string) string {
	seg := lipgloss.NewStyle()
	if on {
		seg = seg.Background(rl.Panel)
	}
	return cellFill(draw(seg, w), w, seg)
}

// inputCells is a field's text in at most w cells: with the focus its end and the caret,
// else its start.
func inputCells(rl roles, seg lipgloss.Style, text, empty string, on bool, w int) string {
	value := seg.Foreground(rl.Text)
	s := ansi.Truncate(text, w, "…")
	if on {
		s = endOf(text, w-1) + "▏"
	}
	out := value.Render(s)
	if text == "" {
		out += seg.Foreground(rl.Dim).Render(empty)
	}
	return out
}

// endOf is the end of s in at most w cells: what is being typed stays in sight.
func endOf(s string, w int) string {
	n := ansi.StringWidth(s)
	if n <= w {
		return s
	}
	for cut := n - w + 1; cut <= n; cut++ { // a wide character at the cut may stay whole
		if end := ansi.TruncateLeft(s, cut, ""); ansi.StringWidth(end) < w {
			return "…" + end
		}
	}
	return ""
}

// typeName adds the field that takes the name of what goes. The label says the whole name,
// on rows of its own where there is no room for it beside the field.
func (mb *modalBody) typeName(rl roles, name, text string) {
	label := "type " + visible(name)
	lw := max(formLabelW, lipgloss.Width(label)+2)
	y := len(mb.b.lines)
	beside := ""
	if mb.w-lw < minFieldW {
		mb.text(label, lipgloss.NewStyle().Foreground(rl.Accent).Bold(true))
		lw = 0
	} else {
		beside = labelCells(rl, label, lw, true)
	}
	mb.row(beside + valueCells(rl, mb.w-lw, true, func(seg lipgloss.Style, w int) string {
		return inputCells(rl, seg, visible(text), "", true, w)
	}))
	mb.focus = mb.since(y)
}

// others is the names after the one at i, and round to those before it: the order in
// which → goes through them.
func others(names []string, i int) []string {
	if i < 0 || i >= len(names) {
		return nil
	}
	return append(slices.Clone(names[i+1:]), names[:i]...)
}

// marked adds a line with a mark before it; its next rows start under its text.
func (mb *modalBody) marked(mark string, markSt lipgloss.Style, text string, st lipgloss.Style) {
	for _, ln := range wrapWords(text, max(1, mb.w-2)) {
		mb.row(cellFill(markSt.Render(mark), 2, lipgloss.NewStyle()) + st.Render(ln))
		mark = ""
	}
}

// pickedRow is a row of a list with a cursor: mark and name, then what the row says
// beside it, or under it where the name or the box leaves no room.
func pickedRow(rl roles, mark, name string, nameW int, text string, textSt lipgloss.Style, picked bool, w int) block {
	seg, cur := lipgloss.NewStyle(), "  "
	if picked {
		seg, cur = seg.Background(rl.Panel), "▸ "
	}
	head := seg.Foreground(rl.Accent).Render(cur)
	if mark != "" {
		head += mark + seg.Render(" ")
	}
	headW := lipgloss.Width(head)
	named := head + seg.Bold(picked).Foreground(rl.Text).Render(name)
	textSt = textSt.Background(seg.GetBackground())
	b := block{w: w}
	indent := headW + nameW
	if lipgloss.Width(name) >= nameW || w-indent < minFieldW {
		b.lines = append(b.lines, cellFill(named, w, seg))
		named, indent = "", headW
	}
	for _, ln := range wrapWords(text, max(1, w-indent)) {
		b.lines = append(b.lines, cellFill(cellFill(named, indent, seg)+textSt.Render(ln), w, seg))
		named = ""
	}
	if len(b.lines) == 0 {
		b.lines = []string{cellFill(named, w, seg)}
	}
	return b
}

// blockingFirst is the clashes, those that block first.
func blockingFirst(clashes []model.DraftClash) []model.DraftClash {
	clashes = slices.Clone(clashes)
	slices.SortStableFunc(clashes, func(a, b model.DraftClash) int {
		return cmp.Compare(btoi(b.Blocking), btoi(a.Blocking))
	})
	return clashes
}
