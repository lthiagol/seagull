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

// addRecorder keeps the spec of each AddApp call; the fake keeps only the
// names of its calls.
type addRecorder struct {
	*fake.Backend
	specs []model.AppSpec
}

func (r *addRecorder) AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	r.specs = append(r.specs, spec)
	return r.Backend.AddApp(ctx, spec)
}

// recordAdds puts a recorder in front of the golden model's fake backend.
func recordAdds(m Model) (Model, *addRecorder) {
	rec := &addRecorder{Backend: testBackend(m)}
	m.backend = rec
	return m, rec
}

// fillAddForm types the ledger app into the add-app form (the host stays the
// one the form opened on) and leaves the cursor on secretEnv.
func fillAddForm(t *testing.T, m Model) Model {
	t.Helper()
	return pressKeys(t, m, "I", "ledger", "tab", "https://git.example/ledger.git", "tab", "main", "tab", "deploy", "tab", "tab", "LEDGER_TOKEN")
}

// lastToast is the newest toast's detail and whether it reports success.
func lastToast(t *testing.T, m Model) (string, bool) {
	t.Helper()
	if len(m.toasts) == 0 {
		t.Fatal("no toast")
	}
	last := m.toasts[len(m.toasts)-1]
	return last.detail, last.ok
}

func TestAddAppEmptyNameOrRepoNeverChecks(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = pressKeys(t, m, "I", "enter")
	if m.draftUI == nil || m.draftUI.err != "name the app" {
		t.Fatalf("enter with no name: form %+v, want the name asked for", m.draftUI)
	}
	m = pressKeys(t, m, "l", "enter")
	if m.draftUI == nil || !strings.Contains(m.draftUI.err, "repo URL") {
		t.Fatalf("enter with no repo: form %+v, want the repo asked for", m.draftUI)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 0 {
		t.Fatalf("backend calls = %v, want none", calls)
	}
}

func TestAddAppOpensOnTheSelectedAppsHost(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("gitea")
	m = pressKeys(t, m, "I")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.host != "seashore" {
		t.Fatalf("I on gitea (host seashore) opened %+v", m.draftUI)
	}
}

func TestAddAppChecksThenSavesTheExactSpec(t *testing.T) {
	m, rec := recordAdds(goldenModel(t, 120, 32))
	m = pressKeys(t, fillAddForm(t, m), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.chk == nil || !m.draftUI.chk.OK {
		t.Fatalf("enter on a passing check: ui %+v, want the checked screen", m.draftUI)
	}
	if calls := rec.AppCalls; len(calls) != 1 || calls[0] != "check ledger" {
		t.Fatalf("calls = %v, want one check", calls)
	}

	// The checked form saves on enter, with no name typed.
	m = pressKeys(t, waited(m, settlePause), "enter")

	want := model.AppSpec{Name: "ledger", Repo: "https://git.example/ledger.git", Ref: "main", Path: "deploy",
		Host: "demo", SecretEnv: "LEDGER_TOKEN"}
	if len(rec.specs) != 1 || rec.specs[0] != want {
		t.Fatalf("AddApp calls = %+v, want once with %+v", rec.specs, want)
	}
	if m.draftUI != nil {
		t.Fatalf("a saved app left the form open: %+v", m.draftUI)
	}
	if detail, ok := lastToast(t, m); detail != "added ledger (autoSync off)" || !ok {
		t.Fatalf("toast = %q ok=%v, want the added toast", detail, ok)
	}
	if calls := rec.AppCalls; len(calls) != 2 || calls[1] != "add ledger" {
		t.Fatalf("calls = %v, want check then add", calls)
	}
	if !hasApp(rec.Backend, "ledger") {
		t.Fatal("the saved app is not in the snapshot")
	}
}

// TestAddAppRefusedStaysOnTheForm: a refused check shows under the form, enter checks
// again and nothing is saved.
func TestAddAppRefusedStaysOnTheForm(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).AppCheck = &model.AppCheck{OK: false, Problems: []string{"container name shop-db-1 is taken"}}
	m = pressKeys(t, fillAddForm(t, m), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.chk == nil || m.draftUI.chk.OK {
		t.Fatalf("a refused check: ui %+v, want the form with it", m.draftUI)
	}
	if m.draftUI.field != afSecret {
		t.Errorf("a problem of no field moved the focus to %d", m.draftUI.field)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"─ Add app · 1 thing to fix ─", "│  name        ledger", "✗ container name shop-db-1 is taken", "enter check again   esc cancel"} {
		if !strings.Contains(view, want) {
			t.Errorf("the refused form misses %q:\n%s", want, view)
		}
	}
	m = pressKeys(t, waited(m, settlePause), "enter")
	if calls := testBackend(m).AppCalls; fmt.Sprint(calls) != "[check ledger check ledger]" {
		t.Fatalf("enter on a refused check: calls %v, want a second check", calls)
	}
}

// TestAddAppNotesRenderAsBullets: each note is a bullet row on the checked
// screen, passed or refused.
func TestAddAppNotesRenderAsBullets(t *testing.T) {
	const note = "project ledger is already running on demo: adding adopts it"
	for _, chk := range []model.AppCheck{
		{OK: true, Notes: []string{note}},
		{OK: false, Problems: []string{"container name shop-db-1 is taken"}, Notes: []string{note}},
	} {
		m := goldenModel(t, 120, 32)
		testBackend(m).AppCheck = &chk
		m = pressKeys(t, fillAddForm(t, m), "enter")
		if view := stripANSI(m.View().Content); !strings.Contains(view, "· "+note) {
			t.Errorf("OK=%v: the note is not a bullet row:\n%s", chk.OK, view)
		}
	}
}

func TestAddAppCheckErrorKeepsTheForm(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).Err = errors.New("ssh: no route to host")
	m = pressKeys(t, fillAddForm(t, m), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.af[afName] != "ledger" {
		t.Fatalf("a failed check: ui %+v, want the form with its fields", m.draftUI)
	}
	if !strings.Contains(m.draftUI.err, "no route to host") {
		t.Fatalf("err = %q, want the check's error", m.draftUI.err)
	}
	if detail, ok := lastToast(t, m); ok || !strings.Contains(detail, "no route") {
		t.Fatalf("toast = %q ok=%v, want the failed check", detail, ok)
	}
}

func TestAddAppEscGoesBackKeepingFields(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = pressKeys(t, fillAddForm(t, m), "enter", "esc")
	ui := m.draftUI
	if ui == nil || ui.kind != dkAppForm || ui.chk != nil {
		t.Fatalf("esc on the checked screen: ui %+v, want the form with nothing checked", ui)
	}
	if ui.af[afName] != "ledger" || ui.af[afRepo] != "https://git.example/ledger.git" || ui.af[afSecret] != "LEDGER_TOKEN" || ui.host != "demo" {
		t.Fatalf("the form lost its fields: %+v", ui)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI != nil {
		t.Fatalf("esc on the form left it open: %+v", m.draftUI)
	}
}

func TestAddAppIgnoresKeysWhileChecking(t *testing.T) {
	m := fillAddForm(t, goldenModel(t, 120, 32))
	m.draftUI.loading = true
	m = pressKeys(t, m, "enter", "x")
	if m.draftUI == nil || !m.draftUI.loading || m.draftUI.af[afSecret] != "LEDGER_TOKEN" {
		t.Fatalf("keys during a check: ui %+v, want it unchanged", m.draftUI)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 0 {
		t.Fatalf("calls during a check = %v, want none", calls)
	}
}

// TestAddAppEscDuringCheckDropsTheLateReply: esc closes the form while the
// check runs; the check's reply then closes its toast and reopens nothing.
func TestAddAppEscDuringCheckDropsTheLateReply(t *testing.T) {
	m := fillAddForm(t, goldenModel(t, 120, 32))
	upd, check := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if check == nil || m.draftUI == nil || !m.draftUI.loading {
		t.Fatalf("enter did not start a check: ui %+v", m.draftUI)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.draftUI != nil {
		t.Fatalf("esc during a check left the form open: %+v", m.draftUI)
	}
	m = mustUpdate(t, m, check())
	if m.draftUI != nil {
		t.Fatalf("the late check reply reopened the modal: %+v", m.draftUI)
	}
	if detail, ok := lastToast(t, m); detail != "checked ledger: ok" || !ok {
		t.Fatalf("toast = %q ok=%v, want the check's toast", detail, ok)
	}
}

// TestAddAppEscDuringSaveDropsTheLateReply: esc closes the checked screen
// while the save runs; the save's reply then toasts and reopens nothing.
func TestAddAppEscDuringSaveDropsTheLateReply(t *testing.T) {
	m, rec := recordAdds(goldenModel(t, 120, 32))
	m = pressKeys(t, fillAddForm(t, m), "enter")
	upd, save := waited(m, settlePause).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = upd.(Model)
	if save == nil || m.draftUI == nil || !m.draftUI.loading {
		t.Fatalf("enter did not start the save: ui %+v", m.draftUI)
	}
	if keys := fmt.Sprint(m.draftKeys()); !strings.Contains(keys, "the save still runs") || strings.Contains(keys, "enter") {
		t.Fatalf("footer while saving = %s, want only esc saying the save still runs", keys)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.draftUI != nil {
		t.Fatalf("esc during the save left the modal open: %+v", m.draftUI)
	}
	m = mustUpdate(t, m, save())
	if m.draftUI != nil {
		t.Fatalf("the late save reply reopened the modal: %+v", m.draftUI)
	}
	if len(rec.specs) != 1 {
		t.Fatalf("adds = %d, want the save to run once", len(rec.specs))
	}
	if detail, ok := lastToast(t, m); detail != "added ledger (autoSync off)" || !ok {
		t.Fatalf("toast = %q ok=%v, want the added toast", detail, ok)
	}
}

// noCheckRefusal is a backend whose AddApp refuses with an error and no check,
// as the remote client sees a refused save over the socket.
type noCheckRefusal struct{ *fake.Backend }

func (noCheckRefusal) AddApp(context.Context, model.AppSpec) (model.AppCheck, error) {
	return model.AppCheck{}, errors.New("port 8080 is published by shop-web-1 on demo")
}

// TestAddAppSaveRefusedWithNoCheckTurnsTheScreenRefused: the refusal's error
// becomes the ✗ problem and the form reads as refused.
func TestAddAppSaveRefusedWithNoCheckTurnsTheScreenRefused(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.backend = noCheckRefusal{testBackend(m)}
	m = pressKeys(t, waited(pressKeys(t, fillAddForm(t, m), "enter"), settlePause), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.chk == nil || m.draftUI.chk.OK {
		t.Fatalf("a refused save: ui %+v, want the checked screen refused", m.draftUI)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"✗ port 8080 is published by shop-web-1 on demo", "enter check again"} {
		if !strings.Contains(view, want) {
			t.Errorf("refused save misses %q:\n%s", want, view)
		}
	}
}

// checkedRefusal is a backend whose check passes but whose save refuses with
// the full check, as the remote client returns a refused save over the socket.
type checkedRefusal struct{ *fake.Backend }

func (checkedRefusal) AddApp(context.Context, model.AppSpec) (model.AppCheck, error) {
	chk := model.AppCheck{OK: false, Revision: "9f2c4ab1e0d7c3b5a8e6f4d2c1b0a9e8f7d6c5b4",
		Services: []string{"web", "db"}, Notes: []string{"project ledger is already running on demo: adding adopts it"},
		Clashes:  []string{"port 8080 is published by shop-web-1 on demo"},
		Problems: []string{"clash: port 8080 is published by shop-web-1 on demo", "container name shop-db-1 is taken on demo", "path is required"}}
	return chk, fmt.Errorf("%w: %s", model.ErrAppRefused, strings.Join(chk.Problems, "; "))
}

// TestAddAppSaveRefusedShowsTheWholeCheck: a refused save over the socket shows
// the check it returned, as the embedded path does: services, notes, every
// problem once, and no input line.
func TestAddAppSaveRefusedShowsTheWholeCheck(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.backend = checkedRefusal{testBackend(m)}
	m = pressKeys(t, waited(pressKeys(t, fillAddForm(t, m), "enter"), settlePause), "enter")
	if m.draftUI == nil || m.draftUI.kind != dkAppForm || m.draftUI.chk == nil || len(m.draftUI.chk.Problems) != 3 {
		t.Fatalf("a refused save: ui %+v, want the checked screen with the 3 problems", m.draftUI)
	}
	view := stripANSI(m.View().Content)
	for _, want := range []string{"2 services, web and db", "project ledger is already running on demo", "✗ container name shop-db-1 is taken on demo",
		"✗ path is required", "✗ port 8080 is published by shop-web-1 on demo", "enter check again"} {
		if !strings.Contains(view, want) {
			t.Errorf("refused save misses %q:\n%s", want, view)
		}
	}
	if n := strings.Count(view, "port 8080 is published"); n != 1 {
		t.Errorf("the clash is drawn %d times, want once:\n%s", n, view)
	}
	if strings.Contains(view, "refused: app refused") {
		t.Errorf("refused save shows the error text:\n%s", view)
	}
}

// TestAddAppEarlyRefusalShowsNoPassedStep: a refusal before the clone (a blank
// path) draws no ✓ row, since no later step ran.
func TestAddAppEarlyRefusalShowsNoPassedStep(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).AppCheck = &model.AppCheck{OK: false,
		Problems: []string{"path is required: the compose file inside the repo, e.g. docker-compose.yml"}}
	m = pressKeys(t, m, append(append([]string{}, goldenAddNoPathKeys...), "enter")...)
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "✗ path is required") {
		t.Errorf("early refusal misses its problem:\n%s", view)
	}
	if strings.Contains(view, "✓") {
		t.Errorf("early refusal draws a ✓ row for a step that never ran:\n%s", view)
	}
}

// TestAddAppBlockingClashIsListedOnce: the server's blocking clash comes as
// both a clash and a "clash: " problem; it is drawn once, as ✗. A clash with no
// such problem is a bullet that says it does not block.
func TestAddAppBlockingClashIsListedOnce(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).AppCheck = &model.AppCheck{OK: false,
		Clashes:  []string{"port 8080 is published by shop-web-1", "proxy is shared with app blog"},
		Problems: []string{"clash: port 8080 is published by shop-web-1"}}
	m = pressKeys(t, fillAddForm(t, m), "enter")
	view := stripANSI(m.View().Content)
	if n := strings.Count(view, "port 8080 is published by shop-web-1"); n != 1 {
		t.Errorf("the blocking clash is drawn %d times, want once:\n%s", n, view)
	}
	if !strings.Contains(view, "✗ port 8080 is published by shop-web-1") {
		t.Errorf("the blocking clash is not a ✗ row:\n%s", view)
	}
	if !strings.Contains(view, "· proxy is shared with app blog (does not block)") {
		t.Errorf("the non-blocking clash is not a bullet:\n%s", view)
	}
}

// TestAddAppCheckedScreenShowsServerTextVisible: the revision and the diff
// types are server text, shown with control characters escaped.
func TestAddAppCheckedScreenShowsServerTextVisible(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).AppCheck = &model.AppCheck{OK: true, Revision: "\x1b[2Jabcdef",
		Diff: &model.Diff{App: "ledger", Items: []model.DiffItem{{Service: "web", Type: model.DiffType("Create\x1b")}}}}
	m = pressKeys(t, fillAddForm(t, m), "enter")
	raw := m.View().Content
	if strings.Contains(raw, "\x1b[2J") {
		t.Errorf("a control sequence from the revision reached the screen")
	}
	view := stripANSI(raw)
	for _, want := range []string{`at \x1b[2Jabc`, `create\x1b web`} {
		if !strings.Contains(view, want) {
			t.Errorf("checked screen misses %q:\n%s", want, view)
		}
	}
}

// TestRemoveAppIsOfferedOnlyOnAnAppRow: Remove app is in the palette with an
// app selected, not on a host header.
func TestRemoveAppIsOfferedOnlyOnAnAppRow(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.focus = focusSidebar
	for i, r := range m.sidebarRows() {
		if r.kind == rowHost && r.host == "demo" {
			m.cursor = i
			break
		}
	}
	if paletteHas(m, "Remove from seagull") {
		t.Error("Remove app is offered on a host header")
	}
	m = pressKeys(t, m, "X")
	if m.draftUI != nil || len(testBackend(m).AppCalls) != 0 {
		t.Errorf("X on a host header: ui %+v, calls %v; want nothing", m.draftUI, testBackend(m).AppCalls)
	}
	m.selectApp("blog")
	if !paletteHas(m, "Remove from seagull") {
		t.Error("Remove app is not offered on a config app")
	}
}

// paletteHas is whether the palette lists an enabled item with this label.
func paletteHas(m Model, label string) bool {
	for _, it := range m.paletteItems() {
		if it.label == label {
			return true
		}
	}
	return false
}

func TestRemoveAppNeedsTheTypedName(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m = pressKeys(t, m, "down", "X")
	if m.draftUI == nil || m.draftUI.kind != dkAppRemove || m.draftUI.draft != "blog" {
		t.Fatalf("X on blog opened %+v, want the remove confirm", m.draftUI)
	}
	m = pressKeys(t, m, "b", "l", "o", "enter")
	if m.draftUI == nil || m.draftUI.err != "type blog exactly to remove it" {
		t.Fatalf("a short name: ui %+v", m.draftUI)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 0 {
		t.Fatalf("a short name called %v", calls)
	}
	m = pressKeys(t, m, "g", "enter")
	if m.draftUI != nil {
		t.Fatalf("the matching name left the confirm open: %+v", m.draftUI)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 1 || calls[0] != "rm blog" {
		t.Fatalf("calls = %v, want one removal", calls)
	}
	if hasApp(testBackend(m), "blog") {
		t.Fatal("the removed app is still in the snapshot")
	}
	if detail, ok := lastToast(t, m); detail != "removed blog" || !ok {
		t.Fatalf("toast = %q ok=%v, want removed blog", detail, ok)
	}
}

func TestRemoveAppOnADraftOrPreviewSaysWhereItGoes(t *testing.T) {
	m := draftModel(t)
	m = pressKeys(t, m, "X")
	if m.draftUI != nil || m.msg != "a draft is discarded with D" {
		t.Fatalf("X on a draft: modal %+v, msg %q", m.draftUI, m.msg)
	}

	m = goldenModel(t, 120, 32)
	goldenPreviewFixture(testBackend(m))
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "X")
	if m.draftUI != nil || m.msg != "a preview is discarded with D" {
		t.Fatalf("X on a preview: modal %+v, msg %q", m.draftUI, m.msg)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 0 {
		t.Fatalf("X on a preview called %v", calls)
	}
}

func TestAddAndRemoveAreInTheKeymapAndPalette(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.focus = focusSidebar
	m.selectApp("blog") // Remove app is offered on a config app row only
	for _, id := range []string{"app-add", "app-remove"} {
		found := false
		for _, s := range keymap {
			if s.id == id {
				found = true
				if s.desc == "" || s.title == "" {
					t.Errorf("%s: desc %q title %q; want both", id, s.desc, s.title)
				}
			}
		}
		if !found {
			t.Errorf("no shortcut %s", id)
		}
	}
	if s := m.shortcutFor("I"); s == nil || s.id != "app-add" {
		t.Errorf("I in the sidebar = %+v, want app-add", s)
	}
	labels := map[string]bool{}
	for _, it := range m.paletteItems() {
		labels[it.label] = true
	}
	if !labels["Add an app from a repo"] || !labels["Remove from seagull"] {
		t.Errorf("palette labels miss Add app or Remove app: %v", labels)
	}
}

// TestAddAndRemoveShowInTheKeymapOverlay: ? lists both keys with what they do.
func TestAddAndRemoveShowInTheKeymapOverlay(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 60), "?")
	view := stripANSI(m.View().Content)
	for _, want := range []string{"I", "add an app from a repo", "X", "remove from seagull"} {
		if !strings.Contains(view, want) {
			t.Errorf("Keys dialog misses %q", want)
		}
	}
}

// hasApp is whether the fake lists app in its snapshot.
func hasApp(b *fake.Backend, app string) bool {
	for _, a := range b.Apps {
		if a.App == app {
			return true
		}
	}
	return false
}

// TestAutoSyncOffIsAtOnceOnAConfigApp: A on a config app with autoSync on turns
// it off with no confirm, through SetApp; the toast names the setting.
func TestAutoSyncOffIsAtOnceOnAConfigApp(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog")
	m = pressKeys(t, m, "A")
	if m.draftUI != nil {
		t.Fatalf("A on blog (autoSync on) opened %+v, want no confirm", m.draftUI)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 1 || calls[0] != "set blog autosync=false" {
		t.Fatalf("calls = %v, want one autoSync off", calls)
	}
	if detail, ok := lastToast(t, m); detail != "autoSync off" || !ok {
		t.Fatalf("toast = %q ok=%v, want autoSync off", detail, ok)
	}
	if st, _ := m.statusOf("blog"); st == nil || st.AutoSync {
		t.Fatalf("blog's status after the call: %+v, want autoSync off", st)
	}
}

// TestAutoSyncOnAConfigAppAsksFirst: with autoSync off, A asks first. esc
// cancels with no call; enter or y turns it on through SetApp.
func TestAutoSyncOnAConfigAppAsksFirst(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("gitea")
	m = pressKeys(t, m, "A")
	if m.draftUI == nil || m.draftUI.kind != dkAppAutoSyncOn || m.draftUI.draft != "gitea" {
		t.Fatalf("A on gitea (autoSync off) opened %+v, want the on confirm", m.draftUI)
	}
	// The box wraps the sentence: its host is on the next line.
	if view := stripANSI(m.View().Content); !strings.Contains(view, "─ Turn on auto-sync for gitea on seashore? ─") || !strings.Contains(view, "seagull then applies every push to seashore.") {
		t.Fatalf("the confirm does not name the app and host:\n%s", view)
	}
	if calls := testBackend(m).AppCalls; len(calls) != 0 {
		t.Fatalf("A called %v before the confirm", calls)
	}
	m = pressKeys(t, m, "esc")
	if m.draftUI != nil || len(testBackend(m).AppCalls) != 0 {
		t.Fatalf("esc: ui %+v, calls %v; want the confirm closed and no call", m.draftUI, testBackend(m).AppCalls)
	}
	for _, confirm := range []string{"enter", "y"} {
		m := goldenModel(t, 120, 32)
		m.selectApp("gitea")
		m = pressKeys(t, m, "A", confirm)
		if calls := testBackend(m).AppCalls; len(calls) != 1 || calls[0] != "set gitea autosync=true" {
			t.Fatalf("%s: calls = %v, want one autoSync on", confirm, calls)
		}
		if detail, ok := lastToast(t, m); detail != "autoSync on" || !ok {
			t.Fatalf("%s: toast = %q ok=%v, want autoSync on", confirm, detail, ok)
		}
		if st, _ := m.statusOf("gitea"); st == nil || !st.AutoSync {
			t.Fatalf("%s: gitea's status after the call: %+v, want autoSync on", confirm, st)
		}
	}
}

// TestAutoSyncFailureToastsAndKeepsState: a refused SetApp toasts its error
// and the status keeps its autoSync.
func TestAutoSyncFailureToastsAndKeepsState(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).Err = errors.New("config is read-only")
	m.selectApp("blog")
	m = pressKeys(t, m, "A")
	if detail, ok := lastToast(t, m); ok || !strings.Contains(detail, "config is read-only") {
		t.Fatalf("toast = %q ok=%v, want the refusal", detail, ok)
	}
	if st, _ := m.statusOf("blog"); st == nil || !st.AutoSync {
		t.Fatalf("blog's status after a refusal: %+v, want autoSync still on", st)
	}
}

// TestAutoSyncKeyNeedsAnAppRow: A on a host header does nothing, and on a
// preview it says so with no call.
func TestAutoSyncKeyNeedsAnAppRow(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.focus = focusSidebar
	for i, r := range m.sidebarRows() {
		if r.kind == rowHost && r.host == "demo" {
			m.cursor = i
			break
		}
	}
	m = pressKeys(t, m, "A")
	if m.draftUI != nil || len(testBackend(m).AppCalls) != 0 {
		t.Fatalf("A on a host header: ui %+v, calls %v; want nothing", m.draftUI, testBackend(m).AppCalls)
	}

	p := previewModel(t)
	p = pressKeys(t, p, "A")
	if p.msg != "a preview has no auto-sync toggle" || p.draftUI != nil {
		t.Fatalf("A on a preview: msg %q, ui %+v; want the no-toggle message", p.msg, p.draftUI)
	}
	if calls := testBackend(p).AppCalls; len(calls) != 0 {
		t.Fatalf("A on a preview called %v", calls)
	}
}

// TestAutoSyncIsAPaletteItemOnAConfigApp: with no footer hint on config apps,
// the palette is where the toggle is found.
func TestAutoSyncIsAPaletteItemOnAConfigApp(t *testing.T) {
	m := goldenModel(t, 120, 32)
	m.selectApp("blog")
	if !paletteHas(m, "Turn auto-sync on or off") {
		t.Error("the palette misses Auto-sync on or off on a config app")
	}
}
