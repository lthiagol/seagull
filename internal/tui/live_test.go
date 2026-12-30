package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// TestWatchMessageRefreshes: a backend change reaches the model through the
// watch feed and re-reads the snapshot, with no tick in between.
func TestWatchMessageRefreshes(t *testing.T) {
	m := newTestModel(t)
	b := testBackend(m)
	b.Apps[0].Sync = model.SyncOutOfSync
	b.Changed()

	msg := m.watchCmd()()
	if _, ok := msg.(changedMsg); !ok {
		t.Fatalf("watch fed %T, want changedMsg", msg)
	}
	upd, cmd := m.Update(msg)
	m = upd.(Model)
	// The batch's first member is the refresh. The second re-arms the watch,
	// which blocks until the next change, so the test does not run it.
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("changedMsg cmd = %T, want a refresh and a re-armed watch", cmd())
	}
	m = mustUpdate(t, m, batch[0]())
	if st, _ := m.statusOf("blog"); st.Sync != model.SyncOutOfSync {
		t.Fatalf("snapshot not refreshed by the watch: blog sync = %s", st.Sync)
	}
}

// TestInFlightAppShowsSpinner: an app the controller reports in flight shows
// the spinner in APPS and the main title, and its actions are disabled.
func TestInFlightAppShowsSpinner(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	b := testBackend(m)
	b.Apps[0].InFlight = true
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if !m.appBusy("blog") {
		t.Fatal("in-flight app not busy")
	}
	if n := strings.Count(stripANSI(m.View().Content), spinGlyph(0)); n < 2 {
		t.Fatalf("spinner drawn %d times, want at least APPS and the title", n)
	}
	if m.canAct() {
		t.Fatal("actions enabled while the app is in flight")
	}
	syncs := b.Syncs
	m = key(t, m, runeKey('s'))
	if b.Syncs != syncs {
		t.Fatal("s ran a sync on an in-flight app")
	}

	b.Apps[0].InFlight = false
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.appBusy("blog") || !m.canAct() {
		t.Fatal("app still locked after the reconcile ended")
	}
	view := stripANSI(m.View().Content)
	for _, g := range spinnerFrames {
		if strings.Contains(view, g) {
			t.Fatalf("spinner still drawn after the reconcile ended: %q", g)
		}
	}
}

// paint is the View Bubble Tea draws after each Update. The spinner loop goes
// on only while that View draws a glyph.
func paint(m Model) Model {
	_ = m.View()
	return m
}

