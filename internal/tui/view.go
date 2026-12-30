package tui

import (
	tea "charm.land/bubbletea/v2"
)

// View renders via the block engine and declares the frame's screen
// properties: altscreen, solid background, window title, mouse mode.
func (m Model) View() tea.View {
	f := m.draw()
	if m.spin != nil {
		m.spin.Store(showsSpinner(f.text)) // the spinner loop runs only while one shows
	}
	v := tea.NewView(f.text)
	v.AltScreen = true
	rl := r(m.opts.Theme)
	v.BackgroundColor = rl.Bg
	v.ForegroundColor = rl.Text
	v.WindowTitle = "seagull"
	if m.mouseOn {
		v.MouseMode = tea.MouseModeCellMotion
	} else {
		v.MouseMode = tea.MouseModeNone
	}
	return v
}
