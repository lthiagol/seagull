package tui

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// barText is the key bar as drawn on the screen's last row, without its margins.
func barText(m Model) string {
	lines := viewLines(m)
	return strings.TrimSpace(lines[len(lines)-1])
}

// screenKeys are the keys on show: those on the bottom border of each pane, from the top
// left, then the key bar, with " | " between.
func screenKeys(m Model) string {
	var out []string
	for _, ln := range viewLines(m) {
		for _, found := range paneBottom.FindAllStringSubmatch(ln, -1) {
			if keys := strings.TrimSpace(strings.Trim(found[1], "─")); keys != "" {
				out = append(out, keys)
			}
		}
	}
	return strings.Join(append(out, barText(m)), " | ")
}

var paneBottom = regexp.MustCompile(`╰([^╰╯]*)╯`)

// shownHints are the hints of the panes on show and of the key bar, before any is cut.
func shownHints(m Model) []footerHint {
	out := m.footerHints()
	for f := focusSidebar; f <= focusEvents; f++ {
		if f == m.focus || m.focusShown(f) && !m.narrow() {
			out = append(out, m.labelled(m.paneHints(f), f)...)
		}
	}
	return out
}

// barStates are the pages of the key bar, each in a state where every key it
// lists has something to do: a cursor off the ends, two containers, an open
// search.
var barStates = map[string]func(t *testing.T, w, h int) Model{
	"filter": func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "/", "b") },
	"events": func(t *testing.T, w, h int) Model {
		m := goldenModel(t, w, h)
		m.focus = focusEvents
		return pressKeys(t, m, "k", "k")
	},
	"docker-events": func(t *testing.T, w, h int) Model { // the panels are in its place on the big ones
		m := pressKeys(t, goldenModel(t, w, h), "d")
		if m.focusShown(focusEvents) {
			m.focus = focusEvents
		}
		return pressKeys(t, m, "k", "k")
	},
	"docker": func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "d", "down", "down") },
	"docker-detail": func(t *testing.T, w, h int) Model {
		return pressKeys(t, dockGoto(t, pressKeys(t, goldenModel(t, w, h), "d"), "ops-agent-1"), "enter")
	},
	"overview":      func(t *testing.T, w, h int) Model { return goldenModel(t, w, h) },
	"overview-app":  func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "tab") },
	"overview-host": func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "tab", "j") },
	"container": func(t *testing.T, w, h int) Model {
		return pressKeys(t, onContainerTab(t, w, h), "k", "k", "k")
	},
	"container-found": func(t *testing.T, w, h int) Model {
		return pressKeys(t, containerPage(t, w, h), "/", "w", "e", "b", "enter")
	},
	// With a search kept, ACTIVITY or EVENTS focused.
	"container-activity": func(t *testing.T, w, h int) Model {
		return pressKeys(t, containerPage(t, w, h), "/", "w", "e", "b", "enter", "tab")
	},
	"container-events": func(t *testing.T, w, h int) Model {
		m := pressKeys(t, containerPage(t, w, h), "/", "w", "e", "b", "enter")
		if m.focusShown(focusEvents) {
			m.focus = focusEvents
		}
		return pressKeys(t, m, "k", "k")
	},
	// The first of its boxes that scrolls; the log where there is no box.
	"container-box": func(t *testing.T, w, h int) Model {
		m := goldenModel(t, w, h)
		for i := range 30 {
			live := &testBackend(m).Apps[1].Live[0]
			live.Volumes = append(live.Volumes, fmt.Sprintf("vol%02d:/data", i))
		}
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "down", "enter", "enter")
		if m.onePage() {
			return pressKeys(t, m, "tab")
		}
		return m
	},
	"compose": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "down", "enter", "6", "j", "j")
	},
	"compose-found": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "down", "enter", "6", "/", "image", "enter")
	},
	"draft":   func(t *testing.T, w, h int) Model { return goldenCaseModel(t, "draft-detail", w, h) },
	"preview": func(t *testing.T, w, h int) Model { return pressKeys(t, barPreviewModel(t, w, h), "3") },
	"app": func(t *testing.T, w, h int) Model {
		return pressKeys(t, shopWithTwoContainers(t, goldenModel(t, w, h)), "down", "down", "enter")
	},
	"app-sidebar": func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "down") },
	"activity": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "down", "enter", "2", "j")
	},
	"logs": func(t *testing.T, w, h int) Model { return logsFocusedModel(t, w, h) },
	"app-ops": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "down", "enter", "s", "x", "s", "x", "0", "5")
	},
	"paused":         func(t *testing.T, w, h int) Model { return pausedModel(t, w, h, "1") },
	"paused-compose": func(t *testing.T, w, h int) Model { return pausedModel(t, w, h, "6") },
	"no-hosts":       func(t *testing.T, _, _ int) Model { return bareModel(t, 0) },
	"overview-filtered": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "f")
	},
	"host": func(t *testing.T, w, h int) Model { return pressKeys(t, goldenModel(t, w, h), "enter") },
	"host-docker": func(t *testing.T, w, h int) Model {
		return pressKeys(t, goldenModel(t, w, h), "enter", "j", "j")
	},
	"no-app": func(t *testing.T, w, h int) Model { return barNoAppModel(t, w, h) },
	"daemon-row": func(t *testing.T, w, h int) Model {
		m := mustUpdate(t, daemonsModel(t), tea.WindowSizeMsg{Width: w, Height: h})
		m = pressKeys(t, m, "3") // leaves the dashboard
		m.cursor = slices.IndexFunc(m.sidebarRows(), func(r sideRow) bool { return r.daemon == "lakeside" })
		m.anchorCursor()
		return m
	},
}

