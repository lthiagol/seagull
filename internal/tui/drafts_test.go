package tui

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// draftModel is the golden model with the draft ledger, and the draft
// selected (four moves down the sidebar) with its detail read.
func draftModel(t *testing.T) Model {
	t.Helper()
	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "down", "down")
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// lastDraftCall is the last write the fake backend recorded: the reads a
// refresh makes after an operation ("detail …") are skipped.
func lastDraftCall(t *testing.T, m Model) string {
	t.Helper()
	calls := testBackend(m).DraftCalls
	for i := len(calls) - 1; i >= 0; i-- {
		if !strings.HasPrefix(calls[i], "detail ") {
			return calls[i]
		}
	}
	return ""
}

func TestDraftSidebarGroup(t *testing.T) {
	m := draftModel(t)
	var kinds []rowKind
	for _, r := range m.sidebarRows() {
		if r.host == "demo" {
			kinds = append(kinds, r.kind)
		}
	}
	// host, blog, shop, the DRAFTS head, then the draft.
	want := []rowKind{rowHost, rowApp, rowApp, rowDraftHead, rowDraft}
	if len(kinds) != len(want) {
		t.Fatalf("demo rows = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("demo rows = %v, want %v", kinds, want)
		}
	}
	if got := m.selectedApp(); got != "ledger" {
		t.Fatalf("selected = %q, want ledger", got)
	}
	for _, a := range m.hostApps("demo") {
		if a.App == "ledger" {
			t.Fatal("a draft is listed among the host's apps")
		}
	}
	if _, n := m.appCounts(); n != 3 {
		t.Fatalf("%d apps, want 3 (drafts are not apps in the header)", n)
	}
}

func TestDraftNewNeedsNameThenCreates(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('n'))
	if m.draftUI == nil || m.draftUI.kind != dkNew {
		t.Fatal("n did not open the new draft form")
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err == "" {
		t.Fatal("an empty name must keep the form open with a refusal")
	}
	m = typeText(t, m, "shop-2")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatal("create did not close the form")
	}
	found := false
	for _, d := range testBackend(m).Drafts {
		if d.Name == "shop-2" && d.Host == "demo" {
			found = true
		}
	}
	if !found {
		t.Fatal("the new draft is not on host demo")
	}
}

// TestDraftSealInOneStep: S shows the changes with the message's field under them; the
// letters that are keys elsewhere are typed, and enter seals with the preview's token.
func TestDraftSealInOneStep(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('S'))
	if m.draftUI == nil || m.draftUI.kind != dkSealPreview || m.draftUI.preview.Token == "" {
		t.Fatalf("S did not open the preview with a token: %+v", m.draftUI)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err == "" || strings.HasPrefix(lastDraftCall(t, m), "seal") {
		t.Fatalf("enter with no message: %+v, last call %q", m.draftUI, lastDraftCall(t, m))
	}
	m = typeText(t, m, "quick jcks")
	box := stripANSI(m.View().Content)
	if !strings.Contains(box, "+    image: nginx:1.28") || !strings.Contains(box, "message     quick jcks▏") {
		t.Fatalf("the diff and the message are not on one step:\n%s", box)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatal("seal did not close the modal")
	}
	if got := lastDraftCall(t, m); got != "preview ledger" && got != "seal ledger quick jcks" {
		t.Fatalf("last draft call = %q", got)
	}
	if !slices.Contains(testBackend(m).DraftCalls, "seal ledger quick jcks") {
		t.Fatalf("calls %q", testBackend(m).DraftCalls)
	}
	// esc leaves without a seal, from the same step.
	m = typeText(t, pressKeys(t, draftModel(t), "S"), "no")
	if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape}); m.draftUI != nil || slices.Contains(testBackend(m).DraftCalls, "seal ledger no") {
		t.Fatalf("esc: %+v, calls %q", m.draftUI, testBackend(m).DraftCalls)
	}
}

func TestDraftSealRefusedWhenPreviewFails(t *testing.T) {
	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	testBackend(m).Preview = model.SealPreview{Error: "compose.yaml: services.web.image is required"}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "down", "down", "S", "enter")
	if m.draftUI == nil || m.draftUI.sealOpen() || strings.Contains(stripANSI(m.View().Content), "message ") {
		t.Fatal("a failing preview must not take a message")
	}
	if strings.HasPrefix(lastDraftCall(t, m), "seal") {
		t.Fatalf("a failing preview sealed: %q", lastDraftCall(t, m))
	}
}

