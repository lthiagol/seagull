package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Dialogs: every overlay is one frame over its own page, dimmed: the title on
// the top border, the text from the left, its keys on the last line. The keys and
// the entries are hits that run what their keys run.

// The dialogs' widths, in cells. A box is never wider than the terminal less
// dialogMargin.
const (
	dialogW      = 72
	paletteW     = 104
	reportW      = 120 // the seal preview, an event or an operation
	dialogMargin = 4
	dialogEdge   = 3 // one border and the two blank cells beside the text
)

// minListRows is the rows the palette's list, which scrolls by itself, keeps on a short
// screen, taking the box's blank rows.
const minListRows = 6

// dialogWidth is the width of a box drawn most cells wide.
func (m Model) dialogWidth(most int) int {
	return min(m.width-dialogMargin, most)
}

// modalInner is the rows a box keeps inside its borders: the body (the screen
// less the top bar and the footer) less the two border rows.
func (m Model) modalInner() int {
	return max(1, m.height-4)
}

// dialogRoom is the rows a box has for its body: all but the key line.
func (m Model) dialogRoom() int {
	return max(1, m.modalInner()-1)
}

// dialog is an open dialog, ready to draw.
type dialog struct {
	id     string // the dialog and its step: another one starts at its top
	title  string // its body's
	danger bool   // it stops, removes or discards something: a red border
	body   *modalBody
	keys   [][2]string // the key line: key, label
	tag    string      // the bottom border's count, of the palette's list
	err    string      // the refusal the body shows, if any
	foot   *modalBody  // rows above the key line that do not scroll, nil for none
}

// dialogScroll is the open dialog's scroll: the first body row shown, of the
// dialog id names, the refusal it showed last, and whether the row its keys act
// on was in view.
type dialogScroll struct {
	id   string
	off  int
	err  string
	seen bool
	cur  int // the list's cursor
}

// dialog is the dialog on top; ok is false for the screen itself.
func (m Model) dialog() (d dialog, ok bool) {
	if m.memo == nil { // else it is part of a frame
		m.memo = &frameMemo{}
	}
	switch m.activeOverlay() {
	case ovActions:
		d = m.actionsDialog()
	case ovConfirm:
		d = m.confirmDialog()
	case ovEvent:
		d = m.eventDialog()
	case ovKeymap:
		d = m.keysDialog()
	case ovPalette:
		d = m.paletteDialog()
	case ovDraft:
		d = m.draftDialog()
	default:
		return d, false
	}
	d.id = fmt.Sprintf("%d|%s", m.activeOverlay(), d.id)
	d.title = d.body.title
	under := d.body
	if d.foot != nil {
		under = d.foot
	}
	under.gap()
	under.gap()
	return d, true
}

// footBody is the rows of text a dialog's body keeps, if it has them, before the rows
// that do not scroll keep their blank ones.
const footBody = 12

// footRows is the rows of d that do not scroll, as they fit the screen.
func (m Model) footRows(d dialog) block {
	if d.foot == nil {
		return block{w: d.body.w}
	}
	return d.foot.fit(m.dialogRoom() - min(d.body.solid(), footBody)).b
}

// dialogRows is d's body as it fits the screen, the first row shown and how
// many are. Blank rows go first; a body still too long scrolls.
func (m Model) dialogRows(d dialog) (mb *modalBody, off, h int) {
	room := max(1, m.dialogRoom()-len(m.footRows(d).lines))
	mb = d.body.fit(room)
	h = min(len(mb.b.lines), room)
	if m.dlg.id == d.id {
		off = scrollFit(m.dlg.off, len(mb.b.lines), h)
	}
	return mb, off, h
}

