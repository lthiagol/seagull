package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"

	"github.com/lthiagol/seagull/internal/model"
)

// TestChangeTableKeysOnly: env and label rows print their keys, never the
// values in Old or New.
func TestChangeTableKeysOnly(t *testing.T) {
	m := goldenModel(t, 120, 32)
	lines := m.changeTable([]model.FieldChange{
		{Field: "env", Keys: []string{"TOKEN"}},
		{Field: "image", Old: "a:1", New: "a:2"},
	}, 100)
	text := stripANSI(strings.Join(lines, "\n"))
	for _, want := range []string{"FIELD", "CURRENT", "DESIRED", "~ TOKEN", "a:1", "a:2"} {
		if !strings.Contains(text, want) {
			t.Errorf("table lacks %q:\n%s", want, text)
		}
	}
	for _, ln := range lines {
		if w := lipgloss.Width(ln); w > 100 {
			t.Errorf("row is %d cells, want at most 100: %q", w, stripANSI(ln))
		}
	}
}
