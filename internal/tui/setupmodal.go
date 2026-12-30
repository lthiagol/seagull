package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// The setup checklist (the draft modal's box, like credmodal.go): , lists
// four things a new install needs and marks each done or needing the operator.
// enter on an item opens its form (git credentials, add an app) or shows the
// command to run (notifications, service install). It opens by itself once
// per session, when the first snapshot has no config app and no credential.

// The checklist's items, in order: draftUI.cur is one of them.
const (
	suCreds = iota
	suApps
	suNotify
	suService
	suCount
)

// Each item's enter message for the two items that have no form.
const (
	setupNotifyText  = "optional: add a notify: block to config.yaml (docs/configuration.md, Notifications)"
	setupServiceText = "info: with systemd, not in a container: sudo seagull setup"
)

// setupState is what a checklist line says: done, needs the operator, an
// optional step, or information only.
type setupState int

const (
	suDone setupState = iota
	suNeeds
	suOptional
	suInfo
)

// setupRow is one line of the checklist.
type setupRow struct {
	title string
	text  string
	state setupState
}

// setupProbeMsg is the credentials read the first snapshot with no config app
// starts: an empty list opens the checklist.
type setupProbeMsg struct {
	creds []model.Credential
	err   error
}

// configApps counts the config apps: the snapshot's count when it has one,
// else its app statuses that are neither a draft nor a preview.
func (m Model) configApps() int {
	if m.snap.ConfigApps != nil {
		return *m.snap.ConfigApps
	}
	n := 0
	for _, st := range m.snap.Apps {
		if !m.isDraft(st.App) && !m.isPreview(st.App) {
			n++
		}
	}
	return n
}

// openSetup opens the checklist and reads the credentials it marks.
func (m *Model) openSetup() tea.Cmd {
	m.draftUI = &draftUI{kind: dkSetup, loading: true}
	return m.credsRead()
}

// noConfigApps is the snapshot saying the config has no app. A snapshot with
// no count (an older server) never says so.
func (m Model) noConfigApps() bool {
	return m.snap.ConfigApps != nil && *m.snap.ConfigApps == 0
}

// someDaemonDown reports whether a daemon of a multi-daemon snapshot is not
// connected: its apps may be missing from the snapshot.
func someDaemonDown(ds []client.DaemonStatus) bool {
	for _, d := range ds {
		if d.State != client.DaemonConnected {
			return true
		}
	}
	return false
}

// firstSnapshot runs on the first snapshot of the session with every daemon
// connected: with no config app, it reads the credentials, and setupProbed
// opens the checklist when there are none. A snapshot with a daemon down waits
// for a later one. Later snapshots never open it.
func (m *Model) firstSnapshot() tea.Cmd {
	if m.setupSeen || someDaemonDown(m.snap.Daemons) {
		return nil
	}
	m.setupSeen = true
	if !m.noConfigApps() {
		return nil
	}
	backend, ctx := m.backend, m.ctx
	return func() tea.Msg {
		creds, err := backend.Credentials(ctx)
		return setupProbeMsg{creds: creds, err: err}
	}
}

// setupProbed opens the checklist when the probe read no credential and no
// config app is there by now. A failed read opens nothing.
func (m Model) setupProbed(msg setupProbeMsg) (Model, tea.Cmd) {
	if msg.err == nil && len(msg.creds) == 0 && m.noConfigApps() {
		m.openDraftUI(&draftUI{kind: dkSetup, creds: msg.creds})
	}
	return m, nil
}

// credsUnknown is why the checklist cannot say whether there are credentials: the read
// failed, or it found none and a daemon that is down may have some. "" when it can.
func (m Model) credsUnknown(ui *draftUI) string {
	if ui.err != "" {
		return "could not be read" // the box says why
	}
	if len(ui.creds) == 0 {
		for _, d := range m.snap.Daemons {
			if m.daemonDown(d.Name) {
				return d.Name + " does not answer"
			}
		}
	}
	return ""
}

// setupRows is what each line of the checklist says, from the snapshot and the
// credentials the checklist last read.
func (m Model) setupRows(ui *draftUI) [suCount]setupRow {
	var rows [suCount]setupRow
	switch {
	case ui.loading:
		rows[suCreds] = setupRow{title: "Git credentials", text: "reading…", state: suInfo}
	case m.credsUnknown(ui) != "":
		rows[suCreds] = setupRow{title: "Git credentials", text: "not known: " + m.credsUnknown(ui), state: suInfo}
	case len(ui.creds) > 0:
		hosts := make([]string, 0, len(ui.creds))
		for _, c := range ui.creds {
			hosts = append(hosts, c.Host)
		}
		rows[suCreds] = setupRow{title: "Git credentials", state: suDone,
			text: fmt.Sprintf("%d credential(s): %s", len(ui.creds), visible(strings.Join(hosts, ", ")))}
	default:
		rows[suCreds] = setupRow{title: "Git credentials", state: suNeeds, text: "needs you: private https repos need a token"}
	}
	if n := m.configApps(); n > 0 {
		rows[suApps] = setupRow{title: "Apps", state: suDone, text: fmt.Sprintf("%d app(s) in the config", n)}
	} else {
		rows[suApps] = setupRow{title: "Apps", state: suNeeds, text: "needs you: add the first app"}
	}
	rows[suNotify] = m.setupNotifyRow()
	rows[suService] = setupRow{title: "Service install", state: suInfo, text: setupServiceText}
	return rows
}