// barPreviewModel is the golden model with the cursor on the preview of blog.
func barPreviewModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	goldenPreviewFixture(testBackend(m))
	m = mustUpdate(t, m, tickMsg(goldenNow))
	return pressKeys(t, m, "down", "down")
}

// barNoAppModel has a tab open with the cursor on a host that has no apps, the
// second row.
func barNoAppModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	b.Hosts = append([]model.HostPill{{Name: "bare", Transport: "mem"}, {Name: "idle", Transport: "mem"}}, b.Hosts...)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.cursor = 1
	m.anchorCursor()
	m.showTab(tabDetail)
	if m.selectedApp() != "" || m.selectedHost() != "idle" {
		t.Fatalf("selected app %q on host %q, want none on idle", m.selectedApp(), m.selectedHost())
	}
	return m
}

// pausedModel has blog paused, its tab open and focused.
func pausedModel(t *testing.T, w, h int, tab string) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	for i := range b.Apps {
		b.Apps[i].Paused = true
	}
	m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "enter", tab)
	if !m.isPaused(m.actionable()) {
		t.Fatalf("app %q is not paused", m.actionable())
	}
	return m
}

// bareModel has that many hosts, and no app or event.
func bareModel(t *testing.T, hosts int) Model {
	t.Helper()
	m := goldenModel(t, 120, 32)
	b := testBackend(m)
	b.Hosts, b.Apps = b.Hosts[:hosts], nil
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.events = nil
	return m
}

