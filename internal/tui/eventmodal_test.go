package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// longErrorEvent is the newest event of the event-modal golden: a failed sync
// whose error runs over several paragraphs.
var longErrorEvent = model.Event{
	App:    "blog",
	Time:   goldenNow.Add(30 * time.Second),
	Action: "sync",
	Result: string(model.SyncError),
	Summary: "compose up failed for blog: Bind for 0.0.0.0:8080 failed: port is already allocated. " +
		"The port is held by another container on this host (shop-web-1 publishes 8080).\n\n" +
		"The reconcile stopped before db and web were created, so nothing new is running for this pass. " +
		"Free the port or change the published port in compose.yaml, then sync again.\n\n" +
		"service db: dependency failed to start: container blog-db-1 is unhealthy " +
		"(healthcheck pg_isready exited 2 three times in a row)\n" +
		"stderr: FATAL: the database system is starting up",
}

// eventModalModel is the golden model with longErrorEvent as the newest event,
// the EVENTS panel focused on it and its modal open.
func eventModalModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	testBackend(m).AddEvent(longErrorEvent)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "tab", "tab", "enter")
	if m.eventModal == nil {
		t.Fatal("enter on the focused EVENTS row did not open the modal")
	}
	return m
}

// frameText is the drawn screen, ANSI stripped.
func frameText(m Model) string {
	return stripANSI(m.View().Content)
}

// openBox is the open dialog's box as drawn over the page.
func openBox(t *testing.T, m Model) block {
	t.Helper()
	d, ok := m.dialog()
	if !ok {
		t.Fatal("no dialog is open")
	}
	return m.dialogBox(d)
}

// boxText is openBox's text, ANSI stripped.
func boxText(t *testing.T, m Model) string {
	t.Helper()
	return stripANSI(strings.Join(openBox(t, m).lines, "\n"))
}

// boxLines are the rows of the open dialog that are not blank, without its borders.
func boxLines(t *testing.T, m Model) []string {
	t.Helper()
	rows := strings.Split(boxText(t, m), "\n")
	var out []string
	for _, ln := range rows[1 : len(rows)-1] {
		if ln = strings.TrimSpace(strings.Trim(ln, "│")); ln != "" {
			out = append(out, ln)
		}
	}
	return out
}