// An older daemon's error may quote a value of the draft's files: the dialog masks it,
// as the draft's page does.
func TestDraftSealMasksTheError(t *testing.T) {
	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	testBackend(m).Preview = model.SealPreview{Error: "compose.yaml: bad variable ${PW:-hunter2"}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "down", "down", "S")
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "cannot seal: compose.yaml: bad variable ${PW:***") || strings.Contains(view, "hunter2") {
		t.Errorf("want the error without its value:\n%s", view)
	}
}

func TestDraftRollbackPicksSealThenConfirms(t *testing.T) {
	m := draftModel(t)
	m = pressKeys(t, m, "R", "enter", "y")
	want := "rollback ledger 4f1c2a9e8b7d6c5b4a3928170615243c2d1e0f9a"
	if got := lastDraftCall(t, m); got != want {
		t.Fatalf("last draft call = %q, want %q", got, want)
	}
}

func TestDraftDiscardNeedsExactName(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('D'))
	m = typeText(t, m, "led")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err == "" {
		t.Fatal("a wrong name must keep the prompt open")
	}
	if strings.HasPrefix(lastDraftCall(t, m), "discard") {
		t.Fatal("discard ran with a wrong name")
	}
	for range 3 {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	m = typeText(t, m, "ledger")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := lastDraftCall(t, m); got != "discard ledger" {
		t.Fatalf("last draft call = %q", got)
	}
	if len(testBackend(m).Drafts) != 0 {
		t.Fatal("discard left the draft in the list")
	}
}

func TestEditorCommandHonoursVisualThenEditor(t *testing.T) {
	t.Setenv("VISUAL", "code --wait")
	t.Setenv("EDITOR", "vim")
	if got := editorCommand(); len(got) != 2 || got[0] != "code" || got[1] != "--wait" {
		t.Fatalf("VISUAL: got %q", got)
	}
	t.Setenv("VISUAL", "")
	if got := editorCommand(); len(got) != 1 || got[0] != "vim" {
		t.Fatalf("EDITOR: got %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := editorCommand(); len(got) != 1 || got[0] != "vi" {
		t.Fatalf("fallback: got %q", got)
	}
}

// fakeEditor is a script that appends a line to the file it is given, so the
// test drives the same argv the TUI builds, with a real temp file.
func fakeEditor(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "editor.sh")
	body := "#!/bin/sh\necho '# edited by the test' >> \"$1\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestDraftEditWritesBackWithVersion(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", fakeEditor(t))
	m := draftModel(t)
	b := testBackend(m)
	b.DraftFiles = map[string]model.DraftFile{"ledger compose.yaml": {Path: "compose.yaml", Content: "services: {}\n", Version: "v1"}}

	// e, then the file: the fetch lands a temp file with the content.
	m = pressKeys(t, m, "e")
	if m.draftUI == nil || m.draftUI.kind != dkEditPick {
		t.Fatal("e did not list the draft's files")
	}
	ready := m.draftEditFetch("ledger", "compose.yaml")().(draftEditReadyMsg)
	if ready.err != nil {
		t.Fatal(ready.err)
	}
	info, err := os.Stat(ready.tmp)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("temp file mode = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	// The editor runs (argv from editorCommand, as the TUI runs it).
	argv := editorCommand()
	if out, err := exec.Command(argv[0], append(argv[1:], ready.tmp)...).CombinedOutput(); err != nil {
		t.Fatalf("editor: %v %s", err, out)
	}
	m = mustUpdate(t, m, draftEditDoneMsg{name: ready.name, path: ready.path, version: ready.version, orig: ready.orig, tmp: ready.tmp})
	if _, err := os.Stat(ready.tmp); !os.IsNotExist(err) {
		t.Fatal("the temp file was not removed")
	}
	if got := b.DraftFiles["ledger compose.yaml"]; !strings.Contains(got.Content, "edited by the test") || got.Version == "v1" {
		t.Fatalf("file after save = %+v", got)
	}
}

