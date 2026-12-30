package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
)

// syncFailBackend fails Sync and leaves the rest to the wrapped backend.
type syncFailBackend struct{ client.Backend }

func (syncFailBackend) Sync(context.Context, string) error {
	return errors.New("pull denied")
}

// failedSyncModel is a model on blog whose next sync fails.
func failedSyncModel(t *testing.T) Model {
	t.Helper()
	m := newTestModel(t)
	m.backend = syncFailBackend{Backend: m.backend}
	return key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
}

// TestSyncSuccessRaisesToastAndLogs: a finished sync logs an OK operation and
// raises an OK toast naming the app and the verb.
func TestSyncSuccessRaisesToastAndLogs(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	m = key(t, m, runeKey('s'))
	if len(m.toasts) != 1 || !m.toasts[0].ok || m.toasts[0].title != "blog · sync" {
		t.Fatalf("toasts = %+v, want one OK toast for blog · sync", m.toasts)
	}
	if len(m.ops) != 1 || m.ops[0].state != opOK || m.ops[0].verb != "sync" || m.ops[0].app != "blog" {
		t.Fatalf("ops = %+v, want one OK sync of blog", m.ops)
	}
	if m.ops[0].text == "" {
		t.Error("success text empty: the status after the sync is the log message")
	}
}

// TestFailedOperationRaisesDangerToast: a failed sync logs its error and raises
// a Danger toast carrying it.
func TestFailedOperationRaisesDangerToast(t *testing.T) {
	m := failedSyncModel(t)
	m = key(t, m, runeKey('s'))
	if len(m.toasts) != 1 || m.toasts[0].ok {
		t.Fatalf("toasts = %+v, want one failed toast", m.toasts)
	}
	if !strings.Contains(m.toasts[0].detail, "pull denied") {
		t.Errorf("toast detail = %q, want the error", m.toasts[0].detail)
	}
	if op := m.ops[len(m.ops)-1]; op.state != opFailed || !strings.Contains(op.text, "pull denied") {
		t.Errorf("logged op = %+v, want the failure with its error", op)
	}
}

// TestToastStackCapsAtThreeNewestOnTop: a fourth toast drops the oldest, and
// the newest is drawn on the top row of the stack.
func TestToastStackCapsAtThreeNewestOnTop(t *testing.T) {
	m := newTestModel(t)
	for i := 0; i < 4; i++ {
		id := m.startOp("sync", fmt.Sprintf("app%d", i))
		m.finishOp(id, "ok", nil)
	}
	if len(m.toasts) != toastMax {
		t.Fatalf("%d toasts, want %d", len(m.toasts), toastMax)
	}
	if m.toasts[0].title != "app1 · sync" {
		t.Errorf("oldest kept toast = %q, want app1 · sync", m.toasts[0].title)
	}
	text := stripANSI(m.draw().text)
	newest, older := strings.Index(text, "app3 · sync"), strings.Index(text, "app2 · sync")
	if newest < 0 || older < 0 || newest > older {
		t.Errorf("toast stack order: app3 at %d, app2 at %d; want the newest first", newest, older)
	}
}

// TestToastExpires: a toast's expiry timer removes it.
func TestToastExpires(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown})
	m = key(t, m, runeKey('s'))
	if len(m.toasts) != 1 {
		t.Fatalf("%d toasts after sync, want 1", len(m.toasts))
	}
	m = mustUpdate(t, m, toastExpiredMsg{id: m.toasts[0].id})
	if len(m.toasts) != 0 {
		t.Errorf("%d toasts after expiry, want 0", len(m.toasts))
	}
}

// TestToastDismissByKeyAndClick: x removes the newest toast, and a click on a
// toast removes that one.
func TestToastDismissByKeyAndClick(t *testing.T) {
	m := newTestModel(t)
	for _, app := range []string{"one", "two"} {
		m.finishOp(m.startOp("sync", app), "ok", nil)
	}
	m = key(t, m, runeKey('x'))
	if len(m.toasts) != 1 || m.toasts[0].title != "one · sync" {
		t.Fatalf("after x: toasts = %+v, want only the older one", m.toasts)
	}
	id := fmt.Sprintf("toast:%d", m.toasts[0].id)
	m = mustClick(t, m, hitCenterX(t, m, id), hitCenterY(t, m, id))
	if len(m.toasts) != 0 {
		t.Errorf("click on %s left %d toasts", id, len(m.toasts))
	}
}

