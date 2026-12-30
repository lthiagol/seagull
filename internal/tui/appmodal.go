package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The app modal (draftmodal.go's dialog): I adds a config app from a repo, after a
// pre-check whose result shows under the form; X removes a config app after a typed name. The
// keys and the boxes follow the draft modal; the calls are the backend's
// CheckApp, AddApp and RemoveApp.

// The add-app form's fields, in tab order. The text fields live in draftUI.af
// at their index; afHost is the host chooser and has no text.
const (
	afName = iota
	afRepo
	afRef
	afPath
	afHost
	afSecret
	afFields
)

// appCheckedMsg is a pre-check that ended: the result, or its error. op is the
// logged operation the toast closes.
type appCheckedMsg struct {
	op   int
	name string
	chk  model.AppCheck
	err  error
}

// appSavedMsg is an add that ended: the app's check (a refusal carries its
// problems), or the error.
type appSavedMsg struct {
	op   int
	name string
	chk  model.AppCheck
	err  error
}

// appRemovedMsg is a removal that ended, or its error.
type appRemovedMsg struct {
	op   int
	name string
	err  error
}

// addAppHost is the host a new app goes to: the one whose page is open, else the
// selected row's host, else the selected app's host, else the first host.
func (m Model) addAppHost() string {
	if m.hostShown() {
		return m.pageHost
	}
	if h := m.selectedHost(); m.hostIndex(h) >= 0 {
		return h
	}
	if st, ok := m.statusOf(m.selectedApp()); ok && m.hostIndex(st.Host) >= 0 {
		return st.Host
	}
	return m.firstHost()
}

// openAddApp opens the add-app form on addAppHost.
func (m *Model) openAddApp() {
	m.draftUI = &draftUI{kind: dkAppForm, host: m.addAppHost()}
}

// onAppRow is the enabled test of X: the cursor is on an app's own row. A host
// header would otherwise stand for its first app, so X there does nothing. With
// the Overview or a host's page focused these keys are off (sidebarHidden).
func onAppRow(m Model) bool {
	if m.sidebarHidden() {
		return false
	}
	return m.rowApp() != ""
}

// openRemoveApp opens the typed-name confirm for the selected config app. A
// draft or a preview is discarded with D, so X says so instead.
func (m *Model) openRemoveApp() {
	app := m.selectedApp()
	switch {
	case app == "":
		m.setMsg("select an app to remove", false)
	case m.isDraft(app):
		m.setMsg("a draft is discarded with D", false)
	case m.isPreview(app):
		m.setMsg("a preview is discarded with D", false)
	default:
		m.draftUI = &draftUI{kind: dkAppRemove, draft: app}
	}
}

// addAppKey runs a key in the add-app form: tab and arrows move between the
// fields, left/right choose the host, typing fills a text field, and enter
// checks the app, or saves what passed the check. An edit drops the check. Nothing is
// read while a check or a save runs.
func (m Model) addAppKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if ui.loading {
		return m, nil
	}
	if msg.String() == "enter" {
		if ui.chk != nil && ui.chk.OK {
			return m.saveApp()
		}
		return m.checkApp()
	}
	was := ui.af
	ui.formKey(msg, afFields, func(step int) {
		if ui.field == afHost {
			ui.host = m.stepHost(ui.host, step)
			ui.edited()
		}
	})
	if ui.af != was {
		ui.edited()
	}
	return m, nil
}

// edited drops what the add-app check found: it was about another spec.
func (ui *draftUI) edited() {
	if ui.kind == dkAppForm && ui.chk != nil {
		ui.chk, ui.err, ui.settled = nil, "", time.Time{}
	}
}

// settlePause is how long what a check found is on show before enter acts on it: enter
// also started the check, and a held or doubled one must not save what nobody read.
const settlePause = 700 * time.Millisecond

// strayEnter reports whether an enter pressed now comes too soon after a check landed.
func (ui *draftUI) strayEnter(now time.Time) bool { return stray(&ui.settled, now, settlePause) }

// checkApp runs the pre-check of the form's app as a logged operation; its
// result lands as an appCheckedMsg. A blank name or repo is refused here, with
// no call.
func (m Model) checkApp() (Model, tea.Cmd) {
	ui := m.draftUI
	name := strings.TrimSpace(ui.af[afName])
	if name == "" {
		ui.err = "name the app"
		return m, nil
	}
	repo := strings.TrimSpace(ui.af[afRepo])
	if repo == "" {
		ui.err = "type the repo URL: no credentials in it"
		return m, nil
	}
	host, ok := m.liveHost(ui)
	if !ok {
		return m, nil
	}
	spec := model.AppSpec{Name: name, Repo: repo, Ref: strings.TrimSpace(ui.af[afRef]),
		Path: strings.TrimSpace(ui.af[afPath]), Host: host, SecretEnv: strings.TrimSpace(ui.af[afSecret])}
	ui.spec, ui.chk, ui.loading, ui.err = spec, nil, true, ""
	ui.op = m.startOp("check", name)
	op, backend, ctx := ui.op, m.backend, m.ctx
	return m, func() tea.Msg {
		chk, err := backend.CheckApp(ctx, spec)
		return appCheckedMsg{op: op, name: name, chk: chk, err: err}
	}
}

