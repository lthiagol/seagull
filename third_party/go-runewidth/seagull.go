package runewidth

// SeagullWidthTableLimit is the rune from which widths come from the strict
// lookup table: 0x300 means the table was never built (the seagull patch, see
// SEAGULL.md). seagull's own tests (internal/tui) check it, so a go-runewidth
// update that drops the patch fails make ci: with upstream's code the first
// wide rune moves it to 0x110000, and a renamed variable stops the build.
func SeagullWidthTableLimit() int32 { return strictWidthLUTLimit.Load() }
