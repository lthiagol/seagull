package tui

import (
	"fmt"
	"image/color"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/theme"
)

// bgSeq is the truecolor background escape lipgloss writes for hex.
func bgSeq(t *testing.T, hex string) string {
	t.Helper()
	r, g, b, _ := lipgloss.Color(hex).RGBA()
	return fmt.Sprintf("48;2;%d;%d;%d", r>>8, g>>8, b>>8)
}

// TestThemeKeyCyclesFlavors: T steps through the flavors in order, wraps, and
// flashes the new name in the top bar.
func TestThemeKeyCyclesFlavors(t *testing.T) {
	m := goldenModel(t, 120, 32)
	want := []string{"mocha", "frappe", "latte", "dracula", "macchiato", "mocha"}
	for _, name := range want {
		m = key(t, m, runeKey('T'))
		if m.opts.Theme != name {
			t.Fatalf("after T: theme = %q, want %q", m.opts.Theme, name)
		}
		if !strings.Contains(ansi.Strip(m.msg), "theme "+name) {
			t.Errorf("flash = %q, want it to name %q", ansi.Strip(m.msg), name)
		}
	}
}

// TestThemeSwitchRecolorsScreen: the logo chip (Brand role) and the terminal
// background follow the flavor at once, with ANSI kept.
func TestThemeSwitchRecolorsScreen(t *testing.T) {
	m := goldenModel(t, 120, 32)
	before := m.View().Content
	if !strings.Contains(before, bgSeq(t, theme.Default().Mauve)) {
		t.Fatalf("macchiato logo chip is not drawn with its Mauve background")
	}
	if !sameColor(m.View().BackgroundColor, theme.Default().Base) {
		t.Fatalf("macchiato terminal background is not Base")
	}

	m = key(t, m, runeKey('T'))
	mocha, _ := theme.ByName(theme.Mocha)
	after := m.View().Content
	if !strings.Contains(after, bgSeq(t, mocha.Mauve)) {
		t.Errorf("mocha logo chip is not drawn with its Mauve background")
	}
	if strings.Contains(after, bgSeq(t, theme.Default().Mauve)) {
		t.Errorf("macchiato Mauve still drawn after switching to mocha")
	}
	if !sameColor(m.View().BackgroundColor, mocha.Base) {
		t.Errorf("terminal background did not follow the switch to mocha")
	}
}

// TestEveryFlavorRendersCleanly: each flavor keeps the golden geometry, every
// line exactly the terminal width.
func TestEveryFlavorRendersCleanly(t *testing.T) {
	for _, name := range theme.Names() {
		for _, size := range goldenSizes {
			t.Run(name+"-"+size.name, func(t *testing.T) {
				m := goldenModel(t, size.w, size.h)
				m.opts.Theme = name
				for i, line := range strings.Split(ansi.Strip(m.View().Content), "\n") {
					if w := ansi.StringWidth(line); w != size.w && w != 0 {
						t.Errorf("line %d is %d cells, want %d", i, w, size.w)
					}
				}
			})
		}
	}
}

// sameColor compares two colours by their RGBA values.
func sameColor(c color.Color, hex string) bool {
	if c == nil {
		return false
	}
	r1, g1, b1, _ := c.RGBA()
	r2, g2, b2, _ := lipgloss.Color(hex).RGBA()
	return r1 == r2 && g1 == g2 && b1 == b2
}