// TestDraftEditNotSavedIsKept: an edit that was not written back stays in its temp file,
// and the toast, the operation and the last message say where.
func TestDraftEditNotSavedIsKept(t *testing.T) {
	for _, c := range []struct {
		name, edit string
		exit, call error
		why        string
	}{
		{name: "stale version", edit: "y", why: "ledger: file changed, reopen"},
		{name: "daemon away", edit: "y", call: errors.New("no answer"), why: "ledger: no answer"},
		{name: "masked error", edit: "y", call: errors.New("bad ${KEY:-hunter2} here"), why: "ledger: bad ${KEY:" + maskedValue},
		{name: "not UTF-8", edit: "caf\xe9", why: "ledger: compose.yaml is not UTF-8 text"},
		{name: "editor failed", edit: "y", exit: errors.New("exit status 1"), why: "editor: exit status 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			m := draftModel(t)
			b := testBackend(m)
			b.DraftFiles = map[string]model.DraftFile{"ledger compose.yaml": {Path: "compose.yaml", Content: "x", Version: "v2"}}
			b.Err = c.call
			tmp, err := writeTemp("compose.yaml", c.edit)
			if err != nil {
				t.Fatal(err)
			}
			m = mustUpdate(t, m, draftEditDoneMsg{name: "ledger", path: "compose.yaml", version: "v1", orig: "x", tmp: tmp, err: c.exit})
			if got, err := os.ReadFile(tmp); err != nil || string(got) != c.edit {
				t.Errorf("the edit = %q, %v; want %q", got, err, c.edit)
			}
			if got := b.DraftFiles["ledger compose.yaml"].Content; got != "x" {
				t.Errorf("the draft's file = %q, want it as it was", got)
			}
			want := c.why + " · your edit is in " + tmp
			if len(m.toasts) != 1 || m.toasts[0].ok || m.toasts[0].detail != want {
				t.Errorf("toasts %+v, want one that failed: %q", m.toasts, want)
			}
			if op := m.ops[len(m.ops)-1]; op.state != opFailed || op.text != want {
				t.Errorf("operation %+v, want failed: %q", op, want)
			}
			if m.draftUI == nil || m.draftUI.kind != dkMessage || m.draftUI.text != "✗ "+want {
				t.Errorf("dialog %+v, want %q", m.draftUI, want)
			}
		})
	}
}

// TestDraftEditUnchangedLeavesNoFile: with nothing to keep the temp file goes, also when
// the editor failed.
func TestDraftEditUnchangedLeavesNoFile(t *testing.T) {
	for want, exit := range map[string]error{"no changes to compose.yaml": nil, "✗ editor: exit status 1": errors.New("exit status 1")} {
		m := draftModel(t)
		tmp, err := writeTemp("compose.yaml", "x")
		if err != nil {
			t.Fatal(err)
		}
		m = mustUpdate(t, m, draftEditDoneMsg{name: "ledger", path: "compose.yaml", version: "v1", orig: "x", tmp: tmp, err: exit})
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Errorf("%s: the temp file is still there: %v", want, err)
		}
		if m.openMessage(); m.draftUI == nil || m.draftUI.text != want || len(m.ops) != 0 {
			t.Errorf("message %+v, operations %+v; want %q and none", m.draftUI, m.ops, want)
		}
	}
}

// TestWriteTempPlainName: the temp file's name reads the same in a message.
func TestWriteTempPlainName(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for path, end := range map[string]string{"web/a  *`b.yaml": "-a____b.yaml", strings.Repeat("n", 250) + ".conf": "-" + strings.Repeat("n", 59) + ".conf"} {
		tmp, err := writeTemp(path, "x")
		if err != nil || !strings.HasSuffix(tmp, end) {
			t.Errorf("writeTemp(%q) = %q, %v; want it to end in %q", path, tmp, err, end)
		}
	}
}