// TestKeyBarText pins each page's bar, whole on the two wide sizes and cut to
// what fits on the narrow one.
func TestKeyBarText(t *testing.T) {
	const (
		big    = "310x87"
		page   = "154x87"
		mid    = "120x32"
		narrow = "60x24"
	)
	sizes := map[string][2]int{big: {310, 87}, page: {154, 87}, mid: {120, 32}, narrow: {60, 24}}
	for _, c := range []struct{ page, size, want string }{
		{"filter", big, "enter keep the filter   esc clear it"},
		{"filter", mid, "enter keep the filter   esc clear it"},
		{"filter", narrow, "enter keep the filter   esc clear it"},
		{"events", big, "/ filter  f status | o orphans | j/k move  enter open  G newest | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"events", mid, "/ filter  f status | o orphans | j/k move  enter open  G newest | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"events", narrow, "j/k move  enter open  G newest | tab pane   e events   esc back   ^p run   ? all keys"},
		{"docker-events", mid, "j/k move  enter open  G newest | tab pane   d apps   esc back   ^p palette   ? all keys   q quit"},
		{"docker-events", narrow, "j/k move  enter open  G newest | tab pane   e events   esc back   ^p run   ? all keys"},
		{"docker", big, "j/k move  enter open app  ←/→ kind  f filter  / search | tab pane   d apps   ^p palette   ? all keys   q quit"},
		{"docker", mid, "j/k move  enter open app  ←/→ kind  f filter  / search | tab pane   d apps   ^p palette   ? all keys   q quit"},
		{"docker", narrow, "j/k move  enter open app  ←/→ kind  f filter  / search | tab pane   e events   d apps   ^p run   ? all keys"},
		{"docker-detail", mid, "←/→ kind  f filter  / search  L pause | tab pane   d apps   esc back   ^p palette   ? all keys   q quit"},
		{"docker-detail", narrow, "←/→ kind  f filter  / search  L pause | tab pane   e events   esc back   ^p run   ? all keys"},
		{"overview", big, "enter open  / filter | o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"overview", mid, "enter open  / filter | o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"overview", narrow, "enter open  / filter  f status  j/k move | tab pane   e events   ←/→ screen   ^p run   ? all keys"},
		// The whole log fits the tallest screen, so j/k have nothing to scroll.
		{"container", big, "f status | L pause  / search | tab pane   d docker   esc back to shop   ^p palette   ? all keys   q quit"},
		{"container", mid, "f status | j/k scroll  L follow  G newest  / search | tab pane   d docker   esc back to shop   ^p palette   ? all keys   q quit"},
		{"container-found", big, "f status | j/k scroll  L follow  G newest  / search  n/N match | tab pane   d docker   esc clear search   ^p palette   ? all keys   q quit"},
		{"container-box", page, "f status | L pause  / search | j/k scroll | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"container-activity", big, "f status | L follow  G newest  / search  n/N match | enter open | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"container-events", mid, "f status | L follow  / search  n/N match | j/k move  enter open  G newest | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"container-events", narrow, "j/k move  enter open  G newest | tab pane   e events   esc back   ^p run   ? all keys"},
		{"container", narrow, "j/k scroll  L follow  G newest  / search | tab pane   e events   esc back   ^p run   ? all keys"},
		// The compose file is on the app's page there.
		{"compose", big, "f status | s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"compose-found", big, "f status | n/N match  s sync  r refresh  a actions | tab pane   d docker   esc clear search   ^p palette   ? all keys   q quit"},
		{"compose", mid, "f status | j/k move  v raw  / search  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"compose", narrow, "j/k move  v raw  / search  s sync  r refresh | tab pane   e events   esc back   ^p run   ? all keys"},
		{"compose-found", mid, "f status | j/k move  v raw  / search  n/N match  s sync  r refresh  a actions | tab pane   d docker   esc clear search   ^p palette   ? all keys   q quit"},
		{"draft", big, "f status | e edit  S seal  s sync  R roll back  B publish  A auto-sync  D discard | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"draft", mid, "/ filter  f status | e edit  S seal  s sync  R roll back  B publish  A auto-sync  D discard | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"draft", narrow, "e edit  S seal  s sync  R roll back  B publish | tab pane   ←/→ screen   esc back   ^p run   ? all keys"},
		{"preview", big, "enter open  / filter | s sync  r refresh  E expiry  D discard | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"preview", mid, "enter open  / filter | s sync  r refresh  E expiry  D discard | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"preview", narrow, "enter open  / filter  f status  j/k move | tab pane   e events   esc overview   ^p run   ? all keys"},
		{"app", big, "f status | j/k move  enter open container  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"app", mid, "/ filter  f status | j/k move  enter open container  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"app", narrow, "j/k move  enter open container  s sync  r refresh | tab pane   e events   esc back   ^p run   ? all keys"},
		{"app-sidebar", mid, "enter open  / filter | s sync  r refresh  a actions | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"activity", big, "j/k move  enter open | / filter  f status | s sync  r refresh  a actions | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"activity", page, "/ filter  f status | s sync  r refresh  a actions | j/k move  enter open | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"logs", big, "/ filter  f status | s sync  r refresh  a actions | j/k scroll  L pause | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"logs", page, "/ filter  f status | s sync  r refresh  a actions | j/k scroll  L pause | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"logs", mid, "/ filter  f status | j/k scroll  L pause  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"logs", narrow, "j/k scroll  L pause  s sync  r refresh  a actions | tab pane   e events   esc back   ^p run   ? all keys"},
		{"activity", mid, "/ filter  f status | j/k move  enter open  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"app-ops", mid, "/ filter  f status | j/k move  enter open | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"host", big, "/ filter  f status | j/k move  enter open app  s sync  r refresh  a actions  o scan orphans | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"host", mid, "/ filter  f status | j/k move  enter open app  s sync  r refresh  a actions  o scan orphans | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"host", narrow, "j/k move  enter open app  s sync  r refresh  a actions | tab pane   e events   esc overview   ^p run   ? all keys"},
		{"host-docker", page, "/ filter  f status | j/k move  enter open Docker  o scan orphans | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"no-app", big, "enter open  / filter | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"no-app", mid, "enter open  / filter | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"no-app", narrow, "enter open  / filter  f status  j/k move | tab pane   e events   esc overview   ^p run   ? all keys"},
		{"daemon-row", mid, "enter open  / filter | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
	} {
		size := sizes[c.size]
		if got := screenKeys(barStates[c.page](t, size[0], size[1])); got != c.want {
			t.Errorf("%s at %s:\n got %s\nwant %s", c.page, c.size, got, c.want)
		}
	}
}

// TestKeyBarHidesIdleKeys: a key with nothing to do right now is not listed.
func TestKeyBarHidesIdleKeys(t *testing.T) {
	for _, c := range []struct {
		name string
		m    func() Model
		want string
	}{
		{"busy app", func() Model { return goldenCaseModel(t, "in-flight", 120, 32) },
			"/ filter  f status | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"one container", func() Model { return goldenCaseModel(t, "app-containers", 120, 32) },
			"/ filter  f status | enter open container  s sync  r refresh  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"main focused on the overview", func() Model { return pressKeys(t, goldenModel(t, 120, 32), "tab", "j") },
			"/ filter  f status | j/k move  enter open  o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"host tab open already", func() Model { return pressKeys(t, barNoAppModel(t, 120, 32), "enter") },
			"/ filter  f status | o scan orphans | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"one host's screen", func() Model { return goldenCaseModel(t, "host-screen", 120, 32) },
			"enter open  / filter | s sync  r refresh  a actions | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"search with no match", func() Model {
			return pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "6", "/", "zzz", "enter")
		}, "f status | j/k move  v raw  / search  s sync  r refresh  a actions | tab pane   d docker   esc clear search   ^p palette   ? all keys   q quit"},
		{"search being typed", func() Model { return goldenCaseModel(t, "compose-search", 120, 32) },
			"enter keep the search   esc clear it"},
		{"draft an app owns", func() Model { return goldenCaseModel(t, "draft-handed", 120, 32) },
			"/ filter  f status | D discard | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"draft never sealed", func() Model {
			m := goldenModel(t, 120, 32)
			goldenDraftFixture(testBackend(m), false)
			testBackend(m).Drafts[0].Seals = 0
			return pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "down", "down", "down", "down")
		}, "enter open  / filter | e edit  S seal  A auto-sync  D discard | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"container with APPS focused", func() Model { // L follows the log only from the page's panels
			m := onContainerTab(t, 120, 32)
			m.focus = focusSidebar
			return m
		}, "enter open  / filter | tab pane   ←/→ screen   d docker   esc back to shop   ^p palette   ? all keys   q quit"},
		{"container search with no match", func() Model {
			return pressKeys(t, containerPage(t, 120, 32), "/", "z", "z", "enter")
		}, "f status | j/k scroll  L pause  / search | tab pane   d docker   esc clear search   ^p palette   ? all keys   q quit"},
		{"narrow Docker view over a draft", func() Model { // e is the draft's, which is off there
			return pressKeys(t, goldenCaseModel(t, "draft-detail", 60, 24), "esc", "d")
		}, "j/k move  enter open app  ←/→ kind  f filter  / search | tab pane   d apps   ^p run   ? all keys   q quit"},
		{"filter kept on the overview", func() Model { return pressKeys(t, goldenModel(t, 120, 32), "f") },
			"enter open  / filter | o orphans | tab pane   ←/→ screen   d docker   esc clear filter   ^p palette   ? all keys   q quit"},
		{"filter kept, EVENTS focused", func() Model {
			m := pressKeys(t, goldenModel(t, 120, 32), "/", "b", "enter")
			m.focus = focusEvents
			return m
		}, "/ filter  f status | o orphans | j/k move  enter open | tab pane   d docker   esc clear filter   ^p palette   ? all keys   q quit"},
		{"EVENTS focused over an app, on the newest", func() Model {
			m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter")
			m.focus = focusEvents
			return m
		}, "/ filter  f status | s sync  r refresh  a actions | j/k move  enter open | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"narrow overview, main focused", func() Model { return pressKeys(t, goldenModel(t, 60, 24), "tab", "j") },
			"j/k move  enter open  o orphans | tab pane   e events   esc back   ^p run   ? all keys"},
		{"an app's row on the overview", func() Model { return pressKeys(t, goldenModel(t, 120, 32), "tab") },
			"/ filter  f status | j/k move  enter open  s sync  r refresh  a actions  o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"a paused app's row on the overview", func() Model {
			m := goldenModel(t, 120, 32)
			testBackend(m).Paused["shop"] = true
			return pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "tab", "j")
		}, "/ filter  f status | j/k move  enter open  P resume  a actions  o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"a busy app's row on the overview", func() Model {
			m := goldenModel(t, 120, 32)
			testBackend(m).Paused["shop"] = true
			testBackend(m).Apps[1].InFlight = true
			return pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), "tab", "j")
		}, "/ filter  f status | j/k move  enter open  o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"the row is gone", func() Model {
			m := pressKeys(t, goldenModel(t, 120, 32), "tab")
			testBackend(m).Apps = testBackend(m).Apps[1:]
			return mustUpdate(t, m, tickMsg(goldenNow))
		}, "/ filter  f status | j/k move  o orphans | tab pane   ←/→ screen   d docker   ^p palette   ? all keys   q quit"},
		{"compose tab, APPS focused", func() Model {
			m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "6")
			m.focus = focusSidebar
			return m
		}, "enter open  / filter | s sync  r refresh  a actions | tab pane   ←/→ screen   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"paused app", func() Model { return pausedModel(t, 120, 32, "1") },
			"/ filter  f status | P resume  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"paused app's compose file", func() Model { return pausedModel(t, 120, 32, "6") },
			"f status | j/k move  v raw  / search  P resume  a actions | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
		{"orphans tab, main focused", func() Model {
			m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "o")
			m.focus = focusMain
			return m
		}, "/ filter  f status | enter open | tab pane   d docker   esc back   ^p palette   ? all keys   q quit"},
		{"no hosts", func() Model { return bareModel(t, 0) },
			"/ filter  f status | o orphans | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"no events", func() Model {
			m := bareModel(t, 0)
			m.focus = focusEvents
			return m
		}, "/ filter  f status | o orphans | tab pane   d docker   ^p palette   ? all keys   q quit"},
		{"compose tab with no app", func() Model {
			m := bareModel(t, 1)
			m.showTab(tabCompose)
			m.focus = focusMain
			return m
		}, "f status | tab pane   d docker   esc overview   ^p palette   ? all keys   q quit"},
	} {
		if got := screenKeys(c.m()); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// barPresses are the key presses a hint names: both of a pair.
func barPresses(t *testing.T, hint string) []tea.KeyPressMsg {
	t.Helper()
	switch hint {
	case "←/→":
		return []tea.KeyPressMsg{{Code: tea.KeyLeft}, {Code: tea.KeyRight}}
	case "^p":
		return []tea.KeyPressMsg{{Code: 'p', Mod: tea.ModCtrl}}
	}
	names := []string{hint}
	if hint != "/" {
		names = strings.Split(hint, "/")
	}
	var out []tea.KeyPressMsg
	for _, name := range names {
		msg, ok := keyPress(name)
		if !ok {
			t.Fatalf("hint %q names no key", hint)
		}
		out = append(out, msg)
	}
	return out
}

// TestKeyBarKeysWork: on every page, each key listed changes the screen or
// returns a command. Each press has a model of its own, since copies share maps.
func TestKeyBarKeysWork(t *testing.T) {
	for page, state := range barStates {
		for _, size := range [][2]int{{310, 87}, {154, 87}, {120, 32}, {60, 24}} {
			hints := shownHints(state(t, size[0], size[1]))
			if len(hints) == 0 {
				t.Errorf("%s: no hints", page)
			}
			for _, h := range hints {
				works := false
				for _, msg := range barPresses(t, h.key) {
					m := state(t, size[0], size[1])
					before := m.View().Content
					after, cmd := m.handleKey(msg)
					works = works || cmd != nil || after.View().Content != before
				}
				if !works {
					t.Errorf("%s at %v: %s %s does nothing", page, size, h.key, h.label)
				}
			}
		}
	}
}

// TestEscDoesWhatItSays: escDoes names what esc then does, for every branch of
// handleKey.
func TestEscDoesWhatItSays(t *testing.T) {
	state := func(name string, w, h int) func() Model {
		return func() Model { return barStates[name](t, w, h) }
	}
	golden := func(w, h int, keys ...string) func() Model {
		return func() Model { return pressKeys(t, goldenModel(t, w, h), keys...) }
	}
	for _, c := range []struct {
		name string
		m    func() Model
		want string
		done func(m Model) bool // the state esc leaves; nil = the screen stays as it was
	}{
		{"filter typed", state("filter", 120, 32), "clear it",
			func(m Model) bool { return !m.filter.Focused() && m.query() == "" }},
		{"search typed", golden(120, 32, "down", "enter", "6", "/", "ima"), "clear it",
			func(m Model) bool { return !m.cmpSearching && m.cmpQuery == "" && m.tab == tabCompose }},
		{"docker table", state("docker", 120, 32), "", nil},
		{"docker narrow table", state("docker", 60, 24), "", nil},
		{"docker narrow detail", state("docker-detail", 60, 24), "back",
			func(m Model) bool { return m.docker && !m.dock.detail }},
		{"docker events", state("docker-events", 120, 32), "back",
			func(m Model) bool { return m.docker && m.focus == focusMain }},
		{"docker events with a filter", func() Model {
			m := golden(120, 32, "f", "d")()
			m.focus = focusEvents
			return m
		}, "back", func(m Model) bool { return m.focus == focusMain && m.status != "" }},
		{"filter kept", golden(120, 32, "/", "b", "enter"), "clear filter",
			func(m Model) bool { return m.query() == "" }},
		{"status filter over a container", func() Model {
			m := onContainerTab(t, 120, 32)
			m.status = "synced"
			return m
		}, "clear filter", func(m Model) bool { return m.status == "" && m.tab == tabContainer }},
		{"compose search", state("compose-found", 60, 24), "clear search",
			func(m Model) bool { return m.cmpQuery == "" && m.tab == tabCompose && m.focus == focusMain }},
		{"container search", state("container-found", 120, 32), "clear search",
			func(m Model) bool { return m.ctrQuery == "" && m.containerShown() }},
		{"container search typed", func() Model { return pressKeys(t, onContainerTab(t, 120, 32), "/", "G") }, "clear it",
			func(m Model) bool { return !m.ctrSearching && m.ctrQuery == "" && m.containerShown() }},
		{"container", state("container", 120, 32), "back to shop",
			func(m Model) bool { return m.tab == tabDetail && !m.dash }},
		{"narrow container", state("container", 60, 24), "back",
			func(m Model) bool { return m.tab == tabDetail && m.focus == focusMain }},
		{"narrow events over a container", state("container-events", 60, 24), "back",
			func(m Model) bool { return m.containerShown() && m.focus == focusMain }},
		{"activity on one page", state("activity", 154, 87), "back",
			func(m Model) bool { return m.pageShown() && m.focus == focusMain }},
		{"logs on one page", state("logs", 310, 87), "back",
			func(m Model) bool { return m.pageShown() && m.focus == focusMain }},
		{"activity tab", state("activity", 120, 32), "overview", Model.dashboardShown},
		{"narrow main", state("app", 60, 24), "back",
			func(m Model) bool { return m.focus == focusSidebar && !m.dash }},
		{"narrow events", state("events", 60, 24), "back",
			func(m Model) bool { return m.focus == focusSidebar }},
		{"ops tab", state("app-ops", 120, 32), "back",
			func(m Model) bool { return m.tab == tabDetail && !m.dash }},
		{"orphans tab on one host's screen", golden(120, 32, "right", "o"), "back",
			func(m Model) bool { return m.tab == tabDetail && m.screen != "" }},
		{"ops tab under the overview", golden(120, 32, "5", "0"), "", nil},
		{"app", state("app", 120, 32), "overview", Model.dashboardShown},
		{"overview", state("overview", 120, 32), "", nil},
		{"one host's screen", golden(120, 32, "right"), "", nil},
	} {
		m := c.m()
		if got := m.escDoes(); got != c.want {
			t.Errorf("%s: escDoes = %q, want %q", c.name, got, c.want)
		}
		before := m.View().Content
		early := c.done != nil && c.done(m) // read now: copies share the Docker view's state
		after, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		if c.done == nil {
			if after.View().Content != before {
				t.Errorf("%s: esc changed the screen", c.name)
			}
			continue
		}
		if early || !c.done(after) {
			t.Errorf("%s: esc did not do %q (before %v, after %v)", c.name, c.want, early, c.done(after))
		}
	}
}

// TestKeyBarHintsNameShortcuts: every hint with an id names a shortcut bound
// to its key, so a renamed id cannot drop a hint for good.
func TestKeyBarHintsNameShortcuts(t *testing.T) {
	for i, bar := range [][]barHint{barFilter, barSearch, barGlobal, paneApps, paneEvents, paneRows, paneLog, paneDockTable,
		paneDock, paneApp, paneAppLog, paneOverview, paneHost, paneCompose, paneDraft, panePreview} {
		for _, h := range bar {
			if h.id != "" && !slices.ContainsFunc(keymap, func(s shortcut) bool {
				return s.id == h.id && slices.Contains(s.keys, h.press)
			}) {
				t.Errorf("bar %d: no shortcut %q on key %q", i, h.id, h.press)
			}
		}
	}
}

// TestShortcutIDsAreOneKeys: an id names one entry of the table, since the Docker view and
// the key bars look keys up by it. Only tab and shift+tab share one.
func TestShortcutIDsAreOneKeys(t *testing.T) {
	keys := map[string][]string{}
	for _, s := range keymap {
		keys[s.id] = append(keys[s.id], s.keys...)
		if n := len(keys[s.id]); n > len(s.keys) && s.id != "focus" {
			t.Errorf("%q is the id of all of %q", s.id, keys[s.id])
		}
	}
	for _, set := range []map[string]bool{dockShortcuts, dockEventsShortcuts} {
		for id := range set {
			if keys[id] == nil {
				t.Errorf("the Docker view keeps %q, which no key has", id)
			}
		}
	}
}

// TestPaneKeysPlace: a pane's keys end its bottom border, those that need the focus are on
// the pane that has it alone, and a border too short for any stays whole.
func TestPaneKeysPlace(t *testing.T) {
	bottoms := func(m Model) (out []string) {
		for _, ln := range viewLines(m) {
			out = append(out, paneBottom.FindAllString(ln, -1)...)
		}
		return out
	}
	for _, size := range [][2]int{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}, {40, 20}} {
		m := barStates["app"](t, size[0], size[1])
		checkFrame(t, fmt.Sprint(size), m)
		moves := 0
		for _, b := range bottoms(m) {
			if strings.Contains(b, " ") && (!strings.HasPrefix(b, "╰─") || !strings.HasSuffix(b, " ─╯") || strings.HasSuffix(b, "── ─╯")) {
				t.Errorf("%v: the keys do not end the border: %s", size, b)
			}
			moves += strings.Count(b, "j/k")
		}
		if moves != 1 {
			t.Errorf("%v: j/k on %d panes, want the focused one: %q", size, moves, bottoms(m))
		}
	}
	m := goldenModel(t, 120, 32)
	if got := m.paneKeys(focusSidebar, 8); got != "" {
		t.Errorf("8 cells hold %q", got)
	}
}
