package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// boxCells is the cells inside the open dialog's borders on the row that starts with
// start, each with its style, and the row's text.
func boxCells(t *testing.T, m Model, start string) (cells []string, text string) {
	t.Helper()
	rows := cellGrid(m)
	x0, y0, x1, y1 := findBox(t, start, m, rows)
	lines := strings.Split(m.View().Content, "\n")
	for y := y0 + 1; y < y1; y++ {
		if text := strings.Join(rows[y][x0+dialogEdge:x1-dialogEdge+1], ""); strings.HasPrefix(text, start) {
			return cellSGR(t, lines[y])[x0+dialogEdge : x1-dialogEdge+1], text
		}
	}
	t.Fatalf("no row starts with %q:\n%s", start, boxText(t, m))
	return nil, ""
}

// TestFormFieldColours: the focused field has a bold label in the accent colour and its
// value on a strip to the end of the box; the others a dim label and a plain value, and
// what a choice offers besides is dim.
func TestFormFieldColours(t *testing.T) {
	rl := r("macchiato")
	fg := func(c lipgloss.Style) string { return sgrParams(c) }
	accent := fg(lipgloss.NewStyle().Foreground(rl.Accent)) + "||1"
	dim, text := fg(lipgloss.NewStyle().Foreground(rl.Dim)), fg(lipgloss.NewStyle().Foreground(rl.Text))
	panel := sgrParams(lipgloss.NewStyle().Background(rl.Panel))
	m := pressKeys(t, goldenModel(t, 120, 32), "n", "led")

	cells, _ := boxCells(t, m, "name        led▏")
	if cells[0] != accent || cells[formLabelW] != text+"|"+panel+"|" || cells[len(cells)-1] != "|"+panel+"|" || cells[formLabelW-1] != "||" {
		t.Errorf("focused field: label %q gap %q value %q end %q", cells[0], cells[formLabelW-1], cells[formLabelW], cells[len(cells)-1])
	}
	cells, row := boxCells(t, m, "host        demo  ←/→ seashore")
	if cells[0] != dim+"||" || cells[formLabelW] != text+"||" || cells[18] != dim+"||" || cells[len(cells)-1] != "||" {
		t.Errorf("other field %q: label %q value %q rest %q end %q", row, cells[0], cells[formLabelW], cells[18], cells[len(cells)-1])
	}
	m = pressKeys(t, m, "tab")
	if cells, _ = boxCells(t, m, "host        demo  ←/→ seashore"); cells[0] != accent || cells[18] != dim+"|"+panel+"|" {
		t.Errorf("focused choice: label %q rest %q", cells[0], cells[18])
	}

	// The name to type is a focused field too, in a box with a red border.
	m = pressKeys(t, goldenModel(t, 120, 32), "down", "X", "bl")
	if cells, _ = boxCells(t, m, "type blog   bl▏"); cells[0] != accent || cells[len(cells)-1] != "|"+panel+"|" {
		t.Errorf("name to type: label %q end %q", cells[0], cells[len(cells)-1])
	}
}

// TestFormChoicesInWords: each choice shows its value and what ←/→ offers, and the
// backend gets the values it always got.
func TestFormChoicesInWords(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "n", "led", "tab", "tab", "right")
	boxCells(t, m, "starter     minimal example  ←/→ empty ")

	m = pressKeys(t, goldenModel(t, 120, 32), "down", "W", "x", "tab", "tab", "tab")
	for _, want := range []string{"never  ←/→ in 24h, in 7 days ", "in 24h  ←/→ in 7 days, never ", "in 7 days  ←/→ never, in 24h "} {
		boxCells(t, m, "expires     "+want)
		m = pressKeys(t, m, "right")
	}
	m = pressKeys(t, m, "tab", "right")
	boxCells(t, m, "app secret  read from the app  ←/→ not used ")

	m = uiModel(t, 120, 32, draftUI{kind: dkPublish, draft: "ledger", field: pubHistory})
	boxCells(t, m, "history     full  ←/→ one commit ")
	if m = pressKeys(t, m, "right"); !m.draftUI.squash {
		t.Error("one commit is not a squash")
	}
	boxCells(t, m, "history     one commit  ←/→ full ")

	// One host: there is nothing else to choose. Many: cut with "…".
	m = pressKeys(t, goldenModel(t, 120, 32), "n")
	m.snap.Hosts = m.snap.Hosts[:1]
	if _, row := boxCells(t, m, "host "); strings.TrimSpace(row) != "host        demo" {
		t.Errorf("one host: %q", row)
	}
	for i := range 20 {
		m.snap.Hosts = append(m.snap.Hosts, model.HostPill{Name: fmt.Sprintf("host-%02d", i)})
	}
	if _, row := boxCells(t, m, "host "); !strings.HasSuffix(row, "…") || !strings.Contains(row, "demo  ←/→ host-00, ") {
		t.Errorf("many hosts: %q", row)
	}
}

