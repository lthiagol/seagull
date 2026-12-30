package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

func driftModel(t *testing.T) Model {
	t.Helper()
	m := filterModel(t,
		model.AppStatus{App: "alpha", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
		model.AppStatus{App: "beta", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
		model.AppStatus{App: "gamma", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
	)
	m = onSidebar(m)
	m.setStatus("problems")
	// Select beta the way an operator does: down keys.
	for i := 0; i < 5 && m.selectedApp() != "beta"; i++ {
		m = pressKeys(t, m, "down")
	}
	if got := m.selectedApp(); got != "beta" {
		t.Fatalf("setup: selected %q, want beta", got)
	}
	return m
}

// TestSelectionFollowsAppWhenRowsChange (T1): with the problems filter on and
// beta selected, alpha healing removes a row above the cursor; the selection
// stays on beta instead of sliding to gamma.
func TestSelectionFollowsAppWhenRowsChange(t *testing.T) {
	m := driftModel(t)
	b := testBackend(m)
	b.Apps[0].Diff = nil // alpha heals
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if apps, _ := appRows(m); slices.Contains(apps, "alpha") {
		t.Fatalf("setup: alpha still listed: %v", apps)
	}
	if got := m.selectedApp(); got != "beta" {
		t.Errorf("after alpha healed: selected %q, want beta", got)
	}
}

// TestSelectionGoesWithTheFilteredApp: the selected app stops matching the filter
// by itself. No other app gets the selection and no key acts, until the user picks
// a row.
func TestSelectionGoesWithTheFilteredApp(t *testing.T) {
	heal := func(m Model) Model {
		testBackend(m).Apps[1].Diff = nil
		return mustUpdate(t, m, tickMsg(time.Now()))
	}
	nothing := func(what string, m Model) Model {
		t.Helper()
		if m.selectedApp() != "" || m.cursor != -1 {
			t.Errorf("%s: %q is selected, cursor %d", what, m.selectedApp(), m.cursor)
		}
		ops := len(m.ops)
		if m = pressKeys(t, m, "s", "r", "a", "P", "X", "i", "A"); len(m.ops) != ops || m.actionsOpen || m.draftUI != nil {
			t.Errorf("%s: a key acted: operations %+v, actions %v, dialog %+v", what, m.ops, m.actionsOpen, m.draftUI)
		}
		return m
	}
	m := nothing("healed", heal(driftModel(t)))
	testBackend(m).Apps[1].Diff = diffOf(1)
	m = nothing("a problem again", mustUpdate(t, m, tickMsg(time.Now())))
	if m = pressKeys(t, m, "j", "j"); m.selectedApp() != "alpha" {
		t.Errorf("j selects %q, want the first app", m.selectedApp())
	}

	// A header shows its first app, which no key acts on: the next one must not take
	// its place.
	m = driftModel(t)
	m = pressKeys(t, mustClickHit(t, m, "host:demo"), "s")
	if len(m.ops) != 0 || m.selectedApp() != "alpha" {
		t.Fatalf("s on the header: operations %+v, app %q", m.ops, m.selectedApp())
	}
	testBackend(m).Apps[0].Diff = nil
	nothing("the header's app is synced", mustUpdate(t, m, tickMsg(time.Now())))

	// The text filter: beta moves to a host that does not match.
	m = driftModel(t)
	m.setStatus("")
	m = pressKeys(t, m, "/", "d", "e", "m", "enter")
	m.selectApp("beta")
	testBackend(m).Apps[1].Host = "seashore"
	nothing("text", mustUpdate(t, m, tickMsg(time.Now())))

	// The user's own change of the filter may select a match.
	m = pressKeys(t, driftModel(t), "/", "g", "a", "m")
	if m.selectedApp() != "gamma" {
		t.Errorf("typing gam selects %q", m.selectedApp())
	}
	// An app that still matches keeps the selection when only the filter changed.
	m = pressKeys(t, driftModel(t), "f", "f", "f")
	if m.status != "" || m.selectedApp() == "" {
		t.Errorf("back to all: status %q, app %q", m.status, m.selectedApp())
	}
}

// TestSelectionFollowsClickedHost (T1): a host header picked with the mouse
// stays picked when an app row above it goes.
func TestSelectionFollowsClickedHost(t *testing.T) {
	m := filterModel(t,
		model.AppStatus{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
		model.AppStatus{App: "wiki", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
		model.AppStatus{App: "gitea", Host: "seashore", AutoSync: true, Sync: model.SyncOutOfSync, Health: model.HealthHealthy, Diff: diffOf(1)},
	)
	m.setStatus("problems")
	m = mustClickHit(t, m, "host:seashore")
	if r := m.rowAt(m.cursor); r == nil || r.kind != rowHost || r.host != "seashore" {
		t.Fatalf("setup: cursor row %+v, want the seashore header", r)
	}
	testBackend(m).Apps[0].Diff = nil // blog heals
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if r := m.rowAt(m.cursor); r == nil || r.kind != rowHost || r.host != "seashore" {
		t.Errorf("after blog healed: cursor row %+v, want the seashore header", r)
	}
}

// TestSelectionAfterFilterEsc (T1): the filter moved the selection to
// gamma; esc restores the full list with gamma still selected, at once and
// after the next read.
func TestSelectionAfterFilterEsc(t *testing.T) {
	m := filterModel(t,
		model.AppStatus{App: "alpha", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "beta", Host: "demo", Sync: model.SyncSynced},
		model.AppStatus{App: "gamma", Host: "demo", Sync: model.SyncSynced},
	)
	for i := 0; i < 5 && m.selectedApp() != "beta"; i++ {
		m = pressKeys(t, m, "down")
	}
	m = pressKeys(t, m, "/", "g", "a", "m")
	if got := m.selectedApp(); got != "gamma" {
		t.Fatalf("setup: filtered selection %q, want gamma", got)
	}
	m = pressKeys(t, m, "esc")
	if got := m.selectedApp(); got != "gamma" {
		t.Errorf("after esc: selected %q, want gamma", got)
	}
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if got := m.selectedApp(); got != "gamma" {
		t.Errorf("after esc and a tick: selected %q, want gamma", got)
	}
}

// TestDraftAndPreviewResultsKeepReadSlot (T6): a preview or draft result
// that lands while a read is in flight starts no second read; it marks the
// model dirty, and the follow-up runs after the first read lands.
func TestDraftAndPreviewResultsKeepReadSlot(t *testing.T) {
	results := map[string]func(m *Model) tea.Msg{
		"preview created": func(m *Model) tea.Msg {
			return previewCreatedMsg{op: m.startOp("preview", "blog"), info: model.PreviewInfo{Name: "pv", App: "blog", Branch: "b"}}
		},
		"preview failed": func(m *Model) tea.Msg {
			return previewCreatedMsg{op: m.startOp("preview", "blog"), err: errors.New("no")}
		},
		"draft created": func(m *Model) tea.Msg {
			return draftCreatedMsg{op: m.startOp("draft", "blog"), from: "blog", info: model.DraftInfo{Name: "d"}}
		},
		"publish done": func(*Model) tea.Msg { return draftPublishDoneMsg{name: "d"} },
		"publish refused": func(m *Model) tea.Msg {
			m.draftUI = &draftUI{kind: dkPublishConfirm, draft: "d"}
			return draftPublishDoneMsg{name: "d", err: errors.New("refused")}
		},
		"preview refused": func(m *Model) tea.Msg {
			return previewRefusedMsg{op: m.startOp("sync", "blog"), app: "blog", err: errors.New("clash"), snap: m.snap}
		},
	}
	for name, result := range results {
		t.Run(name, func(t *testing.T) {
			m := newTestModel(t)
			ob := &orderedBackend{Backend: testBackend(m), entered: make(chan struct{}, 16), hold: make(chan struct{})}
			m.backend = ob

			upd, cmd := m.Update(changedMsg{})
			m = upd.(Model)
			first := startRead(cmd().(tea.BatchMsg)[0])
			<-ob.entered

			upd, _ = m.Update(result(&m))
			m = upd.(Model)
			ob.mu.Lock()
			reads := ob.version
			ob.mu.Unlock()
			if reads != 1 || !m.reading || !m.dirty {
				t.Fatalf("reads=%d reading=%v dirty=%v, want 1 read in flight and dirty", reads, m.reading, m.dirty)
			}

			close(ob.hold)
			upd, cmd = m.Update(<-first)
			m = upd.(Model)
			if cmd == nil {
				t.Fatal("no follow-up read after the first landed")
			}
			upd, _ = m.Update(<-startRead(cmd))
			m = upd.(Model)
			if m.reading || ob.maxInFlight != 1 {
				t.Fatalf("reading=%v maxInFlight=%d, want reads never to overlap", m.reading, ob.maxInFlight)
			}
		})
	}
}

// snapFailBackend: commands succeed, reads fail.
type snapFailBackend struct{ client.Backend }

func (snapFailBackend) Snapshot(context.Context) (client.Snapshot, error) {
	return client.Snapshot{}, errors.New("read timed out")
}

// TestCommandOKWhenFollowUpReadFails (T7): the command succeeded, so its op
// is OK; the read failure shows as a read error, not as the op's failure.
func TestCommandOKWhenFollowUpReadFails(t *testing.T) {
	m := newTestModel(t)
	m.backend = snapFailBackend{Backend: testBackend(m)}
	id := m.startOp("sync", "blog")
	m.busy = map[string]bool{"blog": true}
	msg := m.actionCmd(id, "blog", func(context.Context) error { return nil })()
	upd, _ := m.Update(msg)
	m = upd.(Model)
	op := m.opByID(id)
	if op.state != opOK {
		t.Errorf("op state %v (%q), want OK", op.state, op.text)
	}
	if len(m.toasts) == 0 || !m.toasts[len(m.toasts)-1].ok {
		t.Error("want an OK toast")
	}
	if m.busy["blog"] {
		t.Error("app still busy")
	}
	if !strings.Contains(ansi.Strip(m.msg), "read timed out") {
		t.Errorf("status line %q, want the read error", m.msg)
	}
}

// TestDraftAndPreviewRepliesScrubbed (T8): server text in create results,
// draft detail and publish results is scrubbed before it is stored.
func TestDraftAndPreviewRepliesScrubbed(t *testing.T) {
	const evil = "x\x1b]8;;https://evil.example/\x07click\x1b]8;;\x07\x1b[31m"
	clean := func(where, s string) {
		t.Helper()
		if strings.ContainsAny(s, "\x1b\x07") {
			t.Errorf("%s not scrubbed: %q", where, s)
		}
	}
	m := newTestModel(t)
	id := m.startOp("preview", "blog")
	m = mustUpdate(t, m, previewCreatedMsg{op: id, info: model.PreviewInfo{Name: "pv" + evil, App: "blog", Branch: "b" + evil}})
	clean("preview op", m.opByID(id).text)
	clean("preview toast", m.toasts[len(m.toasts)-1].detail)
	if m.draftUI != nil {
		clean("preview modal", m.draftUI.draft)
	}
	// The frame has its own SGR styling; no OSC (hyperlink) may get through.
	if v := m.View().Content; strings.Contains(v, "\x1b]") || strings.Contains(v, "\x07") {
		t.Error("preview view carries an OSC sequence")
	}

	m = newTestModel(t)
	id = m.startOp("draft", "blog")
	m = mustUpdate(t, m, draftCreatedMsg{op: id, from: "blog", info: model.DraftInfo{Name: "d" + evil, ClashNote: evil}})
	clean("draft op", m.opByID(id).text)
	if m.draftUI != nil {
		clean("draft modal", m.draftUI.draft+m.draftUI.note)
	}

	m = newTestModel(t)
	m.draftState("d") // a read is out
	m = mustUpdate(t, m, draftDetailMsg{name: "d", det: model.DraftDetail{Info: model.DraftInfo{Name: "d" + evil}}})
	clean("draft detail", m.draftState("d").det.Info.Name)

	m = newTestModel(t)
	m.draftUI = &draftUI{kind: dkPublishConfirm, draft: "d"}
	m = mustUpdate(t, m, draftPublishDoneMsg{name: "d", res: model.PublishResult{Commit: evil}})
	if m.draftUI == nil || m.draftUI.result == nil {
		t.Fatal("setup: no publish result")
	}
	clean("publish result", m.draftUI.result.Commit)
}

// TestDraftDetailKeepsVisibleWarnings (T8): paths drawn through visible()
// are not scrubbed, so a hidden character still shows as a warning.
func TestDraftDetailKeepsVisibleWarnings(t *testing.T) {
	m := draftModel(t)
	m = mustUpdate(t, m, draftDetailMsg{name: "ledger", det: model.DraftDetail{Files: []model.DraftEntry{{Path: "x\u202egpj.sh"}}}})
	if got := strings.Join(m.appPage(m.currentApp(), 80).body.lines(), "\n"); !strings.Contains(ansi.Strip(got), "x‹U+202E›gpj.sh") {
		t.Errorf("draft files lost the U+202E warning:\n%s", ansi.Strip(got))
	}
}

// TestSyncKeepsTheProblemSelected: with the problems filter on, s leaves its app
// listed and selected while the sync runs.
func TestSyncKeepsTheProblemSelected(t *testing.T) {
	upd, cmd := driftModel(t).Update(runeKey('s'))
	m := upd.(Model)
	if cmd == nil || !m.busy["beta"] {
		t.Fatalf("s started nothing: busy %v", m.busy)
	}
	m.setSnap(m.snap) // as the next tick does
	m.clampCursor()
	if m.selectedApp() != "beta" {
		t.Errorf("%q is selected while beta syncs", m.selectedApp())
	}
}

// TestHeaderKeepsItsApp: a header selects its first app. When a snapshot puts
// another app first, none is selected until the user picks one or the first app is
// back; before the user's first key the header follows the apps as they arrive.
func TestHeaderKeepsItsApp(t *testing.T) {
	first := model.AppStatus{App: "aaa", Host: "demo", AutoSync: true, Sync: model.SyncOutOfSync, Diff: diffOf(1)}
	for _, status := range []string{"", "problems"} {
		m := driftModel(t)
		m.setStatus(status)
		m = mustClickHit(t, m, "host:demo")
		if m.selectedApp() != "alpha" || !m.touched {
			t.Fatalf("status %q: the header selects %q, touched %v", status, m.selectedApp(), m.touched)
		}
		b := testBackend(m)
		was := b.Apps
		b.Apps = append([]model.AppStatus{first}, was...)
		for range 2 { // it holds on the next ticks
			m = mustUpdate(t, m, tickMsg(time.Now()))
		}
		if m.selectedApp() != "" || m.selectedHost() != "demo" {
			t.Errorf("status %q: app %q, host %q selected", status, m.selectedApp(), m.selectedHost())
		}
		if got := pressKeys(t, m, "s"); len(got.ops) != 0 {
			t.Errorf("status %q: s ran %+v", status, got.ops)
		}
		if got := pressKeys(t, m, "j"); got.selectedApp() != "aaa" {
			t.Errorf("status %q: j selects %q", status, got.selectedApp())
		}
		b.Apps = was
		if m = mustUpdate(t, m, tickMsg(time.Now())); m.selectedApp() != "alpha" {
			t.Errorf("status %q: with alpha first again, %q is selected", status, m.selectedApp())
		}
	}

	m := filterModel(t, model.AppStatus{App: "bbb", Host: "demo"})
	b := testBackend(m)
	b.Apps = append([]model.AppStatus{first}, b.Apps...)
	if m = mustUpdate(t, m, tickMsg(time.Now())); m.selectedApp() != "aaa" {
		t.Errorf("before any key the header selects %q, want the first app", m.selectedApp())
	}
}

// TestEmptyFilterSelectsNothingByItself: an app that starts matching a filter that
// listed nothing is not selected; typing on is the user's own pick.
func TestEmptyFilterSelectsNothingByItself(t *testing.T) {
	m := filterModel(t, model.AppStatus{App: "blog", Host: "demo", Sync: model.SyncSynced})
	m.setStatus("problems")
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.appRowCount() != 0 {
		t.Fatal("blog is a problem already")
	}
	testBackend(m).Apps[0].Sync = model.SyncError
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.appRowCount() != 1 || m.selectedApp() != "" {
		t.Errorf("%d rows, %q selected", m.appRowCount(), m.selectedApp())
	}

	m = pressKeys(t, filterModel(t, model.AppStatus{App: "blog", Host: "demo"}), "/", "bx")
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m = mustUpdate(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m = mustUpdate(t, m, tickMsg(time.Now())); m.selectedApp() != "blog" {
		t.Errorf("after typing on: %q selected, want blog", m.selectedApp())
	}
}