// TestSpinnerLoopStopsWhenIdle: the frame loop advances while an app is busy
// and stops once nothing is.
func TestSpinnerLoopStopsWhenIdle(t *testing.T) {
	m := key(t, mustUpdate(t, newTestModel(t), tea.WindowSizeMsg{Width: 60, Height: 24}), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	b := testBackend(m)
	b.Apps[0].InFlight = true
	m = paint(mustUpdate(t, m, tickMsg(time.Now())))
	m = paint(mustUpdate(t, m, tickMsg(time.Now()))) // the first message after the glyph starts the loop
	if !m.spinning {
		t.Fatal("no spinner loop for an in-flight app")
	}

	upd, cmd := m.Update(spinMsg{})
	m = paint(upd.(Model))
	if cmd == nil || m.spinFrame != 1 {
		t.Fatalf("busy frame: cmd=%v frame=%d, want a re-armed frame at 1", cmd, m.spinFrame)
	}

	b.Apps[0].InFlight = false
	m = mustUpdate(t, m, tickMsg(time.Now()))
	upd, cmd = m.Update(spinMsg{})
	m = upd.(Model)
	if cmd != nil || m.spinning {
		t.Fatal("spinner loop kept running with nothing in flight")
	}
}

// TestSpinnerLoopPausesOffScreen: with no spinner glyph on screen (the narrow
// Docker view draws no app rows) the loop stops without advancing the frame, and
// the next message after the glyph is back restarts it.
func TestSpinnerLoopPausesOffScreen(t *testing.T) {
	m := key(t, mustUpdate(t, newTestModel(t), tea.WindowSizeMsg{Width: 60, Height: 24}), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	b := testBackend(m)
	b.Apps[0].InFlight = true
	m = paint(mustUpdate(t, m, tickMsg(time.Now())))
	m = paint(mustUpdate(t, m, tickMsg(time.Now()))) // the first message after the glyph starts the loop
	upd, _ := m.Update(spinMsg{})
	m = paint(upd.(Model))
	if !m.spinning || m.spinFrame != 1 {
		t.Fatalf("visible busy app: spinning=%v frame=%d, want a running loop at frame 1", m.spinning, m.spinFrame)
	}

	m = paint(key(t, m, runeKey('d'))) // Docker view: no glyph on screen
	if strings.ContainsAny(stripANSI(m.View().Content), strings.Join(spinnerFrames, "")) {
		t.Fatal("the Docker view drew a spinner glyph")
	}
	upd, cmd := m.Update(spinMsg{})
	m = paint(upd.(Model))
	if cmd != nil || m.spinning || m.spinFrame != 1 {
		t.Fatalf("off-screen busy app: cmd=%v spinning=%v frame=%d, want the loop stopped at frame 1", cmd, m.spinning, m.spinFrame)
	}
	m = paint(mustUpdate(t, m, tickMsg(time.Now())))
	if m.spinning {
		t.Fatal("a message restarted the loop with no glyph on screen")
	}

	m = paint(key(t, m, runeKey('d'))) // back to the Apps view: the glyph is drawn again
	m = paint(mustUpdate(t, m, tickMsg(time.Now())))
	if !m.spinning {
		t.Fatal("the loop did not restart on the next message once the glyph was back")
	}
	upd, cmd = m.Update(spinMsg{})
	if m = upd.(Model); cmd == nil || m.spinFrame != 2 {
		t.Fatalf("restarted loop: cmd=%v frame=%d, want a re-armed frame at 2", cmd, m.spinFrame)
	}
}

// orderedBackend wraps the fake so snapshot reads are numbered and can be
// held. Each read returns the next version in Unreconciled (a count these
// tests do not use) and records how many reads ran at once. A held read
// waits for a receive on hold before it returns.
type orderedBackend struct {
	client.Backend
	entered chan struct{} // one value per read that starts

	mu          sync.Mutex
	version     int
	inFlight    int
	maxInFlight int
	hold        chan struct{}
	fail        bool
}

func (b *orderedBackend) Snapshot(ctx context.Context) (client.Snapshot, error) {
	b.mu.Lock()
	b.version++
	v, hold, fail := b.version, b.hold, b.fail
	b.inFlight++
	b.maxInFlight = max(b.maxInFlight, b.inFlight)
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.inFlight--
		b.mu.Unlock()
	}()
	b.entered <- struct{}{}
	if hold != nil {
		<-hold
	}
	if fail {
		return client.Snapshot{}, errors.New("read failed")
	}
	snap, err := b.Backend.Snapshot(ctx)
	snap.Unreconciled = v
	return snap, err
}

// startRead runs cmd on its own goroutine, as Bubble Tea does, and returns
// the message it produces.
func startRead(cmd tea.Cmd) <-chan tea.Msg {
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	return ch
}

// TestOverlappingChangesReadOnceThenOnce: changes that arrive while a read
// is in flight start no read of their own. They mark the model dirty, and
// when the read lands exactly one follow-up read runs. The snapshots apply
// in version order and no two reads overlap.
func TestOverlappingChangesReadOnceThenOnce(t *testing.T) {
	m := newTestModel(t)
	fb := testBackend(m)
	ob := &orderedBackend{Backend: fb, entered: make(chan struct{}, 16), hold: make(chan struct{})}
	m.backend = ob

	upd, cmd := m.Update(changedMsg{})
	m = upd.(Model)
	first := startRead(cmd().(tea.BatchMsg)[0]) // [read, re-armed watch]
	<-ob.entered                                // the first read is in Snapshot

	for i := 0; i < 2; i++ {
		// The re-armed watch blocks until a change, so the returned cmd is
		// not run: only the flags show that no read was started.
		upd, _ = m.Update(changedMsg{})
		m = upd.(Model)
		if !m.reading || !m.dirty {
			t.Fatalf("change %d during a read: reading=%v dirty=%v, want both set", i, m.reading, m.dirty)
		}
	}

	close(ob.hold)
	upd, cmd = m.Update(<-first)
	m = upd.(Model)
	if m.snap.Unreconciled != 1 {
		t.Fatalf("first read applied version %d, want 1", m.snap.Unreconciled)
	}
	if cmd == nil {
		t.Fatal("dirty model did not start the follow-up read")
	}
	upd, cmd = m.Update(<-startRead(cmd))
	m = upd.(Model)
	if m.snap.Unreconciled != 2 {
		t.Fatalf("follow-up read applied version %d, want 2", m.snap.Unreconciled)
	}
	if cmd != nil || m.reading || m.dirty {
		t.Fatalf("more than one follow-up read: cmd=%v reading=%v dirty=%v", cmd, m.reading, m.dirty)
	}
	if ob.version != 2 || ob.maxInFlight != 1 {
		t.Fatalf("reads=%d maxInFlight=%d, want 2 reads and never more than one in flight", ob.version, ob.maxInFlight)
	}
}

// TestFailedReadFreesReadSlot: a failed plain read clears the in-flight
// flag, so the next change reads again.
func TestFailedReadFreesReadSlot(t *testing.T) {
	m := newTestModel(t)
	ob := &orderedBackend{Backend: testBackend(m), entered: make(chan struct{}, 16), fail: true}
	m.backend = ob

	upd, cmd := m.Update(changedMsg{})
	m = upd.(Model)
	upd, cmd = m.Update(<-startRead(cmd().(tea.BatchMsg)[0]))
	m = upd.(Model)
	if cmd != nil {
		t.Fatal("failed read started a follow-up with nothing dirty")
	}
	if m.reading || m.dirty {
		t.Fatalf("failed read left reading=%v dirty=%v", m.reading, m.dirty)
	}

	ob.fail = false
	upd, cmd = m.Update(changedMsg{})
	m = upd.(Model)
	upd, _ = m.Update(<-startRead(cmd().(tea.BatchMsg)[0]))
	m = upd.(Model)
	if m.snap.Unreconciled != 2 {
		t.Fatalf("next change after a failure applied version %d, want 2", m.snap.Unreconciled)
	}
}

// orphansFailBackend fails Orphans and leaves the rest to the wrapped backend.
type orphansFailBackend struct{ client.Backend }

func (orphansFailBackend) Orphans(context.Context) ([]model.Orphan, bool, error) {
	return nil, false, errors.New("host unreachable")
}

// TestFailedOrphansLoadKeepsReadSlot: an Orphans failure while a plain read
// is in flight is not that read's failure. The slot stays held, no read
// starts, and the read still running ends with exactly one follow-up.
func TestFailedOrphansLoadKeepsReadSlot(t *testing.T) {
	m := newTestModel(t)
	ob := &orderedBackend{Backend: testBackend(m), entered: make(chan struct{}, 16), hold: make(chan struct{})}
	m.backend = orphansFailBackend{Backend: ob}

	upd, cmd := m.Update(changedMsg{})
	m = upd.(Model)
	first := startRead(cmd().(tea.BatchMsg)[0])
	<-ob.entered
	upd, _ = m.Update(changedMsg{})
	m = upd.(Model)

	upd, _ = m.Update(m.orphansCmd(m.startOp("orphans", "all hosts"))())
	m = upd.(Model)
	if !m.reading || !m.dirty || m.orphansBusy {
		t.Fatalf("failed orphans load: reading=%v dirty=%v busy=%v, want both flags set and the scan done", m.reading, m.dirty, m.orphansBusy)
	}
	ob.mu.Lock()
	reads := ob.version
	ob.mu.Unlock()
	if reads != 1 {
		t.Fatalf("failed orphans load started a read: %d reads, want 1", reads)
	}

	close(ob.hold)
	upd, cmd = m.Update(<-first)
	m = upd.(Model)
	if cmd == nil {
		t.Fatal("read landing after the orphans failure did not start the follow-up")
	}
	upd, cmd = m.Update(<-startRead(cmd))
	m = upd.(Model)
	if cmd != nil || m.reading || m.dirty {
		t.Fatalf("more than one follow-up read: cmd=%v reading=%v dirty=%v", cmd, m.reading, m.dirty)
	}
	if ob.maxInFlight != 1 {
		t.Fatalf("maxInFlight=%d, want reads never to overlap", ob.maxInFlight)
	}
}

// TestCommandResultDuringReadFollowedByOneRead: a command's result that lands
// while a read is in flight marks the model dirty, so one re-read follows.
func TestCommandResultDuringReadFollowedByOneRead(t *testing.T) {
	m := newTestModel(t)
	ob := &orderedBackend{Backend: testBackend(m), entered: make(chan struct{}, 16), hold: make(chan struct{})}
	m.backend = ob

	upd, cmd := m.Update(changedMsg{})
	m = upd.(Model)
	first := startRead(cmd().(tea.BatchMsg)[0])
	<-ob.entered

	upd, cmd = m.Update(refreshMsg{snap: client.Snapshot{}, app: "blog"})
	m = upd.(Model)
	if cmd != nil || !m.dirty {
		t.Fatalf("command result during a read: cmd=%v dirty=%v, want no cmd and dirty", cmd, m.dirty)
	}

	close(ob.hold)
	upd, cmd = m.Update(<-first)
	m = upd.(Model)
	if cmd == nil {
		t.Fatal("read landing after a command result did not start the re-read")
	}
	upd, cmd = m.Update(<-startRead(cmd))
	m = upd.(Model)
	if cmd != nil || m.reading || m.dirty {
		t.Fatalf("more than one re-read: cmd=%v reading=%v dirty=%v", cmd, m.reading, m.dirty)
	}
}

// TestBusyAppKeySaysWhy: an app key pressed while its app is mid-pass does
// nothing but say why in the message bar; the action does not run.
func TestBusyAppKeySaysWhy(t *testing.T) {
	const want = "blog: seagull is checking now — wait for it to end"
	for _, k := range []rune{'r', 'a', 'P'} { // s waits instead: TestSyncWaitsForCheck
		m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
		b := testBackend(m)
		b.Apps[0].InFlight, b.Apps[0].InFlightAction = true, "check"
		m = mustUpdate(t, m, tickMsg(time.Now()))
		m = key(t, m, runeKey(k))
		if m.msg != want || m.actionsOpen || b.Syncs != 0 || b.Refreshes != 0 || b.Paused["blog"] {
			t.Errorf("%c on a busy app: msg %q, actions %v, syncs %d, refreshes %d, paused %v; want msg %q and nothing run",
				k, m.msg, m.actionsOpen, b.Syncs, b.Refreshes, b.Paused["blog"], want)
		}
		if m = mustUpdate(t, m, tickMsg(time.Now())); m.msg != want {
			t.Errorf("%c: msg %q while the check runs", k, m.msg)
		}
		b.Apps[0].InFlight = false
		if m = mustUpdate(t, m, tickMsg(time.Now())); m.msg != "" {
			t.Errorf("%c: msg %q after the check ended", k, m.msg)
		}
	}
}

// TestSyncWaitsForCheck: s pressed during a check that runs by itself syncs once, when the
// check ends, and never late, on a paused app or behind another action.
func TestSyncWaitsForCheck(t *testing.T) {
	for _, c := range []struct {
		name  string
		then  func(*model.AppStatus) // what the check leaves
		after time.Duration
		syncs int
	}{
		{"check ends", func(st *model.AppStatus) { st.InFlight = false }, time.Second, 1},
		{"too late", func(st *model.AppStatus) { st.InFlight = false }, holdSyncMax + time.Second, 0},
		{"still checking too late", func(*model.AppStatus) {}, holdSyncMax + time.Second, 0},
		{"another action", func(st *model.AppStatus) { st.InFlightAction = "stop" }, time.Second, 0},
		{"paused", func(st *model.AppStatus) { st.InFlight, st.Paused = false, true }, time.Second, 0},
	} {
		m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
		b := testBackend(m)
		b.Apps[0].InFlight, b.Apps[0].InFlightAction = true, "check"
		m = mustUpdate(t, m, tickMsg(time.Now()))
		m = key(t, m, runeKey('s'))
		m = mustUpdate(t, m, tickMsg(time.Now()))
		if m.msg != "blog: syncs when the check that runs now ends" || b.Syncs != 0 {
			t.Fatalf("%s: during the check: msg %q, %d syncs", c.name, m.msg, b.Syncs)
		}
		m.heldSyncAt = m.heldSyncAt.Add(-c.after)
		c.then(&b.Apps[0])
		m = mustUpdate(t, m, tickMsg(time.Now()))
		if b.Syncs != c.syncs || (c.syncs == 0) != strings.Contains(m.msg, "press s again") {
			t.Errorf("%s: %d syncs, want %d; msg %q", c.name, b.Syncs, c.syncs, m.msg)
		}
		b.Apps[0].InFlight, b.Apps[0].Paused = false, false
		if m = mustUpdate(t, m, tickMsg(time.Now())); b.Syncs != c.syncs {
			t.Errorf("%s: a later read synced", c.name)
		}
	}
	// Another action than a check: s is refused as before.
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown})
	b := testBackend(m)
	b.Apps[0].InFlight, b.Apps[0].InFlightAction = true, "stop"
	m = key(t, mustUpdate(t, m, tickMsg(time.Now())), runeKey('s'))
	b.Apps[0].InFlight = false
	if m = mustUpdate(t, m, tickMsg(time.Now())); b.Syncs != 0 {
		t.Error("s during a stop synced after it")
	}
}