// TestPlaceOverKeepsWidth: the overlay replaces the cells under it, keeps the
// rest of each line and leaves every line base's width. Its hits come first.
func TestPlaceOverKeepsWidth(t *testing.T) {
	dot := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff0000")).Render("··········")
	base := block{w: 10, lines: []string{dot, dot, dot}, hits: []hit{{id: "under", x: 0, y: 0, w: 10, h: 3}}}
	top := block{w: 3, lines: []string{"abc", "def"}, hits: []hit{{id: "over", x: 0, y: 0, w: 3, h: 2}}}
	out := placeOver(base, top, 4, 1)
	want := []string{"··········", "····abc···", "····def···"}
	for i, line := range out.lines {
		if got := ansi.Strip(line); got != want[i] {
			t.Errorf("line %d = %q, want %q", i, got, want[i])
		}
		if w := lipgloss.Width(line); w != 10 {
			t.Errorf("line %d is %d cells, want 10", i, w)
		}
	}
	if len(out.hits) != 2 || out.hits[0].id != "over" || out.hits[0].x != 4 || out.hits[0].y != 1 {
		t.Errorf("hits = %+v, want the overlay's first, moved to (4,1)", out.hits)
	}

	// Wide runes straddle both edges of the overlay: the left one is cut at
	// x, the right one at x+top.w. The right edge's rune is dropped and its
	// cell blanked, so the base's last cell (the border) survives.
	wide := block{w: 12, lines: []string{"ab界界界界x│"}}
	out = placeOver(wide, block{w: 2, lines: []string{"XY"}}, 3, 0)
	if got, want := ansi.Strip(out.lines[0]), "ab XY 界界x│"; got != want {
		t.Errorf("wide edges: line = %q, want %q", got, want)
	}
	if w := lipgloss.Width(out.lines[0]); w != 12 {
		t.Errorf("wide edges: line is %d cells, want 12", w)
	}
}

// TestOpModalFollowsRunningOp: a modal opened on a running operation shows
// that it runs and an in-progress summary; once the operation ends it shows the
// final state and text, not the state it opened with.
func TestOpModalFollowsRunningOp(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "ok"
		if fail {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			m := newTestModel(t)
			if fail {
				m.backend = syncFailBackend{Backend: m.backend}
			}
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
			upd, cmd := m.Update(runeKey('s'))
			m = upd.(Model)
			end := actionMsg(cmd) // the sync's result, delivered after the modal opens
			m = pressKeys(t, m, "0", "5")
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}) // focus MAIN
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			if m.eventModal == nil || m.eventModal.op == nil {
				t.Fatal("enter on the running row did not open the operation")
			}
			running := stripANSI(strings.Join(openBox(t, m).lines, "\n"))
			if !strings.Contains(running, "blog on demo · sync running") || !strings.Contains(running, "in progress") {
				t.Fatalf("running operation modal lacks its state and the in-progress summary:\n%s", running)
			}

			m = mustUpdate(t, m, end)
			title, text := "blog on demo · synced", "healthy"
			if fail {
				title, text = "blog on demo · sync failed", "pull denied"
			}
			box := stripANSI(strings.Join(openBox(t, m).lines, "\n"))
			if !strings.Contains(box, title) || strings.Contains(box, "running") || strings.Contains(box, "in progress") {
				t.Errorf("finished operation modal lacks %q or still runs:\n%s", title, box)
			}
			if !strings.Contains(box, text) {
				t.Errorf("finished operation modal lacks its final text %q:\n%s", text, box)
			}
		})
	}
}

