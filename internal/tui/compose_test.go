package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

func composeModel(t *testing.T) Model {
	t.Helper()
	return composeModelAt(t, 120, 32)
}

func composeModelAt(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	for i := range testBackend(m).Apps {
		if testBackend(m).Apps[i].App == "blog" {
			testBackend(m).Apps[i].Diff = richDiff()
		}
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	return pressKeys(t, m, "down", "enter", "6")
}

// TestComposeReadsOnOpenAndOnChange: opening the tab reads the file once; a
// tick with no change reads nothing; a new pass re-reads.
func TestComposeReadsOnOpenAndOnChange(t *testing.T) {
	m := composeModel(t)
	b := testBackend(m)
	if m.tab != tabCompose || !m.cmpLoaded || b.ComposeReads != 1 {
		t.Fatalf("tab %v loaded %v reads %d", m.tab, m.cmpLoaded, b.ComposeReads)
	}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if b.ComposeReads != 1 {
		t.Errorf("unchanged tick re-read: %d reads", b.ComposeReads)
	}
	b.Apps[0].LastSync = goldenNow.Add(time.Second)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if b.ComposeReads != 2 {
		t.Errorf("new pass not re-read: %d reads", b.ComposeReads)
	}
	_ = m
}

// TestComposeSingleInFlight: a change while a read runs queues one more
// read, started when the first lands.
func TestComposeSingleInFlight(t *testing.T) {
	m := composeModel(t)
	m.cmpKey = "stale"
	cmd := m.composeSync()
	if cmd == nil || !m.cmpBusy {
		t.Fatal("no read started")
	}
	m.cmpKey = "stale2"
	if again := m.composeSync(); again != nil || !m.cmpDirty {
		t.Fatal("second read started while one is in flight")
	}
	msg := cmd().(composeMsg)
	if next := m.composeLanded(msg); next == nil {
		t.Error("queued read not started on landing")
	}
}

// TestComposeErrorLine: a failed read shows an inline error.
func TestComposeErrorLine(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).Err = errors.New("boom")
	m = pressKeys(t, m, "down", "enter", "6")
	if got := strings.Join(viewLines(m), "\n"); !strings.Contains(got, "compose unavailable: boom") {
		t.Errorf("no error line:\n%s", got)
	}
}

// TestComposeToggleRaw: v switches between rendered and raw text.
func TestComposeToggleRaw(t *testing.T) {
	m := composeModel(t)
	view := strings.Join(viewLines(m), "\n")
	if !strings.Contains(view, "nginx:1.27-alpine") || strings.Contains(view, "${NGINX_TAG}") || !strings.Contains(view, "rendered") {
		t.Fatalf("rendered view wrong:\n%s", view)
	}
	m = pressKeys(t, m, "v")
	view = strings.Join(viewLines(m), "\n")
	if !strings.Contains(view, "${NGINX_TAG}") || !strings.Contains(view, "raw ·") || strings.Contains(view, " ~ ") {
		t.Fatalf("raw view wrong:\n%s", view)
	}
	m = pressKeys(t, m, "v")
	if m.cmpRaw {
		t.Error("v did not toggle back")
	}
}

// TestComposeSearch: / types a query that jumps to the first match, n/N
// step through matches, esc clears it.
func TestComposeSearch(t *testing.T) {
	m := composeModel(t)
	m = pressKeys(t, m, "/", "i", "m", "a", "g", "e", "enter")
	if m.cmpSearching || m.cmpQuery != "image" || m.composeCursor() != 3 {
		t.Fatalf("searching %v query %q cursor %d", m.cmpSearching, m.cmpQuery, m.composeCursor())
	}
	m = pressKeys(t, m, "n")
	if m.composeCursor() != 13 {
		t.Errorf("n: cursor %d, want 13", m.composeCursor())
	}
	m = pressKeys(t, m, "n")
	if m.composeCursor() != 3 {
		t.Errorf("n wraps: cursor %d, want 3", m.composeCursor())
	}
	m = pressKeys(t, m, "N")
	if m.composeCursor() != 13 {
		t.Errorf("N: cursor %d, want 13", m.composeCursor())
	}
	if m.filter.Focused() {
		t.Error("/ opened the app filter on the Compose tab")
	}
	m = pressKeys(t, m, "esc")
	if m.cmpQuery != "" || m.tab != tabCompose {
		t.Errorf("esc: query %q tab %v", m.cmpQuery, m.tab)
	}
	m = pressKeys(t, m, "G")
	if m.composeCursor() != 15 {
		t.Errorf("G: cursor %d", m.composeCursor())
	}
	m = pressKeys(t, m, "g")
	if m.composeCursor() != 0 {
		t.Errorf("g: cursor %d", m.composeCursor())
	}
}

