package tui

import (
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/model"
)

// dialogSizes are the four golden sizes, a narrow one and the smallest screen.
var dialogSizes = []struct{ w, h int }{{310, 87}, {154, 87}, {120, 32}, {80, 24}, {60, 24}, {40, 16}}

// dialogCase is a dialog the frame tests open: a golden case, or ui set on the
// golden drafts model.
type dialogCase struct {
	name, title string
	danger      bool
	ui          *draftUI
	open        func(t *testing.T, w, h int) Model
}

// dialogCases is every kind of dialog, with the title on its border.
func dialogCases() []dialogCase {
	manyCreds := []model.Credential{{Host: "git.example", Username: "bot", UsedBy: []string{"blog"}}, {Host: "git2.example", Username: "bot"}}
	spec := model.CredSpec{Host: "git.example", Username: "bot"}
	return []dialogCase{
		{name: "confirm", title: "Stop blog on demo?", danger: true},
		{name: "actions", title: "Actions · demo / blog"},
		{name: "palette", title: "Go to or run"},
		{name: "event", title: "blog on demo · sync failed", open: eventModalModel},
		{name: "event-changes", title: "blog on demo · synced", open: changesModal},
		{name: "operation", title: "blog on demo · sync failed", open: func(t *testing.T, w, h int) Model {
			m := goldenModel(t, w, h)
			m.backend = syncFailBackend{Backend: m.backend}
			m = pressKeys(t, m, "down", "s")
			m.openOp(0)
			return mustUpdate(t, m, spinMsg{})
		}},
		{name: "draft-new", title: "New draft"},
		{name: "draft-from", title: "Draft a copy of demo / blog"},
		{name: "draft-seal", title: "Seal ledger on demo"},
		{name: "draft-seal-clashes", title: "Seal ledger on demo"},
		{name: "draft-seal-clashes-list", title: "Seal ledger · 6 clashes block it"},
		{name: "draft-clashes", title: "Seal blog-draft · 2 clashes block it"},
		{name: "draft-clashes-many", title: "Seal blog-draft · 6 clashes block it"},
		{name: "draft-publish", title: "Publish ledger to a repo"},
		{name: "draft-orphan-discard", title: "Discard ledger on demo?", danger: true},
		{name: "preview-new", title: "Preview a branch of blog"},
		{name: "preview-clashes", title: "Sync feature/x · 2 clashes block it"},
		{name: "preview-expiry", title: "When does feature/x go away?"},
		{name: "preview-discard", title: "Discard the preview feature/x?", danger: true},
		{name: "preview-sync-refused", title: "Sync feature/x · 1 clash blocks it"},
		{name: "add-form", title: "Add app"},
		{name: "add-checked", title: "Add app · checked"},
		{name: "add-refused", title: "Add app · 2 things to fix"},
		{name: "remove-confirm", title: "Remove blog from seagull on demo?", danger: true},
		{name: "git-interval", title: "Git interval · demo"},
		{name: "edit-pick", title: "Edit file · ledger", ui: &draftUI{kind: dkEditPick, draft: "ledger", items: []string{"compose.yaml", "web/index.html"}}},
		{name: "rollback-pick", title: "Roll back · ledger", ui: &draftUI{kind: dkRollbackPick, draft: "ledger", items: []string{"4f1c2a9"}, label: []string{"4f1c2a9  first cut"}}},
		{name: "rollback-confirm", title: "Roll back ledger on demo?", danger: true, ui: &draftUI{kind: dkRollbackConfirm, draft: "ledger", seal: "4f1c2a9"}},
		{name: "autosync-draft", title: "Turn on auto-sync for ledger on demo?", ui: &draftUI{kind: dkAutoSyncOn, draft: "ledger"}},
		{name: "autosync-app", title: "Turn on auto-sync for gitea on seashore?", ui: &draftUI{kind: dkAppAutoSyncOn, draft: "gitea"}},
		{name: "publish-confirm", title: "Publish ledger to a repo", ui: publishConfirmUI()},
		{name: "publish-result", title: "Published · ledger", ui: &draftUI{kind: dkPublishResult, draft: "ledger",
			result: &model.PublishResult{Commit: "9c2e7a1d4b", Snippet: "apps:\n  - name: ledger\n    ref: main\n"}}},
		{name: "creds", title: "Git credentials", ui: &draftUI{kind: dkCreds, creds: manyCreds}},
		{name: "cred-form", title: "Git credential · add", ui: &draftUI{kind: dkCredForm}},
		{name: "cred-checking", title: "Git credential · add", ui: &draftUI{kind: dkCredForm, loading: true}},
		{name: "cred-checked", title: "Git credential · git.example · checked", ui: &draftUI{kind: dkCredChecked, cspec: spec, cchk: &model.CredCheck{OK: true}}},
		{name: "cred-remove", title: "Remove credential git.example?", danger: true, ui: &draftUI{kind: dkCredRemove, draft: "git.example", creds: manyCreds}},
		{name: "setup", title: "Setup · 1 thing needs you", ui: &draftUI{kind: dkSetup}},
	}
}

func publishConfirmUI() *draftUI {
	ui := &draftUI{kind: dkPublishConfirm, draft: "ledger"}
	ui.form[pubURL], ui.form[pubBranch] = "ssh://git@git.example/a-long-group/ledger-with-a-long-name.git", "main"
	return ui
}

// model is the case's dialog open at w×h.
func (c dialogCase) model(t *testing.T, w, h int) Model {
	t.Helper()
	switch {
	case c.open != nil:
		return c.open(t, w, h)
	case c.ui != nil:
		return uiModel(t, w, h, *c.ui)
	}
	return goldenCaseModel(t, c.name, w, h)
}

// uiModel is the golden drafts model at w×h with ui open.
func uiModel(t *testing.T, w, h int, ui draftUI) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	goldenDraftFixture(testBackend(m), false)
	m = mustUpdate(t, m, tickMsg(goldenNow))
	m.draftUI = &ui
	return mustUpdate(t, m, spinMsg{})
}

// cellSGR is each cell's foreground, background and bold of a drawn line, as
// SGR parameters.
func cellSGR(t *testing.T, line string) []string {
	t.Helper()
	var out []string
	var fg, bg, bold string
	var state byte
	for len(line) > 0 {
		seq, w, n, next := ansi.DecodeSequence(line, state, nil)
		line, state = line[n:], next
		for range w {
			out = append(out, fg+"|"+bg+"|"+bold)
		}
		if w > 0 || !strings.HasPrefix(seq, "\x1b[") || !strings.HasSuffix(seq, "m") {
			continue
		}
		p := strings.Split(seq[2:len(seq)-1], ";")
		for i := 0; i < len(p); i++ {
			switch p[i] {
			case "", "0":
				fg, bg, bold = "", "", ""
			case "1":
				bold = "1"
			case "38", "48":
				if i+4 >= len(p) || p[i+1] != "2" {
					t.Fatalf("not a true colour: %q", seq)
				}
				if c := strings.Join(p[i:i+5], ";"); p[i] == "38" {
					fg = c
				} else {
					bg = c
				}
				i += 4
			default:
				t.Fatalf("unexpected style %q", seq)
			}
		}
	}
	return out
}