// TestFormCaretAlwaysShown: at 40x16 the end of a 200-character value and the caret are on
// show in every text field, also with wide characters, and backspace takes one off.
func TestFormCaretAlwaysShown(t *testing.T) {
	forms := map[string]struct {
		ui     draftUI
		fields []int
	}{
		"new":      {draftUI{kind: dkNew, host: "demo"}, []int{0}},
		"from":     {draftUI{kind: dkFromApp, from: "blog", host: "demo"}, []int{faName}},
		"publish":  {draftUI{kind: dkPublish, draft: "ledger"}, []int{pubURL, pubBranch, pubPath, pubMessage}},
		"preview":  {draftUI{kind: dkPreviewNew, from: "blog", host: "demo"}, []int{pvBranch, pvName}},
		"add":      {draftUI{kind: dkAppForm, host: "demo"}, []int{afName, afRepo, afRef, afPath, afSecret}},
		"cred":     {draftUI{kind: dkCredForm}, []int{cfHost, cfUser, cfRepo}},
		"interval": {draftUI{kind: dkGitInterval, draft: "blog"}, []int{ivGlobal, ivApp}},
		"remove":   {draftUI{kind: dkAppRemove, draft: "blog"}, []int{0}},
		"discard":  {draftUI{kind: dkDiscard, draft: "ledger"}, []int{0}},
		"seal":     {draftUI{kind: dkSealPreview, draft: "ledger", preview: model.SealPreview{Token: "tok"}}, []int{0}},
	}
	for name, c := range forms {
		for _, value := range []string{strings.Repeat("0123456789", 19) + "ends-here!", strings.Repeat("x", 100) + strings.Repeat("界", 95) + "a界b界c"} {
			for _, f := range c.fields {
				ui := c.ui
				ui.field = f
				m := mustUpdate(t, uiModel(t, 40, 16, ui), tea.PasteMsg{Content: value})
				if got := *m.draftUI.textField(); got != value {
					t.Fatalf("%s %d holds %q", name, f, got)
				}
				end := ansi.TruncateLeft(value, ansi.StringWidth(value)-7, "") + "▏"
				if box := boxText(t, m); !strings.Contains(box, end) || !strings.Contains(box, "…") {
					t.Errorf("%s %d: the end %q is not on show:\n%s", name, f, end, box)
				}
				if m = key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace}); !strings.Contains(boxText(t, m), strings.TrimSuffix(value, value[len(value)-1:])[len(value)-5:]+"▏") {
					t.Errorf("%s %d: after backspace:\n%s", name, f, boxText(t, m))
				}
			}
		}
	}
	for w := 2; w < 12; w++ {
		for _, s := range []string{"a界b界c界", "界界界界界界", "abcdefghijkl"} {
			got := endOf(s, w)
			if n := ansi.StringWidth(got); n > w || n < min(w-1, ansi.StringWidth(s)) || !strings.HasSuffix(s, strings.TrimPrefix(got, "…")) {
				t.Errorf("endOf(%q, %d) = %q, %d cells", s, w, got, n)
			}
		}
	}
}

// TestTypeNameLabelIsWhole: a name with no room beside the field is all above it.
func TestTypeNameLabelIsWhole(t *testing.T) {
	m := longNameModel(t, 40, 16)
	m.draftUI = &draftUI{kind: dkAppRemove, draft: longName}
	m = pressKeys(t, mustUpdate(t, m, spinMsg{}), "l")
	if box := boxText(t, m); !strings.Contains(squash(strings.ReplaceAll(box, "│", "")), "type"+longName+"l▏") {
		t.Errorf("the name to type is cut:\n%s", box)
	}
}

// TestAddAppEditUnchecks: any edit of a checked form makes it unchecked, so enter checks
// again; moving between the fields does not.
func TestAddAppEditUnchecks(t *testing.T) {
	edits := map[string]func(Model) Model{
		"typed":     func(m Model) Model { return pressKeys(t, m, "x") },
		"backspace": func(m Model) Model { return key(t, m, tea.KeyPressMsg{Code: tea.KeyBackspace}) },
		"paste":     func(m Model) Model { return mustUpdate(t, m, tea.PasteMsg{Content: "x"}) },
		"host": func(m Model) Model {
			m = key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
			return pressKeys(t, m, "right")
		},
	}
	for name, edit := range edits {
		m, rec := recordAdds(goldenModel(t, 120, 32))
		m = pressKeys(t, fillAddForm(t, m), "enter")
		if box := boxText(t, m); !strings.Contains(box, "─ Add app · checked ─") || !strings.Contains(box, "enter save   esc back to the form") {
			t.Fatalf("not checked:\n%s", box)
		}
		m = edit(m)
		if box := boxText(t, m); m.draftUI.chk != nil || !strings.Contains(box, "─ Add app ─") || !strings.Contains(box, "enter check   esc cancel") {
			t.Errorf("%s: still checked:\n%s", name, box)
		}
		if m = pressKeys(t, m, "enter"); len(rec.specs) != 0 || len(rec.AppCalls) != 2 {
			t.Errorf("%s, then enter: calls %v, want a second check and no save", name, rec.AppCalls)
		}
	}
	m, rec := recordAdds(goldenModel(t, 120, 32))
	m = pressKeys(t, waited(pressKeys(t, fillAddForm(t, m), "enter"), settlePause), "tab", "tab", "enter")
	if len(rec.specs) != 1 || m.draftUI != nil {
		t.Errorf("tab, then enter: %d saves, form %+v; want it saved", len(rec.specs), m.draftUI)
	}
}

// TestAddAppRefusalFocus: the focus goes to the field the refusal is about.
func TestAddAppRefusalFocus(t *testing.T) {
	for problem, want := range map[string]int{
		`name "ledger" is already an app, draft or preview`:                               afName,
		`app name "Ledger": want 1-41 characters of a-z, 0-9 and -`:                       afName,
		`repo https://git.example/ledger.git at ref "main": not found`:                    afRepo,
		"path is required: the compose file inside the repo, e.g. docker-compose.yml":     afPath,
		`host "demo" is not a configured host`:                                            afHost,
		"secretEnv: open /etc/seagull/x.env: no such file":                                afSecret,
		"clash: port 8080 is published by shop-web-1 on demo":                             afRef,
		"container name shop-db-1 is taken, whatever its path or the host it is found on": afRef,
	} {
		m := fillAddForm(t, goldenModel(t, 40, 16))
		testBackend(m).AppCheck = &model.AppCheck{Problems: []string{problem}}
		m.draftUI.field = afRef // where the focus is when nothing moves it
		if m = pressKeys(t, m, "enter"); m.draftUI.field != want {
			t.Errorf("%s: focus on %d, want %d", problem, m.draftUI.field, want)
		}
		if box := boxText(t, m); !strings.Contains(box, "✗ ") || !strings.Contains(box, "▏") && want != afHost {
			t.Errorf("%s: the refusal and the field are not both on show:\n%s", problem, box)
		}
	}
}

