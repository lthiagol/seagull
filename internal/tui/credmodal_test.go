package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
)

// credCanary is a token typed into the form. No screen, toast or op-log entry
// may ever show it: the form masks it.
const credCanary = "s3cret-CANARY-token"

// credRecorder keeps the spec of each check and save; the fake keeps only the
// names of its calls.
type credRecorder struct {
	*fake.Backend
	checks []model.CredSpec
	saves  []model.CredSpec
}

func (r *credRecorder) CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	r.checks = append(r.checks, spec)
	return r.Backend.CheckCredential(ctx, spec)
}

func (r *credRecorder) SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	r.saves = append(r.saves, spec)
	return r.Backend.SaveCredential(ctx, spec)
}

// credModel is the golden model with one git credential listed, used by the
// mockenv app.
func credModel(t *testing.T) Model {
	t.Helper()
	m := goldenModel(t, 120, 32)
	testBackend(m).Creds = []model.Credential{{Host: "git.example.com", Username: "seagull-bot",
		TokenFile: "/etc/seagull/secrets/git.example.com.token", UsedBy: []string{"mockenv"}}}
	return m
}

// credFormFill opens the list, then types a credential into its form and
// leaves the cursor on the test repo field.
func credFormFill(t *testing.T, m Model, token string) Model {
	t.Helper()
	return pressKeys(t, m, "C", "a", "git.example", "tab", "bot", "tab", token, "tab")
}

func TestCredsListShowsRowsWithoutTokens(t *testing.T) {
	m := credModel(t)
	m = pressKeys(t, m, "C")
	if m.draftUI == nil || m.draftUI.kind != dkCreds {
		t.Fatalf("C opened %+v, want the credentials list", m.draftUI)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"╭─ Git credentials ─", "git.example.com", "seagull-bot", "mockenv"} {
		if !strings.Contains(view, want) {
			t.Errorf("list misses %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "secrets") {
		t.Errorf("list shows the token file:\n%s", view)
	}
}

func TestCredsEmptyListSaysHowToAdd(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "C")
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "None yet. seagull needs one") {
		t.Errorf("empty list misses its empty line:\n%s", view)
	}
}

func TestCredsReadErrorShowsInTheList(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).Err = errors.New("socket: connection refused")
	m = pressKeys(t, m, "C")
	if m.draftUI == nil || m.draftUI.kind != dkCreds || !strings.Contains(m.draftUI.err, "connection refused") {
		t.Fatalf("a failed read: ui %+v, want the list with the error", m.draftUI)
	}
}

func TestCredsGitCredentialsIsAShortcutAndPaletteItem(t *testing.T) {
	m := goldenModel(t, 120, 32)
	s := m.shortcutFor("C")
	if s == nil || s.id != "creds" || s.desc == "" || s.title != "Git credentials" {
		t.Fatalf("C = %+v, want the creds shortcut with a title", s)
	}
	if !paletteHas(m, "Git credentials") {
		t.Error("the palette misses Git credentials")
	}
}

// TestCredAddMasksTheToken: the form says that a token is typed, never the text or its
// length, and a blank field is refused with no call.
func TestCredAddMasksTheToken(t *testing.T) {
	blank := pressKeys(t, goldenModel(t, 120, 32), "C", "a", "tab", "tab", "tab", "enter")
	if blank.draftUI == nil || blank.draftUI.err != "type the host" {
		t.Fatalf("enter with no host: ui %+v", blank.draftUI)
	}
	m := credFormFill(t, goldenModel(t, 120, 32), credCanary)
	view := stripANSI(m.View().Content)
	if strings.Contains(view, "CANARY") {
		t.Fatalf("the token is shown:\n%s", view)
	}
	one := stripANSI(credFormFill(t, goldenModel(t, 120, 32), "C").View().Content)
	if !strings.Contains(view, "│  token       typed, not shown") || one != view {
		t.Errorf("the form does not hide the token and its length:\n%s", view)
	}
	if ui := m.draftUI; ui.cf[cfToken] != credCanary || ui.cf[cfHost] != "git.example" {
		t.Fatalf("the form holds %q / %q, want the typed fields", ui.cf[cfHost], ui.cf[cfToken])
	}
	if calls := testBackend(m).CredCalls; len(calls) != 0 {
		t.Fatalf("typing called %v, want no call", calls)
	}
}

