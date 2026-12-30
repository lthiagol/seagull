package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// The operation log and the toasts. Every user-triggered operation (sync,
// refresh, lifecycle, pause/resume, orphan scan) is an opEntry in the session
// log; its finish raises a toast, a small box over the body's bottom-right
// corner. An app's operations are in its ACTIVITY (activity.go); the Ops tab lists
// the whole log, and enter opens an entry in the event modal with its full text.

// opLogCap is how many operations the log keeps; the oldest go first.
const opLogCap = 200

// Toasts: at most toastMax stack, newest on top, each toastW by toastH cells.
const (
	toastMax = 3
	toastW   = 36
	toastH   = 4
)

// opMinMsgW is the least width of the Ops tab's message: the took column goes
// first when there is less.
const opMinMsgW = 16

// opState is where an operation stands.
type opState int

const (
	opRunning opState = iota
	opOK
	opFailed
)

// opEntry is one operation of this session. text is its result: the status
// after a success, the error after a failure.
type opEntry struct {
	id    int
	verb  string
	app   string
	start time.Time
	dur   time.Duration
	state opState
	text  string
	noApp bool // app is no app's name: a git host, or all hosts

	published *model.PublishResult // a publish that worked: its dialog shows the entry to paste
}

// toast is one finished operation on screen. Its id is the operation's id,
// so the expiry and the hit (toast:<id>) name the same thing.
type toast struct {
	id     int
	title  string // app · verb
	detail string
	ok     bool
	heal   bool // a sync that took the app from drifted to Synced
}

// toastExpiredMsg ends a toast's life after toastFor.
type toastExpiredMsg struct {
	id int
}

// startOp logs an operation that just began and returns its id.
func (m *Model) startOp(verb, app string) int {
	m.opSeq++
	m.ops = append(m.ops, opEntry{id: m.opSeq, verb: verb, app: app, start: m.now(), state: opRunning})
	if over := len(m.ops) - opLogCap; over > 0 {
		m.ops = append([]opEntry(nil), m.ops[over:]...)
	}
	return m.opSeq
}

// startHostOp is startOp for an operation on no app: what names a git host, or all
// hosts.
func (m *Model) startHostOp(verb, what string) int {
	id := m.startOp(verb, what)
	m.ops[len(m.ops)-1].noApp = true
	return id
}

// opByID is the logged operation id, nil once the log has dropped it.
func (m Model) opByID(id int) *opEntry {
	for i := range m.ops {
		if m.ops[i].id == id {
			return &m.ops[i]
		}
	}
	return nil
}

// finishOp records the outcome of operation id and raises its toast: err
// (when set) makes it a failure with its error text, else text is the
// success status. It returns the toast's expiry timer.
func (m *Model) finishOp(id int, text string, err error) tea.Cmd {
	op := m.opByID(id)
	if op == nil {
		return nil
	}
	op.dur = m.now().Sub(op.start)
	if err != nil {
		op.state, op.text = opFailed, wireErr(err)
		if m.quotesDraft(op) {
			op.text = maskError(op.text)
		}
	} else {
		op.state, op.text = opOK, text
	}
	if !op.noApp && (op.verb == "edit" || op.verb == "rollback" || op.verb == "seal") {
		m.draftWrote(op.app)
	}
	m.toasts = append(m.toasts, toast{id: id, title: op.app + " · " + shortVerb(op.verb), detail: op.text, ok: err == nil})
	if over := len(m.toasts) - toastMax; over > 0 {
		m.toasts = slices.Clone(m.toasts[over:])
	}
	return tea.Tick(toastFor, func(time.Time) tea.Msg { return toastExpiredMsg{id: id} })
}

// quotesDraft reports whether op's error may quote the files of a draft or a preview.
func (m Model) quotesDraft(op *opEntry) bool {
	_, preview := m.previewInfo(op.app)
	return !op.noApp && (preview || m.isDraft(op.app) || op.verb == "create" || op.verb == "preview")
}

// dismissToast removes toast id when it is still on screen.
func (m *Model) dismissToast(id int) {
	m.toasts = slices.DeleteFunc(m.toasts, func(t toast) bool { return t.id == id })
}

// dismissTop removes the newest toast (the one on top), the x key.
func (m *Model) dismissTop() {
	if n := len(m.toasts); n > 0 {
		m.toasts = m.toasts[:n-1]
	}
}