// TestAddAppLateCheckIsDropped: the answer to a check of a form that was closed does not
// land on the form opened after it.
func TestAddAppLateCheckIsDropped(t *testing.T) {
	start := func(m Model) (Model, tea.Cmd) {
		upd, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		return upd.(Model), cmd
	}
	m, first := start(fillAddForm(t, goldenModel(t, 120, 32)))
	m = pressKeys(t, m, "esc")
	m, second := start(fillAddForm(t, m))
	if m = mustUpdate(t, m, first()); m.draftUI.chk != nil || !m.draftUI.loading {
		t.Fatalf("the first check's answer landed on the second form: %+v", m.draftUI)
	}
	if m = mustUpdate(t, m, second()); m.draftUI.chk == nil || m.draftUI.loading {
		t.Fatalf("the second answer did not land: %+v", m.draftUI)
	}
}

// TestAddAppSaveNeedsItsHost: a host that left the config or went down after the check is
// not sent.
func TestAddAppSaveNeedsItsHost(t *testing.T) {
	m, rec := recordAdds(goldenModel(t, 120, 32))
	m = waited(pressKeys(t, fillAddForm(t, m), "enter"), settlePause)
	hosts := rec.Hosts
	rec.Hosts = []model.HostPill{{Name: "demo", Unreachable: true}, hosts[1]}
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m = pressKeys(t, m, "enter"); len(rec.specs) != 0 || m.draftUI == nil || m.draftUI.err != "demo does not answer: nothing was sent" {
		t.Fatalf("down: %d saves, ui %+v", len(rec.specs), m.draftUI)
	}
	rec.Hosts = hosts[1:]
	m = mustUpdate(t, m, tickMsg(goldenNow))
	if m = pressKeys(t, m, "enter"); len(rec.specs) != 0 || m.draftUI == nil || m.draftUI.chk != nil || !strings.Contains(m.draftUI.err, "host demo left the config") {
		t.Fatalf("gone: %d saves, ui %+v", len(rec.specs), m.draftUI)
	}
}

// expiryRecorder keeps what SetPreviewExpiry was asked.
type expiryRecorder struct {
	client.Backend
	calls []string
}

func (r *expiryRecorder) SetPreviewExpiry(_ context.Context, name, expire string) error {
	r.calls = append(r.calls, name+" "+expire)
	return nil
}

// TestExpiryChoices: the three stand side by side, the chosen one filled, and enter sends it.
func TestExpiryChoices(t *testing.T) {
	rl := r("macchiato")
	chosen := sgrParams(lipgloss.NewStyle().Foreground(rl.Bar)) + "|" + sgrParams(lipgloss.NewStyle().Background(rl.Accent)) + "|1"
	m := goldenCaseModel(t, "preview-expiry", 120, 32)
	rec := &expiryRecorder{Backend: m.backend}
	m.backend = rec
	for _, c := range []struct{ word, then string }{{"never", "stays until you discard it"}, {"in 24h", "Then its containers are removed"}, {"in 7 days", "Then its containers are removed"}} {
		cells, row := boxCells(t, m, " in 24h   in 7 days   never ")
		var got strings.Builder
		for x, r := range []rune(row) {
			if cells[x] == chosen {
				got.WriteRune(r)
			}
		}
		if got.String() != " "+c.word+" " || !strings.Contains(boxText(t, m), c.then) {
			t.Errorf("chosen %q, want %q and %q:\n%s", got.String(), c.word, c.then, boxText(t, m))
		}
		m = pressKeys(t, m, "right")
	}
	pressKeys(t, m, "left", "enter", "enter")
	if want := "[blog-feature-x 7d]"; fmt.Sprint(rec.calls) != want {
		t.Errorf("calls = %v, want %s", rec.calls, want)
	}
}

// TestClashListOrderAndMask: the clashes that block come first with ✗, the others with ·,
// and no message quotes a value.
func TestClashListOrderAndMask(t *testing.T) {
	m := uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", clashes: []model.DraftClash{
		{Message: "network proxy is shared"}, {Message: "port ${PORT:-hunter2 is taken", Blocking: true}}})
	box := boxText(t, m)
	if strings.Contains(box, "hunter2") {
		t.Errorf("a value is shown:\n%s", box)
	}
	if i, j := strings.Index(box, "│  ✗ port ${PORT:***"), strings.Index(box, "│  · network proxy is shared"); i < 0 || j < i || !strings.Contains(box, "─ Seal ledger · 1 clash blocks it ─") {
		t.Errorf("not the blocking one first:\n%s", box)
	}
	m = uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", clashes: []model.DraftClash{{Message: "network proxy is shared"}}})
	if box := boxText(t, m); !strings.Contains(box, "─ Seal ledger · 1 clash found, none blocks it ─") || strings.Contains(box, "refused") {
		t.Errorf("nothing blocks:\n%s", box)
	}
	m = uiModel(t, 120, 32, draftUI{kind: dkClashes, draft: "ledger", note: "clash check not run: ${X:-hunter2"})
	if box := boxText(t, m); strings.Contains(box, "hunter2") || !strings.Contains(box, "clashes not checked ─") {
		t.Errorf("the note:\n%s", box)
	}
}