// TestRollbackSaysWhatIsLost: the question names the files changed since the last seal, as
// many as fit, and says when they are not known.
func TestRollbackSaysWhatIsLost(t *testing.T) {
	changes := func(paths ...string) (out []model.DraftChange) {
		for _, p := range paths {
			out = append(out, model.DraftChange{Path: p, Kind: "changed"})
		}
		return out
	}
	const all = "file changed since the last seal, and these changes are lost: "
	for _, c := range []struct {
		name    string
		pending []model.DraftChange
		known   bool
		want    string
	}{
		{"none", nil, true, ""},
		{"not known", nil, false, "What changed since the last seal is not known. Any such change is lost."},
		{"one", changes("compose.yaml"), true, "1 " + all + "compose.yaml"},
		{"fit", changes("aaaa", "bbbb", "cccc"), true, "3 " + strings.Replace(all, "file", "files", 1) + "aaaa, bbbb, cccc"},
		{"too many", changes("aaaa", "bbbb", "cccc", "dddd", "eeee"), true, "5 " + strings.Replace(all, "file", "files", 1) + "aaaa, bbbb, cccc and 2 more"},
		{"long", changes("a-very-long-name-of-a-file"), true, "1 " + all + "a-very-long-name-o…"},
	} {
		m := uiModel(t, 120, 32, draftUI{kind: dkRollbackConfirm, draft: "ledger", seal: "4f1c2a9e"})
		st := m.draftState("ledger")
		st.det.Pending, st.loaded = c.pending, true
		st.diffDue = false
		st.diffKey = draftDiffKey(st.det)
		st.setDiff(model.SealPreview{Token: "t", Changes: c.pending}, goldenNow)
		st.diffDue = !c.known
		if got := m.rollbackLoss("ledger", 19); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		d, _ := m.dialog()
		lost := strings.Contains(strings.Join(boxLines(t, m), " "), "lost")
		if d.danger != (c.want != "") || lost != (c.want != "") {
			t.Errorf("%s: danger %v, says lost %v; want both %v", c.name, d.danger, lost, c.want != "")
		}
	}

	m := draftModel(t)
	m.draftUI = &draftUI{kind: dkRollbackConfirm, draft: "ledger", seal: "4f1c2a9e"}
	want := []string{"Restores the folder to seal 4f1c2a9. Files only: nothing deploys", "until you seal again.",
		"2 files changed since the last seal, and these changes are lost:", "compose.yaml, web/index.html", "y roll it back   esc keep the files"}
	if got := boxLines(t, m); !slices.Equal(got, want) {
		t.Errorf("box %q\nwant %q", got, want)
	}
	warn := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Warn).Render("compose.yaml, web/index.html")
	if d, _ := m.dialog(); !strings.Contains(strings.Join(d.body.b.lines, "\n"), warn) {
		t.Error("the files that are lost are not in the warning colour")
	}
}

func TestDraftAutoSyncKeyTurnsOnAfterYes(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('A'))
	if m.draftUI == nil || m.draftUI.kind != dkAutoSyncOn {
		t.Fatalf("A did not ask before turning auto-sync on: %+v", m.draftUI)
	}
	if strings.HasPrefix(lastDraftCall(t, m), "autosync") {
		t.Fatal("auto-sync changed before the y/n")
	}
	m = key(t, m, runeKey('n'))
	if m.draftUI != nil || strings.HasPrefix(lastDraftCall(t, m), "autosync") {
		t.Fatal("n did not leave auto-sync alone")
	}
	m = key(t, m, runeKey('A'))
	m = key(t, m, runeKey('y'))
	if got := lastDraftCall(t, m); got != "autosync ledger true" {
		t.Fatalf("last draft call = %q, want autosync on", got)
	}
	if !m.draftInfoOrZero("ledger").AutoSync {
		t.Fatal("the draft list does not show auto-sync on")
	}
	// Turning it off is at once: no prompt.
	m = key(t, m, runeKey('A'))
	if m.draftUI != nil {
		t.Fatal("turning auto-sync off asked for a confirmation")
	}
	if got := lastDraftCall(t, m); got != "autosync ledger false" {
		t.Fatalf("last draft call = %q, want autosync off", got)
	}
}

// TestDraftAutoSyncConfirmShowsItsText: the draft's on confirm says what it
// turns on; its box was blank before the confirm had its own case.
func TestDraftAutoSyncConfirmShowsItsText(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('A'))
	if view := stripANSI(m.View().Content); !strings.Contains(view, "─ Turn on auto-sync for "+m.selectedDraft()+" on demo? ─") || !strings.Contains(view, "Every seal of this draft then deploys on the next pass, with no") {
		t.Fatalf("the draft's auto-sync confirm does not say what it turns on:\n%s", view)
	}
}

