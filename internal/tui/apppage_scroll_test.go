package tui

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

var pgDown = tea.KeyPressMsg{Code: tea.KeyPgDown}

// topLine is the first line of the page on show.
func topLine(m Model) string {
	p, off, _ := m.pageWindow()
	return strings.TrimSpace(stripANSI(p.body.line(off)))
}

// rowInView reports whether the selected row's line is in the window.
func rowInView(m Model) bool {
	p, off, bodyH := m.pageWindow()
	i := slices.Index(p.ids(), m.pageRowID())
	return i >= 0 && p.rows[i].line >= off && p.rows[i].line < off+bodyH
}

// land gives the page a new snapshot, with blog as edit changed it.
func land(t *testing.T, m Model, edit func(b *fake.Backend, st *model.AppStatus)) Model {
	t.Helper()
	b := testBackend(m)
	edit(b, &b.Apps[0])
	return mustUpdate(t, m, tickMsg(goldenNow))
}

func manyChanges(n int) *model.Diff {
	d := &model.Diff{}
	for i := range n {
		d.Items = append(d.Items, model.DiffItem{Service: fmt.Sprintf("new%02d", i), Type: model.DiffCreate})
	}
	return d
}

func selectRow(t *testing.T, m Model, id string) Model {
	t.Helper()
	for range 500 {
		if m.pageRowID() == id && rowInView(m) {
			return m
		}
		m = pressKeys(t, m, "j")
	}
	t.Fatalf("j never selected %s", id)
	return m
}

// TestPageKeepsTheLineOnShow: what comes or goes above the window does not move the
// line at its top: a snapshot, a compose read, another size.
func TestPageKeepsTheLineOnShow(t *testing.T) {
	m := key(t, pressKeys(t, longPage(t, 154, 87), "6"), pgDown)
	want := topLine(m)
	if !strings.Contains(want, "key0") {
		t.Fatalf("the window starts at %q, want a line of the file", want)
	}
	check := func(what string) {
		t.Helper()
		if got := topLine(m); got != want {
			t.Errorf("%s: %q at the top, want %q", what, got, want)
		}
	}
	m = land(t, m, func(_ *fake.Backend, st *model.AppStatus) { st.Sync, st.Error, st.Diff = model.SyncSynced, "", nil })
	check("the error and 30 changes went")
	m = land(t, m, func(_ *fake.Backend, st *model.AppStatus) {
		st.Diff, st.Warnings = manyChanges(60), []string{"careful"}
	})
	check("60 changes and a warning came")
	m = land(t, m, func(b *fake.Backend, st *model.AppStatus) {
		v := longCompose(400)
		v.Err = "a variable is not set"
		b.ComposeViews["blog"] = v
		st.LastSync = goldenNow.Add(time.Second)
	})
	if !strings.Contains(pageText(m), "render failed") {
		t.Fatal("the file was not read again")
	}
	check("a read brought an error above the file")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 130, Height: 60})
	check("a smaller page")

	// A key works on the line on show.
	n := 0
	fmt.Sscanf(strings.Fields(want)[1], "key%d:", &n)
	m = pressKeys(t, m, "j")
	want = fmt.Sprintf("%d   key%03d: x", n+1, n+1)
	check("j after them")
}

// TestPageSectionShrinksOrGoes: the window stays at the nearest line of the section
// that was at its top, or goes to the next section.
func TestPageSectionShrinksOrGoes(t *testing.T) {
	start := pressKeys(t, longPage(t, 154, 87), "3")
	at := func(m Model, sec pageSec, line int) Model {
		p, _, _ := m.pageWindow()
		m.setPage(p, p.lineOf(pagePos{sec, line}), -1)
		return m
	}
	// The cursor is out of the window in each: it holds nothing.
	shrink := land(t, at(start, secPending, 20), func(_ *fake.Backend, st *model.AppStatus) { st.Diff = manyChanges(5) })
	if got := topLine(shrink); !strings.Contains(got, "new04") {
		t.Errorf("30 changes became 5: %q at the top, want the last of them", got)
	}
	m := at(start, secError, 5)
	m.focus = focusSidebar
	gone := land(t, m, func(_ *fake.Backend, st *model.AppStatus) { st.Error, st.Sync = "", model.SyncOutOfSync })
	if got := topLine(gone); !strings.HasPrefix(got, "PENDING CHANGES") {
		t.Errorf("the error went: %q at the top, want the next section", got)
	}

	// What shows then is the place: the error coming back does not move it.
	gone = land(t, at(start, secError, 5), func(_ *fake.Backend, st *model.AppStatus) { st.Error, st.Sync = "", model.SyncOutOfSync })
	back := land(t, gone, func(_ *fake.Backend, st *model.AppStatus) { st.Error, st.Sync = "down again", model.SyncError })
	if got := topLine(back); got != topLine(gone) {
		t.Errorf("the error came back: %q at the top, want %q", got, topLine(gone))
	}
}