// TestSetupTallRowIsReadable: at 40x16 a row taller than the box is read to its end by the
// paging keys and the wheel before the cursor moves on, and back up again.
func TestSetupTallRowIsReadable(t *testing.T) {
	names := longRows(40)
	for name, move := range map[string]func(Model, int) Model{
		"page": func(m Model, dir int) Model {
			return key(t, m, map[int]tea.KeyPressMsg{1: kPgDown, -1: kPgUp}[dir])
		},
		"wheel": func(m Model, dir int) Model {
			return wheel(t, m, map[int]tea.MouseButton{1: tea.MouseWheelDown, -1: tea.MouseWheelUp}[dir])
		},
	} {
		m := uiModel(t, 40, 16, draftUI{kind: dkSetup, creds: longCreds(names)})
		if !strings.Contains(boxText(t, m), "▸ ✓ Git credentials") {
			t.Fatalf("opened elsewhere:\n%s", boxText(t, m))
		}
		seen := ""
		for range 40 {
			if m.draftUI.cur > 0 {
				break
			}
			seen += boxText(t, m)
			m = mustUpdate(t, move(m, 1), tickMsg(goldenNow)) // a tick does not undo the scroll
		}
		for _, n := range names {
			if !strings.Contains(seen, n) {
				t.Errorf("%s: %s is never shown", name, n)
			}
		}
		if m.draftUI.cur == 0 {
			t.Errorf("%s: the cursor never leaves the row", name)
		}
		for range 40 {
			m = move(m, -1)
		}
		if !strings.Contains(boxText(t, m), "▸ ✓ Git credentials") {
			t.Errorf("%s: not back at the top:\n%s", name, boxText(t, m))
		}
	}
}

// TestDialogHeld: while a pass runs, or the host or the daemon does not answer, a dialog
// says so and enter sends nothing; it works again afterwards. Leaving the config needs no
// host.
func TestDialogHeld(t *testing.T) {
	sent := func(m Model) int {
		b := testBackend(m)
		return len(b.AppCalls) + len(b.DraftCalls) + len(b.PreviewCalls)
	}
	set := func(m Model, app string, change func(*model.AppStatus, *model.HostPill)) Model {
		b := testBackend(m)
		b.Hosts = slices.Clone(b.Hosts)
		for i := range b.Apps {
			if b.Apps[i].App == app {
				change(&b.Apps[i], &b.Hosts[0])
			}
		}
		return mustUpdate(t, m, tickMsg(goldenNow))
	}
	for _, c := range []struct {
		golden, app string
		needsHost   bool
	}{{"remove-confirm", "blog", false}, {"draft-orphan-discard", "ledger", true}, {"preview-discard", "blog-feature-x", true}} {
		m := pressKeys(t, goldenCaseModel(t, c.golden, 120, 32), c.app)
		was := sent(m)
		m = set(m, c.app, func(st *model.AppStatus, _ *model.HostPill) { st.InFlight = true })
		m = pressKeys(t, m, "enter")
		if box := boxText(t, m); sent(m) != was || !strings.Contains(box, "enter works when it ends.") || !strings.Contains(box, "│  esc cancel ") {
			t.Errorf("%s, busy: %d calls:\n%s", c.golden, sent(m)-was, box)
		}
		m = set(m, c.app, func(st *model.AppStatus, h *model.HostPill) { st.InFlight, h.Unreachable = false, true })
		if box := boxText(t, m); strings.Contains(box, "demo does not answer") != c.needsHost {
			t.Errorf("%s, host down:\n%s", c.golden, box)
		}
		if c.needsHost {
			if m = pressKeys(t, m, "enter"); sent(m) != was {
				t.Errorf("%s was sent to a host that is down", c.golden)
			}
		}
		m = set(m, c.app, func(_ *model.AppStatus, h *model.HostPill) { h.Unreachable = false })
		if m = pressKeys(t, m, "enter", "enter"); sent(m) != was+1 {
			t.Errorf("%s: two enters sent %d calls, want 1", c.golden, sent(m)-was)
		}
	}
	m := pressKeys(t, goldenCaseModel(t, "remove-confirm", 120, 32), "blog")
	m = mustUpdate(t, m, readErrMsg{err: fmt.Errorf("%w: dial", client.ErrUnreachable)})
	m.disconnected = true
	if m = pressKeys(t, m, "enter"); sent(m) != 0 || !strings.Contains(boxText(t, m), "The daemon does not answer") {
		t.Errorf("no daemon: %d calls:\n%s", sent(m), boxText(t, m))
	}
}

// TestDialogTargetIsFixed: a dialog acts on what it was opened for, with another row
// selected behind it and the rows changed.
func TestDialogTargetIsFixed(t *testing.T) {
	for _, c := range []struct{ golden, typed, want string }{
		{"remove-confirm", "blog", "rm blog"},
		{"draft-orphan-discard", "ledger", "discard ledger"},
		{"preview-discard", "blog-feature-x", "discard blog-feature-x"},
	} {
		m := goldenCaseModel(t, c.golden, 120, 32)
		title := strings.SplitN(boxText(t, m), "\n", 2)[0]
		m.selectApp("shop")
		b := testBackend(m)
		slices.Reverse(b.Apps)
		m = pressKeys(t, mustUpdate(t, m, tickMsg(goldenNow)), c.typed)
		if got := strings.SplitN(boxText(t, m), "\n", 2)[0]; got != title {
			t.Errorf("%s: the title went from %q to %q", c.golden, title, got)
		}
		m = pressKeys(t, m, "enter", "enter")
		if got := fmt.Sprint(b.AppCalls, b.DraftCalls, b.PreviewCalls); strings.Count(got, c.want) != 1 || strings.Contains(got, "shop") {
			t.Errorf("%s: calls %s, want one %q", c.golden, got, c.want)
		}
	}
}

