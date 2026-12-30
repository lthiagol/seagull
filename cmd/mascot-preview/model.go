package main

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/theme"
	"github.com/lthiagol/seagull/internal/tui"
)

// gap is the space between cards.
const gap = 2

// previewModel shows every grid as a labelled card, or each in a mock
// sidebar (s), drawn by the TUI's own renderer. r re-reads the grids file.
type previewModel struct {
	file          string
	grids         []grid
	err           error
	themes        []string
	theme         int
	icons         string
	sidebar       bool
	width, height int
}

func newPreviewModel(file string) previewModel {
	m := previewModel{file: file, themes: theme.Names(), icons: "nerd"}
	m.theme = slices.Index(m.themes, theme.Default().Name)
	m.reload()
	return m
}

// reload re-reads the file. A bad file keeps the grids on screen and shows
// the error in the footer.
func (m *previewModel) reload() {
	gs, err := loadGrids(m.file)
	m.err = err
	if err == nil {
		m.grids = gs
	}
}

func (m previewModel) Init() tea.Cmd { return nil }

func (m previewModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		n := len(m.themes)
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "r":
			m.reload()
		case "t":
			m.theme = (m.theme + 1) % n
		case "T":
			m.theme = (m.theme + n - 1) % n
		case "i":
			if m.icons == "nerd" {
				m.icons = "unicode"
			} else {
				m.icons = "nerd"
			}
		case "s":
			m.sidebar = !m.sidebar
		}
	}
	return m, nil
}

func (m previewModel) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	if th, err := theme.ByName(m.themes[m.theme]); err == nil {
		v.BackgroundColor = lipgloss.Color(th.Base)
	}
	v.WindowTitle = "mascot preview"
	return v
}

// render lays out the header, the cards and the footer, every line exactly
// the terminal width.
func (m previewModel) render() string {
	name := m.themes[m.theme]
	th, _ := theme.ByName(name)
	bg := lipgloss.NewStyle().Background(lipgloss.Color(th.Base))
	dim := bg.Foreground(lipgloss.Color(th.Overlay1))

	mode := "cards"
	if m.sidebar {
		mode = "sidebar"
	}
	head := []string{
		bg.Bold(true).Render(fmt.Sprintf("mascot preview · %s · theme %s · icons %s · %s", m.file, name, m.icons, mode)),
		dim.Render("r reload · t theme · i icons · s sidebar · q quit"),
	}
	foot := ""
	if m.err != nil {
		foot = bg.Foreground(lipgloss.Color(th.Red)).Render("error: " + m.err.Error())
	}

	body := m.cards(name)
	room := max(0, m.height-len(head)-1)
	if len(body) > room {
		note := fmt.Sprintf("%d more lines below: enlarge the terminal", len(body)-room)
		body = body[:room]
		if foot == "" {
			foot = dim.Render(note)
		}
	}
	lines := append(head, body...)
	for len(lines) < m.height-1 {
		lines = append(lines, "")
	}
	lines = append(lines, foot)

	out := make([]string, len(lines))
	for i, ln := range lines {
		cut := lipgloss.NewStyle().MaxWidth(m.width).Render(ln)
		out[i] = cut + bg.Render(strings.Repeat(" ", max(0, m.width-lipgloss.Width(cut))))
	}
	return strings.Join(out, "\n")
}

// cards lays the grids out in rows that fit the terminal width.
func (m previewModel) cards(themeName string) []string {
	bold := lipgloss.NewStyle().Bold(true)
	var cards [][]string
	cellW := 0
	for _, g := range m.grids {
		label := bold.Render(g.name)
		var card []string
		if m.sidebar {
			h := 6 + (len(g.rows)+1)/2
			card = append([]string{label}, tui.PreviewSidebar(themeName, m.icons, g.rows, tui.SidebarWidth(m.width), h)...)
		} else {
			art := tui.PreviewGull(themeName, g.rows)
			w := max(lipgloss.Width(art[0]), lipgloss.Width(g.name))
			card = []string{label, ""}
			for _, ln := range art {
				card = append(card, centre(ln, w))
			}
		}
		cards = append(cards, card)
		cellW = max(cellW, widest(card))
	}
	perRow := max(1, (m.width+gap)/(cellW+gap))

	var out []string
	for start := 0; start < len(cards); start += perRow {
		end := min(len(cards), start+perRow)
		rowH := 0
		for _, c := range cards[start:end] {
			rowH = max(rowH, len(c))
		}
		for i := range rowH {
			var b strings.Builder
			for _, c := range cards[start:end] {
				cell := ""
				if i < len(c) {
					cell = c[i]
				}
				b.WriteString(pad(cell, cellW) + strings.Repeat(" ", gap))
			}
			out = append(out, b.String())
		}
		out = append(out, "")
	}
	return out
}

// widest is the width of a card's widest line.
func widest(card []string) int {
	w := 0
	for _, ln := range card {
		w = max(w, lipgloss.Width(ln))
	}
	return w
}

// centre pads s with spaces to w cells, centred.
func centre(s string, w int) string {
	return pad(strings.Repeat(" ", max(0, (w-lipgloss.Width(s))/2))+s, w)
}

// pad pads s with spaces to w cells.
func pad(s string, w int) string {
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}