// TestDialogFrame: every dialog at every size sits over its dimmed page, with
// its title on the top border, its keys on the last row, a red border only
// where it stops, removes or discards something, and no colour outside the box
// but Dim on Bar.
func TestDialogFrame(t *testing.T) {
	rl := r("macchiato")
	behind := sgrParams(lipgloss.NewStyle().Foreground(rl.Dim)) + "|" + sgrParams(lipgloss.NewStyle().Background(rl.Bar)) + "|"
	for _, c := range dialogCases() {
		for _, size := range dialogSizes {
			t.Run(fmt.Sprintf("%dx%d-%s", size.w, size.h, c.name), func(t *testing.T) {
				t.Parallel()
				m := c.model(t, size.w, size.h)
				rows := cellGrid(m)
				x0, y0, x1, y1 := findBox(t, c.name, m, rows)
				inner := func(y int) string { return strings.Join(rows[y][x0+1:x1], "") }

				most := map[string]int{"palette": 104, "event": 120, "event-changes": 120, "operation": 120, "draft-seal": 120, "draft-seal-clashes": 120}[c.name]
				if most == 0 {
					most = 72
				}
				if want := min(most, size.w-4); x1-x0+1 != want {
					t.Errorf("box is %d cells wide, want %d", x1-x0+1, want)
				}
				title := c.title
				if room := x1 - x0 + 1 - 6; ansi.StringWidth(title) > room {
					title = ansi.Truncate(title, room, "…")
				}
				if got := inner(y0); !strings.HasPrefix(got, "─ "+title+" ") {
					t.Errorf("top border %q lacks the title %q", got, title)
				}
				keys := inner(y1 - 1)
				if !strings.HasPrefix(keys, "  ") || keys[2] == ' ' || (!strings.Contains(keys, "esc ") && !strings.Contains(keys, "enter ")) {
					t.Errorf("last row is not the key line: %q", keys)
				}
				if d, _ := m.dialog(); strings.Contains(fmt.Sprint(d.keys), "[esc ") && !strings.Contains(keys, "esc ") {
					t.Errorf("key line lost esc: %q", keys)
				}

				edge := sgrParams(lipgloss.NewStyle().Foreground(rl.Accent))
				if c.danger {
					edge = sgrParams(lipgloss.NewStyle().Foreground(rl.Danger))
				}
				lines := strings.Split(m.View().Content, "\n")
				if len(lines) != size.h {
					t.Fatalf("%d rows, want %d", len(lines), size.h)
				}
				for y, line := range lines {
					cells := cellSGR(t, line)
					if len(cells) != size.w {
						t.Fatalf("row %d is %d cells, want %d", y, len(cells), size.w)
					}
					for x, got := range cells {
						if x >= x0 && x <= x1 && y >= y0 && y <= y1 {
							continue
						}
						if got != behind {
							t.Fatalf("cell %d,%d outside the box is %q, want %q", x, y, got, behind)
						}
					}
					if y == y0 {
						if want := edge + "||1"; cells[x0+3] != want {
							t.Errorf("title is %q, want %q", cells[x0+3], want)
						}
					}
					if y >= y0 && y <= y1 && (cells[x0] != edge+"||" || cells[x1] != edge+"||") {
						t.Errorf("row %d: border is %q and %q, want %q", y, cells[x0], cells[x1], edge)
					}
				}
			})
		}
	}
}

// TestDialogRows: a dialog with room has a blank row, its content, two blank
// rows and the key line; the app and host are in the title alone.
func TestDialogRows(t *testing.T) {
	line := func(s string) string { return "│" + s + strings.Repeat(" ", 70-ansi.StringWidth(s)) + "│" }
	want := strings.Join([]string{
		"╭─ Stop blog on demo? " + strings.Repeat("─", 49) + "╮",
		line(""),
		line("  Stops blog-web-1 and blog-db-1."),
		line("  Auto-sync is held until you press P."),
		line(""),
		line(""),
		line("  y stop it   esc keep it running"),
		"╰" + strings.Repeat("─", 70) + "╯",
	}, "\n")
	if got := boxText(t, goldenCaseModel(t, "confirm", 120, 32)); got != want {
		t.Errorf("confirm box is\n%s\nwant\n%s", got, want)
	}
}

// TestDialogPageBehind: what shows around a dialog is the page it opened over,
// toasts included, and none of its hits.
func TestDialogPageBehind(t *testing.T) {
	m := pressKeys(t, goldenModel(t, 120, 32), "down", "enter", "s")
	if len(m.toasts) == 0 {
		t.Fatal("no toast to draw behind")
	}
	page := cellGrid(m)
	m = pressKeys(t, m, "a", "s")
	rows := cellGrid(m)
	x0, y0, x1, y1 := findBox(t, "confirm", m, rows)
	f := m.draw()
	for y := range rows {
		for x := range rows[y] {
			if x >= x0 && x <= x1 && y >= y0 && y <= y1 {
				continue
			}
			if rows[y][x] != page[y][x] {
				t.Fatalf("cell %d,%d is %q, the page has %q", x, y, rows[y][x], page[y][x])
			}
			if id := f.hitAt(x, y); id != "" {
				t.Fatalf("cell %d,%d outside the dialog is the hit %q", x, y, id)
			}
		}
	}
}

// TestDialogClickOutside: a click on the dimmed page changes nothing: not on
// an app row, not on the top bar.
func TestDialogClickOutside(t *testing.T) {
	page := pressKeys(t, withLive(t, goldenModel(t, 120, 32), "blog", "running"), "down")
	for _, id := range []string{"app:shop", "view:docker", "chip:host:seashore"} {
		x, y := hitCenter(t, page, id)
		m := pressKeys(t, page, "a", "s")
		before := m.View().Content
		m = mustClick(t, m, x, y)
		if m.confirm == nil || m.docker || m.screen != "" || m.selectedApp() != "blog" || m.View().Content != before {
			t.Errorf("a click over %s acted under the dialog: confirm %v docker %v screen %q app %q", id, m.confirm, m.docker, m.screen, m.selectedApp())
		}
	}
}

