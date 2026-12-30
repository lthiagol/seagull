package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The git credentials modal (draftmodal.go's box): C lists the credentials
// (host, username, the apps that use them), a adds or replaces one through a
// form and a check, x removes one after a typed host. The token is typed into
// the form only: it is masked on screen and dropped (draftUI.wipe) once the
// form, the check or the save is over. The calls are the backend's
// Credentials, CheckCredential, SaveCredential and RemoveCredential.

// The credential form's fields, all in draftUI.cf. credFields is their tab order.
const (
	cfHost = iota
	cfUser
	cfToken
	cfRepo
	cfDaemon // a choice, only with several daemons
	cfFields
)

// credFields are the form's fields in tab order. With several daemons one of them is the
// daemon that gets the credential.
func (m Model) credFields() []int {
	if m.multi() {
		return []int{cfHost, cfDaemon, cfUser, cfToken, cfRepo}
	}
	return []int{cfHost, cfUser, cfToken, cfRepo}
}

// credField is the field step fields after the form's current one, and round.
func (m Model) credField(ui *draftUI, step int) int {
	fields := m.credFields()
	return fields[(slices.Index(fields, ui.field)+step+len(fields))%len(fields)]
}

// selectedDaemon is the daemon of the row under the cursor, else the one on screen, else
// the first. "" with one daemon.
func (m Model) selectedDaemon() string {
	if !m.multi() {
		return ""
	}
	if r := m.rowAt(m.clampedCursor()); r != nil && r.kind == rowDaemon {
		return r.daemon
	}
	for _, name := range []string{m.daemonOf(m.selectedHost()), m.screen} {
		if _, ok := m.daemonStatus(name); ok {
			return name
		}
	}
	return m.snap.Daemons[0].Name
}

// daemonNames are the names of the attached daemons.
func (m Model) daemonNames() []string {
	names := make([]string, 0, len(m.snap.Daemons))
	for _, d := range m.snap.Daemons {
		names = append(names, d.Name)
	}
	return names
}

// credListMsg is a read of the credentials list that ended.
type credListMsg struct {
	creds []model.Credential
	err   error
}

// credCheckMsg is a check that ended: the result, or its error. op is the
// logged operation the toast closes.
type credCheckMsg struct {
	op   int
	host string
	chk  model.CredCheck
	err  error
}

// credSaveMsg is a save that ended: the check (a refusal carries its
// problems), or the error.
type credSaveMsg struct {
	op   int
	host string
	chk  model.CredCheck
	err  error
}

// credRemoveMsg is a removal that ended, or its error.
type credRemoveMsg struct {
	op   int
	host string
	err  error
}

// openCreds opens the credentials list and reads it.
func (m *Model) openCreds() tea.Cmd {
	m.draftUI = &draftUI{kind: dkCreds, loading: true}
	return m.credsRead()
}

// credsRead reads the backend's credentials; the result lands as a credListMsg.
func (m Model) credsRead() tea.Cmd {
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		creds, err := backend.Credentials(ctx)
		return credListMsg{creds: creds, err: err}
	}
}

// wipe drops the token from the form and the spec. Every way out of the form,
// the check and the save calls it, so the token is not kept past them.
func (ui *draftUI) wipe() {
	ui.cf[cfToken] = ""
	ui.cspec.Token = ""
}

// selectedCred is the listed credential under the cursor.
func (ui *draftUI) selectedCred() (model.Credential, bool) {
	if ui.cur < 0 || ui.cur >= len(ui.creds) {
		return model.Credential{}, false
	}
	return ui.creds[ui.cur], true
}

