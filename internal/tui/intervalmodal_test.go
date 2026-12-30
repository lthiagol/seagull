package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// intervalModel is the golden model with the box open on app blog, host demo:
// all apps 30m, and blog's own interval as given.
func intervalModel(t *testing.T, own string) Model {
	t.Helper()
	m := goldenModel(t, 120, 32)
	testBackend(m).Apps[0].Interval = own
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.selectApp("blog")
	m = pressKeys(t, m, "i")
	if m.draftUI == nil || m.draftUI.kind != dkGitInterval {
		t.Fatalf("i on blog opened %+v, want the git interval box", m.draftUI)
	}
	return m
}

// erase presses backspace n times.
func erase(t *testing.T, m Model, n int) Model {
	t.Helper()
	for range n {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	return m
}

// wantInterval checks the end of a save: the box gone, the backend's calls and
// the toast.
func wantInterval(t *testing.T, m Model, calls []string, toast string, ok bool) {
	t.Helper()
	if m.draftUI != nil {
		t.Errorf("the box is still open: %+v", m.draftUI)
	}
	if got := testBackend(m).AppCalls; !slices.Equal(got, calls) {
		t.Errorf("calls = %q, want %q", got, calls)
	}
	if detail, gotOK := lastToast(t, m); detail != toast || gotOK != ok {
		t.Errorf("toast = %q ok=%v, want %q ok=%v", detail, gotOK, toast, ok)
	}
}

func TestGitIntervalOpensWithTheCurrentValues(t *testing.T) {
	m := intervalModel(t, "15m")
	ui := m.draftUI
	if ui.draft != "blog" || ui.where != "demo" || ui.field != ivGlobal || ui.iv != [ivFields]string{"30m", "15m"} {
		t.Fatalf("box = app %q where %q field %d values %q", ui.draft, ui.where, ui.field, ui.iv)
	}
	if got, want := m.draftKeys(), [][2]string{{"tab", "next"}, {"enter", "save"}, {"esc", "cancel"}}; !slices.Equal(got, want) {
		t.Errorf("footer keys = %v, want %v", got, want)
	}
	view := stripANSI(intervalModel(t, "").View().Content)
	for _, want := range []string{"╭─ Git interval · demo ─", "all apps    30m▏", "blog        (uses all apps)"} {
		if !strings.Contains(view, want) {
			t.Errorf("box misses %q:\n%s", want, view)
		}
	}
}

func TestGitIntervalSavesOnlyWhatChanged(t *testing.T) {
	// Nothing changed: enter closes, with no call and no operation.
	m := pressKeys(t, intervalModel(t, ""), "enter")
	if calls := testBackend(m).AppCalls; m.draftUI != nil || len(calls) != 0 || len(m.ops) != 0 {
		t.Fatalf("enter with nothing changed: box %+v, calls %q, ops %d", m.draftUI, calls, len(m.ops))
	}

	m = pressKeys(t, intervalModel(t, ""), "tab", "15m", "enter")
	wantInterval(t, m, []string{"set blog interval=15m"}, "git interval: blog 15m", true)
	if got := testBackend(m).Apps[0].Interval; got != "15m" || testBackend(m).GitInterval != "30m" {
		t.Errorf("blog %q, all apps %q; want 15m and 30m", got, testBackend(m).GitInterval)
	}
	if len(m.ops) != 1 || m.ops[0].verb != "interval" || m.ops[0].app != "blog" || m.ops[0].state != opOK || len(m.busy) != 0 {
		t.Errorf("ops = %+v, busy %v; want one finished interval op on blog", m.ops, m.busy)
	}

	m = pressKeys(t, erase(t, intervalModel(t, "15m"), 3), "1h", "enter")
	wantInterval(t, m, []string{"settings blog interval=1h"}, "git interval: all apps 1h", true)
	if got := testBackend(m).GitInterval; got != "1h" {
		t.Errorf("all apps = %q, want 1h", got)
	}

	// Both, global first; 5s is the shortest taken.
	m = pressKeys(t, erase(t, intervalModel(t, ""), 3), "1h", "tab", "5s", "enter")
	wantInterval(t, m, []string{"settings blog interval=1h", "set blog interval=5s"}, "git interval: all apps 1h, blog 5s", true)
}

func TestGitIntervalEmptyFieldsSendZero(t *testing.T) {
	m := erase(t, intervalModel(t, "15m"), 3)
	m = erase(t, pressKeys(t, m, "tab"), 3)
	view := stripANSI(m.View().Content)
	for _, want := range []string{"all apps    (default)", "blog        ▏(uses all apps)"} {
		if !strings.Contains(view, want) {
			t.Errorf("emptied box misses %q:\n%s", want, view)
		}
	}
	m = pressKeys(t, m, "enter")
	wantInterval(t, m, []string{"settings blog interval=0", "set blog interval=0"},
		"git interval: all apps default, blog uses all apps", true)

	// 0 typed where the app sets nothing changes nothing.
	m = pressKeys(t, intervalModel(t, ""), "tab", "0", "enter")
	if calls := testBackend(m).AppCalls; m.draftUI != nil || len(calls) != 0 {
		t.Errorf("0 in an empty app field: box %+v, calls %q", m.draftUI, calls)
	}
}

func TestGitIntervalRefusesABadValueOnItsField(t *testing.T) {
	cases := []struct {
		global, app string
		field       int
		err         string
	}{
		{"30m", "abc", ivApp, `blog: "abc" is not a duration: type one like 15m, or 0`},
		{"30m", "4s", ivApp, "blog: 4s is too short: at least 5s, or 0"},
		{"30m", "-1h", ivApp, "blog: -1h is too short: at least 5s, or 0"},
		{"30", "15m", ivGlobal, `all apps: "30" is not a duration: type one like 15m, or 0`},
		{"1s", "1s", ivGlobal, "all apps: 1s is too short: at least 5s, or 0"},
	}
	for _, c := range cases {
		m := erase(t, intervalModel(t, ""), 3)
		m = pressKeys(t, m, c.global, "tab", c.app)
		// Enter from the other field: the cursor still goes to the bad one.
		m.draftUI.field = 1 - c.field
		m = pressKeys(t, m, "enter")
		ui := m.draftUI
		if ui == nil || ui.field != c.field || ui.err != c.err || ui.iv != [ivFields]string{c.global, c.app} {
			t.Errorf("%q/%q: box %+v, want field %d and %q", c.global, c.app, ui, c.field, c.err)
			continue
		}
		if calls := testBackend(m).AppCalls; len(calls) != 0 || len(m.ops) != 0 {
			t.Errorf("%q/%q: calls %q, ops %d; want none", c.global, c.app, calls, len(m.ops))
		}
		if view := stripANSI(m.View().Content); !strings.Contains(view, c.err) {
			t.Errorf("%q/%q: the box does not show the error:\n%s", c.global, c.app, view)
		}
	}
}

func TestGitIntervalMovesBetweenFieldsAndTakesPaste(t *testing.T) {
	m := intervalModel(t, "")
	shiftTab := tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	up := tea.KeyPressMsg{Code: tea.KeyUp}
	var got []int
	for _, k := range []tea.KeyPressMsg{{Code: tea.KeyTab}, {Code: tea.KeyTab}, shiftTab, shiftTab, {Code: tea.KeyDown}, up} {
		m = key(t, m, k)
		got = append(got, m.draftUI.field)
	}
	if want := []int{ivApp, ivGlobal, ivApp, ivGlobal, ivApp, ivGlobal}; !slices.Equal(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
	m = mustUpdate(t, pressKeys(t, m, "tab"), tea.PasteMsg{Content: " 20m "})
	m = pressKeys(t, m, "enter")
	wantInterval(t, m, []string{"set blog interval=20m"}, "git interval: blog 20m", true)

	m = pressKeys(t, intervalModel(t, ""), "tab", "15m", "esc")
	if calls := testBackend(m).AppCalls; m.draftUI != nil || len(calls) != 0 {
		t.Errorf("esc: box %+v, calls %q", m.draftUI, calls)
	}
}

// failingSetApp is a backend whose SetApp fails after SetSettings landed.
type failingSetApp struct{ client.Backend }

func (failingSetApp) SetApp(context.Context, string, model.AppSettings) error {
	return errors.New("disk full")
}

func TestGitIntervalFailuresSayWhatWasNotSaved(t *testing.T) {
	// The global save fails: the app's is not sent.
	m := erase(t, intervalModel(t, ""), 3)
	testBackend(m).Err = errors.New("disk full")
	m = pressKeys(t, m, "1h", "tab", "5m", "enter")
	wantInterval(t, m, []string{"settings blog interval=1h"}, "blog: all apps not saved, blog not sent: disk full", false)

	// An app save that fails alone says only why.
	m = intervalModel(t, "")
	testBackend(m).Err = errors.New("disk full")
	m = pressKeys(t, m, "tab", "5m", "enter")
	wantInterval(t, m, []string{"set blog interval=5m"}, "blog: disk full", false)

	// The global one landed, the app's did not.
	m = erase(t, intervalModel(t, ""), 3)
	fb := testBackend(m)
	m.backend = failingSetApp{fb}
	m = pressKeys(t, m, "1h", "tab", "5m", "enter")
	if detail, ok := lastToast(t, m); ok || detail != "blog: all apps saved, blog not saved: disk full" {
		t.Errorf("toast = %q ok=%v", detail, ok)
	}
	if fb.GitInterval != "1h" || len(m.busy) != 0 {
		t.Errorf("all apps %q, busy %v; want 1h saved and nothing busy", fb.GitInterval, m.busy)
	}
}

// TestGitIntervalOlderDaemon: it reports no interval, so the global row is
// unknown, and its refusal is shown as it is.
func TestGitIntervalOlderDaemon(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).GitInterval = ""
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.selectApp("blog")
	m = pressKeys(t, m, "i", "tab")
	if view := stripANSI(m.View().Content); !strings.Contains(view, "all apps    unknown") {
		t.Errorf("no unknown global row:\n%s", view)
	} else if strings.Contains(view, "uses all apps") {
		t.Errorf("the app's own interval is not known either:\n%s", view)
	}
	testBackend(m).Err = client.ErrOldDaemon
	m = pressKeys(t, m, "tab", "1h", "enter")
	wantInterval(t, m, []string{"settings blog interval=1h"},
		"blog: all apps not saved: this seagull daemon is too old for that: update it", false)

	// The app may have one that is not shown: a typed 0 is sent.
	m = goldenModel(t, 120, 32)
	testBackend(m).GitInterval = ""
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.selectApp("blog")
	m = pressKeys(t, m, "i", "tab", "0", "enter")
	wantInterval(t, m, []string{"set blog interval=0"}, "git interval: blog uses all apps", true)
}

// TestGitIntervalTargetIsFixedWhenItOpens: a moved selection, a new snapshot
// or the app leaving the config never turns a save onto another app, and a
// value that changed underneath is not sent back.
func TestGitIntervalTargetIsFixedWhenItOpens(t *testing.T) {
	m := intervalModel(t, "")
	m.selectApp("shop")
	testBackend(m).GitInterval = "2h"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "tab", "15m", "enter")
	wantInterval(t, m, []string{"set blog interval=15m"}, "git interval: blog 15m", true)

	m = intervalModel(t, "")
	fb := testBackend(m)
	fb.Apps = fb.Apps[1:] // blog leaves: shop takes its row
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "tab", "15m", "enter")
	wantInterval(t, m, []string{"set blog interval=15m"}, "blog: blog is not a config app", false)
	for _, a := range fb.Apps {
		if a.Interval != "" {
			t.Errorf("%s got interval %q", a.App, a.Interval)
		}
	}
}