// TestDialogKeyLineClicks: a key on the key line is a hit that does what the
// key does; a pair of keys is none.
func TestDialogKeyLineClicks(t *testing.T) {
	m := goldenCaseModel(t, "add-form", 120, 32)
	if frameHas(m, "dlgkey:←/→") {
		t.Error("a pair of keys is a hit")
	}
	field := m.draftUI.field
	if m = mustClickHit(t, m, "dlgkey:tab"); m.draftUI.field != (field+1)%afFields {
		t.Errorf("tab click: field %d, want the one after %d", m.draftUI.field, field)
	}
	if m = mustClickHit(t, m, "dlgkey:enter"); m.draftUI == nil || m.draftUI.chk == nil {
		t.Fatalf("enter click did not check the app: %+v", m.draftUI)
	}
	if m = mustClickHit(t, m, "dlgkey:esc"); m.draftUI == nil || m.draftUI.chk != nil {
		t.Fatalf("esc click did not go back to the form: %+v", m.draftUI)
	}

	m = mustClickHit(t, goldenCaseModel(t, "actions", 120, 32), "dlgkey:esc")
	if m.actionsOpen || m.confirm != nil {
		t.Error("esc click did not close the actions")
	}
	m = mustClickHit(t, goldenCaseModel(t, "actions", 120, 32), "action:stop")
	if m = mustClickHit(t, m, "action:stop"); m.confirm == nil {
		t.Error("a click on the selected stop row did not ask to stop")
	}
	m = mustClickHit(t, uiModel(t, 120, 32, draftUI{kind: dkCredForm}), "dlgkey:ctrl+s")
	if m.draftUI == nil || m.draftUI.err != "type the host" {
		t.Errorf("ctrl+s click did not check the form: %+v", m.draftUI)
	}
	m = mustClickHit(t, uiModel(t, 120, 32, draftUI{kind: dkAutoSyncOn, draft: "ledger"}), "dlgkey:y")
	if got := lastDraftCall(t, m); got != "autosync ledger true" {
		t.Errorf("y click: last draft call %q", got)
	}

	// Each of confirm's keys has its hit under its own label.
	m = goldenCaseModel(t, "confirm", 120, 32)
	rows := cellGrid(m)
	var got []string
	for _, h := range m.draw().hits {
		got = append(got, h.id+"="+strings.Join(rows[h.y][h.x:h.x+h.w], ""))
	}
	if want := "[confirm:yes=y stop it confirm:no=esc keep it running]"; fmt.Sprint(got) != want {
		t.Errorf("confirm hits = %v, want %s", got, want)
	}
}

// longRemoveModel asks to remove a credential many apps use, at 40x16: more
// text than the box has rows, and the prompt under it.
func longRemoveModel(t *testing.T) Model {
	t.Helper()
	var apps []string
	for i := range 20 {
		apps = append(apps, fmt.Sprintf("ledger-with-a-name-%02d", i))
	}
	return uiModel(t, 40, 16, draftUI{kind: dkCredRemove, draft: "git.example",
		creds: []model.Credential{{Host: "git.example", UsedBy: apps}}})
}

var kPgDown, kPgUp = tea.KeyPressMsg{Code: tea.KeyPgDown}, tea.KeyPressMsg{Code: tea.KeyPgUp}

// scrollThrough is every row the open dialog shows from here to its end, moved
// by step, and the model there. It checks the title and the key line at each stop.
func scrollThrough(t *testing.T, m Model, step func(Model) Model) (string, Model) {
	t.Helper()
	var all []string
	last := ""
	for range 60 {
		text := boxText(t, m)
		if text == last {
			return strings.Join(all, "\n"), m
		}
		last = text
		rows := strings.Split(text, "\n")
		if d, _ := m.dialog(); !strings.Contains(rows[0], ansi.Truncate(d.title, 20, "")) {
			t.Fatalf("the title is gone: %q", rows[0])
		}
		if keys := rows[len(rows)-2]; !strings.Contains(keys, "esc ") && !strings.Contains(keys, "enter ") {
			t.Fatalf("the key line is gone: %q", keys)
		}
		for _, r := range rows[1 : len(rows)-2] {
			all = append(all, strings.TrimSpace(strings.Trim(r, "│")))
		}
		m = step(m)
	}
	t.Fatalf("the dialog never stops scrolling:\n%s", last)
	return "", m
}

// TestDialogScrollsLongText: on the smallest screen a dialog's text is all
// there to read, by the paging keys and by the wheel, and back up again.
func TestDialogScrollsLongText(t *testing.T) {
	steps := map[string]func(Model) Model{
		"pgdown": func(m Model) Model { return key(t, m, kPgDown) },
		"wheel": func(m Model) Model {
			return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: tea.MouseWheelDown, X: 20, Y: 8}))
		},
	}
	discard := *uiModel(t, 40, 16, draftUI{kind: dkDiscard, draft: "ledger"}).draftUI
	setupUI := draftUI{kind: dkSetup}
	for name, step := range steps {
		for _, c := range []struct {
			what string
			m    Model
			want []string
		}{
			{"remove", goldenCaseModel(t, "remove-confirm", 40, 16), []string{"Its entry leaves", "needed.", "type blog  "}},
			{"orphan discard", goldenCaseModel(t, "draft-orphan-discard", 40, 16), []string{"Its app is no longer", "Volumes are kept.", "type ledger"}},
			{"discard", uiModel(t, 40, 16, discard), []string{"Stops its containers", "type ledger"}},
			{"cred remove", longRemoveModel(t), []string{"Remove the credential for", "ledger-with-a-name-00", "ledger-with-a-name-19", "type git.example"}},
			{"setup", uiModel(t, 40, 16, setupUI), []string{"Git credentials", "Notifications", "Service install"}},
			{"publish", uiModel(t, 40, 16, *publishConfirmUI()), []string{"Push the full history", "ssh://git@git.example/a-long-g", "roup/ledger-with-a-long-name.g", "it on main?", "type ledger"}},
			{"clashes", goldenCaseModel(t, "draft-clashes-many", 40, 16), []string{"✗ port 8080/tcp", "· external network proxy", "port 8443/tcp", "external volume", "own volume"}},
			{"seal", sealClashModel(t, 40, 16), []string{"cannot seal", "+4 more", "~ changed  compose.yaml", "@@ -1,12 +1,12 @@"}},
		} {
			start := boxText(t, c.m)
			all, end := scrollThrough(t, c.m, step)
			for _, w := range c.want {
				if !strings.Contains(all, w) {
					t.Errorf("%s by %s: %q is never shown:\n%s", c.what, name, w, all)
				}
			}
			for range 60 {
				end = key(t, end, kPgUp)
			}
			if got := boxText(t, end); got != start {
				t.Errorf("%s: back at the top the box is\n%s\nwant\n%s", c.what, got, start)
			}
		}
	}
}

