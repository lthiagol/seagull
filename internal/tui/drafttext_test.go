package tui

import (
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
)

func TestVisibleShowsHiddenCharacters(t *testing.T) {
	cases := map[string]string{
		"a\rb":             "a␍b",
		"x\ty":             "x       y",
		"\x1b[8m":          `\x1b[8m`,
		"a\u202eb":         "a‹U+202E›b",
		"\u200b\ufeff":     "‹U+200B›‹U+FEFF›",
		"ok ü ✓":           "ok ü ✓",
		"l1\nl2":           "l1␊l2",
		"nul\x00byte":      `nul\x00byte`,
		"c1\u0085 del\x7f": `c1\x85 del\x7f`,
	}
	for in, want := range cases {
		if got := visible(in); got != want {
			t.Errorf("visible(%q) = %q, want %q", in, got, want)
		}
	}
}

// cutRows rebuilds the text of wrapped rows: a continuation row's two-cell
// indent is taken off.
func cutRows(rows []previewRow) string {
	var b strings.Builder
	for i, r := range rows {
		if i > 0 && strings.HasPrefix(r.text, "  ") && rows[i-1].style == r.style && r.style != 0 && r.style != 'h' {
			b.WriteString(strings.TrimPrefix(r.text, "  "))
			continue
		}
		b.WriteString(r.text)
	}
	return b.String()
}

func TestWrapKeepsEveryCharacter(t *testing.T) {
	line := "+" + strings.Repeat("ab,", 40) + "END"
	for _, w := range []int{3, 7, 40} {
		rows := appendWrapped(nil, line, '+', w)
		for _, r := range rows {
			if n := len([]rune(r.text)); n > w && !strings.HasPrefix(r.text, "  ") {
				t.Errorf("w=%d: row %q is %d cells", w, r.text, n)
			}
		}
		if got := cutRows(rows); got != line {
			t.Errorf("w=%d: rebuilt %q, want the whole line", w, got)
		}
	}
}

func TestPreviewShowsHiddenCharactersVisibly(t *testing.T) {
	m := draftModel(t)
	testBackend(m).Preview = model.SealPreview{Token: "tok",
		Changes: []model.DraftChange{{Path: "entry.sh", Kind: "added"}},
		Diffs: []model.DraftDiff{{Path: "entry.sh", Kind: "added",
			Text: "+echo ok\r\n+x\u202eq\x1b[1A\x1b[2K"}},
	}
	m = key(t, m, runeKey('S'))
	raw := m.View().Content
	if strings.Contains(raw, "\u202e") || strings.Contains(raw, "\x1b[1A") || strings.Contains(raw, "\r") {
		t.Fatal("a hidden character reached the terminal raw")
	}
	shown := stripANSI(raw)
	for _, want := range []string{"␍", "‹U+202E›", `\x1b[1A`} {
		if !strings.Contains(shown, want) {
			t.Errorf("preview does not show %q", want)
		}
	}
}

func TestPreviewLongLineIsReachable(t *testing.T) {
	m := draftModel(t)
	long := "+" + strings.Repeat("0123456789", 12) + " privileged: true"
	testBackend(m).Preview = model.SealPreview{Token: "tok",
		Changes: []model.DraftChange{{Path: "compose.yaml", Kind: "changed"}},
		Diffs:   []model.DraftDiff{{Path: "compose.yaml", Kind: "changed", Text: long}},
	}
	m = key(t, m, runeKey('S'))
	if strings.Contains(stripANSI(m.View().Content), "…") {
		t.Error("the preview cuts a long line with an ellipsis")
	}
	rows := diffRows(m.draftUI.preview, diffLook{w: m.previewWidth(), indent: 2, gap: 1})
	if got := cutRows(rows); !strings.Contains(got, "privileged: true") {
		t.Fatalf("wrapped rows lost the end of the line: %q", got)
	}
	for i := 0; i < 100; i++ {
		m = key(t, m, runeKey('j'))
	}
	// The row break may fall inside the phrase, so each half is checked.
	shown := stripANSI(m.View().Content)
	if !strings.Contains(shown, "privileged:") || !strings.Contains(shown, "true") {
		t.Error("the end of the long line is not reachable by scrolling")
	}
}