// withLive gives app one container per state, named <app>-web-1, -db-1, -job-1 and then
// by number.
func withLive(t *testing.T, m Model, app string, states ...string) Model {
	t.Helper()
	b := testBackend(m)
	apps := slices.Clone(b.Apps)
	for i := range apps {
		if apps[i].App != app {
			continue
		}
		apps[i].Live = nil
		for n, state := range states {
			service := fmt.Sprintf("x%d", n)
			if n < 3 {
				service = []string{"web", "db", "job"}[n]
			}
			apps[i].Live = append(apps[i].Live, model.Container{ID: app + service, Name: m.label(app) + "-" + service + "-1", Service: service, State: state})
		}
	}
	b.Apps = apps
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// evHit is the hit id of the events-tail row at cursor index i (oldest first).
func evHit(m Model, i int) string {
	events := m.visibleEvents()
	return eventHitID(events[len(events)-1-i])
}

// TestEventModalOpensFromEventsPanel: enter on the focused EVENTS row opens
// the event under the cursor (the newest, at the bottom); esc and q
// close it, enter opens its app, and any other key leaves it open.
func TestEventModalOpensFromEventsPanel(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "tab", "tab")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.eventModal == nil {
		t.Fatal("enter did not open the event modal")
	}
	if ev := m.eventModal.ev; ev.App != "shop" || ev.Summary != "no changes" {
		t.Errorf("modal shows %+v, want the newest event (shop, no changes)", ev)
	}

	m = key(t, m, runeKey('x'))
	if m.eventModal == nil {
		t.Error("an unrelated key closed the modal")
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.eventModal != nil {
		t.Error("esc did not close the modal")
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = key(t, m, runeKey('q'))
	if m.eventModal != nil {
		t.Error("q did not close the modal")
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = key(t, waited(m, settlePause), tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.eventModal != nil || m.currentApp() == nil || m.currentApp().App != "shop" || m.focus != focusMain || m.dashboardShown() {
		t.Errorf("enter did not open shop's page: dialog %v, app %q", m.eventModal != nil, m.selectedApp())
	}
}

// TestEventModalClickTwice: the first click on an EVENTS row selects its app
// and the row and focuses the panel; a second click on the selected row opens
// the modal.
func TestEventModalClickTwice(t *testing.T) {
	m := mustClickHit(t, goldenModel(t, 120, 32), "app:shop") // sidebar on shop: the blog row must move it
	m = mustClickHit(t, m, evHit(m, 0))                       // the oldest row: not selected yet
	if m.eventModal != nil || m.focus != focusEvents || m.evCursor != 0 || m.selectedApp() != "blog" {
		t.Fatalf("first click: modal %v, focus %v, cursor %d, app %q; want no modal, events focus, cursor 0, blog",
			m.eventModal != nil, m.focus, m.evCursor, m.selectedApp())
	}

	m = mustClickHit(t, m, evHit(m, 0))
	if m.eventModal == nil {
		t.Fatal("second click on the selected row did not open the modal")
	}
	want := goldenNow.Add(-3 * time.Minute) // the oldest blog event
	if ev := m.eventModal.ev; ev.App != "blog" || !ev.Time.Equal(want) {
		t.Errorf("modal shows %s at %v, want blog at %v", ev.App, ev.Time, want)
	}
}

// actHit is the hit id of the ACTIVITY row of the app's event i (newest first).
func actHit(m Model, i int) string {
	return "act:" + eventHitID(m.appEvents(m.currentApp())[i])
}

// TestEventHitIsStableAcrossTrim: an EVENTS hit names its event, not its row.
// When the list shifts after the hit was drawn, the stale hit still resolves to
// that event, and one whose event has left the tail does nothing.
func TestEventHitIsStableAcrossTrim(t *testing.T) {
	m := goldenModel(t, 120, 32)
	stale := evHit(m, 1)                  // blog 2 minutes back
	gone := evHit(m, 0)                   // blog 3 minutes back: the oldest
	m.events = m.events[:len(m.events)-1] // the oldest event leaves the list
	if got := m.eventRowOf(stale); got != 0 {
		t.Fatalf("stale hit resolves to row %d, want 0 (its event moved down)", got)
	}
	if got := m.eventRowOf(gone); got != -1 {
		t.Fatalf("trimmed hit resolves to row %d, want -1", got)
	}

	m, _ = m.clickHit(gone)
	if m.eventModal != nil || m.focus == focusEvents {
		t.Fatal("a click on a trimmed event's hit changed the screen")
	}
	m, _ = m.clickHit(stale)
	m, _ = m.clickHit(stale)
	want := goldenNow.Add(-2 * time.Minute)
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(want) {
		t.Fatalf("stale hit opened %+v, want the blog event at %v", m.eventModal, want)
	}
}

// TestEventModalFromActivity: a click on a row of the Activity tab
// opens its event (newest first), and enter on the top row does the same.
func TestEventModalFromActivity(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "2")
	m = mustClickHit(t, m, actHit(m, 0))
	want := goldenNow.Add(-time.Minute) // blog's newest event
	if m.eventModal == nil || m.eventModal.ev.App != "blog" || !m.eventModal.ev.Time.Equal(want) {
		t.Fatalf("click on row 0: modal = %+v, want blog at %v", m.eventModal, want)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.eventModal != nil {
		t.Fatal("esc did not close the modal")
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.eventModal == nil || !m.eventModal.ev.Time.Equal(want) {
		t.Fatalf("enter on the Activity tab: modal = %+v, want the top row", m.eventModal)
	}
}

// TestEventModalCloseButton: a click on esc close closes the modal.
func TestEventModalCloseButton(t *testing.T) {
	m := eventModalModel(t, 120, 32)
	m = mustClickHit(t, m, "modal:close")
	if m.eventModal != nil {
		t.Error("clicking esc close did not close the modal")
	}
}

// TestEventModalWidth: the box is 120 cells at most, 2 cells clear of each edge.
func TestEventModalWidth(t *testing.T) {
	for _, c := range []struct{ w, h, want int }{{154, 87, 120}, {120, 32, 116}, {80, 24, 76}} {
		if w := openBox(t, eventModalModel(t, c.w, c.h)).w; w != c.want {
			t.Errorf("%d cols: box %d wide, want %d", c.w, w, c.want)
		}
	}
}

// TestEventModalScrollsSummary: j/k, the paging keys and the wheel move the
// text within its window and clamp at both ends; the bottom border shows
// the rows on show over the total while the text overflows.
func TestEventModalScrollsSummary(t *testing.T) {
	m := eventModalModel(t, 60, 16)
	d, _ := m.dialog()
	mb, _, h := m.dialogRows(d)
	n := len(mb.b.lines)
	if n <= h+1 {
		t.Fatalf("the text has %d rows, %d shown: the test needs an overflowing one", n, h)
	}
	at := func(what string, m Model, off int) {
		t.Helper()
		if m.eventModal == nil {
			t.Fatalf("%s closed the dialog", what)
		}
		if tag := fmt.Sprintf(" %d-%d/%d ", off+1, off+h, n); m.dlg.off != off || !strings.Contains(boxText(t, m), tag) {
			t.Errorf("%s: off %d, want %d with %q on the border:\n%s", what, m.dlg.off, off, tag, boxText(t, m))
		}
	}
	at("opening", m, 0)
	at("k at the top", pressKeys(t, m, "k"), 0)
	m = pressKeys(t, m, "j")
	at("j", m, 1)
	at("k", pressKeys(t, m, "k"), 0)
	at("pgdown", key(t, m, kPgDown), min(n-h, 1+h))
	for range n {
		m = pressKeys(t, m, "j")
	}
	at("j past the end", m, n-h)
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelUp, X: 40, Y: 8}))
	at("wheel up", m, max(0, n-h-3))
}

// TestEventModalNoIndicatorWhenItFits: a short summary shows no scroll count.
func TestEventModalNoIndicatorWhenItFits(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "tab", "tab", "enter")
	if m.eventModal == nil {
		t.Fatal("modal did not open")
	}
	if d, _ := m.dialog(); d.tag != "" || strings.Contains(boxText(t, m), "1/1") {
		t.Error("a one-row summary shows a scroll count")
	}
}

// TestEventModalEmptySummary: an event without a summary has its state alone.
func TestEventModalEmptySummary(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.eventModal = &eventModalState{ev: model.Event{App: "blog", Action: "sync", Result: string(model.SyncSynced)}}
	if got := boxLines(t, m); !slices.Equal(got, []string{"sync", m.icons.Check + " synced", "enter open the app   esc close"}) {
		t.Errorf("rows = %q", got)
	}
}

// TestEventModalGeometry: the modal keeps the render invariants at both golden
// sizes and both icon sets: a centred box with its sides in fixed columns, and
// every row exactly the terminal width.
func TestEventModalGeometry(t *testing.T) {
	sizes := append([]struct {
		name string
		w, h int
	}{}, goldenSizes...)
	sizes = append(sizes, struct {
		name string
		w, h int
	}{"56x20", 56, 20}) // narrow: the change values stack
	for _, size := range sizes {
		for _, set := range []string{"nerd", "unicode"} {
			for _, kind := range []string{"event-modal", "event-modal-changes"} {
				name := size.name + "-" + set + "-" + kind
				t.Run(name, func(t *testing.T) {
					open := eventModalModel
					if kind == "event-modal-changes" {
						open = changesModal
					}
					m := open(t, size.w, size.h)
					m.opts.Icons = set
					m.icons = PickIcons(set)
					checkInvariants(t, name, m, cellGrid(m), "centred")
				})
			}
		}
	}
}

// changesEvent is the newest event of the changes golden: a sync that applied
// seven changes (two of them more than the event kept): a create, a remove, an
// image and env change and a masked command change. The modal shows the masked
// values.
var changesEvent = model.Event{
	App:     "blog",
	Time:    goldenNow.Add(30 * time.Second),
	Action:  "sync",
	Result:  string(model.SyncSynced),
	Summary: "applied 7 change(s)",
	Changes: []model.EventChange{
		{Service: "cache", FieldChange: model.FieldChange{Field: "created"}},
		{Service: "web", FieldChange: model.FieldChange{Field: "image", Old: "nginx:1.26", New: "nginx:1.27"}},
		{Service: "web", FieldChange: model.FieldChange{Field: "env", Keys: []string{"DB_PASSWORD"}}},
		{Service: "db", FieldChange: model.FieldChange{Field: "command", Old: "postgres --password=***",
			New: "postgres --password=*** (secret changed)"}},
		{Service: "old", FieldChange: model.FieldChange{Field: "removed"}},
	},
	ChangesMore: 2,
}

// changesModal is the golden model with changesEvent as the newest event and
// its modal open.
func changesModal(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	testBackend(m).AddEvent(changesEvent)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "tab", "tab", "enter")
	if m.eventModal == nil {
		t.Fatal("enter on the focused EVENTS row did not open the modal")
	}
	return m
}