// TestOrphansFailureClearsBusyAndRetries: a failed orphan scan ends its scan
// with a Danger toast, and pressing o again scans once more.
func TestOrphansFailureClearsBusyAndRetries(t *testing.T) {
	m := newTestModel(t)
	good := m.backend
	m.backend = orphansFailBackend{Backend: good}
	m = key(t, m, runeKey('o'))
	if m.orphansBusy {
		t.Fatal("failed orphan scan left orphansBusy set")
	}
	if len(m.toasts) != 1 || m.toasts[0].ok || m.toasts[0].title != "all hosts · orphans" {
		t.Fatalf("toasts = %+v, want a failed orphan scan toast", m.toasts)
	}

	m.backend = good
	m = key(t, m, runeKey('o'))
	if m.orphansBusy || len(m.ops) != 2 || m.ops[1].state != opOK {
		t.Fatalf("retry: busy=%v ops=%+v, want a finished OK scan", m.orphansBusy, m.ops)
	}
}

// TestOpsLogCapsAtLimit: the log keeps the newest opLogCap operations.
func TestOpsLogCapsAtLimit(t *testing.T) {
	m := newTestModel(t)
	for i := 0; i < opLogCap+5; i++ {
		m.startOp("sync", "blog")
	}
	if len(m.ops) != opLogCap {
		t.Fatalf("%d operations logged, want %d", len(m.ops), opLogCap)
	}
	if m.ops[0].id != 6 || m.ops[len(m.ops)-1].id != opLogCap+5 {
		t.Errorf("kept ids %d..%d, want 6..%d", m.ops[0].id, m.ops[len(m.ops)-1].id, opLogCap+5)
	}
}

// TestOpsTabListsOperations: with no app open key 5 opens the Ops tab with its header and the
// finished operations; enter on a row opens its full result in the event modal.
func TestOpsTabListsOperations(t *testing.T) {
	m := failedSyncModel(t)
	m = key(t, m, runeKey('s'))
	m = key(t, m, runeKey('x')) // dismiss the failure's toast
	m = pressKeys(t, m, "0", "5")
	if m.tab != tabOps {
		t.Fatalf("tab = %v, want the Ops tab", m.tab)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"time", "message", "sync", "blog", "FAILED", "pull denied"} {
		if !strings.Contains(view, want) {
			t.Errorf("Ops tab lacks %q", want)
		}
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}) // focus MAIN
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.eventModal == nil {
		t.Fatal("enter on an Ops row did not open the event modal")
	}
	_, _, text := m.eventOutcome()
	if op := m.modalOp(); op == nil || op.state != opFailed || !strings.Contains(text, "pull denied") {
		t.Errorf("modal = %+v, want the failed operation with its error", m.eventModal)
	}
}

// TestOpsRowClickOpens: a click on an Ops row opens its operation.
func TestOpsRowClickOpens(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown})
	m = key(t, m, runeKey('s'))
	m = key(t, m, runeKey('x'))
	m = pressKeys(t, m, "0", "5")
	id := fmt.Sprintf("op:%d", m.ops[0].id)
	m = mustClick(t, m, hitCenterX(t, m, id), hitCenterY(t, m, id))
	if m.eventModal == nil || m.eventModal.ev.Action != "sync" {
		t.Fatalf("click on %s did not open the sync operation", id)
	}
}

// TestOpModalShowsStateAndDuration: an operation opened from the Ops tab shows
// its own state and duration; the state it left the app in is its text.
func TestOpModalShowsStateAndDuration(t *testing.T) {
	m := key(t, withLive(t, newTestModel(t), "blog", "running"), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	m = key(t, m, runeKey('a'))
	m = key(t, m, runeKey('s'))
	m = key(t, m, runeKey('y')) // confirm the stop
	m = pressKeys(t, m, "0", "5")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyTab}) // focus MAIN
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.eventModal == nil || m.eventModal.op == nil {
		t.Fatal("enter on the stop row did not open the operation")
	}
	if m.eventModal.op.state != opOK {
		t.Fatalf("stop op state = %v, want OK", m.eventModal.op.state)
	}
	box := stripANSI(strings.Join(openBox(t, m).lines, "\n"))
	for _, want := range []string{"─ blog on demo · stopped ─", " · stop · took " + durText(m.eventModal.op.dur), "stopped  the app is now: synced, degraded"} {
		if !strings.Contains(box, want) {
			t.Errorf("operation modal lacks %q:\n%s", want, box)
		}
	}
}