// setupNotifyRow names the notify channels, with several daemons each one's own. It is
// done when no daemon says that it has none; one too old to say is left out.
func (m Model) setupNotifyRow() setupRow {
	row := setupRow{title: "Notifications", state: suOptional, text: setupNotifyText}
	if len(m.snap.Notify) == 0 {
		return row
	}
	row.state, row.text = suDone, "notify: "+visible(strings.Join(m.snap.Notify, ", "))
	if !m.multi() {
		return row
	}
	var each []string
	for _, d := range m.snap.Daemons {
		switch {
		case d.Notify == nil:
		case len(d.Notify) == 0:
			row.state = suOptional
			each = append(each, "none on "+d.Name)
		default:
			each = append(each, strings.Join(d.Notify, ", ")+" on "+d.Name)
		}
	}
	if len(each) > 0 {
		row.text = "notify: " + visible(strings.Join(each, "; "))
	}
	return row
}

// setupKey runs a key on the checklist: up and down move the cursor, enter
// opens the item under it.
func (m Model) setupKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	switch msg.String() {
	case "up", "k":
		ui.cur = max(0, ui.cur-1)
	case "down", "j":
		ui.cur = min(suCount-1, ui.cur+1)
	case "enter":
		return m.setupOpen(ui.cur)
	}
	return m, nil
}

// setupOpen opens item's form in place of the checklist; the form's esc comes
// back to the checklist (setupBack). The two items with no form replace the
// checklist with their command as the message.
func (m Model) setupOpen(item int) (Model, tea.Cmd) {
	switch item {
	case suCreds:
		cmd := m.openCreds()
		m.draftUI.setup = true
		return m, cmd
	case suApps:
		m.openAddApp()
		m.draftUI.setup = true
		return m, nil
	case suNotify:
		m.draftUI = nil
		m.setMsg(setupNotifyText, false)
	case suService:
		m.draftUI = nil
		m.setMsg(setupServiceText, false)
	}
	return m, nil
}

// setupBack closes the form the checklist opened and reads the checklist
// again, with the cursor on the item that opened the form.
func (m Model) setupBack(ui *draftUI) (Model, tea.Cmd) {
	item := suCreds
	if ui.kind == dkAppForm {
		item = suApps
	}
	ui.wipe()
	m.draftUI = &draftUI{kind: dkSetup, cur: item, loading: true}
	return m, m.credsRead()
}

// setupTitle says how many of the checklist's items need the operator, once all are known.
func (m Model) setupTitle(ui *draftUI) string {
	title := "Setup" + m.soleDaemonTag()
	if ui.loading || m.credsUnknown(ui) != "" {
		return title
	}
	n := 0
	for _, r := range m.setupRows(ui) {
		n += btoi(r.state == suNeeds)
	}
	switch n {
	case 0:
		return title + " · nothing needs you"
	case 1:
		return title + " · 1 thing needs you"
	}
	return fmt.Sprintf("%s · %d things need you", title, n)
}

// setupBox writes the checklist: one line per item, the cursor on the picked one.
func (m Model) setupBox(mb *modalBody, rl roles, ui *draftUI) {
	for i, r := range m.setupRows(ui) {
		mark := lipgloss.NewStyle()
		if i == ui.cur {
			mark = mark.Background(rl.Panel)
		}
		glyph, detail := "", rl.Soft
		switch r.state {
		case suDone:
			glyph = mark.Foreground(rl.OK).Render("✓")
		case suNeeds:
			glyph = mark.Foreground(rl.Danger).Render("!")
		case suOptional:
			glyph, detail = mark.Foreground(rl.Dim).Render("○"), rl.Dim
		case suInfo:
			glyph, detail = mark.Foreground(rl.Dim).Render("·"), rl.Dim
		}
		mb.field(pickedRow(rl, glyph, r.title, pickNameW, visible(r.text), lipgloss.NewStyle().Foreground(detail), i == ui.cur, mb.w), i == ui.cur)
	}
}
