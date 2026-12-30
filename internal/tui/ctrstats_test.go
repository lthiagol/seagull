package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// ctrStatsDefault is the interval before TestMain shrinks it.
var ctrStatsDefault = ctrStatsEvery

// statsDone runs cmd and what follows from it, and counts the waits for the next stats
// read that it starts.
func statsDone(m Model, cmd tea.Cmd) (Model, int) {
	if cmd == nil {
		return m, 0
	}
	waits := 0
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			var n int
			m, n = statsDone(m, c)
			waits += n
		}
	case ctrStatsTickMsg:
		return m, 1
	case tickMsg, spinMsg, toastExpiredMsg, dockTickMsg, hostInvTickMsg:
	default:
		m, cmd = dockStep(m, msg)
		return statsDone(m, cmd)
	}
	return m, waits
}

// statsStep is one message, with what it starts: the reads of shop-web-1's stats and the
// waits for the next one.
func statsStep(m Model, msg tea.Msg) (_ Model, reads, waits int) {
	ctrCalls(m)
	m, cmd := dockStep(m, msg)
	m, waits = statsDone(m, cmd)
	return m, strings.Count(ctrCalls(m), "stats:shop-web-1"), waits
}

// statRows are the values of the rows of stats on the page.
func statRows(m Model) string {
	var out []string
	for _, ln := range strings.Split(factsText(m), "\n") {
		name, val, _ := strings.Cut(words(ln), " ")
		if slices.Contains([]string{"cpu", "memory", "net", "block"}, name) {
			out = append(out, val)
		}
	}
	return strings.Join(out, " | ")
}

const pageStats = "0.4% | 38.1 MiB no limit | ↓ 1.2 MiB ↑ 9.8 MiB | r 0 B w 12.0 KiB"

// edited is m after a snapshot read, with shop-web-1 changed by edit; it counts as
// statsStep does.
func edited(m Model, edit func(*model.Container)) (Model, int, int) {
	c := &testBackend(m).Apps[1].Live[0]
	edit(c)
	return statsStep(m, tickMsg(goldenNow))
}