// TestIdleAppKeyOpensActions: with no pass running, a opens the actions
// overlay and the message bar stays quiet.
func TestIdleAppKeyOpensActions(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	m = key(t, m, runeKey('a'))
	if !m.actionsOpen || m.msg != "" {
		t.Fatalf("a on an idle app: actions %v, msg %q; want the overlay and no message", m.actionsOpen, m.msg)
	}
}

// TestBusyAppKeyNoSelection: with no app selected (the host row) a busy app
// elsewhere gives no message, and the key does nothing.
func TestBusyAppKeyNoSelection(t *testing.T) {
	m := newTestModel(t) // cursor on the host row
	testBackend(m).Apps[0].InFlight = true
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m = key(t, m, runeKey('a'))
	if m.msg != "" || m.actionsOpen {
		t.Fatalf("a with no app selected: msg %q, actions %v; want no message and no overlay", m.msg, m.actionsOpen)
	}
}

// TestBusyAppKeyDockerView: over the Docker view the Apps keys stay silent,
// busy app or not (the view's key filter runs first).
func TestBusyAppKeyDockerView(t *testing.T) {
	m := key(t, newTestModel(t), tea.KeyPressMsg{Code: tea.KeyDown}) // select blog
	m = key(t, m, runeKey('d'))
	testBackend(m).Apps[0].InFlight = true
	m = mustUpdate(t, m, tickMsg(time.Now()))
	m = key(t, m, runeKey('a'))
	if m.msg != "" || m.actionsOpen {
		t.Fatalf("a over the Docker view: msg %q, actions %v; want no message and no overlay", m.msg, m.actionsOpen)
	}
}