// TestDialogTitlesNameTheDaemon: with several daemons a title tells two apps of one name
// apart, and the name to type is the app's own.
func TestDialogTitlesNameTheDaemon(t *testing.T) {
	m := multiModel(t, 120, 32, false)
	m.selectApp("seashore/blog")
	for k, want := range map[string]string{"X": "─ Remove blog from seagull on demo · seashore? ─", "F": "─ Draft a copy of seashore / blog ─",
		"W": "─ Preview a branch of blog · seashore ─", "C": "─ Git credentials ─"} {
		if box := boxText(t, pressKeys(t, m, k)); !strings.Contains(box, want) {
			t.Errorf("%s: no title %q:\n%s", k, want, box)
		}
	}
	m = pressKeys(t, m, "X", "blog", "enter")
	if calls := testBackend(m).AppCalls; fmt.Sprint(calls) != "[rm seashore/blog]" {
		t.Errorf("calls = %v", calls)
	}
}

// TestFormKeysOnNarrowScreens: at 40x16 the key line keeps enter and esc.
func TestFormKeysOnNarrowScreens(t *testing.T) {
	for _, c := range []struct{ golden, want string }{
		{"add-form", "enter check   esc cancel"}, {"add-checked", "enter save   esc back"}, {"add-refused", "enter check again   esc cancel"},
		{"draft-new", "enter create   esc cancel"}, {"draft-publish", "enter review   esc cancel"}, {"git-interval", "enter save   esc cancel"},
		{"preview-expiry", "enter set   esc cancel"},
	} {
		if box := boxText(t, goldenCaseModel(t, c.golden, 40, 16)); !strings.Contains(box, "│  "+c.want+" ") {
			t.Errorf("%s: no key line %q:\n%s", c.golden, c.want, box)
		}
	}
}

// TestDraftRefusalIsMasked: an error about a draft's files quotes no value in its dialogs.
func TestDraftRefusalIsMasked(t *testing.T) {
	m := pressKeys(t, uiModel(t, 120, 32, *publishConfirmUI()), "ledger")
	m = mustUpdate(t, m, draftPublishDoneMsg{name: "ledger", err: errors.New("compose.yaml: ${TOKEN:-hunter2")})
	if box := boxText(t, m); strings.Contains(box, "hunter2") || !strings.Contains(box, "compose.yaml: ${TOKEN:***") {
		t.Errorf("the refusal:\n%s", box)
	}

	// With the dialog closed it is on a toast and in the log.
	m, reply := startPublish(t, uiModel(t, 160, 32, *publishConfirmUI()), errors.New("compose.yaml: ${TOKEN:-hunter2"))
	m = mustUpdate(t, pressKeys(t, m, "esc"), reply())
	if view := stripANSI(m.View().Content); strings.Contains(view, "hunter2") || !strings.Contains(view, "compose.yaml: ${TOKEN:***") {
		t.Errorf("the toast:\n%s", view)
	}
	if text := m.ops[0].text; text != "compose.yaml: ${TOKEN:***" {
		t.Errorf("the log has %q", text)
	}
}

// TestDraftOperationErrorIsMasked: so is the error of any operation on a draft or a
// preview; an app's own is shown as it is.
func TestDraftOperationErrorIsMasked(t *testing.T) {
	refused := errors.New("compose.yaml: ${TOKEN:-hunter2")
	for _, tc := range []struct{ verb, app, want string }{
		{"seal", "ledger", "compose.yaml: ${TOKEN:***"},
		{"create", "new-one", "compose.yaml: ${TOKEN:***"},
		{"preview", "blog", "compose.yaml: ${TOKEN:***"},
		{"sync", "blog-pr-7", "compose.yaml: ${TOKEN:***"},
		{"sync", "blog", refused.Error()},
	} {
		m := uiModel(t, 120, 32, draftUI{kind: dkSetup})
		m.snap.Previews = []model.PreviewInfo{{Name: "blog-pr-7", App: "blog"}}
		m = mustUpdate(t, m, errMsg{app: tc.app, op: m.startOp(tc.verb, tc.app), err: refused})
		if got := m.ops[0].text; got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.verb, tc.app, got, tc.want)
		}
	}
}

// TestDraftErrorsMaskedEverywhere: the values that an older daemon's error quotes are on
// no screen: not in the lists, EVENTS, the draft's page or the toast of a new draft.
func TestDraftErrorsMaskedEverywhere(t *testing.T) {
	const quoted = "compose.yaml: ${TOKEN:-hunter2"
	for _, app := range []string{"ledger", "gone"} {
		m := uiModel(t, 200, 60, draftUI{kind: dkSetup})
		m.draftUI = nil
		b := testBackend(m)
		b.EventLog = append([]model.Event{{Time: goldenNow, App: app, Action: "sync", Result: string(model.SyncError), Summary: quoted}}, b.EventLog...)
		b.Apps = slices.Clone(b.Apps)
		for i := range b.Apps {
			if b.Apps[i].App == app {
				b.Apps[i].Sync, b.Apps[i].Error = model.SyncError, quoted
			}
		}
		m = mustUpdate(t, m, tickMsg(goldenNow))
		if !strings.Contains(fmt.Sprint(m.events), "${TOKEN:***") {
			t.Fatalf("%s: the event did not land: %v", app, m.events)
		}
		if held := fmt.Sprint(m.events, m.snap.Apps); strings.Contains(held, "hunter2") {
			t.Errorf("%s: the value is held: %s", app, held)
		}
		for _, screen := range []string{"page", "overview"} {
			if screen == "overview" {
				m = pressKeys(t, m, "0")
			}
			if view := stripANSI(m.View().Content); strings.Contains(view, "hunter2") {
				t.Errorf("%s, %s:\n%s", app, screen, view)
			}
		}
		for _, st := range b.Apps {
			if st.App == app && st.Error != quoted {
				t.Error("masking changed the backend's status")
			}
		}
	}
	m := uiModel(t, 120, 32, draftUI{kind: dkSetup})
	m = mustUpdate(t, m, draftCreatedMsg{op: m.startOp("create", "copy"), from: "blog", info: model.DraftInfo{Name: "copy", ClashNote: quoted}})
	if text := m.ops[0].text; strings.Contains(text, "hunter2") || !strings.Contains(text, "${TOKEN:***") {
		t.Errorf("the new draft's operation: %q", text)
	}
}

