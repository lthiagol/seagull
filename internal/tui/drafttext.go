package tui

import (
	"fmt"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
)

// visible is s as the terminal should show text from a draft (paths, diff
// lines, messages): a carriage return is ␍, a newline ␊, a tab runs to the next
// 8-column stop, other control characters are \xNN, and format characters
// that can hide or reorder text (bidi overrides and isolates, zero-width,
// BOM) are ‹U+XXXX›. Nothing is dropped.
func visible(s string) string {
	var b strings.Builder
	col := 0
	add := func(v string) {
		b.WriteString(v)
		col += lipgloss.Width(v)
	}
	for _, r := range s {
		switch {
		case r == '\t':
			add(strings.Repeat(" ", 8-col%8))
		case r == '\r':
			add("␍")
		case r == '\n':
			add("␊")
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			add(fmt.Sprintf(`\x%02x`, r))
		case unicode.Is(unicode.Cf, r):
			add(fmt.Sprintf("‹U+%04X›", r))
		default:
			add(string(r))
		}
	}
	return b.String()
}

// cutCells splits s after its longest prefix of at most w cells. It always
// takes at least one character, so it advances; nothing is dropped.
func cutCells(s string, w int) (string, string) {
	cells := 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if cells+rw > w && i > 0 {
			return s[:i], s[i:]
		}
		cells += rw
	}
	return s, ""
}

// appendWrapped adds s to out as rows of at most w cells. A continuation row
// is indented by two cells, so a wrapped line reads as one line.
func appendWrapped(out []previewRow, s string, style byte, w int) []previewRow {
	seg, rest := cutCells(s, w)
	out = append(out, previewRow{text: seg, style: style})
	for rest != "" {
		seg, rest = cutCells(rest, max(1, w-2))
		out = append(out, previewRow{text: "  " + seg, style: style})
	}
	return out
}
