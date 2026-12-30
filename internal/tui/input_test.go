package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// TestPasteLineIsOneLine: pasted text is one line for a single-line field:
// newlines and tabs become spaces, other control characters are dropped.
func TestPasteLineIsOneLine(t *testing.T) {
	cases := map[string]string{
		"blog":       "blog",
		"a\nb":       "a b",
		"a\r\nb":     "a  b",
		"tab\there":  "tab here",
		"bell\x07!":  "bell!",
		"ok\x1b[2J ": "ok[2J ",
	}
	for in, want := range cases {
		if got := pasteLine(in); got != want {
			t.Errorf("pasteLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPasteFillsFilter: with the APPS filter focused, a paste lands in it.
func TestPasteFillsFilter(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, runeKey('/'))
	m = mustUpdate(t, m, tea.PasteMsg{Content: "blo\x07g"})
	if got := m.filter.Value(); got != "blog" {
		t.Fatalf("filter = %q, want blog", got)
	}
}

// TestPasteFillsFocusedFormField: the focused field of an open form takes the
// paste, and a typed-name confirmation still needs the exact name.
func TestPasteFillsFocusedFormField(t *testing.T) {
	m := draftModel(t)
	m = key(t, m, runeKey('n'))
	m = mustUpdate(t, m, tea.PasteMsg{Content: "ledger-2"})
	if m.draftUI == nil || m.draftUI.text != "ledger-2" {
		t.Fatalf("new draft name = %+v, want ledger-2", m.draftUI)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m = key(t, m, runeKey('D'))
	m = mustUpdate(t, m, tea.PasteMsg{Content: "ledge"})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.err == "" {
		t.Fatal("a pasted name that is not the draft's name must keep the confirm open")
	}
	m = mustUpdate(t, m, tea.PasteMsg{Content: "r"})
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatal("the exact pasted name did not confirm the discard")
	}
}

// TestPasteFillsPaletteAndComposeSearch: the palette query and the compose
// search take a paste too.
func TestPasteFillsPaletteAndComposeSearch(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, ctrlP)
	m = mustUpdate(t, m, tea.PasteMsg{Content: "blog"})
	if m.palette == nil || m.palette.query != "blog" {
		t.Fatalf("palette query = %+v, want blog", m.palette)
	}

	m = composeModel(t)
	m = key(t, m, runeKey('/'))
	m = mustUpdate(t, m, tea.PasteMsg{Content: "image"})
	if !m.cmpSearching || m.cmpQuery != "image" {
		t.Fatalf("compose search %v query %q, want searching image", m.cmpSearching, m.cmpQuery)
	}
}

// TestPasteIgnoredWithoutTextField: an overlay with no text field ignores a
// paste, and the screen under it keeps its state.
func TestPasteIgnoredWithoutTextField(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "?")
	m = mustUpdate(t, m, tea.PasteMsg{Content: "blog"})
	if !m.keymap || m.filter.Value() != "" {
		t.Fatalf("keymap %v filter %q: a paste reached a hidden field", m.keymap, m.filter.Value())
	}
}

// TestHostGoneKeepsFormsSafe: a form stores its host by name. When the list
// loses the host, the form shows the first host, refuses the create with a
// message, and the next enter creates on that host: no panic.
func TestHostGoneKeepsFormsSafe(t *testing.T) {
	m := typeText(t, pressKeys(t, goldenModel(t, 120, 32), "n"), "ledger-3")
	m = pressKeys(t, m, "tab", "right")
	if m.draftUI == nil || m.draftUI.host != "seashore" {
		t.Fatalf("new draft host = %+v, want seashore", m.draftUI)
	}
	backend := testBackend(m)
	backend.Hosts = backend.Hosts[:1]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	_ = m.View()

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || !strings.Contains(m.draftUI.err, "left the config") {
		t.Fatalf("create on a gone host: form %+v, want the form open with a refusal", m.draftUI)
	}
	if m.draftUI.host != "demo" {
		t.Errorf("form host = %q, want the first host demo", m.draftUI.host)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatal("the form did not create on the first host")
	}
	if d := lastDraft(m, "ledger-3"); d == nil || d.Host != "demo" {
		t.Fatalf("draft ledger-3 = %+v, want it on demo", d)
	}
}

// TestHostFollowsItsNameAcrossReorder: the chosen host is found by name, so a
// reordered list creates on the host the user picked, not the one now at its
// old position.
func TestHostFollowsItsNameAcrossReorder(t *testing.T) {
	m := typeText(t, pressKeys(t, goldenModel(t, 120, 32), "n"), "ledger-2")
	m = pressKeys(t, m, "tab", "right")
	backend := testBackend(m)
	backend.Hosts = []model.HostPill{backend.Hosts[1], backend.Hosts[0]}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatalf("create did not close the form: %+v", m.draftUI)
	}
	if d := lastDraft(m, "ledger-2"); d == nil || d.Host != "seashore" {
		t.Fatalf("draft ledger-2 = %+v, want it on seashore", d)
	}
}