func TestDraftSealPreviewShowsDiffAndScrolls(t *testing.T) {
	m := draftModel(t)
	testBackend(m).Preview = model.SealPreview{Token: "tok",
		Changes: []model.DraftChange{{Path: "notes.txt", Kind: "changed"}},
		Diffs:   []model.DraftDiff{{Path: "notes.txt", Kind: "changed", Text: strings.TrimSuffix(strings.Repeat("+line\n", 30), "\n")}},
	}
	m = key(t, m, runeKey('S'))
	if m.draftUI == nil || m.draftUI.kind != dkSealPreview {
		t.Fatal("S did not open the preview")
	}
	d, _ := m.dialog()
	mb, _, window := m.dialogRows(d)
	rows := len(mb.b.lines)
	if want := fmt.Sprintf(" 1-%d/%d ─╯", window, rows); window >= rows || !strings.Contains(stripANSI(m.View().Content), want) {
		t.Fatalf("the preview does not say %q", want)
	}
	for i := 0; i < 100; i++ {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if got, want := m.dlg.off, rows-window; got != want {
		t.Fatalf("scroll = %d, want it stopped at %d", got, want)
	}
	if want := fmt.Sprintf("%d-%d/%d ─╯", rows-window+1, rows, rows); !strings.Contains(stripANSI(m.View().Content), want) {
		t.Errorf("scrolled to its end, the preview does not say %q", want)
	}
	if !strings.Contains(stripANSI(m.View().Content), "pgup/pgdn scroll") {
		t.Error("the preview does not say it scrolls")
	}
	for i := 0; i < 100; i++ {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	}
	if !strings.Contains(stripANSI(m.View().Content), "changed  notes.txt") {
		t.Error("the preview does not show the change label")
	}
}

// draftInfoOrZero is the snapshot's entry of a draft, zero when absent.
func (m Model) draftInfoOrZero(name string) model.DraftInfo {
	info, _ := m.draftInfo(name)
	return info
}

// A publish walks the form, the typed-name confirm and the result: the apps:
// entry to paste is shown, and the draft is recorded as published.
func TestDraftPublishFormConfirmsThenShowsTheEntry(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('B'))
	if m.draftUI == nil || m.draftUI.kind != dkPublish || m.draftUI.form[pubBranch] != "main" {
		t.Fatalf("B opened %+v, want the publish form with branch main", m.draftUI)
	}
	m = typeText(t, m, "file:///srv/ledger.git")
	m, _ = m.handleDraftKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.kind != dkPublishConfirm {
		t.Fatalf("enter on the form = %+v, want the confirm step", m.draftUI)
	}
	m = typeText(t, m, "led")
	m, cmd := m.handleDraftKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err == "" || cmd != nil {
		t.Fatal("a wrong name must keep the confirm open and publish nothing")
	}
	for range 3 {
		m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	m = typeText(t, m, "ledger")
	m, cmd = m.handleDraftKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("the confirm with the name returned no publish")
	}
	m = mustUpdate(t, m, cmd())
	if m.draftUI == nil || m.draftUI.kind != dkPublishResult || m.draftUI.result == nil {
		t.Fatalf("after the publish = %+v, want the result", m.draftUI)
	}
	if !strings.Contains(m.draftUI.result.Snippet, "name: ledger") {
		t.Errorf("result snippet = %q", m.draftUI.result.Snippet)
	}
	if got := lastDraftCall(t, m); got != "publish ledger" {
		t.Errorf("last draft call = %q", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Error("enter on the result did not close it")
	}
}

// A handed-over draft is read-only in the TUI: its write keys open nothing.
func TestDraftHandedOverOpensNothing(t *testing.T) {
	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), true)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "down", "down")
	m = mustUpdate(t, m, tickMsg(goldenNow))
	for _, k := range []rune{'S', 'B', 'A', 'R', 'e'} {
		m = key(t, m, runeKey(k))
		if m.draftUI != nil {
			t.Errorf("key %q opened %+v on a handed-over draft", k, m.draftUI.kind)
		}
	}
}