// TestPageKeepsTheSelectedRowOnShow: a selected row that was on show still is after a
// snapshot, a resize and -/+, and the search's line too.
func TestPageKeepsTheSelectedRowOnShow(t *testing.T) {
	few := longPage(t, 154, 87)
	few = land(t, few, func(_ *fake.Backend, st *model.AppStatus) { st.Diff = manyChanges(2) })
	few = selectRow(t, few, "ctr:ctr11")
	m := land(t, few, func(_ *fake.Backend, st *model.AppStatus) { st.Diff = manyChanges(90) })
	if m.pageRowID() != "ctr:ctr11" || !rowInView(m) || m.enterDoes() != "open container" {
		t.Errorf("90 changes: %s, on show %v, enter does %q", m.pageRowID(), rowInView(m), m.enterDoes())
	}
	if m = land(t, m, func(_ *fake.Backend, st *model.AppStatus) { st.Diff = manyChanges(1) }); !rowInView(m) {
		t.Error("and back to 1: the row is out of the window")
	}

	m = selectRow(t, longPage(t, 154, 87), "ctr:ctr11")
	was := m.bodyRows(m.middleHeight())
	for _, k := range []string{"+", "+", "-", "-"} {
		if m = pressKeys(t, m, k); m.pageRowID() != "ctr:ctr11" || !rowInView(m) {
			t.Errorf("%s: %s, on show %v", k, m.pageRowID(), rowInView(m))
		}
		if k == "+" && m.bodyRows(m.middleHeight()) < was {
			was = 0 // the window did get smaller
		}
	}
	if was != 0 {
		t.Error("+ did not take a line of the page")
	}

	m = pressKeys(t, longPage(t, 154, 87), "/", "k", "e", "y", "0", "9", "enter")
	for range 8 {
		m = pressKeys(t, m, "n")
	}
	small := mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 50})
	if text := stripANSI(small.View().Content); !strings.Contains(text, "key098: x") {
		t.Errorf("the match is not on the smaller page:\n%s", text)
	}
}

// TestPageKeyedSectionWaitsForTheFile: 6 pressed while the file is not read yet puts
// COMPOSE at the top once it is, though a selected container was on show before.
func TestPageKeyedSectionWaitsForTheFile(t *testing.T) {
	m := goldenModel(t, 154, 87)
	testBackend(m).ComposeViews["shop"] = longCompose(400)
	step(t, &m, kDown)
	step(t, &m, kDown) // not drained: the file is read once the selection rests
	read := step(t, &m, kEnter)
	step(t, &m, runeKey('6'))
	if !rowInView(m) || !strings.Contains(pageText(m), "loading compose file") {
		t.Fatal("the test needs the container on show and the file not read")
	}
	if m = drainCmd(t, m, read); !strings.HasPrefix(topLine(m), "COMPOSE") {
		t.Errorf("%q at the top", topLine(m))
	}
}

// TestPageRandomWalk: whatever comes and whatever is pressed, a snapshot never takes a
// selected row off the window, and never moves the file's line at its top unless the
// page's end or that row asks for it.
func TestPageRandomWalk(t *testing.T) {
	for seed := range int64(5) {
		rnd := rand.New(rand.NewSource(seed))
		m := longPage(t, 154, 87)
		if seed%2 == 1 {
			m = longPage(t, 120, 32)
		}
		for step := range 80 {
			if rnd.Intn(2) == 0 {
				keys := []string{"j", "k", "3", "6", "1", "n", "+", "-"}
				if m.onePage() {
					m = pressKeys(t, m, keys[rnd.Intn(len(keys))])
				} else {
					m = pressKeys(t, m, keys[rnd.Intn(2)])
				}
				if rnd.Intn(3) == 0 {
					m = key(t, m, pgDown)
				}
				continue
			}
			sel, seen, top := m.pageRowID(), rowInView(m), topLine(m)
			m = land(t, m, func(_ *fake.Backend, st *model.AppStatus) {
				st.Diff, st.Error = manyChanges(rnd.Intn(50)), strings.Repeat("line of it\n", rnd.Intn(9))
			})
			if sel == errRowID && m.pageRowID() != sel {
				continue // its row went
			}
			if seen && !rowInView(m) {
				t.Fatalf("seed %d, step %d: %s left the window", seed, step, sel)
			}
			p, off, bodyH := m.pageWindow()
			if !seen && strings.Contains(top, "key") && off < p.body.len()-bodyH && topLine(m) != top {
				t.Fatalf("seed %d, step %d: %q at the top became %q", seed, step, top, topLine(m))
			}
		}
	}
}