// TestCredAddBlankTokenNeverChecks: a credential without a token is refused
// before any call.
func TestCredAddBlankTokenNeverChecks(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "C", "a", "git.example", "tab", "bot", "tab", "tab", "enter")
	if m.draftUI == nil || m.draftUI.err != "type the token" {
		t.Fatalf("enter with no token: ui %+v", m.draftUI)
	}
	if calls := testBackend(m).CredCalls; len(calls) != 0 {
		t.Fatalf("calls = %v, want none", calls)
	}
}

func TestCredAddCheckRunsWithTheExactSpec(t *testing.T) {
	m := goldenModel(t, 120, 32)
	rec := &credRecorder{Backend: testBackend(m)}
	m.backend = rec
	m = pressKeys(t, m, "C", "a", "git.example", "tab", "bot", "tab", credCanary, "tab")
	m = pressKeys(t, m, "git.example/ledger.git", "enter")
	want := model.CredSpec{Host: "git.example", Username: "bot", Token: credCanary, TestRepo: "git.example/ledger.git"}
	if len(rec.checks) != 1 || rec.checks[0] != want {
		t.Fatalf("CheckCredential calls = %+v, want once with %+v", rec.checks, want)
	}
	if calls := rec.CredCalls; len(calls) != 1 || calls[0] != "check git.example" {
		t.Fatalf("calls = %v, want one check", calls)
	}
	if m.draftUI == nil || m.draftUI.kind != dkCredChecked || m.draftUI.cchk == nil || !m.draftUI.cchk.OK {
		t.Fatalf("a passed check: ui %+v, want the checked screen", m.draftUI)
	}
}

func TestCredCheckScreenShowsTestedNotesProblems(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CredCheck = &model.CredCheck{OK: true, TestedRepo: "git.example/ledger.git",
		Notes: []string{"the token reads 2 repos"}, Replaces: true}
	m = pressKeys(t, credFormFill(t, m, credCanary), "enter")
	view := stripANSI(m.View().Content)
	for _, want := range []string{"✓ tested git.example/ledger.git", "note: the token reads 2 repos", "replaces the token for git.example"} {
		if !strings.Contains(view, want) {
			t.Errorf("passed check misses %q:\n%s", want, view)
		}
	}
	if keys := fmt.Sprint(m.draftKeys()); !strings.Contains(keys, "enter save") || !strings.Contains(keys, "esc back") {
		t.Errorf("footer of a passed check = %s, want enter save and esc back", keys)
	}

	m = goldenModel(t, 120, 32)
	testBackend(m).CredCheck = &model.CredCheck{OK: false, Problems: []string{"ls-remote: authentication failed"}}
	m = pressKeys(t, credFormFill(t, m, credCanary), "enter")
	view = stripANSI(m.View().Content)
	if !strings.Contains(view, "✗ ls-remote: authentication failed") || !strings.Contains(view, "Not saved: fix these and check again.") {
		t.Errorf("refused check misses its problem or the Not saved line:\n%s", view)
	}
	if keys := fmt.Sprint(m.draftKeys()); strings.Contains(keys, "save") {
		t.Errorf("footer of a refused check = %s, want no save", keys)
	}
}

// TestCredProblemsBlockTheSave: a refused check cannot be saved, enter does
// nothing on it, and its token is dropped at once.
func TestCredProblemsBlockTheSave(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CredCheck = &model.CredCheck{OK: false, Problems: []string{"ls-remote: authentication failed"}}
	m = pressKeys(t, waited(pressKeys(t, credFormFill(t, m, credCanary), "enter"), settlePause), "enter")
	if calls := testBackend(m).CredCalls; len(calls) != 1 || calls[0] != "check git.example" {
		t.Fatalf("calls = %v, want the check only", calls)
	}
	if m.draftUI.cf[cfToken] != "" || m.draftUI.cspec.Token != "" {
		t.Fatal("a refused check kept the token")
	}
}