// TestComposeEnterJumpsToDiff: enter on a marked line opens the Diff tab
// scrolled to that service; on an unmarked line it does nothing.
func TestComposeEnterJumpsToDiff(t *testing.T) {
	m := composeModelAt(t, 80, 24)
	m = pressKeys(t, m, "enter") // line 1: no mark
	if m.tab != tabCompose {
		t.Fatal("enter on an unmarked line left the tab")
	}
	m = pressKeys(t, m, "G", "k", "enter") // line 15: db labels
	if m.tab != tabDiff {
		t.Fatalf("tab %v, want diff", m.tab)
	}
	lines := viewLines(m)
	if !strings.Contains(strings.Join(lines[4:6], "\n"), "blog-db-1") || m.mainOffset() == 0 {
		t.Errorf("diff not scrolled to db:\n%s", strings.Join(lines, "\n"))
	}
}

// TestComposeScrubsText: control sequences in the served file never reach
// the screen.
func TestComposeScrubsText(t *testing.T) {
	v := scrubCompose(model.ComposeView{Rendered: "a: \x1b[31mred\x07\n", Path: "p\x1b]0;x\x07"})
	if strings.ContainsAny(v.Rendered+v.Path, "\x1b\x07") {
		t.Errorf("not scrubbed: %q %q", v.Rendered, v.Path)
	}
}

// TestTabRowActiveKeepsLabel: at 80x24 the active tab keeps its label while
// the others go icon-only, each hit matches its drawn chip, and a row that
// still does not fit scrolls with ‹/›.
func TestTabRowActiveKeepsLabel(t *testing.T) {
	m := composeModelAt(t, 80, 24)
	row := viewLines(m)[2]
	if !strings.Contains(row, "Compose") || strings.Contains(row, "Detail") || strings.Contains(row, "Events") {
		t.Errorf("tab row %q: want only the active label", row)
	}
	items := m.tabChips(m.currentApp())
	_, hits := m.tabRow(items, m.mainWidth()-4)
	for i, h := range hits {
		tier := 2
		if items[i].on {
			tier = 0
		}
		if want := ansi.StringWidth(items[i].chip(tier)); h.w != want || h.id != items[i].id {
			t.Errorf("hit %d = %+v, want id %s width %d", i, h, items[i].id, want)
		}
	}
	tight, _ := m.tabRow(items, 20)
	if !strings.Contains(ansi.Strip(tight), "Compose") || !strings.ContainsAny(ansi.Strip(tight), "‹›") {
		t.Errorf("tight row %q: want the active label and a scroll marker", ansi.Strip(tight))
	}
}

// TestComposeUnsealedDraft: a draft that was never sealed has no file to read yet, which
// is no error.
func TestComposeUnsealedDraft(t *testing.T) {
	m := goldenModel(t, 120, 32)
	st := &m.snap.Apps[0]
	m.cmpApp, m.cmpLoaded, m.cmpErr = st.App, true, "not checked out yet"
	text := func(seals int) string {
		m.snap.Drafts = []model.DraftInfo{{Name: st.App, Host: st.Host, Seals: seals}}
		return stripANSI(strings.Join(m.composeBody(st, 80).head, "\n"))
	}
	if got := text(0); !strings.Contains(got, "not sealed yet") || strings.Contains(got, "unavailable") {
		t.Errorf("never sealed:\n%s", got)
	}
	if got := text(1); !strings.Contains(got, "compose unavailable") {
		t.Errorf("sealed, and the read failed:\n%s", got)
	}
}