// TestPageEnterNeedsTheRowOnShow: with the selected row out of the window enter does
// nothing and is not offered; j and k go to the nearest row on show, or scroll.
func TestPageEnterNeedsTheRowOnShow(t *testing.T) {
	enterOffered := func(m Model) bool {
		return slices.ContainsFunc(shownHints(m), func(h footerHint) bool { return h.key == "enter" })
	}
	m := pressKeys(t, longPage(t, 154, 87), "6")
	if m.pageRowID() != "ctr:ctr11" || rowInView(m) {
		t.Fatalf("the test needs ctr11 above the window, not %s", m.pageRowID())
	}
	if open := pressKeys(t, m, "enter"); open.tab != tabDetail || open.eventModal != nil || !strings.HasPrefix(topLine(open), "COMPOSE") || enterOffered(m) {
		t.Errorf("in the file: enter opened tab %v, offered %v", open.tab, enterOffered(m))
	}
	_, off, _ := m.pageWindow()
	if _, down, _ := pressKeys(t, m, "j").pageWindow(); down != off+1 {
		t.Errorf("no row on show: j went from %d to %d", off, down)
	}

	// The Detail tab, back at its top from another tab that was scrolled.
	for _, size := range [][2]int{{120, 32}, {154, 87}} {
		m = selectRow(t, longPage(t, size[0], size[1]), "ctr:ctr11")
		p, _, bodyH := m.pageWindow()
		m.goPlace(pagePos{}, tabDetail) // the top, as after another tab
		m = land(t, m, func(_ *fake.Backend, st *model.AppStatus) { st.Diff = manyChanges(70) })
		if rowInView(m) || p.rows[0].line >= bodyH {
			t.Fatalf("%v: the test needs ctr11 below the window and the error in it", size)
		}
		if open := pressKeys(t, m, "enter"); open.tab != tabDetail || open.eventModal != nil || enterOffered(m) {
			t.Errorf("%v: enter opened tab %v, offered %v", size, open.tab, enterOffered(m))
		}
		for _, k := range []string{"j", "k"} {
			got := pressKeys(t, m, k)
			if _, off, _ := got.pageWindow(); got.pageRowID() != errRowID || off != 0 || got.enterDoes() != "full output" {
				t.Errorf("%v: %s selected %s at %d, enter does %q", size, k, got.pageRowID(), off, got.enterDoes())
			}
		}
	}
}

// TestPageWheelTakesTheCursor: the wheel moves the cursor with the window, over the
// error's lines too.
func TestPageWheelTakesTheCursor(t *testing.T) {
	m := longPage(t, 120, 50)
	var over hit
	for _, h := range m.draw().hits {
		if h.id == errRowID {
			over = h
		}
	}
	if over.id == "" {
		t.Fatal("the error is not on show")
	}
	wheel := func(b tea.MouseButton) {
		m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: over.x + 1, Y: over.y}))
	}
	m = onSidebar(m) // the wheel acts on what is under it, not on the panel in focus
	wheel(tea.MouseWheelDown)
	if _, off, _ := m.pageWindow(); off == 0 || m.selectedApp() != "blog" {
		t.Fatalf("over the error: the page is at %d, on %q", off, m.selectedApp())
	}
	m = onMain(m)
	for range 100 {
		if !strings.Contains(topLine(m), "ctr") {
			wheel(tea.MouseWheelDown)
		}
	}
	if !rowInView(m) || !strings.HasPrefix(m.pageRowID(), "ctr:") {
		t.Errorf("the cursor is on %s, on show %v", m.pageRowID(), rowInView(m))
	}
}