// TestCredSaveStoresAndReloadsTheList: enter on a passed check saves the exact
// spec, toasts, and the list shows the credential again.
func TestCredSaveStoresAndReloadsTheList(t *testing.T) {
	m := goldenModel(t, 120, 32)
	rec := &credRecorder{Backend: testBackend(m)}
	m.backend = rec
	m = pressKeys(t, credFormFill(t, m, credCanary), "enter")
	ui := m.draftUI
	m = pressKeys(t, waited(m, settlePause), "enter")
	if len(rec.saves) != 1 || rec.saves[0].Token != credCanary || rec.saves[0].Host != "git.example" {
		t.Fatalf("SaveCredential calls = %+v, want once with the form's spec", rec.saves)
	}
	if calls := rec.CredCalls; calls[len(calls)-1] != "save git.example" {
		t.Fatalf("calls = %v, want the save last", calls)
	}
	if detail, ok := lastToast(t, m); detail != "saved credential for git.example" || !ok {
		t.Fatalf("toast = %q ok=%v, want the saved toast", detail, ok)
	}
	if ui.kind != dkCreds || ui.cf[cfToken] != "" || ui.cspec.Token != "" {
		t.Fatalf("after the save: kind %v, token kept, want the list with no token", ui.kind)
	}
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "git.example") {
		t.Errorf("the list does not show the saved credential:\n%s", view)
	}
}

// TestCredReplaceIsPrefilledFromTheRow: a on a listed row opens the form on
// that host and username, to replace its token.
func TestCredReplaceIsPrefilledFromTheRow(t *testing.T) {
	m := pressKeys(t, credModel(t), "C", "a")
	if ui := m.draftUI; ui == nil || ui.kind != dkCredForm || ui.cf[cfHost] != "git.example.com" || ui.cf[cfUser] != "seagull-bot" || ui.cf[cfToken] != "" {
		t.Fatalf("a on the row: ui %+v, want the form on the row's host and username", ui)
	}
}

