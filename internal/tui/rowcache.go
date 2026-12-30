package tui

import (
	"maps"
	"sort"
	"strings"
	"sync"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// rowCache memoizes sidebarRows: one View reaches it through selectedApp and
// friends dozens to hundreds of times, and Update runs clampCursor after every
// message. It is shared by the copies of a Model (Bubble Tea passes models by
// value), so the key, not the copy, says whether the rows still hold.
//
// The key is every input of buildSidebarRows: a stale key is a wrong sidebar,
// so an input added there must be added to rowKeyOf too (rowcache_test.go
// changes each one).
type rowCache struct {
	mu   sync.Mutex
	ok   bool
	key  rowKey
	rows []sideRow
}

type rowKey struct {
	snapGen int // bumped wherever m.snap is replaced (setSnap)
	// The snapshot's slices by identity and its scalars, so a snapshot
	// assigned without setSnap still misses.
	hosts     *model.HostPill
	nHosts    int
	apps      *model.AppStatus
	nApps     int
	drafts    *model.DraftInfo
	nDrafts   int
	previews  *model.PreviewInfo
	nPreviews int
	daemons   *client.DaemonStatus
	nDaemons  int

	screen, query, status string
	collapsed             string // the collapsed keys, sorted (the map is shared and mutated in place)
	// What the problems status reads besides the snapshot (hasProblem).
	disconnected bool
}

func first[T any](s []T) *T {
	if len(s) == 0 {
		return nil
	}
	return &s[0]
}

func (m Model) rowKeyOf() rowKey {
	k := rowKey{
		snapGen: m.snapGen,
		hosts:   first(m.snap.Hosts), nHosts: len(m.snap.Hosts),
		apps: first(m.snap.Apps), nApps: len(m.snap.Apps),
		drafts: first(m.snap.Drafts), nDrafts: len(m.snap.Drafts),
		previews: first(m.snap.Previews), nPreviews: len(m.snap.Previews),
		daemons: first(m.snap.Daemons), nDaemons: len(m.snap.Daemons),
		screen: m.screen,
		query:  m.query(),
		status: m.status,

		collapsed: setKey(m.collapsed), disconnected: m.disconnected,
	}
	return k
}

// setKey is the members of a set, sorted, as one string.
func setKey(set map[string]bool) string {
	if len(set) == 0 {
		return ""
	}
	keys := make([]string, 0, len(set))
	for c, on := range set {
		if on {
			keys = append(keys, c)
		}
	}
	sort.Strings(keys)
	return strings.Join(keys, "\x00")
}

// setSnap replaces the snapshot; the row cache keys on snapGen. snapTag is
// the tag of what is held, so a read that carries the same tag is not taken. The
// page of a host that it no longer has closes, and what was read of a draft that it no longer has
// goes: another one may take its name.
func (m *Model) setSnap(s client.Snapshot) {
	m.snap = s
	m.snapTag = s.Tag
	m.snapGen++
	for i := range m.snap.Apps { // the scrub's copy, not the backend's
		m.snap.Apps[i].Error = m.pageError(&m.snap.Apps[i])
	}
	m.closeLostHost()
	maps.DeleteFunc(m.drafts, func(name string, _ *draftState) bool { return !m.isDraft(name) })
}

// sidebarRows flattens the sidebar (buildSidebarRows), built once per change
// of its inputs. The result is shared: callers must not modify it.
func (m Model) sidebarRows() []sideRow {
	c := m.rows
	if c == nil {
		return m.buildSidebarRows()
	}
	key := m.rowKeyOf()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ok || c.key != key {
		rows := m.buildSidebarRows()
		c.rows, c.key, c.ok = rows[:len(rows):len(rows)], key, true
	}
	return c.rows
}
