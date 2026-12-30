package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lthiagol/seagull/internal/theme"
)

// key is a key press of the given text.
func key(s string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// sized is the model after a window of w x h.
func sized(t *testing.T, w, h int) previewModel {
	t.Helper()
	m := newPreviewModel("current.txt")
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return next.(previewModel)
}

// press sends one key press through Update.
func press(m previewModel, s string) previewModel {
	next, _ := m.Update(key(s))
	return next.(previewModel)
}

func screen(m previewModel) string {
	return ansi.Strip(m.View().Content)
}

func TestViewAt120x40(t *testing.T) {
	m := sized(t, 120, 40)
	lines := strings.Split(m.View().Content, "\n")
	if len(lines) != 40 {
		t.Fatalf("view has %d lines, want 40", len(lines))
	}
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != 120 {
			t.Errorf("line %d is %d cells, want 120", i, w)
		}
	}
	s := screen(m)
	for _, want := range []string{"mascot preview", "current.txt", "theme macchiato", "icons nerd",
		"r reload · t theme · i icons · s sidebar · q quit", "big-mine", "small-puzzled"} {
		if !strings.Contains(s, want) {
			t.Errorf("screen lacks %q", want)
		}
	}
}

func TestKeysCycleThemeAndIcons(t *testing.T) {
	m := sized(t, 120, 40)
	names := theme.Names()
	start := m.themes[m.theme]
	m = press(m, "t")
	if got := m.themes[m.theme]; got == start || !strings.Contains(screen(m), "theme "+got) {
		t.Errorf("t: theme %q, header %q", got, screen(m))
	}
	m = press(m, "T")
	if m.themes[m.theme] != start {
		t.Errorf("T did not step back to %q", start)
	}
	// Every theme is reached by t, and the cycle wraps.
	for i := 0; i < len(names); i++ {
		m = press(m, "t")
	}
	if m.themes[m.theme] != start {
		t.Errorf("t cycle did not wrap to %q", start)
	}
	m = press(m, "i")
	if m.icons != "unicode" || !strings.Contains(screen(m), "icons unicode") {
		t.Errorf("i: icons %q", m.icons)
	}
	m = press(m, "i")
	if m.icons != "nerd" {
		t.Errorf("second i: icons %q", m.icons)
	}
}

func TestSidebarMode(t *testing.T) {
	m := press(sized(t, 120, 60), "s")
	s := screen(m)
	if !strings.Contains(s, "sidebar") || !strings.Contains(s, "APPS 2") || !strings.Contains(s, "seagull") {
		t.Errorf("sidebar mode lacks the mock sidebar:\n%s", s)
	}
	if strings.Contains(press(m, "s").View().Content, "APPS 2") {
		t.Errorf("second s did not return to cards")
	}
}

func TestQuitKeys(t *testing.T) {
	m := sized(t, 120, 40)
	for _, k := range []tea.KeyPressMsg{key("q"), {Code: 'c', Mod: tea.ModCtrl}} {
		_, cmd := m.Update(k)
		if cmd == nil {
			t.Fatalf("%q: no command", k.String())
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Errorf("%q: command is not Quit", k.String())
		}
	}
}

func TestReloadShowsEditsAndKeepsGridsOnError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "grids.txt")
	if err := os.WriteFile(file, []byte("## one\nWW\nWW\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := sized(t, 120, 40)
	m.file = file
	m = press(m, "r")
	if len(m.grids) != 1 || m.err != nil {
		t.Fatalf("reload: %d grids, err %v", len(m.grids), m.err)
	}
	if err := os.WriteFile(file, []byte("## one\nWWW\nWW\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m = press(m, "r")
	if m.err == nil || len(m.grids) != 1 {
		t.Fatalf("bad reload: %d grids, err %v", len(m.grids), m.err)
	}
	if s := screen(m); !strings.Contains(s, "error:") || !strings.Contains(s, "2 pixels") {
		t.Errorf("footer lacks the parse error:\n%s", s)
	}
}

func TestNarrowAndShortTerminals(t *testing.T) {
	for _, sz := range [][2]int{{40, 12}, {60, 20}} {
		m := press(sized(t, sz[0], sz[1]), "s")
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) != sz[1] {
			t.Errorf("%dx%d: %d lines", sz[0], sz[1], len(lines))
		}
		for i, ln := range lines {
			if w := lipgloss.Width(ln); w != sz[0] {
				t.Errorf("%dx%d line %d is %d cells", sz[0], sz[1], i, w)
			}
		}
	}
	if s := screen(sized(t, 120, 8)); !strings.Contains(s, "more lines below") {
		t.Errorf("short terminal does not say what is hidden:\n%s", s)
	}
}
