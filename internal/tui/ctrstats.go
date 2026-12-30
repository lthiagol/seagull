package tui

import (
	"errors"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The stats of a container's page: one read when the page of a running container comes on
// show, and one ctrStatsEvery after each that landed. A dialog over the page does not
// stop them.

// ctrStatsEvery is the pause between a read that landed and the next one. A var so the
// tests can shrink it.
var ctrStatsEvery = 5 * time.Second

// ctrStatsKeep is the age from which a sample is not shown any more: the reads fail, or
// hang.
const ctrStatsKeep = 15 * time.Second

// ctrStats is the stats of the container on show, which key names with its start: one
// that was replaced keeps its name. gen numbers the keys, so that the reads and ticks
// of an earlier one end. due is a read to do once none is in flight (busy).
type ctrStats struct {
	key       string
	gen       int
	due, busy bool
	// landed is whether a read came back, off that there is nothing more to read. at is
	// when the last good sample landed, by this clock and not the daemon's.
	landed, off bool
	stats       model.ContainerStats
	at          time.Time
}

type ctrStatsMsg struct {
	gen   int
	stats model.ContainerStats
	err   error
}

// ctrStatsTickMsg: ctrStatsEvery has passed since the read of gen that landed last.
type ctrStatsTickMsg struct{ gen int }

// ctrStatsKey is the container whose stats are read, "" when there is none: its page is
// not on show, it does not run, or its host cannot be asked.
func (m Model) ctrStatsKey() string {
	if m.docker || m.tooSmall() || !m.containerShown() || !m.logsPlaced() {
		return ""
	}
	c, host := m.shownContainer(), m.currentApp().Host
	if c.State != "running" || m.hostKeyDown(host) {
		return ""
	}
	return host + "\x00" + m.ctrApp + "\x00" + c.Name + "\x00" + strconv.FormatInt(c.StartedAt.UnixNano(), 10)
}

// ctrStatsSync runs after every update: it starts the read that is due. The container
// is asked for by its name, as the snapshot has no IDs.
func (m *Model) ctrStatsSync() tea.Cmd {
	s := &m.ctrStats
	if key := m.ctrStatsKey(); key != s.key {
		*s = ctrStats{key: key, gen: s.gen + 1, due: key != "", busy: s.busy}
	}
	if !s.due || s.busy {
		return nil
	}
	s.due, s.busy = false, true
	backend, ctx := m.backend, m.ctx
	host, name, gen := m.currentApp().Host, m.ctrName, s.gen
	return func() tea.Msg {
		st, err := backend.HostContainerStats(ctx, host, name)
		return ctrStatsMsg{gen: gen, stats: st, err: err}
	}
}

// ctrStatsLanded applies a read and starts the wait for the next one. A failed read
// leaves the last sample; one that says there is nothing to read ends them, until the
// container runs anew or the page is opened again.
func (m *Model) ctrStatsLanded(msg ctrStatsMsg) tea.Cmd {
	s := &m.ctrStats
	s.busy = false
	if msg.gen != s.gen {
		return nil
	}
	s.landed = true
	switch {
	case errors.Is(msg.err, model.ErrNotRunning), errors.Is(msg.err, model.ErrNoContainer),
		errors.Is(msg.err, model.ErrInventoryUnsupported):
		s.off = true
		return nil
	case msg.err == nil:
		s.stats, s.at = msg.stats, m.now()
	}
	gen := s.gen
	return tea.Tick(ctrStatsEvery, func(time.Time) tea.Msg { return ctrStatsTickMsg{gen} })
}

func (m *Model) ctrStatsTick(gen int) {
	if s := &m.ctrStats; gen == s.gen && s.key != "" {
		s.due = true
	}
}

// ctrStatFacts are the rows of the stats, none where nothing is read. They have their
// place before the first sample.
func (m Model) ctrStatFacts(sty ovStyles) []fact {
	s := &m.ctrStats
	if s.key == "" || s.off {
		return nil
	}
	facts := m.statFacts(s.stats, sty)
	none := ""
	switch {
	case !s.landed:
		none = "…"
	case s.at.IsZero() || m.now().Sub(s.at) > ctrStatsKeep:
		none = "—"
	}
	if none != "" {
		for i := range facts {
			facts[i].value = sty.dim.Render(none)
		}
	}
	return facts
}