// TestPublishHoldIsPerDraft: a publish that runs holds no other draft's.
func TestPublishHoldIsPerDraft(t *testing.T) {
	m := uiModel(t, 120, 32, *publishConfirmUI())
	m.startOp("publish", "ledger")
	if !m.publishing("ledger") || m.publishing("other") {
		t.Errorf("publishing: ledger %v, other %v", m.publishing("ledger"), m.publishing("other"))
	}
}

// TestDaemonDialogTitles: the dialogs about all apps of a daemon name its host only when
// it has one.
func TestDaemonDialogTitles(t *testing.T) {
	for _, kind := range []draftKind{dkCreds, dkSetup} {
		m := uiModel(t, 120, 32, draftUI{kind: kind})
		if got := openTitle(m); strings.Contains(got, "demo") {
			t.Errorf("two hosts: title %q", got)
		}
		m.snap.Hosts = m.snap.Hosts[:1]
		if got := openTitle(m); !strings.Contains(got, " · demo") {
			t.Errorf("one host: title %q", got)
		}
	}
}

// waited is m with d gone by.
func waited(m Model, d time.Duration) Model {
	now := m.now().Add(d)
	m.now = func() time.Time { return now }
	return m
}

// boxWords is the text of the open dialog on one line, however it wraps.
func boxWords(t *testing.T, m Model) string {
	t.Helper()
	return strings.Join(boxLines(t, m), " ")
}

// started is m after enter, and the call that enter sent, which has not run yet.
func started(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	upd, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("enter sent nothing:\n%s", boxText(t, m))
	}
	return upd.(Model), cmd
}

// startPublish types the name into the open publish confirm and sends it; err is what the
// backend answers, nil for a publish that works.
func startPublish(t *testing.T, m Model, err error) (Model, tea.Cmd) {
	t.Helper()
	m, cmd := started(t, pressKeys(t, m, "ledger"))
	return m, func() tea.Msg {
		b := testBackend(m)
		was := b.Err
		b.Err = err
		defer func() { b.Err = was }()
		return cmd()
	}
}

// TestPublishClosesWhileItRuns: a publish is an operation of the log. esc closes its dialog
// while it runs, and how it ends is on the screen, also at 80x24.
func TestPublishClosesWhileItRuns(t *testing.T) {
	const refused = "branch main has other history: publish to a new branch"
	for _, c := range []struct {
		err   error
		text  string
		state opState
	}{{errors.New(refused), refused, opFailed}, {nil, "commit fakecom", opOK}} {
		m, reply := startPublish(t, uiModel(t, 80, 24, *publishConfirmUI()), c.err)
		if len(m.ops) != 1 || m.ops[0].verb != "publish" || m.ops[0].app != "ledger" || m.ops[0].state != opRunning {
			t.Fatalf("ops = %+v, want one publish of ledger that runs", m.ops)
		}
		if m = pressKeys(t, m, "esc"); m.draftUI != nil {
			t.Fatalf("esc left %+v", m.draftUI)
		}
		m = mustUpdate(t, m, reply())
		if m.draftUI != nil || m.ops[0].state != c.state || m.ops[0].text != c.text {
			t.Errorf("the late reply: dialog %+v, operation %+v; want %q", m.draftUI, m.ops[0], c.text)
		}
		view := stripANSI(m.View().Content)
		if !strings.Contains(view, "ledger · publish") || !strings.Contains(view, c.text[:14]) {
			t.Errorf("the end of the publish is not on the screen:\n%s", view)
		}
	}
}

// TestPublishReplyIsItsOwn: the reply to a publish whose dialog was closed does not land on
// the dialog of the next one, and that one is not sent while the first runs.
func TestPublishReplyIsItsOwn(t *testing.T) {
	for _, err := range []error{errors.New("push refused"), nil} {
		m, reply := startPublish(t, uiModel(t, 120, 32, *publishConfirmUI()), err)
		m = pressKeys(t, m, "esc")
		second := publishConfirmUI()
		second.form[pubURL] = "https://git.example/two.git"
		m.draftUI = second
		m = pressKeys(t, m, "ledger", "enter")
		if box := boxWords(t, m); len(m.ops) != 1 || len(testBackend(m).DraftCalls) != 0 ||
			!strings.Contains(box, "Another publish of ledger is in progress: enter works when it ends.") || strings.Contains(box, "enter publish") {
			t.Fatalf("a second publish while one runs: ops %+v, calls %v: %s", m.ops, testBackend(m).DraftCalls, box)
		}
		m = mustUpdate(t, m, reply())
		if ui := m.draftUI; ui == nil || ui.kind != dkPublishConfirm || ui.err != "" || ui.result != nil || ui.text != "ledger" {
			t.Fatalf("the first reply (%v) landed on the second dialog: %+v", err, ui)
		}
		m, reply = started(t, m)
		// Any reply but its own leaves it running.
		if m = mustUpdate(t, m, draftPublishDoneMsg{op: 1, name: "ledger", err: errors.New("late")}); !m.draftUI.loading || m.draftUI.err != "" {
			t.Errorf("another reply ended the second publish: %+v", m.draftUI)
		}
		if m = mustUpdate(t, m, reply()); m.draftUI.kind != dkPublishResult || !strings.Contains(boxText(t, m), "two.git") {
			t.Errorf("its own reply did not land:\n%s", boxText(t, m))
		}
	}
}