// credKeys runs a key on the credentials list: up and down move the cursor, a
// opens the form (pre-filled with the row's host and username: a replace), x
// asks for the typed host that removes the row's credential.
func (m Model) credsKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if ui.loading {
		return m, nil
	}
	switch msg.String() {
	case "up", "k":
		ui.cur = max(0, ui.cur-1)
	case "down", "j":
		ui.cur = min(max(0, len(ui.creds)-1), ui.cur+1)
	case "a":
		ui.kind, ui.cf, ui.field, ui.err = dkCredForm, [cfFields]string{}, cfHost, ""
		ui.cf[cfDaemon] = m.selectedDaemon()
		if c, ok := ui.selectedCred(); ok {
			ui.cf[cfHost], ui.cf[cfUser] = m.label(c.Host), c.Username
			ui.cf[cfDaemon] = m.daemonOf(c.Host)
		}
	case "x":
		if c, ok := ui.selectedCred(); ok {
			ui.kind, ui.draft, ui.text, ui.err = dkCredRemove, c.Host, "", ""
		}
	}
	return m, nil
}

// credFormKey runs a key in the credential form: tab and arrows move between
// the fields, typing fills the focused one, left/right choose the daemon, and enter
// on the last field (or ctrl+s anywhere) checks the credential. Nothing is read
// while a check runs.
func (m Model) credFormKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if ui.loading {
		return m, nil
	}
	switch msg.String() {
	case "tab", "down":
		ui.field = m.credField(ui, 1)
	case "shift+tab", "up":
		ui.field = m.credField(ui, -1)
	case "enter":
		if ui.field != cfRepo {
			ui.field = m.credField(ui, 1)
			return m, nil
		}
		return m.checkCred()
	case "ctrl+s":
		return m.checkCred()
	default:
		ui.formKey(msg, cfFields, func(step int) {
			if ui.field == cfDaemon {
				names := m.daemonNames()
				at := max(0, slices.Index(names, ui.cf[cfDaemon]))
				ui.cf[cfDaemon] = names[(at+step+len(names))%len(names)]
			}
		})
	}
	return m, nil
}

// checkCred runs the check of the form's credential as a logged operation; its
// result lands as a credCheckMsg. A blank host, username or token is refused
// here, with no call.
func (m Model) checkCred() (Model, tea.Cmd) {
	ui := m.draftUI
	host := strings.TrimSpace(ui.cf[cfHost])
	if host == "" {
		ui.err = "type the host"
		return m, nil
	}
	user := strings.TrimSpace(ui.cf[cfUser])
	if user == "" {
		ui.err = "type the username"
		return m, nil
	}
	token := strings.TrimSpace(ui.cf[cfToken])
	if token == "" {
		ui.err = "type the token"
		return m, nil
	}
	daemon := ui.cf[cfDaemon]
	if m.daemonDown(daemon) {
		ui.err = daemon + " does not answer: nothing was sent"
		return m, nil
	}
	host = client.Key(daemon, host)
	spec := model.CredSpec{Host: host, Username: user, Token: token, TestRepo: strings.TrimSpace(ui.cf[cfRepo])}
	ui.cspec, ui.loading, ui.err = spec, true, ""
	ui.op = m.startHostOp("check", host)
	op, backend, ctx := ui.op, m.backend, m.ctx
	return m, func() tea.Msg {
		chk, err := backend.CheckCredential(ctx, spec)
		return credCheckMsg{op: op, host: host, chk: chk, err: err}
	}
}

// credCheckedKey runs a key on the check screen: enter saves a passed check.
// A refused one only goes back (esc, in handleDraftKey).
func (m Model) credCheckedKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if ui.loading || msg.String() != "enter" || ui.cchk == nil || !ui.cchk.OK {
		return m, nil
	}
	spec := ui.cspec
	ui.loading, ui.err = true, ""
	ui.op = m.startHostOp("save", spec.Host)
	op, backend, ctx := ui.op, m.backend, m.ctx
	return m, func() tea.Msg {
		chk, err := backend.SaveCredential(ctx, spec)
		return credSaveMsg{op: op, host: spec.Host, chk: chk, err: err}
	}
}