// TestCredEscClearsTheToken: esc on the check screen goes back to the form with
// the token dropped; esc on the form goes back to the list; esc on the list
// closes the modal.
func TestCredEscClearsTheToken(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CredCheck = &model.CredCheck{OK: true, TestedRepo: "git.example/ledger.git"}
	m = pressKeys(t, credFormFill(t, m, credCanary), "enter")
	ui := m.draftUI
	if ui.kind != dkCredChecked || ui.cspec.Token != credCanary {
		t.Fatalf("the checked screen holds %+v, want the token for the save", ui)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI != ui || ui.kind != dkCredForm || ui.cf[cfToken] != "" || ui.cspec.Token != "" || ui.cf[cfHost] != "git.example" {
		t.Fatalf("esc on the checked screen: ui %+v, want the form with the host kept and no token", ui)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI != ui || ui.kind != dkCreds {
		t.Fatalf("esc on the form: ui %+v, want the list", ui)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI != nil {
		t.Fatalf("esc on the list left it open: %+v", m.draftUI)
	}
}

// TestCredEscOnTheFormClosesWithTheTokenDropped: closing the modal from the form
// drops the token the form held.
func TestCredEscOnTheFormClosesWithTheTokenDropped(t *testing.T) {
	m := credFormFill(t, goldenModel(t, 120, 32), credCanary)
	ui := m.draftUI
	m = pressKeys(t, m, "esc", "esc")
	if m.draftUI != nil || ui.cf[cfToken] != "" {
		t.Fatalf("closing kept the token %q (modal %+v)", ui.cf[cfToken], m.draftUI)
	}
}

// TestCredSaveRefusedShowsItsProblems: a save the server refuses shows its
// check on the same screen, with no input and the token dropped.
func TestCredSaveRefusedShowsItsProblems(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.backend = credSaveRefusal{testBackend(m)}
	m = pressKeys(t, waited(pressKeys(t, credFormFill(t, m, credCanary), "enter"), settlePause), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkCredChecked || m.draftUI.cchk == nil || m.draftUI.cchk.OK {
		t.Fatalf("a refused save: ui %+v, want the checked screen refused", m.draftUI)
	}
	if m.draftUI.cf[cfToken] != "" || m.draftUI.cspec.Token != "" {
		t.Fatal("a refused save kept the token")
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"✗ token file is not writable", "Not saved: fix these and check again."} {
		if !strings.Contains(view, want) {
			t.Errorf("refused save misses %q:\n%s", want, view)
		}
	}
	if detail, ok := lastToast(t, m); ok || !strings.Contains(detail, "token file is not writable") {
		t.Errorf("toast = %q ok=%v, want the failed save", detail, ok)
	}
}

// credSaveRefusal is a backend whose save refuses with the full check, as the
// server returns it.
type credSaveRefusal struct{ *fake.Backend }

func (credSaveRefusal) SaveCredential(context.Context, model.CredSpec) (model.CredCheck, error) {
	chk := model.CredCheck{OK: false, Problems: []string{"token file is not writable"}}
	return chk, fmt.Errorf("%w: %s", model.ErrCredRefused, strings.Join(chk.Problems, "; "))
}

// TestCredRemoveNeedsTheTypedHost: x asks for the host, a wrong one is refused
// with no call, the typed host removes the credential and the list reloads.
func TestCredRemoveNeedsTheTypedHost(t *testing.T) {
	m := credModel(t)
	m = pressKeys(t, m, "C", "x")
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "mockenv") || !strings.Contains(view, "type git.example.com  ▏") {
		t.Fatalf("remove confirm misses the apps that use it or the typed host line:\n%s", view)
	}
	m = pressKeys(t, m, "g", "i", "t", "enter")
	if m.draftUI == nil || m.draftUI.err != "type git.example.com exactly to remove it" {
		t.Fatalf("a short host: ui %+v", m.draftUI)
	}
	if calls := testBackend(m).CredCalls; len(calls) != 0 {
		t.Fatalf("a short host called %v", calls)
	}
	m = pressKeys(t, m, ".example.com", "enter")
	if calls := testBackend(m).CredCalls; len(calls) != 1 || calls[0] != "rm git.example.com" {
		t.Fatalf("calls = %v, want one removal", calls)
	}
	if m.draftUI == nil || m.draftUI.kind != dkCreds || len(m.draftUI.creds) != 0 {
		t.Fatalf("after the removal: ui %+v, want the list reloaded and empty", m.draftUI)
	}
	if detail, ok := lastToast(t, m); detail != "removed credential for git.example.com" || !ok {
		t.Fatalf("toast = %q ok=%v, want the removed toast", detail, ok)
	}
}

// TestCredRemoveRefusedKeepsTheListWithTheReason: a removal the server refuses
// (an app still uses the host) leaves the list with the reason.
func TestCredRemoveRefusedKeepsTheListWithTheReason(t *testing.T) {
	m := credModel(t)
	fb := testBackend(m)
	m.backend = credRemoveRefusal{fb}
	m = pressKeys(t, m, "C", "x", "git.example.com", "enter")
	if m.draftUI == nil || m.draftUI.kind != dkCreds || !strings.Contains(m.draftUI.err, "in use by mockenv") {
		t.Fatalf("a refused removal: ui %+v, want the list with the reason", m.draftUI)
	}
	if len(fb.Creds) != 1 {
		t.Fatal("a refused removal dropped the credential")
	}
	if detail, ok := lastToast(t, m); ok || !strings.Contains(detail, "in use by mockenv") {
		t.Fatalf("toast = %q ok=%v, want the refusal", detail, ok)
	}
}

// credRemoveRefusal is a backend whose removal is refused: an app uses the host.
type credRemoveRefusal struct{ *fake.Backend }

func (credRemoveRefusal) RemoveCredential(context.Context, string, string) error {
	return errors.New("in use by mockenv: remove it first")
}

// TestCredTokenNeverShowsOnAnyScreen: the canary is typed one rune at a time
// through the whole flow, and no frame, toast or op-log entry ever shows it.
func TestCredTokenNeverShowsOnAnyScreen(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CredCheck = &model.CredCheck{OK: true, TestedRepo: "git.example/ledger.git", Notes: []string{"checked"}}
	steps := []string{"C", "a", "git.example", "tab", "bot", "tab"}
	for _, r := range credCanary {
		steps = append(steps, string(r))
	}
	steps = append(steps, "tab", "enter", "enter", "esc")
	seen := func(m Model) {
		t.Helper()
		if strings.Contains(m.View().Content, "CANARY") {
			t.Fatalf("the token shows on a frame:\n%s", stripANSI(m.View().Content))
		}
		for _, o := range m.ops {
			if strings.Contains(o.text+o.app+o.verb, "CANARY") {
				t.Fatalf("the op log holds the token: %+v", o)
			}
		}
		for _, to := range m.toasts {
			if strings.Contains(to.detail+to.title, "CANARY") {
				t.Fatalf("a toast holds the token: %+v", to)
			}
		}
	}
	for _, k := range steps {
		m = pressKeys(t, waited(m, settlePause), k)
		seen(m)
	}
	if calls := fmt.Sprint(testBackend(m).CredCalls); !strings.Contains(calls, "save git.example") {
		t.Fatalf("calls = %s, want the save among the steps", calls)
	}
}

// TestCredChecksAndSavesStayIntactUnderTyping: keys typed while a check runs
// change nothing and call nothing more.
func TestCredChecksAndSavesStayIntactUnderTyping(t *testing.T) {
	m := credFormFill(t, goldenModel(t, 120, 32), credCanary)
	m.draftUI.loading = true
	m = pressKeys(t, m, "enter", "x")
	if m.draftUI == nil || !m.draftUI.loading || m.draftUI.cf[cfToken] != credCanary {
		t.Fatalf("keys during a check: ui %+v, want it unchanged", m.draftUI)
	}
	if calls := testBackend(m).CredCalls; len(calls) != 0 {
		t.Fatalf("calls during a check = %v, want none", calls)
	}
}

// TestCredFormFooterNamesTheCheckKey: enter checks only from the test repo
// field, so the other fields advertise ctrl+s instead.
func TestCredFormFooterNamesTheCheckKey(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "C", "a")
	if view := stripANSI(m.View().Content); !strings.Contains(view, "ctrl+s check") || strings.Contains(view, "enter check") {
		t.Errorf("host field footer should say ctrl+s check:\n%s", view)
	}
	m = pressKeys(t, m, "tab", "tab", "tab")
	if view := stripANSI(m.View().Content); !strings.Contains(view, "enter check") {
		t.Errorf("test repo field footer should say enter check:\n%s", view)
	}
}

// TestCredFormChoosesTheDaemon: with several daemons the form has the daemon as a choice,
// the selected one first, and the check gets the host with its daemon.
func TestCredFormChoosesTheDaemon(t *testing.T) {
	m := selectApp(t, multiModel(t, 120, 32, false), "seashore/blog")
	rec := &credRecorder{Backend: testBackend(m)}
	m.backend = rec
	m = pressKeys(t, m, "C", "a", "git.example", "tab")
	if box := boxText(t, m); !strings.Contains(box, "daemon      seashore  ←/→ lakeside") {
		t.Fatalf("the form does not offer the daemons:\n%s", box)
	}
	m = pressKeys(t, m, "x", "right") // a letter is no choice
	m = mustUpdate(t, m, tea.PasteMsg{Content: "pasted"})
	if got := m.draftUI.cf[cfDaemon]; got != "lakeside" {
		t.Fatalf("right chose %q, want lakeside", got)
	}
	if m = pressKeys(t, m, "left", "left", "left"); m.draftUI.cf[cfDaemon] != "seashore" {
		t.Fatalf("left chose %q, want seashore", m.draftUI.cf[cfDaemon])
	}
	pressKeys(t, m, "enter", "bot", "tab", credCanary, "tab", "enter")
	want := model.CredSpec{Host: "seashore/git.example", Username: "bot", Token: credCanary}
	if len(rec.checks) != 1 || rec.checks[0] != want {
		t.Fatalf("checks = %+v, want one of %+v", rec.checks, want)
	}
}

// TestCredFormOfARowOnADaemon: a on a listed credential fills in its bare host and its
// daemon, whatever is selected behind the list.
func TestCredFormOfARowOnADaemon(t *testing.T) {
	m := selectApp(t, multiModel(t, 120, 32, false), "lakeside/blog")
	testBackend(m).Creds = []model.Credential{{Host: "seashore/git.example", Username: "bot"}}
	m = pressKeys(t, m, "C", "a")
	if cf := m.draftUI.cf; cf[cfHost] != "git.example" || cf[cfDaemon] != "seashore" || cf[cfUser] != "bot" {
		t.Errorf("the form holds %q, want git.example on seashore for bot", cf)
	}
}

// TestCredFormDaemonDown: a daemon that does not answer gets no token.
func TestCredFormDaemonDown(t *testing.T) {
	m := selectApp(t, multiModel(t, 120, 32, true), "seashore/blog")
	m = pressKeys(t, m, "C", "a", "git.example", "tab", "tab", "bot", "tab", credCanary, "tab", "enter")
	if m.draftUI == nil || m.draftUI.err != "seashore does not answer: nothing was sent" {
		t.Errorf("ui %+v, want the refusal", m.draftUI)
	}
	if calls := testBackend(m).CredCalls; len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
}

// TestCredFormOneDaemonHasNoChoice: with one daemon there is nothing to choose.
func TestCredFormOneDaemonHasNoChoice(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "C", "a")
	if box := boxText(t, m); strings.Contains(box, "daemon") {
		t.Errorf("the form has a daemon:\n%s", box)
	}
	if m = pressKeys(t, m, "tab"); m.draftUI.field != cfUser {
		t.Errorf("tab from the host went to field %d, want the username", m.draftUI.field)
	}
}

// TestCredFormDaemonOfTheScreen: with no app or host selected the form starts on the daemon
// of the selected row, or on the one on screen.
func TestCredFormDaemonOfTheScreen(t *testing.T) {
	row := multiModel(t, 120, 32, false)
	// A daemon has a row of its own only with two hosts.
	testBackend(row).Hosts = append(testBackend(row).Hosts, model.HostPill{Name: "seashore/attic", Transport: "ssh"})
	row = onSidebar(mustUpdate(t, row, tickMsg(goldenNow)))
	for i, r := range row.sidebarRows() {
		if r.kind == rowDaemon && r.daemon == "seashore" {
			row.cursor = i
			row.anchorCursor()
		}
	}
	if r := row.rowAt(row.clampedCursor()); r == nil || r.kind != rowDaemon {
		t.Fatalf("the cursor is on %+v, want the daemon's row", r)
	}
	screen := mustClickHit(t, multiModel(t, 120, 32, false), "chip:host:seashore")
	screen = pressKeys(t, screen, "/", "zzz", "enter")
	screen.curRow = sideRow{} // the filter left no row
	if screen.screen != "seashore" || screen.selectedHost() != "" {
		t.Fatalf("screen %q, host %q; want seashore and none", screen.screen, screen.selectedHost())
	}
	for name, m := range map[string]Model{"row": row, "screen": screen} {
		if got := m.selectedDaemon(); got != "seashore" {
			t.Errorf("%s: the selected daemon is %q, want seashore", name, got)
		}
		if m = pressKeys(t, m, "C", "a"); m.draftUI.cf[cfDaemon] != "seashore" {
			t.Errorf("%s: the form starts on %q, want seashore", name, m.draftUI.cf[cfDaemon])
		}
	}
}