// TestDraftFromAppFormCreatesAndListsClashes: F on an app opens the form
// for it, enter creates the draft from the app, and a draft with clashes
// opens the clash list.
func TestDraftFromAppFormCreatesAndListsClashes(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CreateClashes = goldenCreateClashes()
	m = pressKeys(t, m, "down", "F")
	if m.draftUI == nil || m.draftUI.kind != dkFromApp || m.draftUI.from != "blog" {
		t.Fatalf("F did not open the draft-from-app form for blog: %+v", m.draftUI)
	}
	if got := m.draftUI.text; got != "blog-draft" {
		t.Errorf("default name = %q, want blog-draft", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.kind != dkClashes || len(m.draftUI.clashes) != 3 {
		t.Fatalf("create with clashes did not open the clash list: %+v", m.draftUI)
	}
	var from *model.DraftFrom
	for _, d := range testBackend(m).Drafts {
		if d.Name == "blog-draft" {
			from = d.From
		}
	}
	if from == nil || from.App != "blog" {
		t.Fatalf("the draft does not record its app: %+v", from)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatal("enter did not close the clash list")
	}
}

// TestDraftFromAppNeedsAnApp: F does nothing on a draft.
func TestDraftFromAppNeedsAnApp(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('F'))
	if m.draftUI != nil {
		t.Fatalf("F on a draft opened %+v", m.draftUI)
	}
}

// TestDraftSealPreviewShowsClashes: a blocking clash is listed in the seal
// preview and says why the seal is refused.
func TestDraftSealPreviewShowsClashes(t *testing.T) {
	m := draftModel(t)
	testBackend(m).Preview = model.SealPreview{Error: "1 clash(es) block the seal: see CLASHES",
		Clashes: goldenCreateClashes()[:1]}
	m = key(t, m, runeKey('S'))
	m = mustUpdate(t, m, tickMsg(goldenNow))
	view := stripANSI(m.View().Content)
	for _, want := range []string{"CLASHES", "blocks the seal", "cannot seal"} {
		if !strings.Contains(view, want) {
			t.Errorf("seal preview lacks %q", want)
		}
	}
}

// sealClashModel is the golden's ledger draft at size w x h, with the seal
// preview of seven clashes (six blocking) open.
func sealClashModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	testBackend(m).Preview = goldenBlockedPreview()
	return pressKeys(t, m, "down", "down", "down", "down", "S")
}

// TestDraftSealPreviewListsThreeClashes: the seal preview lists three clashes
// a row each and counts the rest; c opens the whole list, and esc
// goes back to the preview where it was scrolled to.
func TestDraftSealPreviewListsThreeClashes(t *testing.T) {
	m := sealClashModel(t, 80, 24)
	if m.draftUI == nil || m.draftUI.kind != dkSealPreview {
		t.Fatalf("S did not open the seal preview: %+v", m.draftUI)
	}
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "+4 more: press c to list them all") {
		t.Errorf("preview does not count the clashes it leaves out:\n%s", view)
	}
	if strings.Contains(view, "port 8443") {
		t.Errorf("preview lists a clash past the third:\n%s", view)
	}
	m = key(t, m, kPgDown)
	at := m.dlg.off
	if at == 0 {
		t.Fatal("the preview fits: the test needs a longer one")
	}

	m = key(t, m, runeKey('c'))
	if m.draftUI == nil || m.draftUI.kind != dkClashes || !m.draftUI.fromSeal || len(m.draftUI.clashes) != 7 {
		t.Fatalf("c did not open the clash list: %+v", m.draftUI)
	}
	if view := stripANSI(m.View().Content); !strings.Contains(view, "─ Seal ledger · 6 clashes block it ─") {
		t.Errorf("clash list title missing:\n%s", view)
	}
	view = stripANSI(m.View().Content)
	if !strings.Contains(view, "external volume cache") {
		t.Errorf("clash list does not show the last clash:\n%s", view)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.draftUI == nil || m.draftUI.kind != dkSealPreview || m.dlg.off != at {
		t.Fatalf("esc did not go back to the seal preview at row %d: %+v at %d", at, m.draftUI, m.dlg.off)
	}
}

// TestDraftCreatedSaysClashCheckNotRun: a create whose clash check did not run
// opens the clash list with the reason, and never says nothing clashes.
func TestDraftCreatedSaysClashCheckNotRun(t *testing.T) {
	m := goldenModel(t, 120, 32)
	testBackend(m).CreateClashNote = "clash check not run: read secretEnv: open /etc/seagull/app.env: no such file"
	m = pressKeys(t, m, "down", "F")
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.kind != dkClashes || m.draftUI.note == "" {
		t.Fatalf("the create did not show why its clash check did not run: %+v", m.draftUI)
	}
	view := stripANSI(m.View().Content)
	if !strings.Contains(view, "clash check not run: read secretEnv") {
		t.Errorf("clash list lacks the reason:\n%s", view)
	}
	if strings.Contains(view, "nothing clashes") {
		t.Errorf("the create says nothing clashes:\n%s", view)
	}
}