// saveApp adds the app exactly as it was checked.
func (m Model) saveApp() (Model, tea.Cmd) {
	ui := m.draftUI
	if ui.host = ui.spec.Host; m.hostIndex(ui.host) < 0 {
		ui.edited() // the form goes on with another host, which was not checked
	}
	if _, ok := m.liveHost(ui); !ok {
		return m, nil
	}
	spec := ui.spec
	ui.loading, ui.err = true, ""
	ui.op = m.startOp("add", spec.Name)
	op, backend, ctx := ui.op, m.backend, m.ctx
	return m, func() tea.Msg {
		chk, err := backend.AddApp(ctx, spec)
		return appSavedMsg{op: op, name: spec.Name, chk: chk, err: err}
	}
}

// removeAppKey runs a key in the remove confirm: the typed name is matched
// exactly, then enter removes the app.
func (m Model) removeAppKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if !ui.typedName(msg, m.label(ui.draft), "remove it") {
		return m, nil
	}
	name := ui.draft
	m.draftUI = nil
	op := m.startOp("remove", name)
	backend, ctx := m.backend, m.ctx
	return m, func() tea.Msg {
		err := backend.RemoveApp(ctx, name, name)
		return appRemovedMsg{op: op, name: name, err: err}
	}
}

// appMsg lands the add and remove calls. Each closes its logged operation with
// a toast; a landed add or removal re-reads the snapshot so the sidebar shows it.
func (m Model) appMsg(msg tea.Msg) (Model, tea.Cmd) {
	ui := m.draftUI
	switch msg := msg.(type) {
	case appCheckedMsg:
		open := ui != nil && ui.kind == dkAppForm && ui.loading && ui.op == msg.op
		if msg.err != nil {
			if open {
				ui.loading, ui.err = false, wireErr(msg.err)
				ui.settled = m.now().Add(settlePause)
			}
			cmd := m.finishOp(msg.op, "", msg.err)
			return m, cmd
		}
		cmd := m.finishOp(msg.op, "checked "+msg.name+": ok", nil)
		if !msg.chk.OK {
			cmd = m.finishOp(msg.op, "", fmt.Errorf("%d problem(s)", len(msg.chk.Problems)))
		}
		if open {
			ui.loading, ui.err = false, ""
			ui.checked(msg.chk, m.now())
		}
		return m, cmd

	case appSavedMsg:
		open := ui != nil && ui.kind == dkAppForm && ui.op == msg.op
		if msg.err != nil {
			cmd := m.finishOp(msg.op, "", msg.err)
			if open {
				ui.loading, ui.err = false, ""
				chk := msg.chk
				if len(chk.Problems) == 0 {
					// A refusal without a check (no config file): the error is the
					// problem.
					chk = *ui.chk
					chk.OK, chk.Problems = false, []string{wireErr(msg.err)}
				}
				ui.checked(chk, m.now())
			}
			return m, cmd
		}
		if open {
			m.draftUI = nil
		}
		cmd := m.finishOp(msg.op, "added "+msg.name+" (autoSync off)", nil)
		cmd = tea.Batch(cmd, m.requestRead())
		return m, cmd

	case appRemovedMsg:
		var cmd tea.Cmd
		if msg.err != nil {
			cmd = m.finishOp(msg.op, "", msg.err)
		} else {
			cmd = m.finishOp(msg.op, "removed "+m.label(msg.name), nil)
		}
		cmd = tea.Batch(cmd, m.requestRead())
		return m, cmd
	}
	return m, nil
}

// checked puts what a check found under the form, with the focus on the field that the
// first problem with a field is about.
func (ui *draftUI) checked(chk model.AppCheck, now time.Time) {
	ui.chk, ui.settled = &chk, now.Add(settlePause)
	for _, p := range chk.Problems {
		if f := problemField(p); f >= 0 {
			ui.field = f
			return
		}
	}
}

// problemField is the add-app field a problem of the check is about, by how the daemon
// starts it; -1 when it does not say.
func problemField(problem string) int {
	for _, p := range []struct {
		start string
		field int
	}{{"app name ", afName}, {"name ", afName}, {"host ", afHost}, {"path ", afPath}, {"secretEnv: ", afSecret}, {"repo ", afRepo}} {
		if strings.HasPrefix(problem, p.start) {
			return p.field
		}
	}
	return -1
}

// addTitle says how far the add-app form is.
func addTitle(ui *draftUI) string {
	switch {
	case ui.chk == nil:
		return "Add app"
	case ui.chk.OK:
		return "Add app · checked"
	case len(ui.chk.Problems) == 1:
		return "Add app · 1 thing to fix"
	}
	return fmt.Sprintf("Add app · %d things to fix", len(ui.chk.Problems))
}

