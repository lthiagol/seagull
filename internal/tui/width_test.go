package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

// TestCellWidthsUnchanged pins the cell widths the TUI's renderer measures
// (ansi.StringWidthWc, the WcWidth method the bubbletea renderer uses) for
// what seagull draws. The values were captured from go-runewidth v0.0.31
// before seagull's vendored copy dropped its lazy 2.2 MB width table, so a
// patch that changes any width fails here. Runes at or above U+0300 are the
// ones that used to fill that table.
func TestCellWidthsUnchanged(t *testing.T) {
	if os.Getenv("RUNEWIDTH_EASTASIAN") != "" {
		t.Skip("the widths are pinned for the default East Asian setting")
	}
	runes := []struct {
		r    rune
		want int
	}{
		// Box drawing, blocks and shade.
		{'─', 1}, {'│', 1}, {'┌', 1}, {'┼', 1}, {'═', 1}, {'╝', 1}, {'▀', 1}, {'█', 1}, {'▒', 1},
		// Ambiguous symbols the TUI draws in its unicode icon set.
		{'…', 1}, {'°', 1}, {'★', 1}, {'●', 1}, {'◆', 1}, {'▸', 1}, {'▣', 1}, {'⚠', 1},
		{'✓', 1}, {'✗', 1}, {'⏸', 1}, {'▶', 1}, {'↻', 1}, {'⌕', 1}, {'∾', 1}, {'⑂', 1},
		{'◈', 1}, {'▤', 1}, {'∅', 1},
		// Braille spinner frames.
		{'⠋', 1}, {'⠙', 1}, {'⠏', 1},
		// Wide: CJK, fullwidth, Hangul, emoji.
		{'中', 2}, {'文', 2}, {'漢', 2}, {'；', 2}, {'Ａ', 2}, {'가', 2}, {'😀', 2}, {'🐳', 2},
		// Zero width: combining marks, ZWJ, variation selector.
		{0x0301, 0}, {0x0300, 0}, {0x200D, 0}, {0xFE0F, 0},
		// Nerd Font icons from the BMP private use area, and a Thai mark.
		{0xF308, 1}, {0xE725, 1}, {0xF13D, 1}, {0xF8FF, 1}, {0x0E33, 1},
		// Regional indicator, a lone symbol.
		{0x1F1E6, 1}, {0x2500, 1},
	}
	for _, c := range runes {
		if got := ansi.StringWidthWc(string(c.r)); got != c.want {
			t.Errorf("StringWidthWc(%U) = %d, want %d", c.r, got, c.want)
		}
	}

	strs := []struct {
		s          string
		wc, graphm int
	}{
		{"e\u0301", 1, 1},
		{"👨\u200d👩\u200d👧", 6, 2},
		{"中文", 4, 4},
		{"⠋ syncing", 9, 9},
		{"✓ ok", 4, 4},
		{"── box", 6, 6},
		{"🐳 docker", 9, 9},
		{"\uf308 docker", 8, 8},
		{"\ue725 git", 5, 5},
		{"a\u0301\u0302b", 2, 2},
		{"🇯🇵", 2, 2},
	}
	for _, c := range strs {
		if got := ansi.StringWidthWc(c.s); got != c.wc {
			t.Errorf("StringWidthWc(%q) = %d, want %d", c.s, got, c.wc)
		}
		if got := ansi.StringWidth(c.s); got != c.graphm {
			t.Errorf("StringWidth(%q) = %d, want %d", c.s, got, c.graphm)
		}
	}
}

// TestWidthPatchIsWired: go.mod routes go-runewidth to the vendored copy in
// third_party (no 2.2 MB width table, see third_party/go-runewidth/SEAGULL.md).
// Dropping the replace builds and passes every width test but brings the
// table back, so this checks the line itself.
func TestWidthPatchIsWired(t *testing.T) {
	mod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), "replace github.com/mattn/go-runewidth => ./third_party/go-runewidth") {
		t.Error("go.mod no longer replaces go-runewidth with third_party/go-runewidth")
	}
}

// TestNoWidthTableBuilt: measuring wide runes the way the renderer does
// leaves go-runewidth's 2.2 MB strict table unbuilt (the vendored patch).
func TestNoWidthTableBuilt(t *testing.T) {
	for _, r := range []rune{0x2500, 0x4E2D, 0x1F600, 0xF308} {
		ansi.StringWidthWc(string(r))
		runewidth.RuneWidth(r)
	}
	if got := runewidth.SeagullWidthTableLimit(); got != 0x300 {
		t.Errorf("go-runewidth built its width table (limit %#x, want 0x300): the third_party patch is gone", got)
	}
}