// TestDialogScrollTag: a cut body names the rows on show at the right of the
// bottom border; one that fits does not.
func TestDialogScrollTag(t *testing.T) {
	bottom := func(m Model) string {
		rows := strings.Split(boxText(t, m), "\n")
		return rows[len(rows)-1]
	}
	m := longRemoveModel(t)
	d, _ := m.dialog()
	mb, _, h := m.dialogRows(d)
	n := len(mb.b.lines)
	if h != 11 || n <= h {
		t.Fatalf("%d of %d rows on show, want 11 of more", h, n)
	}
	if want := fmt.Sprintf(" 1-11/%d ─╯", n); !strings.HasSuffix(bottom(m), want) {
		t.Errorf("bottom border %q, want it to end in %q", bottom(m), want)
	}
	m = key(t, key(t, m, kPgDown), kPgDown)
	if want := fmt.Sprintf(" %d-%d/%d ─╯", n-10, n, n); !strings.HasSuffix(bottom(m), want) {
		t.Errorf("at the end: bottom border %q, want it to end in %q", bottom(m), want)
	}
	if b := bottom(goldenCaseModel(t, "draft-orphan-discard", 80, 24)); b != "╰"+strings.Repeat("─", 70)+"╯" {
		t.Errorf("a box that fits has the bottom border %q", b)
	}
}

// TestDialogScrollResets: a dialog opened again, and another step, start at
// their top.
func TestDialogScrollResets(t *testing.T) {
	m := longRemoveModel(t)
	ui, top := *m.draftUI, boxText(t, m)
	m = key(t, m, kPgDown)
	if boxText(t, m) == top {
		t.Fatal("pgdown did not scroll")
	}
	other := ui
	other.draft = "git2.example"
	other.creds = []model.Credential{{Host: "git2.example", UsedBy: ui.creds[0].UsedBy}}
	m.draftUI = &other
	if m = mustUpdate(t, m, spinMsg{}); m.dlg.off != 0 || !strings.Contains(boxText(t, m), " 1-11/") {
		t.Errorf("another dialog opened at row %d", m.dlg.off)
	}

	m = key(t, m, kPgDown)
	m.draftUI = nil
	m = mustUpdate(t, m, spinMsg{})
	m.draftUI = &other
	if m = mustUpdate(t, m, spinMsg{}); m.dlg.off != 0 {
		t.Errorf("opened again the dialog starts at row %d", m.dlg.off)
	}

	m = sealClashModel(t, 40, 16)
	m.draftUI.preview.Error = strings.Repeat("a long reason ", 30)
	m = key(t, m, kPgDown)
	if m.dlg.off == 0 {
		t.Fatal("pgdown did not scroll the seal preview")
	}
	if m = pressKeys(t, m, "c"); m.dlg.off != 0 || !strings.Contains(boxText(t, m), "6 clashes") {
		t.Errorf("the clash list opened at row %d:\n%s", m.dlg.off, boxText(t, m))
	}
}

// TestDialogKeepsFocusInView: on the smallest screen the focused field of a
// form is on show after each tab, and the picked row of a list after each j
// and k; typed letters go to the field and bring it back into view.
func TestDialogKeepsFocusInView(t *testing.T) {
	m := uiModel(t, 40, 16, draftUI{kind: dkAppForm, host: "demo"})
	m.draftUI.err = strings.Repeat("a refusal of many words ", 8)
	m = mustUpdate(t, m, spinMsg{}) // the refusal has been on show
	for i := range 2 * afFields {
		label := []string{"name", "repo", "ref", "path", "host", "secretEnv"}[i%afFields]
		if box := boxText(t, m); i > 0 && !strings.Contains(box, "│  "+label+" ") {
			t.Errorf("tab %d: field %s is not on show:\n%s", i, label, box)
		}
		m = pressKeys(t, m, "tab")
	}
	for range 5 {
		m = key(t, m, kPgDown)
	}
	if strings.Contains(boxText(t, m), "│  name ") {
		t.Fatal("pgdown did not scroll the field away")
	}
	m = pressKeys(t, m, "jk")
	if m.draftUI.af[afName] != "jk" || !strings.Contains(boxText(t, m), "jk▏") {
		t.Errorf("typed jk: name %q, box\n%s", m.draftUI.af[afName], boxText(t, m))
	}

	ui := draftUI{kind: dkRollbackPick, draft: "ledger"}
	for i := range 30 {
		ui.items = append(ui.items, fmt.Sprint(i))
		ui.label = append(ui.label, fmt.Sprintf("seal-%02d", i))
	}
	m = uiModel(t, 40, 16, ui)
	for _, k := range []string{"j", "k"} {
		for range 29 {
			m = pressKeys(t, m, k)
			if want := fmt.Sprintf("▸ seal-%02d", m.draftUI.cur); !strings.Contains(boxText(t, m), want) {
				t.Fatalf("after %s the row %q is not on show:\n%s", k, want, boxText(t, m))
			}
		}
	}
	if m.draftUI.cur != 0 {
		t.Errorf("29 j and 29 k end on row %d, want 0", m.draftUI.cur)
	}
}

// TestDialogShowsNewRefusal: a refusal that lands below the rows on show is
// scrolled to, and so is a prompt when it is typed in.
func TestDialogShowsNewRefusal(t *testing.T) {
	const prompt = "type git.example"
	m := longRemoveModel(t)
	if strings.Contains(boxText(t, m), prompt) {
		t.Fatal("the prompt fits: the test needs a longer dialog")
	}
	if m = pressKeys(t, m, "x"); !strings.Contains(boxText(t, m), "│  x▏") {
		t.Errorf("typing did not bring the prompt into view:\n%s", boxText(t, m))
	}
	m = pressKeys(t, m, "enter")
	if box := boxText(t, m); !strings.Contains(box, "│  x▏") || !strings.Contains(box, "remove it ") {
		t.Errorf("the refusal is not on show:\n%s", box)
	}
}

// TestDialogBlankRowsGoFirst: on a short screen the blank rows are left out
// before any text scrolls.
func TestDialogBlankRowsGoFirst(t *testing.T) {
	m := goldenCaseModel(t, "actions", 60, 16) // two rows of text, three actions, the line under them, five blank rows
	box := boxText(t, m)
	for _, want := range []string{"Auto-sync is on", "s stop", "r restart", "t start and u unpause ("} {
		if !strings.Contains(box, want) {
			t.Errorf("box lost %q:\n%s", want, box)
		}
	}
	mb := newDialogBody(36)
	for i := range 4 {
		mb.row(fmt.Sprint(i))
		mb.gap()
	}
	mb.focus = rowSpan{y: 5, h: 1} // the third row
	got := mb.fit(6)
	var rows []string
	for _, ln := range got.b.lines {
		rows = append(rows, strings.TrimSpace(ln))
	}
	if want := "[ 0  1 2 3]"; fmt.Sprint(rows) != want || rows[got.focus.y] != "2" {
		t.Errorf("fit(6) = %v with the focus on %d, want %s on 2", rows, got.focus.y, want)
	}
	if n := len(mb.fit(1).b.lines); n != 4 {
		t.Errorf("fit(1) keeps %d rows, want the four of text", n)
	}
}