// TestGitIntervalMultiDaemon: the box names the app's daemon, reads that
// daemon's global interval and saves to the app's key.
func TestGitIntervalMultiDaemon(t *testing.T) {
	open := func(app, lakeside, seashore string) Model {
		m := multiModel(t, 120, 32, false)
		b := testBackend(m)
		b.Daemons[0].GitInterval, b.Daemons[1].GitInterval = lakeside, seashore
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m.selectApp(app)
		return pressKeys(t, m, "i")
	}
	m := open("seashore/blog", "30m", "1h")
	if ui := m.draftUI; ui == nil || ui.draft != "seashore/blog" || ui.where != "seashore" || ui.iv != [ivFields]string{"1h", ""} {
		t.Fatalf("box = %+v, want seashore/blog with 1h", ui)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"╭─ Git interval · seashore ─", "blog        (uses all apps)"} {
		if !strings.Contains(view, want) {
			t.Errorf("box misses %q:\n%s", want, view)
		}
	}
	m = pressKeys(t, erase(t, m, 2), "15m", "tab", "5m", "enter")
	wantInterval(t, m, []string{"settings seashore/blog interval=15m", "set seashore/blog interval=5m"},
		"git interval: all apps 15m, blog 5m", true)

	// One older daemon beside a newer one.
	m = open("lakeside/blog", "", "1h")
	if view := stripANSI(m.View().Content); !strings.Contains(view, "╭─ Git interval · lakeside ─") || !strings.Contains(view, "unknown") {
		t.Errorf("lakeside's box:\n%s", view)
	}
}