// dialogBox draws d: ╭─ title ──╮, the body, the key line, and the rows shown
// over the total on the bottom border when some are not.
func (m Model) dialogBox(d dialog) block {
	rl := r(m.opts.Theme)
	accent := rl.Accent
	if d.danger {
		accent = rl.Danger
	}
	border := lipgloss.NewStyle().Foreground(accent)
	mb, off, h := m.dialogRows(d)
	w, tag := mb.w+2*dialogEdge, d.tag
	if n := len(mb.b.lines); n > h {
		tag = m.rangeTag(off, off+h, n)
	}
	rows := vstack(blockWindow(mb.b, off, mb.w, h), m.footRows(d), m.keyLine(d.keys, mb.w))
	pad := blank(dialogEdge-2, len(rows.lines)) // panelRows adds the other cell
	return vstack(
		block{w: w, lines: []string{borderRow("╭", "╮", d.title, "", w, border, border.Bold(true))}},
		panelRows(hstack(pad, rows, pad), w, len(rows.lines), border),
		block{w: w, lines: []string{borderRow("╰", "╯", "", tag, w, border, border)}},
	)
}

// rangeTag is the count on a bottom border: rows from (0-based) to to, of n.
func (m Model) rangeTag(from, to, n int) string {
	return lipgloss.NewStyle().Foreground(r(m.opts.Theme).Dim).Render(fmt.Sprintf("%d-%d/%d", from+1, to, n))
}

// keyLine is a dialog's keys from the left, fitted to w as the footer's are,
// each one a hit that does what the key does.
func (m Model) keyLine(keys [][2]string, w int) block {
	rl := r(m.opts.Theme)
	out := block{w: w}
	line, x := "", 0
	for i, h := range fitHints(rl, keyHints(keys), w, hintGap) {
		if i > 0 {
			line += hintGap
			x += len(hintGap)
		}
		s := hintText(rl, h)
		if h.key == nextPrev {
			out.hits = append(out.hits, nextPrevHits(h.label, x)...)
		} else if id := m.keyHit(h.key); id != "" {
			out.hits = append(out.hits, hit{id: id, x: x, y: 0, w: lipgloss.Width(s), h: 1})
		}
		line += s
		x += lipgloss.Width(s)
	}
	out.lines = []string{fit(line, w)}
	return out
}

// nextPrev is the two keys of a list of events as one hint; its label names what each
// does, a comma between.
const nextPrev = "n/p"

// nextPrevHits are the hits of that hint at x: each key, and its own part of the label.
func nextPrevHits(label string, x int) []hit {
	next, prev, _ := strings.Cut(label, ", ")
	at := x + len(nextPrev) + 1
	return []hit{
		{id: "dlgkey:n", x: x, w: 1, h: 1}, {id: "dlgkey:p", x: x + 2, w: 1, h: 1},
		{id: "dlgkey:n", x: at, w: len(next), h: 1}, {id: "dlgkey:p", x: at + len(next) + 2, w: len(prev), h: 1},
	}
}

// keyHit is the hit id of a key on the open dialog's key line, "" for a pair
// of keys (j/k), which has no one thing to do.
func (m Model) keyHit(key string) string {
	switch ov := m.activeOverlay(); {
	case ov == ovConfirm && key == "y":
		return "confirm:yes"
	case ov == ovConfirm:
		return "confirm:no"
	case ov == ovEvent && key == "esc":
		return "modal:close"
	}
	if _, ok := keyPress(key); !ok {
		return ""
	}
	return "dlgkey:" + key
}

// keyPress is the key press a key line's name stands for.
func keyPress(key string) (tea.KeyPressMsg, bool) {
	switch key {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}, true
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}, true
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}, true
	case "ctrl+s":
		return tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}, true
	}
	if rs := []rune(key); len(rs) == 1 {
		return tea.KeyPressMsg{Code: rs[0], Text: key}, true
	}
	return tea.KeyPressMsg{}, false
}