// TestDialogListsFillTheRoom: a dialog that scrolls a list by itself shows as
// much of it as the screen has room for.
func TestDialogListsFillTheRoom(t *testing.T) {
	m := goldenCaseModel(t, "palette", 120, 32)
	if got := len(strings.Split(boxText(t, m), "\n")); got != 30 {
		t.Errorf("the palette is %d rows at 32, want the 30 between the bars", got)
	}
	m = goldenCaseModel(t, "palette", 310, 87)
	if got := m.paletteShown(); got != paletteList {
		t.Errorf("the palette shows %d lines at 87, want %d", got, paletteList)
	}
	m = goldenCaseModel(t, "draft-seal-clashes", 310, 87)
	if box := boxText(t, m); strings.Contains(box, " 1-") && strings.Contains(box, " ─╯") {
		t.Errorf("a diff that fits has a count on its border:\n%s", box)
	}
}

// TestWrapWordsKeepsLongWords: a word longer than the width goes on in the
// next line; nothing of it is dropped.
func TestWrapWordsKeepsLongWords(t *testing.T) {
	for _, c := range []struct {
		s    string
		w    int
		want string
	}{
		{"to abcdefghij on x", 4, "to|abcd|efgh|ij|on x"},
		{"abcd ef", 4, "abcd|ef"},
		{"界界界", 4, "界界|界"},
	} {
		if got := strings.Join(wrapWords(c.s, c.w), "|"); got != c.want {
			t.Errorf("wrapWords(%q, %d) = %q, want %q", c.s, c.w, got, c.want)
		}
	}
}

// TestPublishResultKeepsIndent: the entry to paste keeps its YAML indentation.
func TestPublishResultKeepsIndent(t *testing.T) {
	for _, c := range dialogCases() {
		if c.name != "publish-result" {
			continue
		}
		box := boxText(t, c.model(t, 80, 24))
		for _, want := range []string{"│  apps: ", "│    - name: ledger ", "│      ref: main "} {
			if !strings.Contains(box, want) {
				t.Errorf("box lacks %q:\n%s", want, box)
			}
		}
	}
}

// wheel is one notch of the wheel over the middle of the screen.
func wheel(t *testing.T, m Model, b tea.MouseButton) Model {
	t.Helper()
	return mustUpdate(t, m, tea.MouseWheelMsg(tea.Mouse{Button: b, X: m.width / 2, Y: m.height / 2}))
}

// longRows are n names with a number each, longer lists than any box here.
func longRows(n int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("row-%02d", i))
	}
	return out
}

// longCreds is a credential per name.
func longCreds(names []string) []model.Credential {
	var out []model.Credential
	for _, n := range names {
		out = append(out, model.Credential{Host: n, Username: "bot"})
	}
	return out
}

