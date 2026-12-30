package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// The dialogs that ask y/n: the title is the question, the text says what happens, and
// each key says what it does. n is esc under another name, so the key line leaves it out.

// confirmState is a pending dangerous action awaiting a y/n. Only stop uses
// it today: it auto-pauses reconciliation, so it deserves a beat of thought.
// What y does is fixed here, whatever the snapshot or the selection do meanwhile.
type confirmState struct {
	app    string
	action string
}

// confirmNames is how many containers the text names; the others are counted.
const confirmNames = 4

// handleConfirm keys while a confirm overlay is open.
func (m *Model) handleConfirm(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "y", "Y":
		return m.confirmYes()
	case "n", "N", "esc":
		return m.confirmNo()
	}
	return *m, nil
}

// confirmYes runs the pending action (y, or a click on it). While a pass of the app runs
// the daemon would refuse it, so the dialog stays.
func (m *Model) confirmYes() (Model, tea.Cmd) {
	c := m.confirm
	if c == nil || m.appBusy(c.app) {
		return *m, nil
	}
	m.confirm = nil
	cmd := m.lifecycle(c.app, c.action)
	return *m, cmd
}

// confirmNo cancels the pending action (n, esc, or a click on it).
func (m *Model) confirmNo() (Model, tea.Cmd) {
	m.confirm = nil
	return *m, nil
}

// onHost is an app and the host it runs on, as a title says it. The host carries the
// daemon's name, so the app does not repeat it.
func (m Model) onHost(app string) string {
	if st, ok := m.statusOf(app); ok && st.Host != "" {
		return visible(m.label(app) + " on " + m.titled(st.Host))
	}
	return visible(m.titled(app))
}

// namesText is the names in a sentence: "a", "a and b", "a, b and c", and over
// confirmNames the first ones and how many more.
func namesText(names []string) string {
	if over := len(names) - confirmNames; over > 0 {
		names = append(slices.Clone(names[:confirmNames]), fmt.Sprintf("%d more", over))
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

// confirmDialog asks for a pending stop: the containers it stops, and what it holds.
func (m Model) confirmDialog() dialog {
	rl := r(m.opts.Theme)
	c := m.confirm
	soft, bold := lipgloss.NewStyle().Foreground(rl.Soft), lipgloss.NewStyle().Bold(true).Foreground(rl.Text)
	mb := m.dialogBody(dialogW, "Stop "+m.onHost(c.app)+"?")
	st, ok := m.statusOf(c.app)
	var names []string
	text := "Stops its containers. Which ones is not known now."
	if ok && m.crewKnown(st) {
		cr := crewOf(st)
		names = append(slices.Clone(cr.up), cr.paused...)
		text = "None of its containers runs now."
		if len(names) > 0 {
			text = "Stops " + namesText(names) + "."
		}
	}
	for _, ln := range wrapWords(text, mb.w) {
		words := strings.Split(ln, " ")
		for i, word := range words {
			name := strings.TrimRight(word, ".,")
			if slices.Contains(names, name) {
				words[i] = bold.Render(name) + soft.Render(word[len(name):])
			} else {
				words[i] = soft.Render(word)
			}
		}
		mb.row(strings.Join(words, " "))
	}
	if ok {
		// Stop holds an app without auto-sync too, which only s shows.
		held := "s (sync) is refused"
		if st.AutoSync {
			held = "Auto-sync is held"
		}
		if st.Paused {
			held = strings.Replace(held, " is ", " stays ", 1)
		}
		mb.text(held+" until you press P.", soft)
	}
	keys := yesNo("stop it", "keep it running", mb.w)
	if m.appBusy(c.app) {
		mb.text("A pass of the app is in progress: y works when it ends.", soft)
		keys = keys[1:]
	}
	return dialog{id: c.action + "|" + c.app, danger: true, body: mb, keys: keys}
}

// yesNo is the key line of a dialog that asks: what y and esc do. Both always show; what
// esc does is just cancel where there is no room for more.
func yesNo(yes, no string, w int) [][2]string {
	if len("y "+yes+hintGap+"esc "+no) > w {
		no = "cancel"
	}
	return [][2]string{{"y", yes}, {"esc", no}}
}
