package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// setupApps is one config app for the checklist's fixtures.
var setupApps = []model.AppStatus{{App: "blog", Host: "demo", AutoSync: true, Sync: model.SyncSynced, Health: model.HealthHealthy}}

// setupCred is one git credential, as the list reads it.
var setupCred = []model.Credential{{Host: "git.example", Username: "bot", UsedBy: []string{"blog"}}}

// setupFixture is a model over the fake with the given apps, credentials and
// notify channels, after its first snapshot. With no config app and no
// credential, the first snapshot opens the checklist by itself.
func setupFixture(t *testing.T, apps []model.AppStatus, creds []model.Credential, notify []string) Model {
	t.Helper()
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, apps)
	b.Creds = creds
	b.Notify = notify
	n := len(apps)
	b.ConfigApps = &n
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	return mustUpdate(t, m, tickMsg(time.Now()))
}

// closeSetupIfOpen closes the checklist the first snapshot opened, if it did.
func closeSetupIfOpen(t *testing.T, m Model) Model {
	t.Helper()
	if m.draftUI != nil && m.draftUI.kind == dkSetup {
		return key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	}
	return m
}

// credsFailBackend fails the credential read only.
type credsFailBackend struct {
	*fake.Backend
}

func (credsFailBackend) Credentials(context.Context) ([]model.Credential, error) {
	return nil, errors.New("socket: connection refused")
}

func TestSetupCommaOpensTheChecklist(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), ",")
	if m.draftUI == nil || m.draftUI.kind != dkSetup {
		t.Fatalf(", opened %+v, want the setup checklist", m.draftUI)
	}
	if s := m.shortcutFor(","); s == nil || s.id != "setup" || s.title != "Setup checklist" {
		t.Fatalf(", = %+v, want the setup shortcut with a palette title", s)
	}
	if !paletteHas(m, "Setup checklist") {
		t.Error("the palette misses Setup checklist")
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"╭─ Setup · 1 thing needs you ─", "Git credentials", "Apps", "Notifications", "Service install"} {
		if !strings.Contains(view, want) {
			t.Errorf("checklist misses %q:\n%s", want, view)
		}
	}
}

// TestSetupMarksWhenNothingIsSet: no credential, no config app, no notify
// channel: the two needs-you items, the optional one and the info line.
func TestSetupMarksWhenNothingIsSet(t *testing.T) {
	m := closeSetupIfOpen(t, setupFixture(t, nil, nil, nil))
	m = pressKeys(t, m, ",")
	want := [suCount]setupRow{
		{title: "Git credentials", state: suNeeds, text: "needs you: private https repos need a token"},
		{title: "Apps", state: suNeeds, text: "needs you: add the first app"},
		{title: "Notifications", state: suOptional, text: "optional: add a notify: block to config.yaml (docs/configuration.md, Notifications)"},
		{title: "Service install", state: suInfo, text: "info: with systemd, not in a container: sudo seagull setup"},
	}
	if got := m.setupRows(m.draftUI); got != want {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"needs you: add the first app", "optional: add a notify: block to config.yaml", "info: with systemd, not in a container:"} {
		if !strings.Contains(view, want) {
			t.Errorf("checklist misses %q:\n%s", want, view)
		}
	}
}

// TestSetupMarksDoneWithTheDetails: a credential, a config app and an ntfy
// channel are each ✓, with what they are.
func TestSetupMarksDoneWithTheDetails(t *testing.T) {
	m := pressKeys(t, setupFixture(t, setupApps, setupCred, []string{"ntfy"}), ",")
	want := [suCount]setupRow{
		{title: "Git credentials", state: suDone, text: "1 credential(s): git.example"},
		{title: "Apps", state: suDone, text: "1 app(s) in the config"},
		{title: "Notifications", state: suDone, text: "notify: ntfy"},
		{title: "Service install", state: suInfo, text: "info: with systemd, not in a container: sudo seagull setup"},
	}
	if got := m.setupRows(m.draftUI); got != want {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "✓") || !strings.Contains(view, "1 credential(s): git.example") {
		t.Errorf("checklist misses its done marks:\n%s", view)
	}
}