func TestGitIntervalOpensFromThePalette(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("shop")
	m = pressKeys(t, m, "ctrl+p", "git interval", "enter")
	if ui := m.draftUI; ui == nil || ui.kind != dkGitInterval || ui.draft != "shop" {
		t.Fatalf("palette command opened %+v", ui)
	}
	i := slices.IndexFunc(keymap, func(s shortcut) bool { return s.id == "git-interval" })
	if s := keymap[i]; s.group != groupApp || s.handles(focusEvents) || !s.handles(focusMain) {
		t.Errorf("shortcut = %+v", s)
	}
	keys := stripANSI(pressKeys(t, goldenModel(t, 120, 60), "?").View().Content)
	if !strings.Contains(keys, "git interval") {
		t.Errorf("Keys dialog misses the i line:\n%s", keys)
	}
}

func TestGitIntervalIsForAConfigAppsRow(t *testing.T) {
	// A host header stands for no app.
	m := pressKeys(t, goldenModel(t, 120, 32), "i")
	if r := m.rowAt(m.clampedCursor()); r.kind != rowHost || m.draftUI != nil {
		t.Fatalf("i on row %+v opened %+v", r, m.draftUI)
	}

	for name, c := range map[string]struct {
		fixture func(Model)
		app     string
		msg     string
	}{
		"draft":   {func(m Model) { goldenDraftFixture(testBackend(m), false) }, "ledger", "a draft has no git interval"},
		"preview": {func(m Model) { goldenPreviewFixture(testBackend(m)) }, "", "a preview has no git interval of its own"},
	} {
		m := goldenModel(t, 120, 32)
		c.fixture(m)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if c.app == "" {
			c.app = m.snap.Previews[0].Name
		}
		// selectApp finds config app rows only: walk down to this one.
		for range m.sidebarRows() {
			if m.selectedApp() == c.app && onAppRow(m) {
				break
			}
			m = pressKeys(t, m, "down")
		}
		m = pressKeys(t, m, "i")
		if m.draftUI != nil || m.msg != c.msg {
			t.Errorf("%s: box %+v, msg %q, want %q", name, m.draftUI, m.msg, c.msg)
		}
	}
}

func TestGitIntervalLongAppName(t *testing.T) {
	m := goldenModel(t, 80, 24)
	testBackend(m).Apps[0].App = "uptime-kuma-server"
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.selectApp("uptime-kuma-server")
	m = pressKeys(t, m, "i")
	if view := stripANSI(m.View().Content); !strings.Contains(view, "uptime-kuma-server  (uses all apps)") {
		t.Errorf("the name is cut or runs into the value:\n%s", view)
	}
}

// TestGoldenGitIntervalNarrow keeps the box on narrow screens. It is apart from
// narrowCases, whose screens are all panels.
func TestGoldenGitIntervalNarrow(t *testing.T) {
	for _, size := range narrowSizes[:2] {
		t.Run(size.name, func(t *testing.T) {
			m := pressKeys(t, goldenModel(t, size.w, size.h), "down", "i")
			goldenCompare(t, "narrow-"+size.name+"-git-interval", size.w, stripANSI(m.View().Content)+"\n")
		})
	}
}