// TestPublishEntryOfAClosedDialog: the entry to paste is in the dialog of the operation,
// from the list of operations and from the draft's ACTIVITY, where it is the event's row.
func TestPublishEntryOfAClosedDialog(t *testing.T) {
	m, reply := startPublish(t, uiModel(t, 120, 32, *publishConfirmUI()), nil)
	m = mustUpdate(t, pressKeys(t, m, "esc"), reply())
	entry := func(what string, m Model) {
		t.Helper()
		box := boxText(t, m)
		for _, want := range []string{"commit fakecom", "apps: entry to paste into config.yaml", "│  apps:", "│    - name: ledger", "│      path: compose.yaml"} {
			if !strings.Contains(box, want) {
				t.Errorf("%s misses %q:\n%s", what, want, box)
			}
		}
	}
	ops := m
	ops.openOp(0)
	entry("the operation", ops)

	b := testBackend(m)
	b.AddEvent(model.Event{App: "ledger", Time: goldenNow, Action: "publish", Result: "ok", Summary: "published at commit fakecom"})
	m = mustUpdate(t, m, tickMsg(goldenNow))
	rows := m.listRows(listActivity, "ledger")
	if len(rows) == 0 || rows[0].ev == nil || rows[0].op == nil {
		t.Fatalf("setup: the event and the operation are not one row: %+v", rows)
	}
	m.openRow(listActivity, "ledger", rows, 0)
	entry("the event", m)
}

// TestEnterWaitsForTheCheck: enter starts the check and saves what it found, so a held or
// doubled one saves nothing until what was found has been on show for a while.
func TestEnterWaitsForTheCheck(t *testing.T) {
	for name, c := range map[string]struct {
		open  func(Model) Model
		saves func(Model) int
	}{
		"add": {func(m Model) Model { return fillAddForm(t, m) }, func(m Model) int {
			return strings.Count(fmt.Sprint(testBackend(m).AppCalls), "add ")
		}},
		"credential": {func(m Model) Model { return credFormFill(t, m, credCanary) }, func(m Model) int {
			return strings.Count(fmt.Sprint(testBackend(m).CredCalls), "save ")
		}},
	} {
		m := pressKeys(t, c.open(goldenModel(t, 120, 32)), "enter")
		if box := boxText(t, m); !strings.Contains(box, "enter save") {
			t.Fatalf("%s: not checked:\n%s", name, box)
		}
		for range 40 { // held for longer than the pause
			m = pressKeys(t, waited(m, 30*time.Millisecond), "enter")
		}
		if m = pressKeys(t, waited(m, settlePause-time.Millisecond), "enter"); c.saves(m) != 0 {
			t.Errorf("%s: a held enter saved", name)
		}
		if m = pressKeys(t, waited(m, settlePause), "enter"); c.saves(m) != 1 {
			t.Errorf("%s: enter after the pause made %d saves, want 1", name, c.saves(m))
		}
	}
	// A check that fails is not repeated by a held enter.
	for name, open := range map[string]func(Model) Model{
		"check": func(m Model) Model { return fillAddForm(t, m) },
		"cred":  func(m Model) Model { return credFormFill(t, m, credCanary) },
	} {
		m := open(goldenModel(t, 120, 32))
		testBackend(m).Err = errors.New("no answer")
		had := len(m.ops)
		for range 40 {
			m = pressKeys(t, waited(m, 30*time.Millisecond), "enter")
		}
		if n := len(m.ops) - had; n != 1 {
			t.Errorf("%s: a held enter made %d failing checks, want 1", name, n)
		}
		if m = pressKeys(t, waited(m, settlePause), "enter"); len(m.ops)-had != 2 {
			t.Errorf("%s: enter after the pause did not check again", name)
		}
	}
	// Refused, enter checks again: that waits too. An edit ends the wait.
	m := goldenModel(t, 120, 32)
	testBackend(m).AppCheck = &model.AppCheck{Problems: []string{"path is required"}}
	m = pressKeys(t, fillAddForm(t, m), "enter", "enter")
	if n := len(testBackend(m).AppCalls); n != 1 {
		t.Errorf("a doubled enter made %d checks, want 1", n)
	}
	if m = pressKeys(t, m, "x", "enter"); len(testBackend(m).AppCalls) != 2 {
		t.Errorf("enter after an edit: calls %v, want a second check", testBackend(m).AppCalls)
	}
}

// TestDiscardOfAHandedOverDraft: its containers are the app's: the dialog says that they
// stay, and it needs no host. Once the app is gone the discard stops them.
func TestDiscardOfAHandedOverDraft(t *testing.T) {
	const stays, stops = "Deletes its folder and its seals. App ledger keeps running its containers.", "Stops its containers and removes them"
	for _, c := range []struct {
		handed, orphaned bool
		text, not        string
		calls            int
	}{{false, false, stops, stays, 0}, {true, false, stays, stops, 1}, {true, true, stops, stays, 0}} {
		m := uiModel(t, 120, 32, draftUI{kind: dkDiscard, draft: "ledger"})
		b := testBackend(m)
		b.Drafts[0].HandedOver, b.Drafts[0].Orphaned = c.handed, c.orphaned
		b.Hosts = slices.Clone(b.Hosts)
		b.Hosts[0].Unreachable = true
		m = mustUpdate(t, m, tickMsg(goldenNow))
		box := boxWords(t, m)
		if !strings.Contains(box, c.text) || strings.Contains(box, c.not) || strings.Contains(box, "demo does not answer") != (c.calls == 0) {
			t.Errorf("handed over %v, orphaned %v:\n%s", c.handed, c.orphaned, box)
		}
		m = pressKeys(t, m, "ledger", "enter")
		if n := strings.Count(fmt.Sprint(b.DraftCalls), "discard ledger"); n != c.calls {
			t.Errorf("handed over %v, orphaned %v: %d discards with the host down, want %d", c.handed, c.orphaned, n, c.calls)
		}
	}
}