// credRemoveKey runs a key in the remove confirm: the typed host is matched
// exactly, then enter removes the credential and the list is read again.
func (m Model) credRemoveKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if !ui.typedName(msg, ui.draft, "remove it") {
		return m, nil
	}
	host := ui.draft
	ui.kind, ui.loading, ui.text, ui.err = dkCreds, true, "", ""
	ui.op = m.startHostOp("remove", host)
	op, backend, ctx := ui.op, m.backend, m.ctx
	return m, func() tea.Msg {
		err := backend.RemoveCredential(ctx, host, host)
		return credRemoveMsg{op: op, host: host, err: err}
	}
}

// credMsg lands the credential reads and calls. A landed read refreshes the
// list when it is open; each call closes its logged operation with a toast.
func (m Model) credMsg(msg tea.Msg) (Model, tea.Cmd) {
	ui := m.draftUI
	switch msg := msg.(type) {
	case credListMsg:
		if ui == nil || (ui.kind != dkCreds && ui.kind != dkSetup) {
			return m, nil
		}
		ui.loading = false
		if msg.err != nil {
			ui.err = wireErr(msg.err)
			return m, nil
		}
		ui.err, ui.creds = "", msg.creds
		if ui.kind == dkCreds {
			ui.cur = min(ui.cur, max(0, len(ui.creds)-1))
		}
		return m, nil

	case credCheckMsg:
		open := ui != nil && ui.kind == dkCredForm && ui.op == msg.op
		if msg.err != nil {
			if open {
				ui.loading, ui.err = false, wireErr(msg.err)
				ui.settled = m.now().Add(settlePause)
			}
			cmd := m.finishOp(msg.op, "", msg.err)
			return m, cmd
		}
		if !msg.chk.OK {
			cmd := m.finishOp(msg.op, "", fmt.Errorf("%d problem(s)", len(msg.chk.Problems)))
			if open {
				// A refused check cannot be saved: its token goes now.
				ui.wipe()
				chk := msg.chk
				ui.kind, ui.cchk, ui.loading, ui.err = dkCredChecked, &chk, false, ""
			}
			return m, cmd
		}
		cmd := m.finishOp(msg.op, "checked "+msg.host+": ok", nil)
		if open {
			chk := msg.chk
			ui.kind, ui.cchk, ui.loading, ui.err = dkCredChecked, &chk, false, ""
			ui.settled = m.now().Add(settlePause)
		}
		return m, cmd

	case credSaveMsg:
		open := ui != nil && ui.kind == dkCredChecked && ui.op == msg.op
		if msg.err != nil {
			cmd := m.finishOp(msg.op, "", msg.err)
			if open {
				ui.loading = false
				ui.wipe()
				if len(msg.chk.Problems) > 0 {
					chk := msg.chk
					ui.cchk = &chk
				} else {
					// A refusal without a check (a daemon with no check to return)
					// turns the screen refused: the error is the problem.
					chk := *ui.cchk
					chk.OK, chk.Problems = false, []string{wireErr(msg.err)}
					ui.cchk = &chk
				}
			}
			return m, cmd
		}
		cmd := m.finishOp(msg.op, "saved credential for "+msg.host, nil)
		if !open {
			return m, cmd
		}
		// The saved credential shows in the list, read again.
		ui.wipe()
		ui.kind, ui.cchk, ui.loading, ui.err = dkCreds, nil, true, ""
		return m, tea.Batch(cmd, m.credsRead())

	case credRemoveMsg:
		open := ui != nil && ui.kind == dkCreds && ui.op == msg.op
		if msg.err != nil {
			cmd := m.finishOp(msg.op, "", msg.err)
			if open {
				ui.loading, ui.err = false, wireErr(msg.err)
			}
			return m, cmd
		}
		cmd := m.finishOp(msg.op, "removed credential for "+msg.host, nil)
		if !open {
			return m, cmd
		}
		return m, tea.Batch(cmd, m.credsRead())
	}
	return m, nil
}

// credUsers is who a listed credential logs in as, and the apps that use it.
func credUsers(c model.Credential) string {
	if len(c.UsedBy) == 0 {
		return visible(c.Username) + " · used by no app"
	}
	return visible(c.Username) + " · used by " + visible(strings.Join(c.UsedBy, ", "))
}

