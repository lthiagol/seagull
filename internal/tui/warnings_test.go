package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// warnText is the reconciler's bind-under-state-dir warning.
const warnText = "bind mount under the seagull state dir: /var/lib/seagull/blog/data; move it to the data-root"

// warnSizes are the sizes the warning render tests run at: the two goldens
// and the narrow layout.
var warnSizes = []struct {
	name string
	w, h int
}{{"80x24", 80, 24}, {"120x32", 120, 32}, {"40x20", 40, 20}}

// warnModel is goldenModel with one warning on blog, taken from the next tick.
func warnModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := goldenModel(t, w, h)
	for i := range testBackend(m).Apps {
		if testBackend(m).Apps[i].App == "blog" {
			testBackend(m).Apps[i].Warnings = []string{warnText}
		}
	}
	return mustUpdate(t, m, tickMsg(goldenNow))
}

// rowWith is the first drawn row containing sub, or "".
func rowWith(lines []string, sub string) string {
	for _, ln := range lines {
		if strings.Contains(ln, sub) {
			return ln
		}
	}
	return ""
}

// TestSidebarWarningMarker: an app with warnings shows the warning marker on
// its row, beside its drift count; an app without one shows no marker.
func TestSidebarWarningMarker(t *testing.T) {
	for _, s := range warnSizes {
		t.Run(s.name, func(t *testing.T) {
			m := warnModel(t, s.w, s.h)
			lines := viewLines(m)
			blog := rowWith(lines, "blog")
			if !strings.Contains(blog, m.icons.Warn) {
				t.Fatalf("blog row has no warning marker: %q", blog)
			}
			if !strings.Contains(blog, " 2") {
				t.Errorf("blog row lost its drift count: %q", blog)
			}
			if shop := rowWith(lines, "shop"); strings.Contains(shop, m.icons.Warn) {
				t.Errorf("shop row has a warning marker: %q", shop)
			}
		})
	}
}

// TestDetailWarningsSection: the app detail lists its warnings under a
// WARNINGS heading, and has no such section when there are none.
func TestDetailWarningsSection(t *testing.T) {
	for _, s := range warnSizes {
		t.Run(s.name, func(t *testing.T) {
			m := pressKeys(t, warnModel(t, s.w, s.h), "down", "enter")
			got := strings.Join(viewLines(m), "\n")
			if !strings.Contains(got, "WARNINGS 1") {
				t.Fatalf("no WARNINGS section:\n%s", got)
			}
			plain := pressKeys(t, goldenModel(t, s.w, s.h), "down", "enter")
			if strings.Contains(strings.Join(viewLines(plain), "\n"), "WARNINGS") {
				t.Error("WARNINGS section drawn for an app without warnings")
			}
		})
	}
}

// TestWarningRowsWrap: each warning is wrapped to the width, with the icon on
// its first row, and keeps all its words.
func TestWarningRowsWrap(t *testing.T) {
	m := goldenModel(t, 80, 24)
	for _, w := range []int{32, 40, 80} {
		rows := m.warningRows([]string{warnText}, w)
		var words []string
		for _, ln := range rows {
			if got := ansi.StringWidth(ln); got > w {
				t.Errorf("w=%d: row is %d cells: %q", w, got, ansi.Strip(ln))
			}
			words = append(words, strings.Fields(ansi.Strip(ln))...)
		}
		if !strings.HasPrefix(ansi.Strip(rows[0]), "  "+m.icons.Warn+" ") {
			t.Errorf("w=%d: first row lacks the icon: %q", w, ansi.Strip(rows[0]))
		}
		want := strings.Fields(warnText)
		if len(words) != len(want)+1 || fmt.Sprint(words[1:]) != fmt.Sprint(want) {
			t.Errorf("w=%d: words %q, want the icon then the warning's words", w, words)
		}
	}
}
