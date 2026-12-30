package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// eventsModel has an app blog on each of two hosts (or on demo alone), and events
// of both, of an app that is gone, of a config reload and of yesterday.
func eventsModel(t *testing.T, w, h int, hosts ...string) Model {
	t.Helper()
	b := fake.New(nil, nil)
	for _, name := range hosts {
		b.Hosts = append(b.Hosts, model.HostPill{Name: name})
	}
	b.Apps = []model.AppStatus{{App: "blog", Host: hosts[0]}, {App: "blog2", Host: hosts[len(hosts)-1]}}
	for i, app := range []string{"blog", "blog2", "gone", ""} {
		at := goldenNow.Add(time.Duration(i-5) * time.Minute)
		if i == 0 {
			at = goldenNow.Add(-24 * time.Hour)
		}
		b.AddEvent(model.Event{App: app, Time: at, Action: "check", Result: "ok", Summary: "a summary"})
	}
	return overviewModel(t, w, h, b)
}

// eventLines are the EVENTS rows w cells wide.
func eventLines(m Model, w int) []string {
	var out []string
	for _, ln := range m.viewEvents(w, len(m.visibleEvents())).lines {
		out = append(out, strings.TrimRight(stripANSI(ln), " "))
	}
	return out
}

// TestEventRows: an EVENTS row names the host when there are several, and the day
// when it is not today.
func TestEventRows(t *testing.T) {
	two := eventsModel(t, 120, 40, "demo", "seashore")
	wantDrawn(t, "two hosts", eventLines(two, 80), []string{
		"Dec 17   check   demo/blog      ok        a summary",
		"18:37:00 check   seashore/blog2 ok        a summary",
		"18:38:00 check   gone           ok        a summary",
		"18:39:00 check   config         ok        a summary",
	})
	wantDrawn(t, "one host's screen", eventLines(mustClickHit(t, two, "chip:host:demo"), 80), []string{
		"Dec 17   check   blog         ok        a summary"})
	wantDrawn(t, "one host", eventLines(eventsModel(t, 120, 40, "demo"), 80), []string{
		"Dec 17   check   blog         ok        a summary",
		"18:37:00 check   blog2        ok        a summary",
		"18:38:00 check   gone         ok        a summary",
		"18:39:00 check   config       ok        a summary",
	})

	// Several daemons: the daemon stands for its only host; the same app on two.
	many := eventLines(multiModel(t, 120, 32, false), 80)
	if !strings.Contains(many[1], " seashore/blog Synced ") || !strings.Contains(many[0], " lakeside/blog OutOfSync ") {
		t.Errorf("several daemons: %q", many)
	}
	wantDrawn(t, "a daemon's screen", eventLines(mustClickHit(t, multiModel(t, 120, 32, false), "chip:host:seashore"), 80), []string{
		"18:39:00 sync    blog         Synced    no changes"})

	// An app whose host left the config keeps the host's name.
	lost := mustUpdate(t, two, tickMsg(goldenNow))
	testBackend(lost).Apps[1].Host = "attic"
	if got := eventLines(mustUpdate(t, lost, tickMsg(goldenNow)), 80)[1]; !strings.Contains(got, " attic/blog2 ") {
		t.Errorf("a lost host: %q", got)
	}
}

// TestEventAppWidth: the app column is as wide as the widest name on show, from 12
// to 28 cells and at most a third of the panel.
func TestEventAppWidth(t *testing.T) {
	long := strings.Repeat("lake", 6)
	for _, c := range []struct {
		host string
		w    int // the terminal's
		want int
	}{
		{"h", 80, 12}, {"seashore", 80, 14}, {"seashore", 310, 14},
		{long, 310, 28}, {long, 80, 25}, {long, 60, 18},
	} {
		m := eventsModel(t, c.w, 60, "a", c.host)
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: c.w, Height: 60})
		inner := c.w - 4
		if m.sideWidth() > 0 {
			inner = m.sideWidth() - 4
		}
		evs := m.visibleEvents()
		if _, got := m.eventNames(evs, inner); got != c.want {
			t.Errorf("host %s at %d: %d cells, want %d", c.host, c.w, got, c.want)
		}
		for _, ln := range m.viewEvents(inner, 4).lines {
			if got := ansi.StringWidth(ln); got != inner {
				t.Errorf("host %s at %d: a row of %d cells, want %d", c.host, c.w, got, inner)
			}
		}
	}
	// Only the rows on show count.
	m := eventsModel(t, 80, 60, "a", "seashore")
	if got := stripANSI(m.viewEvents(76, 2).lines[0]); !strings.HasPrefix(got, "18:38:00 check   gone         ok ") {
		t.Errorf("the last two rows: %q", got)
	}
}

// TestActivityShowsTheDay: ACTIVITY has the date of an event of another day, and no
// host.
func TestActivityShowsTheDay(t *testing.T) {
	m := eventsModel(t, 120, 40, "demo", "seashore")
	m.openApp("blog", tabActivity)
	wantTable(t, "ACTIVITY", m.activityBlock(50, 3), 50,
		"time         action  result    what               ",
		"──────────────────────────────────────────────────",
		"Dec 17 18:41 check   OK        a summary          ")
}

// TestCutHost: a name that does not fit loses its host's end, never its app's.
func TestCutHost(t *testing.T) {
	for _, c := range []struct {
		name string
		w    int
		want string
	}{
		{"seashore/blog", 13, "seashore/blog"},
		{"seashore/blog", 12, "seasho…/blog"},
		{"seashore/blog", 7, "s…/blog"},
		{"seashore/blog", 6, "blog"},
		{"lake/side/blog", 9, "lak…/blog"},
		{"a-very-long-name", 8, "a-very-long-name"}, // the column cuts it
	} {
		if got := cutHost(c.name, c.w); got != c.want {
			t.Errorf("%s in %d: %q, want %q", c.name, c.w, got, c.want)
		}
	}
	m := eventsModel(t, 60, 40, "blog", "seashore-server-01")
	if got := strings.Join(eventLines(m, 58), "\n"); !strings.Contains(got, "seashore-ser…/blog2 ") {
		t.Errorf("at 60 columns:\n%s", got)
	}
}