// step runs one message and hands back its command.
func step(t *testing.T, m *Model, msg tea.Msg) tea.Cmd {
	t.Helper()
	upd, cmd := m.Update(msg)
	*m = upd.(Model)
	return cmd
}

// TestPageReadQueuedOffShow: a read queued behind another one, which lands while the
// page is off show, is made when the page is shown again, whether the first one
// failed or not; nothing is read for a hidden page.
func TestPageReadQueuedOffShow(t *testing.T) {
	for _, leave := range []struct{ out, back tea.Msg }{
		{runeKey('4'), runeKey('1')},
		{runeKey('d'), runeKey('d')},
	} {
		for _, fail := range []error{nil, errors.New("boom")} {
			m := goldenModel(t, 154, 87)
			b := testBackend(m)
			b.ComposeViews["shop"] = model.ComposeView{Rendered: "of: shop"}
			step(t, &m, kDown)
			first := step(t, &m, kEnter)
			m.focus = focusSidebar
			step(t, &m, kDown)
			step(t, &m, kEnter) // queued: blog's read is not back
			if m.selectedApp() != "shop" || !m.cmpDirty {
				t.Fatalf("on %q, queued %v", m.selectedApp(), m.cmpDirty)
			}
			step(t, &m, leave.out)
			b.Err = fail
			reply, ok := actionMsg(first).(composeMsg)
			if !ok {
				t.Fatal("enter did not read the file")
			}
			b.Err = nil
			reads := b.ComposeReads
			step(t, &m, reply)
			if m.cmpBusy || b.ComposeReads != reads {
				t.Errorf("%v: a hidden page is read", leave.out)
			}
			m = drainCmd(t, m, step(t, &m, leave.back))
			if text := pageText(m); m.selectedApp() != "shop" || !strings.Contains(text, "of: shop") {
				t.Errorf("%v, first read %v: back on the page:\n%s", leave.out, fail, text)
			}
		}
	}
}

// TestPageReadLandsOffShow: a read of the page's own app that lands while the page is
// off show is kept: it is not made again, and its error shows.
func TestPageReadLandsOffShow(t *testing.T) {
	for _, fail := range []error{nil, errors.New("boom")} {
		m := goldenModel(t, 154, 87)
		b := testBackend(m)
		step(t, &m, kDown)
		read := step(t, &m, kEnter)
		step(t, &m, runeKey('4'))
		b.Err = fail
		reply := actionMsg(read)
		b.Err = nil
		step(t, &m, reply)
		m = pressKeys(t, m, "esc")
		want := "name: blog"
		if fail != nil {
			want = "compose unavailable: boom"
		}
		if !strings.Contains(pageText(m), want) || b.ComposeReads != 1 {
			t.Errorf("fail %v: %d reads:\n%s", fail, b.ComposeReads, pageText(m))
		}
	}
}

// TestPageNotReadUnderDocker: the Docker view over the page reads no compose file.
func TestPageNotReadUnderDocker(t *testing.T) {
	m := pressKeys(t, pageModel(t, 154, 87, nil), "d")
	b := testBackend(m)
	was := b.ComposeReads
	newer := func(_ *fake.Backend, st *model.AppStatus) { st.LastSync = st.LastSync.Add(time.Minute) }
	if m = land(t, m, newer); !m.docker || b.ComposeReads != was {
		t.Errorf("docker %v: %d reads, want %d", m.docker, b.ComposeReads, was)
	}
	if m = pressKeys(t, m, "d"); b.ComposeReads != was+1 {
		t.Errorf("back on the page: %d reads, want %d", b.ComposeReads, was+1)
	}
}

// TestPageSearchEndsWithItsApp: a kept search does not go on in the next app's file.
func TestPageSearchEndsWithItsApp(t *testing.T) {
	m := onSidebar(pressKeys(t, longPage(t, 154, 87), "/", "k", "e", "y", "enter"))
	step(t, &m, kDown)
	if m.selectedApp() != "shop" || m.cmpQuery != "" {
		t.Errorf("on %q the search is %q", m.selectedApp(), m.cmpQuery)
	}
}

// TestPageRawShowsTheFile: v from the top of the page brings COMPOSE on show.
func TestPageRawShowsTheFile(t *testing.T) {
	m := pressKeys(t, longPage(t, 154, 87), "v")
	if !m.cmpRaw || !strings.HasPrefix(topLine(m), "COMPOSE") {
		t.Errorf("raw %v, %q at the top", m.cmpRaw, topLine(m))
	}
}