// TestChangesInTheWindowReadOnce: changes that arrive within changeEvery of the
// last change-driven read wait for one read at the mark, which sees the latest
// state. A change after the window reads at once.
func TestChangesInTheWindowReadOnce(t *testing.T) {
	saved := changeEvery
	changeEvery = 500 * time.Millisecond
	t.Cleanup(func() { changeEvery = saved })

	m := newTestModel(t)
	b := testBackend(m)
	before := b.SnapshotCalls
	// change feeds one changedMsg and returns its command. Only the read in
	// the batch is run: the watch re-arm blocks until the next change.
	change := func() tea.Cmd {
		upd, cmd := m.Update(changedMsg{})
		m = upd.(Model)
		return cmd
	}
	readOf := func(cmd tea.Cmd) tea.Cmd { return cmd().(tea.BatchMsg)[0] }

	// The first change reads at once.
	m = mustUpdate(t, m, readOf(change())())
	if b.SnapshotCalls != before+1 {
		t.Fatalf("first change: %d reads, want 1", b.SnapshotCalls-before)
	}

	// Four more changes inside the window. The first of them schedules the
	// read at the mark (its batch leads with the tick); the rest join it.
	mark := readOf(change())
	for i := 0; i < 3; i++ {
		change()
	}
	if !m.changeWait || b.SnapshotCalls != before+1 {
		t.Fatalf("changes in the window: waiting=%v, %d reads; want one read scheduled and none yet", m.changeWait, b.SnapshotCalls-before)
	}

	// The state moves before the mark: the read there must see it.
	b.Apps[0].Sync = model.SyncOutOfSync
	m = mustUpdate(t, m, mark())
	if b.SnapshotCalls != before+2 {
		t.Fatalf("window: %d reads, want 2 (the immediate one and the mark)", b.SnapshotCalls-before)
	}
	if st, _ := m.statusOf("blog"); st.Sync != model.SyncOutOfSync {
		t.Fatalf("the read at the mark missed the latest state: blog sync = %s", st.Sync)
	}

	// Past the window a change reads at once again.
	m.changeAt = time.Now().Add(-time.Second)
	m = mustUpdate(t, m, readOf(change())())
	if b.SnapshotCalls != before+3 {
		t.Fatalf("change after the window: %d reads, want 3", b.SnapshotCalls-before)
	}
}