// addFormBox writes the add-app form: its fields in tab order, then what the check does,
// or what it found.
func (m Model) addFormBox(mb *modalBody, rl roles, ui *draftUI) {
	mb.input(rl, "name", ui.af[afName], "", ui.field == afName)
	mb.input(rl, "repo", ui.af[afRepo], "", ui.field == afRepo)
	mb.input(rl, "ref", ui.af[afRef], "", ui.field == afRef)
	mb.input(rl, "path", ui.af[afPath], "", ui.field == afPath)
	m.hostChoice(mb, rl, ui, ui.field == afHost)
	mb.input(rl, "secretEnv", ui.af[afSecret], "", ui.field == afSecret)
	mb.gap()
	switch {
	case ui.chk != nil:
		y := len(mb.b.lines)
		m.addFound(mb, rl, ui)
		mb.refusal = mb.since(y)
	case ui.loading:
		mb.text("checking…", lipgloss.NewStyle().Foreground(rl.Dim))
	default:
		// The form has no placeholder for path, so this line says what it is.
		mb.text("enter checks it first: clone, the compose file at path, clashes, first diff. Nothing is saved or deployed yet.", lipgloss.NewStyle().Foreground(rl.Soft))
	}
}

// addFound writes what the check found, in the order it runs: the clone, the compose
// file, the clashes, the problems and the first diff.
func (m Model) addFound(mb *modalBody, rl roles, ui *draftUI) {
	soft, text := lipgloss.NewStyle().Foreground(rl.Soft), lipgloss.NewStyle().Foreground(rl.Text)
	good, bad := lipgloss.NewStyle().Foreground(rl.OK), lipgloss.NewStyle().Foreground(rl.Danger)
	chk := ui.chk
	// The steps stop at the first that fails, so a row is drawn only for a step
	// that ran: the clone sets Revision, the compose load sets Services.
	if chk.Revision != "" {
		mb.marked("✓", good, "cloned "+visible(cmp.Or(ui.spec.Ref, "HEAD"))+" at "+visible(shortHash(chk.Revision)), good)
	}
	if n := len(chk.Services); n > 0 {
		noun := "services"
		if n == 1 {
			noun = "service"
		}
		mb.marked("✓", good, visible(fmt.Sprintf("%s: %d %s, %s", cmp.Or(ui.spec.Path, "repo root"), n, noun, namesText(chk.Services))), good)
		if len(chk.Clashes) == 0 {
			mb.marked("✓", good, "no clashes on "+visible(m.hostName(ui.spec.Host)), good)
		}
	}
	// The server lists a blocking clash twice: in Clashes, and as the problem
	// "clash: <clash>". It is drawn once, as ✗; a clash with no such problem
	// does not block the save.
	for _, p := range chk.Problems {
		if c, ok := strings.CutPrefix(p, "clash: "); ok && slices.Contains(chk.Clashes, c) {
			p = c
		}
		mb.marked("✗", bad, visible(p), text)
	}
	for _, c := range chk.Clashes {
		if !slices.Contains(chk.Problems, "clash: "+c) {
			mb.marked("·", soft, visible(c)+" (does not block)", soft)
		}
	}
	for _, n := range chk.Notes {
		mb.marked("·", soft, visible(n), soft)
	}
	if chk.Diff != nil {
		mb.marked("·", soft, firstDiffText(chk.Diff.Items), soft)
	}
	switch {
	case ui.loading:
		mb.gap()
		mb.text("saving…", lipgloss.NewStyle().Foreground(rl.Dim))
	case chk.OK:
		mb.gap()
		mb.text("Saving adds it to config.yaml with auto-sync off. Nothing deploys until you sync it.", soft)
	}
}

// firstDiffText sums up the first diff of a new app: each change as its type
// and service, at most four of them, then how many more there are.
func firstDiffText(items []model.DiffItem) string {
	if len(items) == 0 {
		return "first diff: none"
	}
	const shown = 4
	var parts []string
	for _, it := range items[:min(len(items), shown)] {
		parts = append(parts, visible(strings.ToLower(string(it.Type)))+" "+visible(it.Service))
	}
	if n := len(items) - shown; n > 0 {
		parts = append(parts, fmt.Sprintf("%d more", n))
	}
	return "first diff: " + strings.Join(parts, ", ")
}

// removeBox writes the remove confirm: what leaves the config, and the typed
// name that removes it.
func (m Model) removeBox(mb *modalBody, rl roles, ui *draftUI) {
	mb.text("Its entry leaves config.yaml. The containers keep running and show in orphans; down them by hand if needed.", lipgloss.NewStyle().Foreground(rl.Soft))
	mb.gap()
	mb.typeName(rl, m.label(ui.draft), ui.text)
}