// TestToastsSitAboveTheBorder: a toast stack ends on main's last row, under the
// tab chips, which stay drawn and clickable.
func TestToastsSitAboveTheBorder(t *testing.T) {
	for _, size := range goldenSizes {
		m := pressKeys(t, goldenModel(t, size.w, size.h), "down", "enter", "s")
		tabY, toastTop, toastEnd := -1, size.h, -1
		for _, h := range m.draw().hits {
			switch {
			case strings.HasPrefix(h.id, "tab:"):
				tabY = h.y
			case strings.HasPrefix(h.id, "toast:"):
				toastTop = min(toastTop, h.y)
				toastEnd = max(toastEnd, h.y+h.h)
			}
		}
		if tabY < 0 || toastEnd < 0 {
			t.Fatalf("%s: tab row %d, toasts ending %d: want both", size.name, tabY, toastEnd)
		}
		if border := m.middleHeight(); toastTop <= tabY || toastEnd != border {
			t.Errorf("%s: toasts on rows %d..%d, want under the tab row %d and down to the border %d",
				size.name, toastTop, toastEnd-1, tabY, border)
		}
	}
}

// TestOpsTookDropsWhenNarrow: the took column goes, head and cells, when the
// message would have less than its least width.
func TestOpsTookDropsWhenNarrow(t *testing.T) {
	m := newTestModel(t)
	m.now = func() time.Time { return goldenNow }
	m.finishOp(m.startOp("sync", "blog"), "Synced", nil)
	m.ops[0].dur = 1500 * time.Millisecond
	m.startOp("refresh", "shop") // still running
	wantTable(t, "ops", m.opsBlock(59), 59,
		"time       took op      app      result    message         ",
		"───────────────────────────────────────────────────────────",
		"18:41:00    0ms refresh shop      RUNNING  in progress     ",
		"18:41:00   1.5s sync    blog      OK       Synced          ")
	wantTable(t, "ops", m.opsBlock(58), 58,
		"time     op      app      result    message               ",
		"──────────────────────────────────────────────────────────",
		"18:41:00 refresh shop      RUNNING  in progress           ",
		"18:41:00 sync    blog      OK       Synced                ")
}

// TestOpsSelectedRowNeedsFocus: the selected operation is highlighted on every
// cell, its multi-line error too, only while main has focus.
func TestOpsSelectedRowNeedsFocus(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.finishOp(m.startOp("sync", "blog"), "", errors.New("pull denied\nretry later"))
	rl := r(m.opts.Theme)
	bgs := map[rune]string{'.': "", 'p': bgOf(lipgloss.NewStyle().Background(rl.Panel)), 'c': bgOf(lipgloss.NewStyle().Background(rl.Danger))}
	const chipX, chipW, w = 8 + 1 + 6 + 1 + 7 + 1 + 8 + 1, 8, 80
	row := func(c string) string {
		return strings.Repeat(c, chipX) + strings.Repeat("c", chipW) + strings.Repeat(c, w-chipX-chipW)
	}
	m.focus = focusSidebar
	wantBgs(t, "no focus", m.opsBlock(w).lines[tableHead], row("."), bgs)
	m.focus = focusMain
	wantBgs(t, "focus", m.opsBlock(w).lines[tableHead], row("p"), bgs)
}