// dialogKey runs the key a click on the key line names, as if it was pressed.
func (m Model) dialogKey(key string) (Model, tea.Cmd) {
	msg, ok := keyPress(key)
	if !ok {
		return m, nil
	}
	m, cmd := m.handleKey(msg)
	m.dialogFollow(msg)
	return m, cmd
}

// dialogPage scrolls the dialog on pgup and pgdown; false for any other key,
// and for the palette, which pages by itself.
func (m *Model) dialogPage(key string) bool {
	switch m.activeOverlay() {
	case ovActions, ovConfirm, ovEvent, ovDraft, ovKeymap:
	default:
		return false
	}
	switch key {
	case "pgup":
		m.scrollDialog(-1, true)
	case "pgdown":
		m.scrollDialog(1, true)
	default:
		return false
	}
	return true
}

// scrollDialog moves the open dialog by a page, or by a wheel step, in
// direction dir. A list with a cursor moves the cursor, and dialogFollow the
// view; a picked row taller than the box is read to its end first.
func (m *Model) scrollDialog(dir int, page bool) {
	d, ok := m.dialog()
	if !ok {
		return
	}
	mb, off, h := m.dialogRows(d)
	step := 3
	if page {
		step = h
	}
	if cur, n := m.picked(); n > 0 {
		if f := mb.focus; f.h > h {
			if to := clamp(off+dir*step, f.y, f.y+f.h-h); to != off {
				m.dlg.off = to
				return
			}
		}
		step = 1
		if page {
			step = max(1, mb.fieldsIn(off, h))
		}
		if to := clamp(cur+dir*step, 0, n-1); m.actionsOpen {
			m.moveActions(to)
		} else {
			m.draftUI.cur = to
		}
		return
	}
	end := max(0, len(mb.b.lines)-h)
	m.dlg = dialogScroll{id: d.id, off: scrollStep(off, dir, step, end, page), err: d.err}
}

// scrollStep is the offset one step (a page or a wheel step) from off in
// direction dir, kept in 0..end. A page back from the end lands where the last
// whole page down was, so paging up stops where paging down did.
func scrollStep(off, dir, step, end int, page bool) int {
	if rest := end % step; page && dir < 0 && off == end && rest > 0 {
		return end - rest
	}
	return clamp(off+dir*step, 0, end)
}

// nudgeDialog scrolls the open dialog's body by d rows.
func (m *Model) nudgeDialog(d int) {
	if dlg, ok := m.dialog(); ok {
		mb, off, h := m.dialogRows(dlg)
		m.dlg = dialogScroll{id: dlg.id, off: clamp(off+d, 0, max(0, len(mb.b.lines)-h)), err: dlg.err}
	}
}

// picked is the cursor of the open dialog's list and the rows it moves over; n
// is 0 for a dialog without a cursor (the palette keeps its own in view), and cur -1
// when no row has it.
func (m Model) picked() (cur, n int) {
	switch m.activeOverlay() {
	case ovActions:
		rows, _ := m.actionRows()
		return actionIndex(rows, m.actionsCur), len(rows)
	case ovDraft:
		return m.draftUI.cur, m.draftUI.picks()
	}
	return 0, 0
}

