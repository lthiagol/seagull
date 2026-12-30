package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// Dev-only hooks for cmd/mascot-preview: they draw gull grids with the real
// renderer, so a new design is judged in the TUI before it is copied into
// mascot.go. The TUI itself never calls them.

// GullGrid is a named pixel grid, as mascot.go holds it.
type GullGrid struct {
	Name string
	Rows []string
}

// CurrentGulls are the grids mascot.go draws today: each mood's big and
// small frame.
func CurrentGulls() []GullGrid {
	return []GullGrid{
		{"big", gullBig}, {"big-mine", gullBigOpen}, {"big-side", gullBigSide}, {"big-puzzled", gullBigPuzzled},
		{"small", gullSmall}, {"small-mine", gullSmallOpen}, {"small-side", gullSmallSide}, {"small-puzzled", gullSmallPuzzled},
	}
}

// PreviewGull draws grid in the theme's roles, as renderGull draws the
// sidebar mascot.
func PreviewGull(themeName string, grid []string) []string {
	return renderGull(r(themeName), grid)
}

// SidebarWidth is the APPS sidebar's width on a terminal termW cells wide.
func SidebarWidth(termW int) int {
	return Model{width: termW, sidebarW: sidebarDefaultW}.appsWidth()
}

// PreviewSidebar draws a mock APPS sidebar w cells wide and h rows tall:
// two mock app rows (icons nerd or unicode), then grid at the bottom, placed
// as mascotRows places the mascot.
func PreviewSidebar(themeName, icons string, grid []string, w, h int) []string {
	rl := r(themeName)
	ic := PickIcons(icons)
	bs, ts := panelStyles(rl, false)
	inner := max(0, w-4)
	centre := func(s string) string {
		pad := max(0, (inner-lipgloss.Width(s))/2)
		return fit(strings.Repeat(" ", pad)+s, inner)
	}
	body := block{w: inner}
	body.lines = append(body.lines,
		lipgloss.NewStyle().Foreground(rl.OK).Render(ic.Check)+" web",
		lipgloss.NewStyle().Foreground(rl.Warn).Render(ic.OutOfSync)+" cache")
	var art []string
	for _, ln := range renderGull(rl, grid) {
		art = append(art, centre(ln))
	}
	art = append(art, centre(lipgloss.NewStyle().Foreground(rl.Dim).Render("seagull")))
	rows := max(0, h-2)
	body = below(body, rows-len(art))
	body.lines = append(body.lines, art...)

	out := []string{borderRow("╭", "╮", "APPS 2", "", w, bs, ts)}
	out = append(out, panelRows(body, w, rows, bs).lines...)
	return append(out, bs.Render("╰"+strings.Repeat("─", max(0, w-2))+"╯"))
}
