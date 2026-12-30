package runewidth

import "testing"

// TestSeagullNoLazyWidthTable pins the seagull patch: a rune at or above
// U+0300 must not build the strict-width table, which is what kept 2.2 MB
// of the TUI resident. Without the patch the limit moves to 0x110000.
func TestSeagullNoLazyWidthTable(t *testing.T) {
	c := NewCondition()
	c.StrictEmojiNeutral = true
	for _, r := range []rune{0x2500, 0x4E2D, 0x1F600, 0xF308} {
		c.RuneWidth(r)
	}
	if got := strictWidthLUTLimit.Load(); got != 0x300 {
		t.Errorf("strictWidthLUTLimit = %#x after wide runes, want 0x300", got)
	}
}