// dialogFollow runs after every message. A dialog or step that just opened
// starts at its top. A list's picked row is always in view. In a form or a text
// the reader's scroll stays until a key, a paste, a new refusal or a resize
// brings the focused field back; a resize leaves a prompt that was out of view.
func (m *Model) dialogFollow(msg tea.Msg) {
	d, ok := m.dialog()
	if !ok {
		m.dlg = dialogScroll{}
		return
	}
	mb, off, h := m.dialogRows(d)
	end := max(0, len(mb.b.lines)-h)
	opened := m.dlg.id != d.id
	refused := d.err != "" && (opened || d.err != m.dlg.err)
	if refused {
		off = mb.refusal.inWindow(off, h)
	}
	var moved, resized, input bool
	switch msg := msg.(type) {
	case tea.PasteMsg:
		moved = true
	case tea.KeyPressMsg:
		moved, input = msg.String() != "pgup" && msg.String() != "pgdown", true
	case tea.MouseWheelMsg:
		input = true
	case tea.WindowSizeMsg:
		resized = true
	}
	// The field comes last: when it and the refusal do not both fit, the field
	// and the refusal's first rows show.
	switch cur, n := m.picked(); {
	case n > 0 && mb.focus.h > h:
		// A row taller than the box: its first rows, then where the reader scrolls it.
		if opened || cur != m.dlg.cur {
			off = mb.focus.y
		}
		off = clamp(off, mb.focus.y, mb.focus.y+mb.focus.h-h)
	case n > 0:
		if input && cur == 0 {
			off = 0 // with the rows above the list
		} else if input && cur == n-1 {
			off = end // with the rows under it
		}
		off = mb.focus.inWindow(off, h)
	case opened:
		if mb.lead {
			off = mb.focus.inWindow(off, h)
		}
	case moved, refused, resized && (mb.lead || m.dlg.seen):
		off = mb.focus.inWindow(off, h)
	}
	off = clamp(off, 0, end)
	cur, _ := m.picked()
	m.dlg = dialogScroll{id: d.id, off: off, err: d.err, seen: mb.focus.within(off, h), cur: cur}
}

// overPage draws box over the screen's own page: dimmed, with none of its hits,
// so only the box takes a click. The box is centred between the two bars.
func (m Model) overPage(box block) block {
	x, y := (m.width-box.w)/2, (m.height-2-len(box.lines))/2
	return placeOver(dimmed(m.pageBlock(), r(m.opts.Theme)), box, max(0, x), 1+max(0, y))
}

// dimmed is b with every cell Dim on the bars' background, and no hits.
func dimmed(b block, rl roles) block {
	st := lipgloss.NewStyle().Foreground(rl.Dim).Background(rl.Bar)
	out := block{w: b.w, exact: true}
	for _, ln := range b.lines {
		out.lines = append(out.lines, st.Render(fit(ansi.Strip(ln), b.w)))
	}
	return out
}

// rowSpan is h rows of a body from row y on.
type rowSpan struct{ y, h int }

// inWindow is the start of a window of h rows, now at off, moved the least that
// shows the span: its first row when it is taller than the window.
func (s rowSpan) inWindow(off, h int) int {
	if s.h == 0 {
		return off
	}
	return min(s.y, max(off, s.y+s.h-h))
}

// within reports whether a window of h rows at off shows the whole span.
func (s rowSpan) within(off, h int) bool {
	return s.h > 0 && s.y >= off && s.y+s.h <= off+h
}

// modalBody collects a dialog's rows, w cells wide. spare holds its blank rows,
// the first ones a short screen drops (fit). fields is each form row's or list
// entry's rows. focus is the rows the keys act on
// (the focused field, the picked row) and refusal those of the last refusal.
// lead marks a focus to show as soon as the dialog opens: a form or a list,
// not a prompt under the text it asks about.
type modalBody struct {
	title   string
	w       int
	b       block
	spare   []int
	fields  []rowSpan
	focus   rowSpan
	refusal rowSpan
	lead    bool
	labelW  int // the labels' column of a form, 0 for formLabelW
}

// newDialogBody is the body of a box of width cells, with the blank row under
// its title.
func newDialogBody(width int) *modalBody {
	w := max(1, width-2*dialogEdge)
	mb := &modalBody{w: w, b: block{w: w}}
	mb.gap()
	return mb
}

// dialogBody is the body of a dialog called title, most cells wide. A title
// longer than its border is the first text too, so all of it can be read.
func (m Model) dialogBody(most int, title string) *modalBody {
	mb := newDialogBody(m.dialogWidth(most))
	mb.title = title
	if lipgloss.Width(title) > mb.w {
		mb.text(title, lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text))
		mb.gap()
	}
	return mb
}