// TestDraftReadOnlyOnShow: a tick reads the selected draft's detail only while no dialog,
// no Docker view and no "too small" is in its place; the first tick after that reads.
func TestDraftReadOnlyOnShow(t *testing.T) {
	size := func(w, h int) func(*testing.T, Model) Model {
		return func(t *testing.T, m Model) Model { return mustUpdate(t, m, tea.WindowSizeMsg{Width: w, Height: h}) }
	}
	press := func(k string) func(*testing.T, Model) Model {
		return func(t *testing.T, m Model) Model { return pressKeys(t, m, k) }
	}
	for name, c := range map[string]struct{ hide, show func(*testing.T, Model) Model }{
		"Docker view": {press("d"), press("d")},
		"Keys dialog": {press("?"), press("esc")},
		"too small":   {size(30, 10), size(120, 32)},
	} {
		m, now := draftModel(t), goldenNow
		m.now = func() time.Time { return now }
		reads := func() (n int) {
			for _, call := range testBackend(m).DraftCalls {
				if call == "detail ledger" {
					n++
				}
			}
			return n
		}
		tick := func() {
			now = now.Add(2 * draftStale)
			m = mustUpdate(t, m, tickMsg(now))
		}
		was := reads()
		if tick(); reads() != was+1 {
			t.Fatalf("%s: a tick on the draft's row made %d reads, want 1", name, reads()-was)
		}
		m = c.hide(t, m)
		tick()
		if tick(); reads() != was+1 {
			t.Errorf("%s: read %d times out of view", name, reads()-was-1)
		}
		m = c.show(t, m)
		if tick(); reads() != was+2 {
			t.Errorf("%s: %d reads back in view, want 1", name, reads()-was-1)
		}
	}
	// A dialog opened before the first read does not hold that one back.
	m := goldenModel(t, 120, 32)
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = pressKeys(t, m, "down", "down", "down", "down", "?")
	if m = mustUpdate(t, m, tickMsg(goldenNow)); !m.keymap || !m.draftKnown("ledger").loaded {
		t.Error("the page behind a dialog was not read")
	}
}

// TestRollbackQuestionKeepsReading: the question names the changes that it loses, so the
// draft is read again while it is open.
func TestRollbackQuestionKeepsReading(t *testing.T) {
	m, now := draftModel(t), goldenNow
	m.now = func() time.Time { return now }
	tick := func() {
		now = now.Add(2 * draftStale)
		m = mustUpdate(t, m, tickMsg(now))
	}
	tick()
	m.draftUI = &draftUI{kind: dkRollbackConfirm, draft: "ledger", seal: "4f1c2a9"}
	was := len(testBackend(m).DraftCalls)
	tick()
	if n := len(testBackend(m).DraftCalls); n != was+1 {
		t.Errorf("a tick under the rollback question made %d draft calls, want one read", n-was)
	}
}

// editFixture is the draft model with one file, its temp files in a folder of the test,
// and the cursor of the draft's page on the file.
func editFixture(t *testing.T) (m Model, tmpDir string) {
	t.Helper()
	tmpDir = t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	m = draftModel(t)
	testBackend(m).DraftFiles = map[string]model.DraftFile{"ledger compose.yaml": {Path: "compose.yaml", Content: "x", Version: "v1"}}
	return m, tmpDir
}