// TestSetupNotifyPerDaemon: with several daemons the item names each one's channels, is
// optional while one has none, and leaves out one that is too old to say.
func TestSetupNotifyPerDaemon(t *testing.T) {
	for _, c := range []struct {
		name     string
		one, two []string
		state    setupState
		text     string
	}{
		{"both", []string{"ntfy", "mail"}, []string{"ntfy"}, suDone, "notify: ntfy, mail on lakeside; ntfy on seashore"},
		{"one has none", []string{"ntfy"}, []string{}, suOptional, "notify: ntfy on lakeside; none on seashore"},
		{"one is older", []string{"ntfy"}, nil, suDone, "notify: ntfy on lakeside"},
		{"both are older", nil, nil, suDone, "notify: ntfy"},
	} {
		m := setupFixture(t, setupApps, setupCred, []string{"ntfy"})
		m.snap.Daemons = []client.DaemonStatus{{Name: "lakeside", Notify: c.one}, {Name: "seashore", Notify: c.two}}
		if got, want := m.setupNotifyRow(), (setupRow{title: "Notifications", state: c.state, text: c.text}); got != want {
			t.Errorf("%s: %+v, want %+v", c.name, got, want)
		}
	}
	m := setupFixture(t, setupApps, setupCred, nil)
	m.snap.Daemons = []client.DaemonStatus{{Name: "lakeside", Notify: []string{}}, {Name: "seashore", Notify: []string{}}}
	if got := m.setupNotifyRow(); got.state != suOptional || got.text != setupNotifyText {
		t.Errorf("no channel anywhere: %+v", got)
	}
}

// TestSetupEnterOpensEachItem: the two items with a form open it; the two
// without one show their command as the message and call no backend.
func TestSetupEnterOpensEachItem(t *testing.T) {
	// A fresh checklist for each item: the draft modal is a pointer, so the
	// cursor of one model would show in the next.
	open := func() Model { return pressKeys(t, setupFixture(t, setupApps, nil, nil), ",") }

	creds := pressKeys(t, open(), "enter")
	if creds.draftUI == nil || creds.draftUI.kind != dkCreds {
		t.Fatalf("enter on Git credentials opened %+v, want the credentials list", creds.draftUI)
	}
	apps := pressKeys(t, open(), "down", "enter")
	if apps.draftUI == nil || apps.draftUI.kind != dkAppForm {
		t.Fatalf("enter on Apps opened %+v, want the add-app form", apps.draftUI)
	}

	notify := pressKeys(t, open(), "down", "down", "enter")
	if notify.draftUI != nil || notify.msg != setupNotifyText {
		t.Fatalf("enter on Notifications: ui %+v msg %q, want the message", notify.draftUI, notify.msg)
	}
	service := pressKeys(t, open(), "down", "down", "down", "enter")
	if service.draftUI != nil || service.msg != setupServiceText {
		t.Fatalf("enter on Service install: ui %+v msg %q, want the message", service.draftUI, service.msg)
	}
	if b := testBackend(service); len(b.CredCalls) != 0 || len(b.AppCalls) != 0 {
		t.Fatalf("message items called the backend: creds %v apps %v", b.CredCalls, b.AppCalls)
	}
}

// TestSetupEscFromAFormReturnsAndReadsAgain: esc from the credentials list or
// the add-app form goes back to the checklist, with the cursor on that item
// and its marks read again.
func TestSetupEscFromAFormReturnsAndReadsAgain(t *testing.T) {
	m := pressKeys(t, setupFixture(t, setupApps, nil, nil), ",", "enter")
	testBackend(m).Creds = setupCred
	m = pressKeys(t, m, "esc")
	if m.draftUI == nil || m.draftUI.kind != dkSetup || m.draftUI.cur != suCreds {
		t.Fatalf("esc from the credentials list: ui %+v, want the checklist on Git credentials", m.draftUI)
	}
	if got := m.setupRows(m.draftUI)[suCreds]; got.state != suDone || got.text != "1 credential(s): git.example" {
		t.Fatalf("credentials row after the add = %+v, want done with the host", got)
	}

	m = pressKeys(t, m, "down", "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm {
		t.Fatalf("enter on Apps: ui %+v, want the add-app form", m.draftUI)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI == nil || m.draftUI.kind != dkSetup || m.draftUI.cur != suApps {
		t.Fatalf("esc from the add-app form: ui %+v, want the checklist on Apps", m.draftUI)
	}
}

// TestSetupOpensByItselfOnceOnTheFirstEmptySnapshot: an empty first snapshot
// with no credential opens the checklist; esc closes it and a later empty
// snapshot does not reopen it.
func TestSetupOpensByItselfOnceOnTheFirstEmptySnapshot(t *testing.T) {
	m := setupFixture(t, nil, nil, nil)
	if m.draftUI == nil || m.draftUI.kind != dkSetup {
		t.Fatalf("first empty snapshot: ui %+v, want the checklist", m.draftUI)
	}
	m = pressKeys(t, m, "esc")
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI != nil {
		t.Fatalf("a later empty snapshot reopened it: %+v", m.draftUI)
	}
}

func TestSetupStaysClosedWithAConfigApp(t *testing.T) {
	if m := setupFixture(t, setupApps, nil, nil); m.draftUI != nil {
		t.Fatalf("a config app in the first snapshot opened %+v", m.draftUI)
	}
}

func TestSetupStaysClosedWithACredential(t *testing.T) {
	if m := setupFixture(t, nil, setupCred, nil); m.draftUI != nil {
		t.Fatalf("a credential in the first snapshot opened %+v", m.draftUI)
	}
}

// TestSetupDraftDoesNotCountAsAnApp: a draft is not a config app, so a
// snapshot with only a draft still opens the checklist.
func TestSetupDraftDoesNotCountAsAnApp(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, []model.AppStatus{{App: "wip", Host: "demo"}})
	b.Drafts = []model.DraftInfo{{Name: "wip", Host: "demo"}}
	none := 0
	b.ConfigApps = &none
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI == nil || m.draftUI.kind != dkSetup {
		t.Fatalf("a draft only: ui %+v, want the checklist", m.draftUI)
	}
}