// credsBox writes the credentials list: its rows, or the empty line, or the
// read in progress.
func (m Model) credsBox(mb *modalBody, rl roles, ui *draftUI) {
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	switch {
	case len(ui.creds) > 0:
		nameW := pickNameW
		for _, c := range ui.creds {
			nameW = max(nameW, min(lipgloss.Width(visible(c.Host))+2, mb.w/2))
		}
		for i, c := range ui.creds {
			mb.field(pickedRow(rl, "", visible(c.Host), nameW, credUsers(c), lipgloss.NewStyle().Foreground(rl.Soft), i == ui.cur, mb.w), i == ui.cur)
		}
	case ui.loading:
		mb.text("reading the credentials…", dim)
	case ui.err == "":
		mb.text("None yet. seagull needs one to read private https repos; ssh repos use the ssh key instead.", lipgloss.NewStyle().Foreground(rl.Soft))
	}
}

// credFormBox writes the credential form. Of the token it says only that there is one:
// not the text, and not its length.
func (m Model) credFormBox(mb *modalBody, rl roles, ui *draftUI) {
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	token := ""
	if ui.cf[cfToken] != "" {
		token = "typed, not shown"
	}
	mb.input(rl, "host", ui.cf[cfHost], "", ui.field == cfHost)
	if m.multi() {
		names := m.daemonNames()
		mb.choice(rl, "daemon", ui.cf[cfDaemon], others(names, slices.Index(names, ui.cf[cfDaemon])), ui.field == cfDaemon)
	}
	mb.input(rl, "username", ui.cf[cfUser], "", ui.field == cfUser)
	mb.input(rl, "token", token, "", ui.field == cfToken)
	mb.input(rl, "test repo", ui.cf[cfRepo], "", ui.field == cfRepo)
	mb.gap()
	if ui.loading {
		mb.text("checking…", dim)
		return
	}
	mb.text("Checked before saving: the token is tried with git ls-remote on the test repo. Nothing is written until it passes. An empty test repo tries an app on the host.", lipgloss.NewStyle().Foreground(rl.Soft))
}

// credCheckedBox writes what the check found: the repo it tried, the notes,
// the problems. A passed check then saves on enter.
func (m Model) credCheckedBox(mb *modalBody, rl roles, ui *draftUI) {
	dim := lipgloss.NewStyle().Foreground(rl.Dim)
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	good := lipgloss.NewStyle().Foreground(rl.OK)
	text := lipgloss.NewStyle().Foreground(rl.Text)
	bad := lipgloss.NewStyle().Foreground(rl.Danger)
	host := visible(ui.cspec.Host)
	chk := ui.cchk
	if chk == nil {
		return
	}
	if chk.OK && chk.TestedRepo != "" {
		mb.marked("✓", good, "tested "+visible(chk.TestedRepo), good)
	}
	for _, n := range chk.Notes {
		mb.text("note: "+visible(n), dim)
	}
	for _, p := range chk.Problems {
		mb.marked("✗", bad, visible(p), text)
	}
	if chk.Replaces {
		mb.text("replaces the token for "+host, soft)
	}
	mb.gap()
	if !chk.OK {
		mb.text("Not saved: fix these and check again.", soft)
		return
	}
	if ui.loading {
		mb.text("saving…", dim)
		return
	}
	mb.text("Saving writes the token file and the config entry for "+host+".", soft)
}

// credRemoveBox writes the remove confirm: the apps that use the credential
// (the removal is refused while any do), and the typed host that removes it.
func (m Model) credRemoveBox(mb *modalBody, rl roles, ui *draftUI) {
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	host := visible(ui.draft)
	apps := "none"
	for _, c := range ui.creds {
		if c.Host == ui.draft && len(c.UsedBy) > 0 {
			apps = visible(strings.Join(c.UsedBy, ", ")) + " (refused while any do)"
		}
	}
	mb.text("Remove the credential for "+host+"? Apps that use it: "+apps+".", soft)
	mb.gap()
	mb.typeName(rl, ui.draft, ui.text)
}