// TestCtrStatsLife: one read as the page opens and one after each wait, which only a read
// that landed starts. A dialog does not stop them; leaving the page or a stop does, and
// a start or opening it again begins anew.
func TestCtrStatsLife(t *testing.T) {
	if ctrStatsDefault != 5*time.Second {
		t.Errorf("a read every %v, want 5s", ctrStatsDefault)
	}
	check := func(what string, reads, waits, wantReads, wantWaits int) {
		t.Helper()
		if reads != wantReads || waits != wantWaits {
			t.Errorf("%s: %d reads and %d waits, want %d and %d", what, reads, waits, wantReads, wantWaits)
		}
	}
	for _, size := range pageSizes {
		m := logsModel(t, size[0], size[1])
		enter := tea.KeyPressMsg{Code: tea.KeyEnter}
		m, r, w := statsStep(m, enter)
		check("open", r, w, 1, 1)
		if !m.containerShown() || !strings.HasPrefix(statRows(m), "0.4% | 38.1 MiB no limit") {
			t.Fatalf("%v: stats %q", size, statRows(m))
		}
		first := ctrStatsTickMsg{m.ctrStats.gen}
		m, r, w = statsStep(m, tickMsg(goldenNow))
		check("a refresh", r, w, 0, 0)
		m, r, w = statsStep(m, first)
		check("a tick", r, w, 1, 1)
		m = pressKeys(t, m, "?")
		if m.activeOverlay() == ovNone {
			t.Fatal("no dialog")
		}
		m, r, w = statsStep(m, first)
		check("a tick under a dialog", r, w, 1, 1)
		m = pressKeys(t, m, "esc")

		m, r, w = statsStep(m, tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.containerShown() {
			t.Fatal("esc stays")
		}
		check("leaving", r, w, 0, 0)
		m, r, w = statsStep(m, first)
		check("a tick after it", r, w, 0, 0)
		m, r, w = statsStep(m, enter)
		check("opened again", r, w, 1, 1)
		m, r, w = statsStep(m, first)
		check("a tick of the page before", r, w, 0, 0)

		for _, state := range []string{"paused", "restarting"} {
			at, r, w := edited(m, func(c *model.Container) { c.State = state })
			check(state, r, w, 0, 0)
			if statRows(at) != "" {
				t.Errorf("%v: %s: stats %q", size, state, statRows(at))
			}
			m, _, _ = edited(at, func(c *model.Container) { c.State = "running" })
		}

		last := ctrStatsTickMsg{m.ctrStats.gen}
		m, r, w = edited(m, func(c *model.Container) { c.State = "exited" })
		check("stopped", r, w, 0, 0)
		if statRows(m) != "" {
			t.Errorf("%v: stopped: stats %q", size, statRows(m))
		}
		m, r, w = statsStep(m, last)
		check("a tick of a stopped one", r, w, 0, 0)
		m, r, w = edited(m, func(c *model.Container) { c.State, c.StartedAt = "running", goldenNow })
		check("started", r, w, 1, 1)
		if !strings.HasPrefix(statRows(m), "0.4%") {
			t.Errorf("%v: started: stats %q", size, statRows(m))
		}
	}
}

// TestCtrStatsOnlyThere: no other page reads them, whatever ticks come, nor does the page
// itself with the Docker view over it or on a screen that is too small.
func TestCtrStatsOnlyThere(t *testing.T) {
	for _, size := range pageSizes {
		for _, keys := range [][]string{{}, {"0"}, {"down", "down"}, {"down", "down", "enter"}, {"down", "down", "enter", "2"},
			{"down", "down", "enter", "5"}, {"down", "enter"}, {"up", "enter"}, {"d"}, {"down", "down", "enter", "enter", "d"}} {
			m := goldenModel(t, size[0], size[1])
			ctrCalls(m)
			m = pressKeys(t, m, keys...)
			calls := ctrCalls(m)
			opened := strings.HasSuffix(strings.Join(keys, " "), "enter enter d")
			if n := strings.Count(calls, "stats:shop-web-1"); n > 0 != opened {
				t.Errorf("%v %v: read %q", size, keys, calls)
			}
			for _, msg := range []tea.Msg{ctrStatsTickMsg{m.ctrStats.gen}, tickMsg(goldenNow), ctrStatsTickMsg{m.ctrStats.gen}} {
				var r, w int
				if m, r, w = statsStep(m, msg); r+w > 0 {
					t.Errorf("%v %v: %T: %d reads, %d waits", size, keys, msg, r, w)
				}
			}
		}
	}
	m := onContainerTab(t, 80, 24)
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 30, Height: 10})
	if _, r, w := statsStep(m, ctrStatsTickMsg{m.ctrStats.gen}); r+w > 0 {
		t.Error("read on a screen that is too small")
	}
}

// TestCtrStatsOneInFlight: a tick while a read is out starts none, a container that was
// replaced meanwhile is read once that one lands, and the late sample is dropped with
// the old one.
func TestCtrStatsOneInFlight(t *testing.T) {
	m := onContainerTab(t, 154, 87)
	gen := m.ctrStats.gen
	m, out := dockStep(m, ctrStatsTickMsg{gen}) // not run: this read is out
	if out == nil || !m.ctrStats.busy {
		t.Fatal("the tick reads nothing")
	}
	m, r, w := statsStep(m, ctrStatsTickMsg{gen})
	if r+w > 0 {
		t.Errorf("a tick with a read out: %d reads, %d waits", r, w)
	}
	if statRows(m) != pageStats {
		t.Errorf("before the replacement: %q", statRows(m))
	}
	m, r, w = edited(m, func(c *model.Container) { c.StartedAt = goldenNow })
	if r+w > 0 || statRows(m) != "… | … | … | …" {
		t.Errorf("replaced with a read out: %d reads, %d waits, stats %q", r, w, statRows(m))
	}
	late := ctrStatsMsg{gen: gen, stats: model.ContainerStats{CPUPercent: 99}}
	upd, cmd := dockStep(m, late)
	if statRows(upd) != "… | … | … | …" {
		t.Errorf("a late sample landed: %q", statRows(upd))
	}
	ctrCalls(upd)
	m, w = statsDone(upd, cmd)
	if calls := ctrCalls(m); calls != "stats:shop-web-1" || w != 1 || statRows(m) != pageStats {
		t.Errorf("then read %q with %d waits: %q", calls, w, statRows(m))
	}
}