// TestDialogCursorAlwaysShown: whatever moves the cursor or changes what fits,
// a list's selected row is drawn, so no key acts on a row that is not shown.
func TestDialogCursorAlwaysShown(t *testing.T) {
	rows := longRows(40)
	setup := []string{"Git credentials", "Apps", "Notifications", "Service install"}
	picked := func(names []string) func(Model) string {
		return func(m Model) string { return names[m.draftUI.cur] }
	}
	cases := []struct {
		name string
		ui   *draftUI // nil: the palette
		row  func(Model) string
	}{
		{"rollback", &draftUI{kind: dkRollbackPick, draft: "ledger", items: rows, label: rows}, picked(rows)},
		{"edit", &draftUI{kind: dkEditPick, draft: "ledger", items: rows}, picked(rows)},
		{"edit, long title", &draftUI{kind: dkEditPick, draft: strings.Repeat("ledger-", 15), items: rows}, picked(rows)},
		{"creds", &draftUI{kind: dkCreds, creds: longCreds(rows)}, picked(rows)},
		{"creds refused", &draftUI{kind: dkCreds, creds: longCreds(rows), err: strings.Repeat("a refusal of many words ", 8)}, picked(rows)},
		{"setup", &draftUI{kind: dkSetup, creds: longCreds(rows[:12])}, func(m Model) string {
			return []string{"✓ ", "✓ ", "○ ", "· "}[m.draftUI.cur] + setup[m.draftUI.cur]
		}},
		{"palette", nil, func(m Model) string {
			rows := m.paletteRows()
			row := rows[m.paletteCursor(rows)].item
			return row.mark + " " + row.label
		}},
	}
	sizes := []struct{ w, h int }{{40, 16}, {80, 20}, {80, 24}}
	for _, c := range cases {
		for i, size := range sizes {
			t.Run(fmt.Sprintf("%s-%dx%d", c.name, size.w, size.h), func(t *testing.T) {
				t.Parallel()
				var m Model
				if c.ui != nil {
					ui := *c.ui
					m = uiModel(t, size.w, size.h, ui)
				} else {
					m = paletteOn(t, size.w, size.h, "blog")
				}
				rng := rand.New(rand.NewSource(int64(i)))
				seen := map[string]bool{}
				for step := range 120 {
					var what string
					switch k := rng.Intn(12); {
					case k < 2:
						what, m = "down", pressKeys(t, m, "down")
					case k < 4:
						what, m = "up", key(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
					case k < 6:
						what, m = "pgdown", key(t, m, kPgDown)
					case k < 7:
						what, m = "pgup", key(t, m, kPgUp)
					case k < 9:
						what, m = "wheel down", wheel(t, m, tea.MouseWheelDown)
					case k < 10:
						what, m = "wheel up", wheel(t, m, tea.MouseWheelUp)
					default:
						to := sizes[rng.Intn(len(sizes))]
						what, m = fmt.Sprint("resize ", to), mustUpdate(t, m, tea.WindowSizeMsg{Width: to.w, Height: to.h})
					}
					want := c.row(m)
					seen[want] = true
					want = m.icons.Sel + " " + want
					if c.ui != nil {
						want = "▸ " + c.row(m)
					}
					if box := boxText(t, m); !strings.Contains(box, ansi.Truncate(want, 24, "")) {
						t.Fatalf("step %d, %s: the row %q is not on show:\n%s", step, what, want, box)
					}
				}
				if len(seen) < 4 {
					t.Errorf("the cursor was on %d rows only: the test moves too little", len(seen))
				}
			})
		}
	}
}

// TestDialogCursorPages: pgdown and pgup move a list's cursor by the rows on
// show, a wheel notch by one, and enter takes the row they end on.
func TestDialogCursorPages(t *testing.T) {
	rows := longRows(30)
	m := uiModel(t, 40, 16, draftUI{kind: dkRollbackPick, draft: "ledger", items: rows, label: rows})
	at := func(what string, want int) {
		t.Helper()
		if m.draftUI.cur != want {
			t.Fatalf("%s: cursor on %d, want %d", what, m.draftUI.cur, want)
		}
	}
	m = key(t, m, kPgDown) // 11 rows on show
	at("pgdown", 11)
	m = wheel(t, m, tea.MouseWheelDown)
	at("wheel down", 12)
	m = wheel(t, m, tea.MouseWheelUp)
	at("wheel up", 11)
	m = key(t, m, kPgUp)
	at("pgup", 0)
	for range 4 {
		m = key(t, m, kPgDown)
	}
	at("pgdown to the end", 29)
	if box := boxText(t, m); !strings.Contains(box, "keep the history.") {
		t.Errorf("on the last row the text under the list is not on show:\n%s", box)
	}
	if m = pressKeys(t, m, "enter"); m.draftUI.kind != dkRollbackConfirm || m.draftUI.seal != "row-29" {
		t.Errorf("enter took %q, want row-29", m.draftUI.seal)
	}

	// The checklist's rows are taller than one: a page is the items on show.
	m = uiModel(t, 40, 16, draftUI{kind: dkSetup})
	m = key(t, m, kPgDown)
	at("checklist pgdown", 3)

	// Back on the first row the list is at its top.
	m = uiModel(t, 40, 16, draftUI{kind: dkCreds, creds: longCreds(rows)})
	for range 4 {
		m = key(t, m, kPgDown)
	}
	for range 29 {
		m = pressKeys(t, m, "k")
	}
	if box := boxText(t, m); m.draftUI.cur != 0 || m.dlg.off != 0 {
		t.Errorf("on row %d the list is not at its top:\n%s", m.draftUI.cur, box)
	}
}

// TestDialogCursorAfterListLands: a credentials list that comes back shorter,
// or a refusal under it, leaves the selected row on show.
func TestDialogCursorAfterListLands(t *testing.T) {
	m := uiModel(t, 80, 20, draftUI{kind: dkCreds, creds: longCreds(longRows(40))})
	for range 5 {
		m = key(t, m, kPgDown)
	}
	m = mustUpdate(t, m, credListMsg{creds: longCreds(longRows(25))})
	if box := boxText(t, m); m.draftUI.cur != 24 || !strings.Contains(box, "▸ row-24") {
		t.Errorf("a shorter list: cursor %d, box\n%s", m.draftUI.cur, box)
	}
	for range 3 {
		m = key(t, m, kPgUp)
	}
	m = mustUpdate(t, m, credListMsg{err: fmt.Errorf("the daemon is gone")})
	if box := boxText(t, m); m.draftUI.err == "" || !strings.Contains(box, "▸ "+m.draftUI.creds[m.draftUI.cur].Host) {
		t.Errorf("a refusal: cursor %d, err %q, box\n%s", m.draftUI.cur, m.draftUI.err, box)
	}
}

// refusedForm is the add-app form at w×h with a refusal longer than the box at
// 40x16, which has been on show.
func refusedForm(t *testing.T, w, h int) Model {
	t.Helper()
	m := uiModel(t, w, h, draftUI{kind: dkAppForm, host: "demo"})
	m.draftUI.err = strings.Repeat("a refusal of many words ", 12)
	return mustUpdate(t, m, spinMsg{})
}

// TestDialogFieldComesBack: a paste, a click on enter, a resize and a refusal
// bring a form's focused field into view; a reader's own scroll does not get
// undone by anything else.
func TestDialogFieldComesBack(t *testing.T) {
	const name = "│  name "
	away := refusedForm(t, 40, 16)
	for range 5 {
		away = key(t, away, kPgDown)
	}
	if strings.Contains(boxText(t, away), name) {
		t.Fatal("pgdown did not scroll the field away")
	}
	// scrolled is that model with a form of its own to change.
	scrolled := func() Model {
		m, ui := away, *away.draftUI
		m.draftUI = &ui
		return m
	}
	if m := mustUpdate(t, mustUpdate(t, scrolled(), spinMsg{}), tickMsg(goldenNow)); m.dlg.off != away.dlg.off {
		t.Errorf("a tick moved the reader from row %d to %d", away.dlg.off, m.dlg.off)
	}
	if m := wheel(t, scrolled(), tea.MouseWheelUp); m.dlg.off != away.dlg.off-3 {
		t.Errorf("a wheel notch went from row %d to %d, want 3 up", away.dlg.off, m.dlg.off)
	}
	if m := mustUpdate(t, scrolled(), tea.PasteMsg{Content: "shop"}); !strings.Contains(boxText(t, m), "shop▏") {
		t.Errorf("a paste is not on show:\n%s", boxText(t, m))
	}
	if m := mustClickHit(t, scrolled(), "dlgkey:enter"); !strings.Contains(boxText(t, m), name) {
		t.Errorf("a click on enter did not bring the field back:\n%s", boxText(t, m))
	}
	if m := mustUpdate(t, scrolled(), tea.WindowSizeMsg{Width: 41, Height: 16}); !strings.Contains(boxText(t, m), name) {
		t.Errorf("a resize did not bring the field back:\n%s", boxText(t, m))
	}
	m := scrolled()
	m.draftUI.err = "another refusal"
	if box := boxText(t, mustUpdate(t, m, spinMsg{})); !strings.Contains(box, name) || !strings.Contains(box, "another refusal") {
		t.Errorf("a new refusal: the field and it are not both on show:\n%s", box)
	}

	// A form with its focus on the last field, made shorter.
	m = refusedForm(t, 120, 40)
	m.draftUI.field = afSecret
	m.draftUI.af[afName] = "shop"
	m = mustUpdate(t, m, spinMsg{})
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 40, Height: 16})
	if !strings.Contains(boxText(t, m), "│  secretEnv ") {
		t.Errorf("a smaller screen hides the focused field:\n%s", boxText(t, m))
	}
}

// TestDialogResizeKeepsReader: a resize keeps a text at its top while the
// prompt under it is out of view, and keeps a prompt that is in view.
func TestDialogResizeKeepsReader(t *testing.T) {
	m := longRemoveModel(t)
	if m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 42, Height: 17}); m.dlg.off != 0 {
		t.Errorf("a resize moved the reader to row %d", m.dlg.off)
	}
	m = pressKeys(t, m, "x")
	m = mustUpdate(t, m, tea.WindowSizeMsg{Width: 40, Height: 16})
	if !strings.Contains(boxText(t, m), "│  x▏") {
		t.Errorf("a resize hid the prompt being typed in:\n%s", boxText(t, m))
	}
}

// TestDialogOpensOnItsField: a form or a list opens with its focus in view,
// and a step that opens with a refusal shows it.
func TestDialogOpensOnItsField(t *testing.T) {
	m := uiModel(t, 40, 16, draftUI{kind: dkCreds, creds: longCreds(longRows(30)), cur: 20})
	if !strings.Contains(boxText(t, m), "▸ row-20") {
		t.Errorf("the list opened without its cursor:\n%s", boxText(t, m))
	}
	m = uiModel(t, 40, 16, draftUI{kind: dkFromApp, from: strings.Repeat(longName, 5), field: faSecret})
	if !strings.Contains(boxText(t, m), "│  app secret ") {
		t.Errorf("the form opened without its field:\n%s", boxText(t, m))
	}
	ui := *longRemoveModel(t).draftUI
	ui.err = "the daemon is gone"
	if m = uiModel(t, 40, 16, ui); !strings.Contains(boxText(t, m), "the daemon is gone") {
		t.Errorf("the step opened without its refusal:\n%s", boxText(t, m))
	}
}