// TestOpsScrollKeepsCursorInView: moving down and back, by key and by wheel,
// always draws the selected row; the top shows the table's head again, and a
// click opens the row under the pointer.
func TestOpsScrollKeepsCursorInView(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 80, 24), "5")
	for i := range 40 {
		m.startOp("sync", fmt.Sprintf("app%02d", i))
	}
	m.focus = focusMain
	bodyH := m.bodyRows(m.middleHeight())
	inView := func(what string) {
		t.Helper()
		id := fmt.Sprintf("op:%d", m.ops[len(m.ops)-1-m.opsTabCursor()].id)
		for _, h := range m.draw().hits {
			if h.id == id {
				return
			}
		}
		t.Fatalf("%s: selected row %d is not drawn (offset %d)", what, m.opsTabCursor(), m.mainOff)
	}
	atTop := func(what string) {
		t.Helper()
		if m.opsTabCursor() != 0 || m.bodyOffset(bodyH) != 0 {
			t.Errorf("%s: row %d at offset %d, want the first at 0", what, m.opsTabCursor(), m.bodyOffset(bodyH))
		}
		if !strings.Contains(stripANSI(m.View().Content), "message") {
			t.Errorf("%s: the head is not drawn", what)
		}
	}
	for i := 1; i < 40; i++ {
		m = key(t, m, runeKey('j'))
		inView("j")
		if m.opsTabCursor() != i {
			t.Fatalf("j: row %d, want %d", m.opsTabCursor(), i)
		}
	}
	if got, want := m.bodyOffset(bodyH), 40+tableHead-bodyH; got != want {
		t.Errorf("last row at offset %d, want %d", got, want)
	}
	for range 39 {
		m = key(t, m, runeKey('k'))
		inView("k")
	}
	atTop("k")

	wheel := func(b tea.MouseButton) {
		m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: 50, Y: 10}))
		inView("wheel")
	}
	for range 60 {
		wheel(tea.MouseWheelDown)
	}
	if got, want := m.bodyOffset(bodyH), 40+tableHead-bodyH; got != want {
		t.Errorf("wheel down ends at offset %d, want %d", got, want)
	}
	m2 := mustClickHit(t, m, "op:3")
	if op := m2.modalOp(); op == nil || op.app != "app02" {
		t.Errorf("a click on op:3 opened %+v, want app02's", op)
	}
	for range 60 {
		wheel(tea.MouseWheelUp)
	}
	if m.bodyOffset(bodyH) != 0 {
		t.Errorf("wheel up ends at offset %d, want 0", m.bodyOffset(bodyH))
	}
}

// TestDurText: a duration in at most six cells.
func TestDurText(t *testing.T) {
	cases := map[string]time.Duration{
		"850ms": 850 * time.Millisecond,
		"12.3s": 12300 * time.Millisecond,
		"1m02s": 62 * time.Second,
	}
	for want, d := range cases {
		if got := durText(d); got != want {
			t.Errorf("durText(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestToastsKeepFrameWidth: with toasts up, every line of the frame is the
// terminal's width at both golden sizes.
func TestToastsKeepFrameWidth(t *testing.T) {
	for _, size := range goldenSizes {
		m := goldenModel(t, size.w, size.h)
		m = pressKeys(t, m, "down", "enter", "s")
		for _, line := range strings.Split(stripANSI(m.View().Content), "\n") {
			if w := lipgloss.Width(line); w != size.w {
				t.Errorf("%s: line is %d cells, want %d: %q", size.name, w, size.w, line)
			}
		}
	}
}

// TestOpsAppColumnLimit: a long app name is cut at 12 cells, and at 20 with
// several daemons, whose names carry the daemon.
func TestOpsAppColumnLimit(t *testing.T) {
	name := "abcdefghijklmnopqrstuvwxyz"
	for daemons, want := range map[int]string{0: name[:11] + "…", 2: name[:19] + "…"} {
		m := goldenModel(t, 120, 32)
		m.snap.Daemons = make([]client.DaemonStatus, daemons)
		m.ops = []opEntry{{id: 1, verb: "sync", app: name, state: opOK, start: goldenNow}}
		if row := ansi.Strip(m.opsBlock(88).lines[tableHead]); !strings.Contains(row, " "+want+" ") {
			t.Errorf("%d daemons: the row %q does not cut the app to %q", daemons, row, want)
		}
	}
}