// toastBox is one toast: a rounded box toastW cells wide in OK or Danger, the
// icon and title on the first row (bold) and the detail on the second (Soft).
func (m Model) toastBox(t toast) block {
	rl := r(m.opts.Theme)
	accent, icon := rl.OK, m.icons.Check
	if !t.ok {
		accent, icon = rl.Danger, m.icons.Err
	}
	border := lipgloss.NewStyle().Foreground(accent)
	iw := toastW - 4
	head := lipgloss.NewStyle().Bold(true).Foreground(accent).Render(icon) + " " +
		lipgloss.NewStyle().Bold(true).Foreground(rl.Text).Render(m.toastTitle(t))
	body := block{w: iw, lines: []string{
		fit(head, iw),
		fit(lipgloss.NewStyle().Foreground(rl.Soft).Render(t.detail), iw),
	}}
	top := block{w: toastW, lines: []string{border.Render("╭" + strings.Repeat("─", toastW-2) + "╮")}}
	bottom := block{w: toastW, lines: []string{border.Render("╰" + strings.Repeat("─", toastW-2) + "╯")}}
	out := vstack(top, panelRows(body, toastW, 2, border), bottom)
	out.hits = []hit{{id: "toast:" + strconv.Itoa(t.id), x: 0, y: 0, w: toastW, h: toastH}}
	return out
}

// toastTitle is the toast's first line: the mascot's MINE! on a heal and
// SQUAWK! on a failure, plain in serious mode.
func (m Model) toastTitle(t toast) string {
	switch {
	case m.opts.Serious:
		return t.title
	case t.heal:
		return "MINE! " + strings.TrimSuffix(t.title, " · sync") + " is back in line"
	case !t.ok:
		return "SQUAWK! " + t.title
	}
	return t.title
}

// mineShowing reports whether a MINE! toast is on screen (the mascot opens
// its beak for as long as it lives).
func (m Model) mineShowing() bool {
	if m.opts.Serious {
		return false
	}
	for _, t := range m.toasts {
		if t.heal {
			return true
		}
	}
	return false
}

// toastBodyTop is the main panel's first body row: under the top border, the
// tab row and the blank row. The toast stack never rises above it.
const toastBodyTop = 4

// toastFloor is the screen row under the toast stack, for panels h rows high: the
// main panel's bottom border. The Docker view keeps one more row clear.
func (m Model) toastFloor(h int) int {
	if m.docker {
		return h - 1
	}
	return h
}

// toastStack draws the toasts one under another, newest on top, and returns
// the stack with its top row. The bottom of the stack sits on the row above
// floor (toastFloor), so the stack grows upward. When the body is too
// short for every toast, the oldest are left out.
func (m Model) toastStack(floor int) (block, int) {
	n := min(len(m.toasts), max(0, floor-toastBodyTop)/toastH)
	parts := make([]block, 0, n)
	for i := len(m.toasts) - 1; i >= len(m.toasts)-n; i-- {
		parts = append(parts, m.toastBox(m.toasts[i]))
	}
	return vstack(parts...), floor - n*toastH
}

// placeOver draws top over base with its top-left cell at (x, y). The cells
// under top are replaced, the rest of each line is kept, and every line stays
// base's width. top's hits come first, so they win over base's at the same cell.
func placeOver(base, top block, x, y int) block {
	out := block{w: base.w}
	for i, line := range base.lines {
		j := i - y
		if j < 0 || j >= len(top.lines) {
			out.lines = append(out.lines, line)
			continue
		}
		left := ansi.Truncate(line, x, "")
		if pad := x - lipgloss.Width(left); pad > 0 {
			left += strings.Repeat(" ", pad)
		}
		right := ansi.TruncateLeft(line, x+top.w, "")
		if lipgloss.Width(right) > base.w-x-top.w {
			// A wide rune straddles the right edge: drop it and blank its cell.
			right = " " + ansi.TruncateLeft(line, x+top.w+1, "")
		}
		out.lines = append(out.lines, fit(left+"\x1b[0m"+top.lines[j]+"\x1b[0m"+right, base.w))
	}
	for _, h := range top.hits {
		h.x += x
		h.y += y
		out.hits = append(out.hits, h)
	}
	out.hits = append(out.hits, base.hits...)
	return out
}

// opsTabCursor is the Ops tab's selected row, newest first. It follows the
// selected operation as others start; when that one has left the log, the one now at
// its place is selected.
func (m Model) opsTabCursor() int {
	if i := m.opRowOf(m.opsSel); i >= 0 {
		return i
	}
	return clamp(m.opsCur, 0, max(0, len(m.ops)-1))
}