// gap adds an empty row.
func (mb *modalBody) gap() {
	mb.spare = append(mb.spare, len(mb.b.lines))
	mb.add(blank(mb.w, 1))
}

// solid is the rows that are not blank ones.
func (mb *modalBody) solid() int { return len(mb.b.lines) - len(mb.spare) }

// fit is the body with blank rows left out, bottom up, until it has at most h
// rows or no blank row is left.
func (mb *modalBody) fit(h int) *modalBody {
	out := *mb
	out.fields = slices.Clone(mb.fields)
	spans := []*rowSpan{&out.focus, &out.refusal}
	for i := range out.fields {
		spans = append(spans, &out.fields[i])
	}
	for i := len(mb.spare) - 1; i >= 0 && len(out.b.lines) > h; i-- {
		y := mb.spare[i]
		out.b = dropRow(out.b, y)
		out.spare = mb.spare[:i]
		for _, s := range spans {
			switch {
			case y < s.y:
				s.y--
			case y < s.y+s.h:
				s.h--
			}
		}
	}
	return &out
}

// dropRow removes row y of b; the rows and hits below it move up one.
func dropRow(b block, y int) block {
	b.lines = append(b.lines[:y:y], b.lines[y+1:]...)
	var hits []hit
	for _, h := range b.hits {
		switch {
		case h.y < y:
			hits = append(hits, h)
		case h.y > y:
			h.y--
			hits = append(hits, h)
		}
	}
	b.hits = hits
	return b
}

// row adds s on one row.
func (mb *modalBody) row(s string) {
	mb.add(block{w: mb.w, lines: []string{fit(s, mb.w)}})
}

// text adds s word-wrapped to the width, one row per line, in style st.
func (mb *modalBody) text(s string, st lipgloss.Style) {
	for _, ln := range wrapWords(s, mb.w) {
		mb.row(st.Render(ln))
	}
}

// add appends the rows of b, with its hits.
func (mb *modalBody) add(b block) { mb.b = vstack(mb.b, b) }

// since is the rows added from row y on.
func (mb *modalBody) since(y int) rowSpan { return rowSpan{y: y, h: len(mb.b.lines) - y} }

// field adds a form's row, or a list's entry, that the keys act on when on.
func (mb *modalBody) field(b block, on bool) {
	y := len(mb.b.lines)
	mb.add(b)
	mb.fields = append(mb.fields, mb.since(y))
	if on {
		mb.focus, mb.lead = mb.since(y), true
	}
}

// fieldsIn is how many fields a window of h rows at off shows whole.
func (mb *modalBody) fieldsIn(off, h int) int {
	n := 0
	for _, s := range mb.fields {
		if s.within(off, h) {
			n++
		}
	}
	return n
}

// prompt adds the one row a dialog reads typed text on.
func (mb *modalBody) prompt(s string) {
	y := len(mb.b.lines)
	mb.row(s)
	mb.focus = mb.since(y)
}

// listRoom is the rows left for a list that scrolls by itself, in a dialog
// whose other rows are head: what the frame and its blank rows leave, and on a
// short screen up to minListRows of theirs.
func (m Model) listRoom(head *modalBody) int {
	const under = 2 // the blank rows above the key line
	room := m.dialogRoom()
	return max(1, max(room-len(head.b.lines)-under, min(minListRows, room-head.solid())))
}

// wrapWords breaks s into lines of at most w cells, at word boundaries. A
// word longer than w goes on in the next line.
func wrapWords(s string, w int) []string {
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && lipgloss.Width(line)+1+lipgloss.Width(word) <= w {
			line += " " + word
			continue
		}
		if line != "" {
			out = append(out, line)
		}
		for lipgloss.Width(word) > w {
			head := ansi.Truncate(word, w, "")
			if head == "" {
				break // not one character fits
			}
			out = append(out, head)
			word = word[len(head):]
		}
		line = word
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}
