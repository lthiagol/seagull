package tui

import (
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// Helpers shared by the view functions: truncation, geometry, selection.

// truncateW truncates a (possibly styled) line to w columns, ANSI-aware.
func truncateW(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

// currentApp returns the app under the sidebar selection.
func (m Model) currentApp() *model.AppStatus {
	name := m.selectedApp()
	if name == "" {
		return nil
	}
	st, _ := m.statusOf(name)
	return st
}

// countPending counts the diff items of a status.
func countPending(st *model.AppStatus) int {
	if st.Diff == nil {
		return 0
	}
	return len(st.Diff.Items)
}