// pinOps selects row i of the Ops tab, clamped, by its operation's id.
func (m *Model) pinOps(i int) {
	if n := len(m.ops); n > 0 {
		m.opsCur = clamp(i, 0, n-1)
		m.opsSel = opID(m.ops[n-1-m.opsCur])
	}
}

// openOps lists every operation. A narrow screen shows one panel, so main gets the
// focus there.
func (m *Model) openOps() {
	m.showTab(tabOps)
	if m.narrow() {
		m.focus = focusMain
	}
}

// moveOps selects row i of the Ops tab (clamped) and scrolls the body so the
// row is in view: the first row with the table's head above it.
func (m *Model) moveOps(i int) {
	cur := clamp(i, 0, max(0, len(m.ops)-1))
	bodyH := m.bodyRows(m.middleHeight())
	off := m.bodyOffset(bodyH)
	if cur == 0 {
		off = 0
	}
	off = rowInWindow(off, cur+tableHead, bodyH)
	m.pinOps(cur)
	m.mainOff, m.mainScope = scrollFit(off, len(m.ops)+tableHead, bodyH), m.mainScopeKey()
}

// opRowOf is the Ops tab row (newest first) of the operation id names, -1 when
// it has left the log.
func (m Model) opRowOf(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "op:"))
	if err != nil {
		return -1
	}
	for i := range m.ops {
		if m.ops[i].id == n {
			return len(m.ops) - 1 - i
		}
	}
	return -1
}

// openOp opens the operation at row i of the Ops tab (newest first) in the
// event dialog.
func (m *Model) openOp(i int) {
	m.openRow(listOps, "", m.listRows(listOps, ""), i)
}

// opChip is an operation state's chip label and colour.
func opChip(rl roles, s opState) (string, color.Color) {
	switch s {
	case opOK:
		return "OK", rl.OK
	case opFailed:
		return "FAILED", rl.Danger
	}
	return "RUNNING", rl.Wait
}

// opDur is an operation's duration: its final one, or the time so far while
// it runs.
func (m Model) opDur(op opEntry) time.Duration {
	if op.state == opRunning {
		return m.now().Sub(op.start)
	}
	return op.dur
}

// opsBlock is the Ops tab body: a table with one row per operation, newest
// first. Each row is an op:<id> hit. An empty log is a hint.
func (m Model) opsBlock(w int) block {
	if len(m.ops) == 0 {
		return block{w: w, lines: []string{fit(m.hint("no operations yet"), w)}}
	}
	// As wide as the EVENTS app column. The minimums keep the columns in place
	// as operations start and end.
	appW := 12
	if m.multi() {
		appW = 20
	}
	cols := []column{
		{head: "time"},
		{head: "took", min: 6, drop: 1, right: true},
		{head: "op", min: 7},
		{head: "app", min: 8, max: appW},
		{head: "result", min: 9},
		{head: "message", min: opMinMsgW, flex: true},
	}
	cur := m.opsTabCursor()
	rows := make([]tableRow, 0, len(m.ops))
	for i := len(m.ops) - 1; i >= 0; i-- {
		rows = append(rows, tableRow{
			cells:    m.opsCells(m.ops[i]),
			hit:      opID(m.ops[i]),
			selected: len(rows) == cur && m.focus == focusMain,
		})
	}
	return m.tableBlock(cols, rows, 1, w)
}

// opsCells is one operation's cells, in opsBlock's columns.
func (m Model) opsCells(op opEntry) []string {
	rl := r(m.opts.Theme)
	dim, soft := lipgloss.NewStyle().Foreground(rl.Dim), lipgloss.NewStyle().Foreground(rl.Soft)
	msg := op.text
	if op.state == opRunning {
		msg = "in progress"
	}
	chip, chipBG := opChip(rl, op.state)
	return []string{
		dim.Render(op.start.Format("15:04:05")),
		soft.Render(durText(m.opDur(op))),
		lipgloss.NewStyle().Foreground(rl.Text).Render(shortVerb(op.verb)),
		soft.Render(op.app),
		lipgloss.NewStyle().Bold(true).Background(chipBG).Foreground(rl.Bg).Render(" " + chip + " "),
		soft.Render(oneLineText(msg)), // Render pads the lines of a multi-line text
	}
}

// durText is a duration in at most six cells: 850ms, 12.3s, 1m02s, 12m34s.
func durText(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	default:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// toastFor is how long a toast stays up. A var so TestMain can shrink it.
var toastFor = 5 * time.Second