// filesIn is how many files dir has.
func filesIn(t *testing.T, dir string) int {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// TestDraftEditOneAtATime: while a file is read for the editor, e says so and reads
// nothing more. It works again once the read failed or the editor closed.
func TestDraftEditOneAtATime(t *testing.T) {
	m, _ := editFixture(t)
	fetch := m.draftEditFetch("ledger", "compose.yaml")
	if m.msg != "reading compose.yaml…" {
		t.Errorf("message %q, want the read", m.msg)
	}
	m.setMsg("", false)
	if cmd := m.draftPickEdit(); cmd != nil || m.draftUI != nil || m.msg != "reading compose.yaml…" {
		t.Errorf("a second e: command %v, dialog %+v, message %q", cmd != nil, m.draftUI, m.msg)
	}
	ready := fetch().(draftEditReadyMsg)
	m, cmd := m.draftMsg(ready)
	if cmd == nil || m.msg != "" {
		t.Fatalf("the read file did not start the editor: message %q", m.msg)
	}
	if m.draftPickEdit(); m.draftUI != nil {
		t.Errorf("e with the editor open: dialog %+v", m.draftUI)
	}
	m = mustUpdate(t, m, draftEditDoneMsg{name: "ledger", path: "compose.yaml", version: "v1", orig: "x", tmp: ready.tmp})
	if m.draftPickEdit(); m.draftUI == nil || m.draftUI.kind != dkEditPick {
		t.Errorf("e after the editor closed: dialog %+v, want the files", m.draftUI)
	}

	m, _ = editFixture(t)
	m.draftEditFetch("ledger", "compose.yaml")
	m = mustUpdate(t, m, draftEditReadyMsg{name: "ledger", path: "compose.yaml", err: errors.New("no answer")})
	if m.draftPickEdit(); m.draftUI == nil || m.draftUI.kind != dkEditPick {
		t.Errorf("e after a failed read: dialog %+v, want the files", m.draftUI)
	}
}

// TestDraftEditDroppedWhenBusyElsewhere: a file that was read after the user went on to
// something else opens no editor, says so and leaves no temp file.
func TestDraftEditDroppedWhenBusyElsewhere(t *testing.T) {
	for name, goOn := range map[string]func(Model) Model{
		"palette":     func(m Model) Model { return pressKeys(t, m, "ctrl+p") },
		"filter":      func(m Model) Model { return pressKeys(t, m, "/") },
		"another app": func(m Model) Model { return pressKeys(t, m, "up", "up") },
		"docker view": func(m Model) Model { return pressKeys(t, m, "d") },
	} {
		t.Run(name, func(t *testing.T) {
			m, dir := editFixture(t)
			fetch := m.draftEditFetch("ledger", "compose.yaml")
			m = goOn(m)
			ready := fetch()
			if n := filesIn(t, dir); n != 1 {
				t.Fatalf("%d temp files, want the one that was read", n)
			}
			m, cmd := m.draftMsg(ready)
			if cmd != nil {
				t.Error("the editor starts over what the user does now")
			}
			if n := filesIn(t, dir); n != 0 {
				t.Errorf("%d temp files are left", n)
			}
			if want := "compose.yaml was not opened, as you went on to something else: press e on it again"; m.msg != want {
				t.Errorf("message %q, want %q", m.msg, want)
			}
			if m.editing != "" {
				t.Errorf("still reading %q", m.editing)
			}
		})
	}
}

// TestKeptEdits: at the end the temp files that hold an edit are named, also one whose save
// has not ended. One with no edit is removed, and one that was saved is not named.
func TestKeptEdits(t *testing.T) {
	m, dir := editFixture(t)
	read := func() draftEditReadyMsg {
		return m.draftEditFetch("ledger", "compose.yaml")().(draftEditReadyMsg)
	}
	edit := func(msg draftEditReadyMsg, text string) draftEditDoneMsg {
		if err := os.WriteFile(msg.tmp, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return draftEditDoneMsg{name: msg.name, path: msg.path, version: msg.version, orig: msg.orig, tmp: msg.tmp}
	}
	unedited, running, saved := read(), read(), read()
	mustUpdate(t, m, edit(saved, "saved"))
	if _, save := m.editDone(edit(running, "running")); save == nil {
		t.Fatal("the edit is not saved")
	} // the TUI ends before the save runs
	if got := m.KeptEdits(); !slices.Equal(got, []string{running.tmp}) {
		t.Errorf("kept %q, want %q", got, running.tmp)
	}
	if _, err := os.Stat(unedited.tmp); !os.IsNotExist(err) || filesIn(t, dir) != 1 {
		t.Errorf("the file with no edit is still there (%v), or %d files are left", err, filesIn(t, dir))
	}
}

// TestSealPreviewLastLineBreak: a file whose only change is the line break at its end has
// no lines in the diff, and says what changed.
func TestSealPreviewLastLineBreak(t *testing.T) {
	const note = "only the line break at the end of the file changed"
	pv := model.SealPreview{
		Changes: []model.DraftChange{{Path: "a.txt", Kind: "changed"}, {Path: "empty.txt", Kind: "added"}},
		Diffs:   []model.DraftDiff{{Path: "a.txt", Kind: "changed"}, {Path: "empty.txt", Kind: "added"}},
	}
	want := []previewRow{{"~ changed  a.txt", 'c'}, {"  " + note, '@'}, {}, {"+ added    empty.txt", 'a'}}
	if got := diffRows(pv, diffLook{w: 80, indent: 2, gap: 1}); !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// TestDraftEditPickedIsMarked: a file chosen from the list is marked as being read, as one
// opened from the page is.
func TestDraftEditPickedIsMarked(t *testing.T) {
	m, _ := editFixture(t)
	m = pressKeys(t, m, "e")
	file := m.draftUI.items[m.draftUI.cur]
	upd, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m = upd.(Model); cmd == nil || m.draftUI != nil || m.editing != file || m.msg != "reading "+file+"…" {
		t.Errorf("after the choice of %s: dialog %+v, reading %q, message %q", file, m.draftUI, m.editing, m.msg)
	}
}