// TestEventModalChangesSection: a sync's changes are a table: what was before and
// after, creates and removes by name, the count of those the event dropped. A narrow
// one has only what came after. A change that no sync made is not called applied, and
// one without values has no columns for them.
func TestEventModalChangesSection(t *testing.T) {
	squeezed := func(m Model) []string {
		var out []string
		for _, ln := range boxLines(t, m) {
			out = append(out, oneSpaced(ln))
		}
		return out
	}
	has := func(what string, m Model, want ...string) {
		t.Helper()
		got := squeezed(m)
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: no row %q in\n%s", what, w, strings.Join(got, "\n"))
			}
		}
	}
	m := changesModal(t, 120, 32)
	has("wide", m, "container field before after", "cache created — —", "web image nginx:1.26 nginx:1.27",
		"env — ~ DB_PASSWORD", "db command postgres --password=*** postgres --password=*** (secret changed)", "old removed — —", "+2 more")
	narrow := changesModal(t, 40, 24)
	has("narrow", narrow, "container field after", "web image nginx:1.27")
	if text := boxText(t, narrow); strings.Contains(text, "1.26") {
		t.Errorf("narrow: the column of before is there:\n%s", text)
	}

	// Names that do not fit go on in the next lines.
	long := changesModal(t, 60, 24)
	long.eventModal.ev.Changes = []model.EventChange{
		{Service: "photos-machine-learning", FieldChange: model.FieldChange{Field: "healthcheck"}},
		{Service: "photos-machine-scheduler", FieldChange: model.FieldChange{Field: "image", Old: "a:1", New: "a:2"}},
	}
	has("long names", long, "photos-machine- healthchec — changed", "learning k", "photos-machine- image a:1 a:2", "scheduler")
	if text := boxText(t, long); strings.Contains(text, "…") {
		t.Errorf("a name is cut:\n%s", text)
	}

	m.eventModal.ev.Action = "check"
	has("a check", m, "container field live now in git")
	if text := boxText(t, m); strings.Contains(text, "before") || strings.Contains(text, "after ") {
		t.Errorf("a check has applied changes:\n%s", text)
	}
	m.eventModal.ev.Changes = changesEvent.Changes[:1]
	has("a create alone", m, "container field", "cache created")

	if strings.Contains(boxText(t, eventModalModel(t, 120, 32)), "container  field") {
		t.Error("an event without changes shows a table")
	}
}

// TestEventModalSyncSecret: the event of a real sync that applied a secret
// argument (internal/tui/testdata/sync-secret-event.json, written by the app
// package's TestSyncSecretEventFixture) shows the masked value and never the
// secret.
func TestEventModalSyncSecret(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "sync-secret-event.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ev model.Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.Changes) != 2 {
		t.Fatalf("fixture has %d changes, want 2", len(ev.Changes))
	}
	m := goldenModel(t, 120, 32)
	testBackend(m).AddEvent(ev)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "tab", "tab", "enter")
	if m.eventModal == nil {
		t.Fatal("enter on the focused EVENTS row did not open the modal")
	}
	text := frameText(m)
	if !strings.Contains(text, "--password=***") {
		t.Errorf("modal lacks the masked argument:\n%s", text)
	}
	if strings.Contains(text, "hunter2") {
		t.Errorf("modal shows the secret:\n%s", text)
	}
}