// TestPreviewHostGoneKeepsFormSafe: the preview form has the same host rule.
func TestPreviewHostGoneKeepsFormSafe(t *testing.T) {
	m := typeText(t, pressKeys(t, goldenModel(t, 120, 32), "down", "W"), "feature")
	m = pressKeys(t, m, "tab", "tab", "right")
	if m.draftUI == nil || m.draftUI.kind != dkPreviewNew || m.draftUI.host != "seashore" {
		t.Fatalf("preview form = %+v, want host seashore", m.draftUI)
	}
	backend := testBackend(m)
	backend.Hosts = backend.Hosts[:1]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	_ = m.View()
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || !strings.Contains(m.draftUI.err, "left the config") {
		t.Fatalf("preview on a gone host: form %+v, want a refusal", m.draftUI)
	}
}

// lastDraft is the fake backend's draft called name, nil when there is none.
func lastDraft(m Model, name string) *model.DraftInfo {
	drafts := testBackend(m).Drafts
	for i := range drafts {
		if drafts[i].Name == name {
			return &drafts[i]
		}
	}
	return nil
}

// clashResult is a draft create that lands with clashes; its operation is
// started first, so the toast has an entry to name.
func clashResult(m *Model) draftCreatedMsg {
	op := m.startOp("create", "blog-draft")
	return draftCreatedMsg{op: op, from: "blog",
		info: model.DraftInfo{Name: "blog-draft", Clashes: goldenCreateClashes()}}
}

// TestClashResultWaitsForOpenForm: a clash list that lands while a form is
// open does not replace it. The form keeps its text; the list opens when the
// form closes, and the toast still says what happened.
func TestClashResultWaitsForOpenForm(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "F")
	m = typeText(t, m, "x")
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI == nil || m.draftUI.kind != dkFromApp || m.draftUI.text != "blog-draftx" {
		t.Fatalf("the form was replaced or lost its text: %+v", m.draftUI)
	}
	if m.pendingUI == nil || m.pendingUI.kind != dkClashes {
		t.Fatalf("the clash list was not held: pending %+v", m.pendingUI)
	}
	if len(m.toasts) == 0 || !strings.Contains(m.toasts[len(m.toasts)-1].detail, "clash") {
		t.Errorf("the toast does not say the draft has clashes: %+v", m.toasts)
	}

	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.draftUI == nil || m.draftUI.kind != dkClashes || m.pendingUI != nil {
		t.Fatalf("closing the form did not open the held list: draft %+v pending %+v", m.draftUI, m.pendingUI)
	}
}

// TestClashResultLeavesKeysWithVisibleOverlay: a clash list that lands under
// the keymap stays hidden. The keymap draws and takes the keys until it
// closes, then the list opens.
func TestClashResultLeavesKeysWithVisibleOverlay(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "?")
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.pendingUI == nil {
		t.Fatalf("the clash list opened over the keymap: draft %+v", m.draftUI)
	}
	if text := m.draw().text; !strings.Contains(text, "What works") {
		t.Fatal("the screen does not show the keymap it should")
	}
	m = key(t, m, runeKey('?'))
	if m.keymap {
		t.Fatal("? did not close the visible keymap")
	}
	if m.draftUI == nil || m.draftUI.kind != dkClashes {
		t.Fatalf("the held list did not open once the keymap closed: %+v", m.draftUI)
	}
}

// TestClashResultWaitsForEventModal: the event modal is an overlay too: esc
// closes it, the held list opens after.
func TestClashResultWaitsForEventModal(t *testing.T) {
	m := newTestModel(t)
	m.eventModal = &eventModalState{ev: model.Event{Summary: "x"}}
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.eventModal == nil {
		t.Fatalf("the list opened over the event modal: draft %+v", m.draftUI)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.eventModal != nil || m.draftUI == nil || m.draftUI.kind != dkClashes {
		t.Fatalf("esc did not close the modal and open the list: draft %+v", m.draftUI)
	}
}

// TestWheelOverDraftModalKeepsSidebar: the wheel over the draft modal moves
// nothing underneath it.
func TestWheelOverDraftModalKeepsSidebar(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 100, 30), "n")
	if m.draftUI == nil {
		t.Fatal("n did not open the draft form")
	}
	cursor, app := m.cursor, m.selectedApp()
	m = mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 50, Y: 15}))
	if m.cursor != cursor || m.selectedApp() != app || m.draftUI == nil {
		t.Errorf("wheel moved the sidebar (cursor %d→%d, app %q→%q) or closed the form",
			cursor, m.cursor, app, m.selectedApp())
	}
}

// TestMouseKeyTogglesWithMessage: m turns mouse reporting off and back on, and
// says so in the flash, as the palette's toggle does.
func TestMouseKeyTogglesWithMessage(t *testing.T) {
	m := newTestModel(t)
	m = key(t, m, runeKey('m'))
	if m.mouseOn {
		t.Fatal("m did not turn the mouse off")
	}
	if !strings.Contains(m.msg, "mouse off") {
		t.Errorf("flash after m = %q, want the mouse-off explanation", m.msg)
	}
	m = key(t, m, runeKey('m'))
	if !m.mouseOn || !strings.Contains(m.msg, "mouse on") {
		t.Errorf("second m: mouse %v flash %q, want mouse on", m.mouseOn, m.msg)
	}
}