// TestSetupReadErrorOpensNothing: when the credential read fails, the first
// snapshot opens nothing.
func TestSetupReadErrorOpensNothing(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, nil)
	none := 0
	b.ConfigApps = &none
	m := New(credsFailBackend{Backend: b}, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI != nil {
		t.Fatalf("a failed credential read opened %+v", m.draftUI)
	}
}

// TestSetupStaysClosedWhenTheConfigAppHasNoStatusYet: the first pass has not
// stored an app's status at start, so the snapshot has no app row, yet the
// config has one: nothing opens, and the Apps line counts it.
func TestSetupStaysClosedWhenTheConfigAppHasNoStatusYet(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, nil)
	one := 1
	b.ConfigApps = &one
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI != nil {
		t.Fatalf("a config app with no status yet opened %+v", m.draftUI)
	}
	m = pressKeys(t, m, ",")
	if got := m.setupRows(m.draftUI)[suApps]; got.state != suDone || got.text != "1 app(s) in the config" {
		t.Fatalf("Apps row = %+v, want done with the config's count", got)
	}
}

// TestSetupStaysClosedWithAnOlderServer: a snapshot with no config count (an
// older server) never opens the checklist by itself, even with no app or
// credential in it.
func TestSetupStaysClosedWithAnOlderServer(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, nil)
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI != nil {
		t.Fatalf("a snapshot with no config count opened %+v", m.draftUI)
	}
}

// TestSetupWaitsForEveryDaemonToConnect: a first snapshot with a daemon down
// may be missing its apps, so it opens nothing and leaves the check for a
// later snapshot, which opens the checklist once every daemon is connected.
func TestSetupWaitsForEveryDaemonToConnect(t *testing.T) {
	b := fake.New([]model.HostPill{{Name: "demo", Transport: "mem"}}, nil)
	none := 0
	b.ConfigApps = &none
	b.Daemons = []client.DaemonStatus{{Name: "a", State: client.DaemonConnected}, {Name: "b", State: client.DaemonUnreachable}}
	m := New(b, context.Background(), Options{Theme: "macchiato"})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI != nil {
		t.Fatalf("a daemon down opened %+v on the first snapshot", m.draftUI)
	}

	b.Daemons[1].State = client.DaemonConnected
	m = mustUpdate(t, m, tickMsg(time.Now()))
	if m.draftUI == nil || m.draftUI.kind != dkSetup {
		t.Fatalf("every daemon connected: ui %+v, want the checklist", m.draftUI)
	}
}

// TestSetupCredentialsNotRead: when the credentials cannot be read, the checklist does not
// say that they are missing, nor how many things need the operator.
func TestSetupCredentialsNotRead(t *testing.T) {
	m := setupFixture(t, setupApps, setupCred, nil)
	m.backend = credsFailBackend{testBackend(m)}
	m = pressKeys(t, m, ",")
	want := setupRow{title: "Git credentials", state: suInfo, text: "not known: could not be read"}
	if got := m.setupRows(m.draftUI)[suCreds]; got != want {
		t.Errorf("row = %+v, want %+v", got, want)
	}
	if got := m.setupTitle(m.draftUI); got != "Setup · demo" {
		t.Errorf("title = %q, want no count", got)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "connection refused") || strings.Contains(view, "needs you") {
		t.Errorf("the checklist misses the error, or says that something is needed:\n%s", view)
	}
}

// TestSetupCredentialsOfADaemonDown: with no credential found and a daemon down, the
// checklist does not say that they are missing. One that was found is listed.
func TestSetupCredentialsOfADaemonDown(t *testing.T) {
	m := pressKeys(t, multiModel(t, 120, 32, true), ",")
	want := setupRow{title: "Git credentials", state: suInfo, text: "not known: seashore does not answer"}
	if got := m.setupRows(m.draftUI)[suCreds]; got != want {
		t.Errorf("row = %+v, want %+v", got, want)
	}
	if got := m.setupTitle(m.draftUI); got != "Setup" {
		t.Errorf("title = %q, want no count", got)
	}

	m = multiModel(t, 120, 32, true)
	testBackend(m).Creds = []model.Credential{{Host: "lakeside/git.example", Username: "bot"}}
	m = pressKeys(t, m, ",")
	if got := m.setupRows(m.draftUI)[suCreds]; got.state != suDone || got.text != "1 credential(s): lakeside/git.example" {
		t.Errorf("with one found: row = %+v", got)
	}
}