// TestUnchangedReadKeepsTheSnapshot: a read whose Tag is the one of the
// snapshot on screen keeps it (no rebuild, no new generation) and still ends
// the operation it follows. A read with another tag is taken, even when the
// snapshot on screen came from a read the TUI took before.
func TestUnchangedReadKeepsTheSnapshot(t *testing.T) {
	m := newTestModel(t)
	held := m.snap
	held.Tag = "t1"
	m = mustUpdate(t, m, refreshMsg{snap: held})
	gen, apps := m.snapGen, &m.snap.Apps[0]

	// Same tag, other content: the TUI keeps what it holds.
	other := []model.AppStatus{{App: "blog", Host: "demo", Sync: model.SyncOutOfSync}}
	m = mustUpdate(t, m, refreshMsg{snap: client.Snapshot{Apps: other, Tag: "t1"}})
	if m.snapGen != gen || &m.snap.Apps[0] != apps {
		t.Fatalf("unchanged read rebuilt the snapshot: generation %d -> %d", gen, m.snapGen)
	}
	if st, _ := m.statusOf("blog"); st.Sync != model.SyncSynced {
		t.Fatalf("unchanged read took new content: blog sync = %s", st.Sync)
	}

	// The operation it follows still ends.
	op := m.startOp("sync", "blog")
	m.busy = map[string]bool{"blog": true}
	m = mustUpdate(t, m, refreshMsg{snap: client.Snapshot{Apps: other, Tag: "t1"}, app: "blog", op: op, done: "done"})
	if m.busy["blog"] {
		t.Fatal("unchanged read after a command left the app busy")
	}

	m = mustUpdate(t, m, refreshMsg{snap: client.Snapshot{Apps: other, Tag: "t2"}})
	if m.snapGen == gen {
		t.Fatal("a read with another tag was not taken")
	}
	if st, _ := m.statusOf("blog"); st.Sync != model.SyncOutOfSync {
		t.Fatalf("changed read: blog sync = %s, want OutOfSync", st.Sync)
	}
}

// TestUnchangedEventsAreNotScrubbed: events that come back as the slice the
// last read returned are kept as they are; a new slice is scrubbed again.
func TestUnchangedEventsAreNotScrubbed(t *testing.T) {
	m := newTestModel(t)
	evs := []model.Event{{App: "blog", Action: "sync", Result: "ok"}}
	m = mustUpdate(t, m, refreshMsg{snap: m.snap, events: evs})
	kept := &m.events[0]

	m = mustUpdate(t, m, refreshMsg{snap: m.snap, events: evs})
	if &m.events[0] != kept {
		t.Fatal("the same events were scrubbed again")
	}
	m = mustUpdate(t, m, refreshMsg{snap: m.snap, events: append([]model.Event(nil), evs...)})
	if &m.events[0] == kept {
		t.Fatal("new events kept the old copy")
	}
}