// TestCtrStatsErrors: an answer that there is nothing to read ends the reads and takes the
// rows away; any other error is tried again, with the last sample on show for 15 seconds.
func TestCtrStatsErrors(t *testing.T) {
	for _, why := range []error{model.ErrNotRunning, model.ErrNoContainer, model.ErrInventoryUnsupported} {
		m := onContainerTab(t, 154, 87)
		b := testBackend(m)
		b.HostContainerErr = fmt.Errorf("%w: x", why)
		m, r, w := statsStep(m, ctrStatsTickMsg{m.ctrStats.gen})
		if r != 1 || w != 0 || statRows(m) != "" || strings.Contains(factsText(m), why.Error()) {
			t.Errorf("%v: %d reads, %d waits:\n%s", why, r, w, factsText(m))
		}
		if m, r, w = statsStep(m, tickMsg(goldenNow)); r+w > 0 {
			t.Errorf("%v: goes on", why)
		}
		b.HostContainerErr = nil
		if m, r, _ = edited(m, func(c *model.Container) { c.StartedAt = goldenNow }); r != 1 || statRows(m) != pageStats {
			t.Errorf("%v: runs anew: %d reads, stats %q", why, r, statRows(m))
		}
	}

	m := onContainerTab(t, 154, 87)
	b := testBackend(m)
	now := goldenNow
	m.now = func() time.Time { return now }
	fail := func(after time.Duration, want string) {
		t.Helper()
		now = goldenNow.Add(after)
		var r, w int
		if m, r, w = statsStep(m, ctrStatsTickMsg{m.ctrStats.gen}); r != 1 || w != 1 || statRows(m) != want {
			t.Errorf("after %v: %d reads, %d waits, stats %q, want %q", after, r, w, statRows(m), want)
		}
	}
	b.HostContainerErr = errors.New("connection reset")
	fail(5*time.Second, pageStats)
	fail(15*time.Second, pageStats)
	fail(15*time.Second+1, "— | — | — | —")
	b.HostContainerErr = nil
	fail(20*time.Second, pageStats)

	b.HostContainerErr = errors.New("connection reset")
	m = pressKeys(t, m, "esc", "enter")
	if statRows(m) != "— | — | — | —" {
		t.Errorf("no sample yet: %q", statRows(m))
	}
}

// statsHosts records the hosts whose container is asked for its stats.
type statsHosts struct {
	client.Backend
	asked *[]string
}

func (b statsHosts) HostContainerStats(_ context.Context, host, id string) (model.ContainerStats, error) {
	*b.asked = append(*b.asked, host+" "+id)
	return pageSample, nil
}

// TestCtrStatsHost: the container is asked for by its name on its own host, as daemons
// name them; a host or a daemon that is down is not asked, and has no rows.
func TestCtrStatsHost(t *testing.T) {
	m := multiModel(t, 154, 87, false)
	b := testBackend(m)
	b.Apps[2].Live = slices.Clone(b.Apps[1].Live)
	var asked []string
	m.backend = statsHosts{b, &asked}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	open := func(app string) {
		t.Helper()
		if !m.selectApp(app) {
			t.Fatalf("no %s", app)
		}
		m.openContainer("shop-web-1")
		m = mustUpdate(t, m, tickMsg(goldenNow))
	}
	open("lakeside/shop")
	open("seashore/blog")
	if got := strings.Join(asked, ","); got != "lakeside/demo shop-web-1,seashore/demo shop-web-1" {
		t.Errorf("asked %q", got)
	}
	if statRows(m) != pageStats {
		t.Errorf("stats %q", statRows(m))
	}
	tick := func() { m = mustUpdate(t, m, ctrStatsTickMsg{m.ctrStats.gen}) }
	for what, down := range map[string]func(bool){
		"host": func(is bool) { b.Hosts[1].Unreachable = is },
		"daemon": func(is bool) {
			b.Daemons[1].State = client.DaemonConnected
			if is {
				b.Daemons[1].State = client.DaemonUnreachable
			}
		},
	} {
		asked = nil
		down(true)
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if tick(); len(asked) > 0 || statRows(m) != "" {
			t.Errorf("%s down: asked %q, stats %q", what, asked, statRows(m))
		}
		down(false)
		if m = mustUpdate(t, m, tickMsg(goldenNow)); len(asked) != 1 || statRows(m) != pageStats {
			t.Errorf("%s back: asked %q, stats %q", what, asked, statRows(m))
		}
	}

	m = onContainerTab(t, 154, 87)
	m.disconnected = true
	if m, r, w := statsStep(m, ctrStatsTickMsg{m.ctrStats.gen}); r+w > 0 || statRows(m) != "" {
		t.Errorf("disconnected: %d reads, %d waits, stats %q", r, w, statRows(m))
	}
}