// TestClashResultWaitsForTypedFilter: a clash list that lands while the APPS
// filter is being typed in opens after the filter loses focus, so the keys the
// user types go to the filter, not to the list.
func TestClashResultWaitsForTypedFilter(t *testing.T) {
	m := typeText(t, pressKeys(t, newTestModel(t), "/"), "bl")
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.pendingUI == nil {
		t.Fatalf("the list opened while the filter was typed in: draft %+v", m.draftUI)
	}
	m = typeText(t, m, "og")
	if got := m.filter.Value(); got != "blog" {
		t.Fatalf("filter = %q, want blog: keys went elsewhere", got)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.kind != dkClashes || m.pendingUI != nil {
		t.Fatalf("the list did not open once the filter lost focus: draft %+v", m.draftUI)
	}
	if got := m.filter.Value(); got != "blog" {
		t.Errorf("enter changed the filter to %q", got)
	}
}

// TestClashResultWaitsForTypedSearch: the same for the compose search prompt.
func TestClashResultWaitsForTypedSearch(t *testing.T) {
	m := typeText(t, pressKeys(t, composeModel(t), "/"), "im")
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.pendingUI == nil {
		t.Fatalf("the list opened during the compose search: draft %+v", m.draftUI)
	}
	m = typeText(t, m, "age")
	if m.cmpQuery != "image" {
		t.Fatalf("search query = %q, want image", m.cmpQuery)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI == nil || m.draftUI.kind != dkClashes {
		t.Fatalf("the list did not open after the search: draft %+v", m.draftUI)
	}
}

// TestClashResultWaitsBehindPalette: the palette is an overlay; the list waits
// for it to close.
func TestClashResultWaitsBehindPalette(t *testing.T) {
	m := key(t, newTestModel(t), ctrlP)
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.palette == nil || m.pendingUI == nil {
		t.Fatalf("the list opened over the palette: draft %+v", m.draftUI)
	}
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.draftUI == nil || m.draftUI.kind != dkClashes {
		t.Fatalf("closing the palette did not open the list: draft %+v", m.draftUI)
	}
}

// TestClashResultWaitsBehindConfirm: a y/n confirm is on top until it is
// answered; the held list then opens and the n answer went to the confirm.
func TestClashResultWaitsBehindConfirm(t *testing.T) {
	m := pressKeys(t, withLive(t, goldenModel(t, 120, 32), "blog", "running"), "down", "enter", "a", "s")
	if m.confirm == nil {
		t.Fatal("confirm did not open")
	}
	msg := clashResult(&m)
	m = mustUpdate(t, m, msg)
	if m.draftUI != nil || m.confirm == nil || m.pendingUI == nil {
		t.Fatalf("the list opened over the confirm: draft %+v", m.draftUI)
	}
	m = key(t, m, runeKey('n'))
	if m.confirm != nil {
		t.Fatal("n did not answer the confirm")
	}
	if m.draftUI == nil || m.draftUI.kind != dkClashes {
		t.Fatalf("answering the confirm did not open the list: draft %+v", m.draftUI)
	}
}

// TestPasteIntoPublishField: the publish form takes a paste into its text
// fields, one line each, and the history choice takes none.
func TestPasteIntoPublishField(t *testing.T) {
	m := key(t, draftModel(t), runeKey('B'))
	if m.draftUI == nil || m.draftUI.kind != dkPublish {
		t.Fatalf("B did not open the publish form: %+v", m.draftUI)
	}
	m = mustUpdate(t, m, tea.PasteMsg{Content: "https://example.test/ledger.git"})
	m = pressKeys(t, m, "tab")
	m = mustUpdate(t, m, tea.PasteMsg{Content: "-dev"})
	m = pressKeys(t, m, "tab", "tab")
	m = mustUpdate(t, m, tea.PasteMsg{Content: "x"})
	ui := m.draftUI
	if ui.form[pubURL] != "https://example.test/ledger.git" {
		t.Errorf("repo URL = %q", ui.form[pubURL])
	}
	if ui.form[pubBranch] != "main-dev" {
		t.Errorf("branch = %q, want main-dev", ui.form[pubBranch])
	}
	if ui.form[pubHistory] != "" || ui.squash {
		t.Errorf("the history choice took a paste: form %q squash %v", ui.form[pubHistory], ui.squash)
	}
}

// TestHostOfFormOpenedWithNoHosts: a form opened before any host exists takes
// the first host that appears, without the "left the config" refusal.
func TestHostOfFormOpenedWithNoHosts(t *testing.T) {
	m := goldenModel(t, 120, 32)
	backend := testBackend(m)
	hosts := backend.Hosts
	backend.Hosts = nil
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = typeText(t, pressKeys(t, m, "n"), "ledger-9")
	backend.Hosts = hosts
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m = key(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.draftUI != nil {
		t.Fatalf("create refused: form %+v", m.draftUI)
	}
	if d := lastDraft(m, "ledger-9"); d == nil || d.Host != "demo" {
		t.Fatalf("draft ledger-9 = %+v, want it on demo", d)
	}
}