// longName is an app name of 65 characters.
var longName = strings.Repeat("ledger-", 9) + "xy"

// longNameModel is the golden model at w×h with blog called longName.
func longNameModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	b := testBackend(m)
	for i := range b.Apps {
		if b.Apps[i].App == "blog" {
			b.Apps[i].App = longName
		}
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// squash is s without its white space, so text wrapped anywhere matches.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }

// TestDialogLongTitle: a title cut at the border is all there in the body, in
// Text, in every dialog; one that fits adds no row.
func TestDialogLongTitle(t *testing.T) {
	down := func(m Model) Model { return key(t, m, kPgDown) }
	for _, size := range []struct{ w, h int }{{40, 16}, {80, 20}} {
		m := longNameModel(t, size.w, size.h)
		m = withLive(t, m, longName, "running")
		m.confirm = &confirmState{app: longName, action: "stop"}
		m = mustUpdate(t, m, spinMsg{})
		all, _ := scrollThrough(t, m, down)
		if !strings.Contains(squash(all), "Stop"+longName+"ondemo?") {
			t.Errorf("%dx%d: the confirm does not name its app and host:\n%s", size.w, size.h, all)
		}
		for _, want := range []string{"Stops" + longName + "-web-1.", "Auto-syncisheld"} {
			if !strings.Contains(squash(all), want) {
				t.Errorf("%dx%d: the confirm lost %q:\n%s", size.w, size.h, want, all)
			}
		}
	}

	for _, c := range dialogCases() {
		m := c.model(t, 40, 16)
		d, _ := m.dialog()
		all, _ := scrollThrough(t, m, down)
		first := strings.Split(all, "\n")
		if first[0] == "" { // the blank row under the border
			first = first[1:]
		}
		cut := ansi.StringWidth(c.title) > 30
		if got := strings.HasPrefix(squash(strings.Join(first, "")), squash(c.title)); got != cut {
			t.Errorf("%s: body starts with the title: %v, want %v (title %q)\n%s", c.name, got, cut, d.title, all)
		}
	}

	// The border has room for 66 cells of title at 80; the 67th adds the rows.
	m := goldenModel(t, 80, 24)
	short, long := m.dialogBody(dialogW, strings.Repeat("x", 66)), m.dialogBody(dialogW, strings.Repeat("x", 67))
	if len(short.b.lines) != 1 || len(long.b.lines) != 4 || len(long.spare) != 2 {
		t.Errorf("bodies start with %d and %d rows (%d blank), want 1 and 4 (2 blank)", len(short.b.lines), len(long.b.lines), len(long.spare))
	}
	want := lipgloss.NewStyle().Foreground(r(m.opts.Theme).Text).Render(strings.Repeat("x", 66))
	if !strings.Contains(long.b.lines[1], want) {
		t.Errorf("the title's row is %q, want it in Text", long.b.lines[1])
	}
}

// TestDialogConfirmUnknownApp: a confirm for an app the snapshot has lost
// names the app alone.
func TestDialogConfirmUnknownApp(t *testing.T) {
	m := goldenModel(t, 80, 24)
	m.confirm = &confirmState{app: "gone", action: "stop"}
	if box := boxText(t, m); !strings.Contains(box, "─ Stop gone? ─") {
		t.Errorf("box is\n%s", box)
	}
}

// TestDialogPagingDoesNotCancel: pgup, pgdown and the wheel scroll Actions, with its
// cursor, and Confirm; no key that is not theirs closes them.
func TestDialogPagingDoesNotCancel(t *testing.T) {
	open := map[string]func(m *Model){
		"actions": func(m *Model) { m.actionsOpen, m.actionsFor = true, longName; m.moveActions(0) },
		"confirm": func(m *Model) { m.confirm = &confirmState{app: strings.Repeat(longName, 6), action: "stop"} },
	}
	for name, open := range open {
		m := withLive(t, longNameModel(t, 40, 16), longName, "running", "exited", "paused")
		open(&m)
		m = mustUpdate(t, m, spinMsg{})
		if other := pressKeys(t, m, "x", "z"); other.activeOverlay() != m.activeOverlay() || m.activeOverlay() == ovNone {
			t.Fatalf("%s: overlay %v, after other keys %v", name, m.activeOverlay(), other.activeOverlay())
		}
		if down := key(t, m, kPgDown); down.dlg.off == 0 || down.activeOverlay() != m.activeOverlay() {
			t.Errorf("%s: pgdown: row %d, overlay %v", name, down.dlg.off, down.activeOverlay())
		} else if up := key(t, down, kPgUp); up.dlg.off != 0 || up.activeOverlay() != m.activeOverlay() {
			t.Errorf("%s: pgup: row %d, overlay %v", name, up.dlg.off, up.activeOverlay())
		}
		if down := wheel(t, m, tea.MouseWheelDown); down.dlg.off == 0 {
			t.Errorf("%s: the wheel did not scroll", name)
		} else if up := wheel(t, down, tea.MouseWheelUp); up.dlg.off != 0 {
			t.Errorf("%s: the wheel up is at row %d", name, up.dlg.off)
		}
	}
}

// TestDialogActionRows: an action row is a hit over its whole width, and the
// key line has enter and esc.
func TestDialogActionRows(t *testing.T) {
	m := goldenCaseModel(t, "actions", 120, 32)
	f := m.draw()
	n := 0
	for _, h := range f.hits {
		if strings.HasPrefix(h.id, "action:") {
			n++
			if h.w != 66 || f.hitAt(h.x+65, h.y) != h.id {
				t.Errorf("%s is %d cells wide, want 66", h.id, h.w)
			}
		} else if h.id != "dlgkey:esc" && h.id != "dlgkey:enter" {
			t.Errorf("unexpected hit %q", h.id)
		}
	}
	if n != 3 {
		t.Errorf("%d action rows, want 3", n)
	}
	if box := boxText(t, m); !strings.Contains(box, "│  ↑/↓ move   enter run   esc cancel  ") {
		t.Errorf("not the key line:\n%s", box)
	}
}

// TestDialogKeyLineKeepsEnter: without esc the last key stays however narrow
// the line is.
func TestDialogKeyLineKeepsEnter(t *testing.T) {
	m := goldenModel(t, 80, 24)
	line := stripANSI(m.keyLine([][2]string{{"j/k", "scroll"}, {"enter", "close"}}, 12).lines[0])
	if strings.TrimSpace(line) != "enter close" {
		t.Errorf("key line is %q, want enter alone", line)
	}
}

// tallClashes is n clashes, the first six with a long message.
func tallClashes(n int) []model.DraftClash {
	var out []model.DraftClash
	for i := range n {
		c := model.DraftClash{Message: fmt.Sprintf("clash-%02d", i), Blocking: true}
		if i < 6 {
			c.Message += strings.Repeat(" long words", 3+i*2)
		}
		out = append(out, c)
	}
	return out
}

// TestDialogClashesPageUp: paging the clash list shows every clash and every
// word of it in both directions, whatever their heights.
func TestDialogClashesPageUp(t *testing.T) {
	var words []string
	for i := range 60 {
		words = append(words, fmt.Sprintf("word%02d", i))
	}
	clashes := tallClashes(12)
	clashes[7].Message = strings.Join(words, " ") // taller than the box at 40x16
	for i := range 12 {
		if i != 7 {
			words = append(words, fmt.Sprintf("clash-%02d", i))
		}
	}
	for _, size := range []struct{ w, h int }{{40, 16}, {80, 20}, {80, 24}} {
		m := uiModel(t, size.w, size.h, draftUI{kind: dkClashes, draft: "ledger", clashes: clashes})
		start := boxText(t, m)
		down, end := scrollThrough(t, m, func(m Model) Model { return key(t, m, kPgDown) })
		up, top := scrollThrough(t, end, func(m Model) Model { return key(t, m, kPgUp) })
		for _, w := range words {
			if !strings.Contains(down, w) || !strings.Contains(up, w) {
				t.Errorf("%dx%d: %s shown going down %v, up %v", size.w, size.h, w, strings.Contains(down, w), strings.Contains(up, w))
			}
		}
		if got := boxText(t, top); got != start {
			t.Errorf("%dx%d: back at the top the box is\n%s\nwant\n%s", size.w, size.h, got, start)
		}
	}
}

// longSeal is the seal preview at w×h with a long reason and a diff of 63 lines; open
// puts it in a draft that can be sealed, so it has the message's field.
func longSeal(t *testing.T, w, h int, open bool) Model {
	t.Helper()
	m := sealClashModel(t, w, h)
	pv := &m.draftUI.preview
	pv.Error = strings.Repeat("a long reason ", 30)
	pv.Diffs[0].Text = strings.TrimSuffix(strings.Repeat("+line\n", 63), "\n")
	if open {
		pv.Error, pv.Token = "", "tok"
	}
	return mustUpdate(t, m, spinMsg{})
}

// TestDialogSealPagesBack: the seal preview's text and diff scroll as one, and pgup goes
// back through the positions pgdown went through.
func TestDialogSealPagesBack(t *testing.T) {
	m := longSeal(t, 40, 16, false)
	walk := func(k tea.KeyPressMsg) (at []int) {
		for {
			at = append(at, m.dlg.off)
			if m = key(t, m, k); at[len(at)-1] == m.dlg.off {
				return at
			}
		}
	}
	down := walk(kPgDown)
	if len(down) < 6 || down[1] != 11 || down[2] != 22 {
		t.Fatalf("pgdown went through %v, want pages of 11 rows", down)
	}
	up := walk(kPgUp)
	slices.Reverse(up)
	if fmt.Sprint(up) != fmt.Sprint(down) {
		t.Errorf("pgup went back through %v, pgdown through %v", up, down)
	}
}

// TestDialogSealKeepsMessage: wherever the diff is scrolled to, the message's field and a
// refusal of it stay on show; a wheel notch moves 3 rows and an arrow 1.
func TestDialogSealKeepsMessage(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}, {40, 16}} {
		m := pressKeys(t, longSeal(t, size[0], size[1], true), "enter")
		d, _ := m.dialog()
		if _, _, h := m.dialogRows(d); h < 8 {
			t.Errorf("%v: %d rows of the diff are on show, want 8 or more", size, h)
		}
		last := m.dlg.off
		for range 60 {
			box := boxText(t, m)
			if !strings.Contains(box, "│  message     ▏") || !strings.Contains(box, "the message is one line") || !strings.Contains(box, "enter seal") {
				t.Fatalf("%v: at row %d the message, its refusal or the keys are gone:\n%s", size, m.dlg.off, box)
			}
			m = key(t, m, kPgDown)
		}
		if m.dlg.off == last {
			t.Errorf("%v: pgdown did not scroll", size)
		}
		m = key(t, m, kPgUp)
		at := m.dlg.off
		if m = wheel(t, m, tea.MouseWheelUp); m.dlg.off != at-3 {
			t.Errorf("%v: a wheel notch went from row %d to %d", size, at, m.dlg.off)
		}
		if m = pressKeys(t, m, "up"); m.dlg.off != at-4 {
			t.Errorf("%v: up went from row %d to %d", size, at-3, m.dlg.off)
		}
	}
}

