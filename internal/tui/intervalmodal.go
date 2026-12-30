package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// The git interval box (draftmodal.go's box): i on a config app shows the
// interval of all apps of its daemon and the app's own, and saves what was
// changed.

// The box's fields, in tab order.
const (
	ivGlobal = iota
	ivApp
	ivFields
)

// gitMinInterval is the shortest interval the daemon takes.
const gitMinInterval = 5 * time.Second

// openGitInterval opens the box on the selected config app. The app, the name
// in the title and the values the fields start from are kept: enter saves to
// that app, whatever moves or changes meanwhile.
func (m *Model) openGitInterval() {
	app := m.selectedApp()
	st, ok := m.statusOf(app)
	switch {
	case m.isDraft(app):
		m.setMsg("a draft has no git interval", false)
	case m.isPreview(app):
		m.setMsg("a preview has no git interval of its own", false)
	case !ok:
		m.setMsg("select an app", false)
	default:
		ui := &draftUI{kind: dkGitInterval, draft: app, where: st.Host}
		global := m.snap.GitInterval
		if m.multi() {
			// Each daemon has its own: the merged snapshot's is empty.
			ui.where = m.daemonOf(app)
			d, _ := m.daemonStatus(ui.where)
			global = d.GitInterval
		}
		ui.iv = [ivFields]string{ivGlobal: global, ivApp: st.Interval}
		ui.ivWas = ui.iv
		m.draftUI = ui
	}
}

// gitIntervalKey runs a key in the box: tab and arrows move between the two
// fields, typing fills the focused one, enter saves.
func (m Model) gitIntervalKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	ui := m.draftUI
	if msg.String() == "enter" {
		return m.saveGitInterval()
	}
	ui.formKey(msg, ivFields, func(int) {})
	return m, nil
}

// gitIntervalValue is a typed field as it is sent: "0" for the default (an
// empty field too), else the duration, at least gitMinInterval.
func gitIntervalValue(s string) (string, error) {
	if s == "" {
		return "0", nil
	}
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		return "", fmt.Errorf("%q is not a duration: type one like 15m, or 0", s)
	case d == 0:
		return "0", nil
	case d < gitMinInterval:
		return "", fmt.Errorf("%s is too short: at least %s, or 0", s, gitMinInterval)
	}
	return s, nil
}

// saveGitInterval sends the fields that changed, as one logged operation: all
// apps first, and the app's only once that landed. A bad value keeps the box
// open on its field, and nothing is sent.
func (m Model) saveGitInterval() (Model, tea.Cmd) {
	ui := m.draftUI
	app, name := ui.draft, m.label(ui.draft)
	var send [ivFields]*string
	var said []string
	for i, label := range [ivFields]string{ivGlobal: "all apps", ivApp: name} {
		typed := strings.TrimSpace(ui.iv[i])
		if typed == ui.ivWas[i] {
			continue
		}
		v, err := gitIntervalValue(typed)
		if err != nil {
			ui.field, ui.err = i, label+": "+err.Error()
			return m, nil
		}
		switch {
		case v != "0":
			said = append(said, label+" "+v)
		case ui.ivWas[i] == "" && ui.ivWas[ivGlobal] != "":
			continue // 0 where nothing was set changes nothing
		case i == ivGlobal:
			said = append(said, label+" default")
		default:
			said = append(said, label+" uses all apps")
		}
		send[i] = &v
	}
	m.draftUI = nil
	if len(said) == 0 {
		return m, nil
	}
	backend := m.backend
	global, own := send[ivGlobal], send[ivApp]
	m.markBusy(app)
	op := m.startOp("interval", app)
	return m, m.actionCmdText(op, app, func(ctx context.Context) error {
		if global != nil {
			if err := backend.SetSettings(ctx, app, model.Settings{Interval: global}); err != nil {
				if own != nil {
					return fmt.Errorf("all apps not saved, %s not sent: %w", name, err)
				}
				return fmt.Errorf("all apps not saved: %w", err)
			}
		}
		if own != nil {
			if err := backend.SetApp(ctx, app, model.AppSettings{Interval: own}); err != nil {
				if global != nil {
					return fmt.Errorf("all apps saved, %s not saved: %w", name, err)
				}
				return err
			}
		}
		return nil
	}, "git interval: "+strings.Join(said, ", "))
}

// gitIntervalBox writes the two fields and what the interval is. An empty field
// says what it stands for, and an older daemon reports neither.
func (m Model) gitIntervalBox(mb *modalBody, rl roles, ui *draftUI) {
	name := m.label(ui.draft)
	// A long app name widens the labels, leaving the placeholder its room.
	mb.labelW = min(lipgloss.Width(name)+2, mb.w-minFieldW)
	empty := [ivFields]string{ivGlobal: "(default)", ivApp: "(uses all apps)"}
	if ui.ivWas[ivGlobal] == "" {
		empty = [ivFields]string{ivGlobal: "unknown", ivApp: "unknown"}
	}
	for i, label := range [ivFields]string{ivGlobal: "all apps", ivApp: name} {
		mb.input(rl, label, ui.iv[i], empty[i], ui.field == i)
	}
	mb.gap()
	mb.text("How often seagull fetches from git. Containers are checked every 30 seconds. s syncs an app now.", lipgloss.NewStyle().Foreground(rl.Soft))
}