// TestCtrStatsLayouts: on every layout the rows have their place before the first sample,
// and nothing moves when it lands. Above the log block goes first, then net, so that the
// facts leave it dockDetailLog rows of a screen; the log followed is on the screen.
func TestCtrStatsLayouts(t *testing.T) {
	for _, c := range []struct {
		size  [2]int
		ports int // a line each
		rows  string
	}{
		{[2]int{310, 87}, 9, "cpu memory net block"},
		{[2]int{154, 87}, 9, "cpu memory net block"},
		{[2]int{120, 50}, 9, "cpu memory net block"},
		{[2]int{120, 32}, 1, "cpu memory net block"},
		{[2]int{120, 32}, 9, "cpu memory"},
		{[2]int{80, 24}, 1, "cpu memory"},
		{[2]int{60, 24}, 1, "cpu memory net block"},
		{[2]int{60, 24}, 2, "cpu memory net"},
		{[2]int{60, 24}, 3, "cpu memory"},
		{[2]int{40, 16}, 1, "cpu memory"},
	} {
		m := onContainerTab(t, 80, 24)
		ctr := &testBackend(m).Apps[1].Live[0]
		ctr.Ports, ctr.Volumes, ctr.Networks = nil, nil, nil
		for i := range c.ports {
			ctr.Ports = append(ctr.Ports, model.Port{Ctl: 80 + i})
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		m = mustUpdate(t, m, tea.WindowSizeMsg{Width: c.size[0], Height: c.size[1]})
		facts := func() (names string, n int) {
			w := m.bodyWidth()
			if w >= ctrTwoW && !m.onePage() {
				w = w/2 - 2
			}
			if m.onePage() {
				w = 60
			}
			lines, _ := m.containerFacts(w)
			var out []string
			for _, ln := range lines {
				if f := strings.Fields(stripANSI(ln)); len(f) > 1 && slices.Contains([]string{"cpu", "memory", "net", "block"}, f[0]) {
					out = append(out, f[0])
				}
			}
			return strings.Join(out, " "), len(lines)
		}
		rows, n := facts()
		if rows != c.rows {
			t.Errorf("%v: rows %q, want %q (%d lines, %d rows)", c.size, rows, c.rows, n, m.bodyRows(m.middleHeight()))
		}
		if !strings.Contains(viewText(m), `10.0.0.5 - -`) {
			t.Errorf("%v: the log is not on the screen:\n%s", c.size, viewText(m))
		}
		m.ctrStats.landed = false
		if before, k := facts(); before != rows || c.size[0] > 40 && k != n {
			t.Errorf("%v: before the first sample: rows %q in %d lines, then %q in %d", c.size, before, k, rows, n)
		}
	}
}

// TestCtrCommand: the container's own argv, with a mark in its place while it is read; an
// older daemon does not tell it, and then there is no row.
func TestCtrCommand(t *testing.T) {
	m := onContainerTab(t, 154, 87)
	if got := lineWith(factsText(m), "command"); words(got) != "command /docker-entrypoint.sh nginx -g daemon off;" {
		t.Errorf("command %q", got)
	}
	loading := m
	loading.ctrImageLoaded = false
	if got := lineWith(factsText(loading), "command"); words(got) != "command …" {
		t.Errorf("while it is read: %q", got)
	}
	m = mustUpdate(t, m, ctrImageMsg{seq: m.ctrImageSeq, app: "shop", container: "shop-web-1", info: model.ImageInfo{ID: "x"}})
	if got := lineWith(factsText(m), "command"); got != "" {
		t.Errorf("an older daemon: %q", got)
	}
}