// TestDialogEventLongTitle: an operation or event whose title takes the whole
// box still scrolls to the end of its text.
func TestDialogEventLongTitle(t *testing.T) {
	m := eventModalModel(t, 40, 16)
	em := *m.eventModal
	em.ev.App = strings.Repeat("ledger-", 35)
	em.ev.Summary = strings.Repeat("many words ", 10) + "the-end"
	m.eventModal = &em
	m = mustUpdate(t, m, spinMsg{})
	all, _ := scrollThrough(t, m, func(m Model) Model { return key(t, m, kPgDown) })
	if !strings.Contains(squash(all), em.ev.App+"·syncfailed") || !strings.Contains(all, " · sync") || !strings.Contains(all, "the-end") {
		t.Errorf("not all of the event is shown:\n%s", all)
	}
}

// TestDialogRefusalUnderLongList: a refusal shows with the picked row wherever
// the cursor is in a list longer than the box, and a long one is cut.
func TestDialogRefusalUnderLongList(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {80, 20}, {40, 16}} {
		for _, cur := range []int{0, 15, 29} {
			name := fmt.Sprintf("%dx%d, row %d", size[0], size[1], cur)
			m := uiModel(t, size[0], size[1], draftUI{kind: dkCreds, creds: longCreds(longRows(30)), cur: cur})
			m = mustUpdate(t, m, credListMsg{err: errors.New("used by blog")})
			row := fmt.Sprintf("▸ row-%02d", cur)
			if box := boxText(t, m); !strings.Contains(box, "used by blog") || !strings.Contains(box, row) || !strings.Contains(box, "esc close") {
				t.Errorf("%s: want the refusal, %q and the key line:\n%s", name, row, box)
			}
			m = mustUpdate(t, m, credListMsg{err: errors.New(strings.Repeat("a long refusal ", 60))})
			if box := boxText(t, m); !strings.Contains(box, "a long refusal") || !strings.Contains(box, "…") || !strings.Contains(box, row) {
				t.Errorf("%s: want a cut refusal and %q:\n%s", name, row, box)
			}
			if _, y0, _, y1 := findBox(t, name, m, cellGrid(m)); y0 < 1 || y1 > size[1]-2 {
				t.Errorf("%s: the box is on rows %d to %d, over a bar", name, y0, y1)
			}
		}
	}
}

// frameHas is whether the drawn frame has a hit with the given id.
func frameHas(m Model, id string) bool {
	for _, h := range m.draw().hits {
		if h.id == id {
			return true
		}
	}
	return false
}