// TestExpiryAndDaemonHeld: a dialog waits for the daemon of what it is about, and only for
// that one.
func TestExpiryAndDaemonHeld(t *testing.T) {
	m := goldenCaseModel(t, "preview-expiry", 120, 32)
	rec := &expiryRecorder{Backend: m.backend}
	m.backend, m.disconnected = rec, true
	if box := boxText(t, m); !strings.Contains(box, "The daemon does not answer: enter works when it is back.") || strings.Contains(box, "enter set") {
		t.Errorf("expiry, no daemon:\n%s", box)
	}
	if m = pressKeys(t, m, "enter"); len(rec.calls) != 0 || m.draftUI == nil {
		t.Errorf("expiry, no daemon: calls %v, dialog %+v", rec.calls, m.draftUI)
	}

	for app, calls := range map[string]int{"lakeside/blog": 1, "seashore/blog": 0} {
		m := multiModel(t, 120, 32, true) // seashore is down
		m.draftUI = &draftUI{kind: dkAppRemove, draft: app}
		if box := boxText(t, m); strings.Contains(box, "seashore does not answer: enter works when it is back.") != (calls == 0) {
			t.Errorf("%s:\n%s", app, box)
		}
		if m = pressKeys(t, m, "blog", "enter"); len(testBackend(m).AppCalls) != calls {
			t.Errorf("%s: calls %v, want %d", app, testBackend(m).AppCalls, calls)
		}
	}
}

// TestCredLateCheckIsDropped: the answer to a check of a form that was closed does not land
// on the form opened after it.
func TestCredLateCheckIsDropped(t *testing.T) {
	m, first := started(t, credFormFill(t, goldenModel(t, 120, 32), credCanary))
	m, second := started(t, credFormFill(t, pressKeys(t, m, "esc"), credCanary))
	if m = mustUpdate(t, m, first()); m.draftUI.kind != dkCredForm || !m.draftUI.loading {
		t.Fatalf("the first check's answer landed on the second form: kind %d", m.draftUI.kind)
	}
	if m = mustUpdate(t, m, second()); m.draftUI.kind != dkCredChecked {
		t.Fatalf("the second answer did not land: kind %d", m.draftUI.kind)
	}
}

// TestAddAppFoundComesIntoView: at 40x16 what the check found is scrolled to when it lands.
func TestAddAppFoundComesIntoView(t *testing.T) {
	m := fillAddForm(t, goldenModel(t, 40, 16))
	testBackend(m).AppCheck = &model.AppCheck{OK: true, Revision: "9f2c4ab1e0", Services: []string{"web", "db"},
		Notes: []string{"project ledger is already running on demo: adding adopts it"}}
	m, check := started(t, m)
	m = key(t, m, kPgUp) // the reader looks at the top meanwhile
	if m = mustUpdate(t, m, check()); !strings.Contains(boxWords(t, m), "adding adopts it") {
		t.Errorf("what the check found is out of view:\n%s", boxText(t, m))
	}
}

// TestSetupTallRowStartsAtItsTop: the cursor that comes back to a row taller than the box
// shows its first rows.
func TestSetupTallRowStartsAtItsTop(t *testing.T) {
	m := uiModel(t, 40, 16, draftUI{kind: dkSetup, creds: longCreds(longRows(40))})
	m = pressKeys(t, m, "down")
	if box := boxText(t, m); m.draftUI.cur != 1 || strings.Contains(box, "✓ Git credentials") {
		t.Fatalf("setup: the row's top is still on show:\n%s", box)
	}
	if box := boxText(t, pressKeys(t, m, "up")); !strings.Contains(box, "▸ ✓ Git credentials") {
		t.Errorf("not at the row's top:\n%s", box)
	}
}

// TestHoldIsShortInEvents: EVENTS and the Overview's last event name a hold as ACTIVITY
// does; the event's own dialog has it in full.
func TestHoldIsShortInEvents(t *testing.T) {
	for action, short := range map[string]string{"pause-reconcile": "hold", "resume-reconcile": "resume"} {
		m := goldenModel(t, 160, 40)
		testBackend(m).AddEvent(model.Event{App: "shop", Time: goldenNow, Action: action, Result: "ok", Summary: "by hand"})
		m = mustUpdate(t, m, tickMsg(goldenNow))
		row := ""
		for _, ln := range m.viewEvents(100, len(m.visibleEvents())).lines {
			if ln = stripANSI(ln); strings.Contains(ln, "by hand") {
				row = ln
			}
		}
		if f := strings.Fields(row); len(f) < 3 || f[1] != short || f[2] != "demo/shop" {
			t.Errorf("%s in EVENTS: %q, want %s demo/shop", action, row, short)
		}
		if view := stripANSI(m.View().Content); !strings.Contains(view, " "+short+" shop ") || strings.Contains(view, action) {
			t.Errorf("%s on the Overview:\n%s", action, view)
		}
		m.openEventAt(len(m.visibleEvents()) - 1)
		if box := boxText(t, m); !strings.Contains(box, strings.ReplaceAll(action, "-", " ")) {
			t.Errorf("%s in its dialog:\n%s", action, box)
		}
	}
}
