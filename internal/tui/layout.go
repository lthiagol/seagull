package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Layout engine (ported from change-gate's layout.go, trimmed): a block is
// lines of exact-width text plus mouse "hits" — regions a click can act on.
// The renderer and the hit-test share the same blocks, so a click lands on
// what is drawn (replacing the hand-maintained geometry in mouse.go).

// hit is a place a mouse can act on. id says what it is; x, y, w, h are its
// cells in the block that holds it.
type hit struct {
	id   string
	x, y int
	w, h int
}

// block is lines of text, each exactly w cells wide, with the hits drawn in
// them.
type block struct {
	w     int
	lines []string
	hits  []hit
	// exact: every line is known to be exactly w cells wide (the layout
	// functions that fit each line set it), so stacking it again skips the
	// re-measure. A block built by hand leaves it false and is fitted.
	exact bool
}

// fitted is line of p as a block w wide needs it: as is when p is exact at w.
func (p block) fitted(line string, w int) string {
	if p.exact && p.w == w {
		return line
	}
	return fit(line, w)
}

// blank is h empty lines, w cells wide.
func blank(w, h int) block {
	lines := make([]string, max(0, h))
	for i := range lines {
		lines[i] = strings.Repeat(" ", max(0, w))
	}
	return block{w: w, lines: lines, exact: w >= 0}
}

// below pads b with plain background down to h lines.
func below(b block, h int) block {
	if len(b.lines) >= h {
		return b
	}
	return vstack(b, blank(b.w, h-len(b.lines)))
}

// fit makes s exactly w cells wide, one row, truncated with an ellipsis.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = oneLineText(s)
	// One line now: its width is ansi.StringWidth (lipgloss.Width would split
	// it into lines first). Measured once; a line already w wide, the common
	// case at every nesting level, comes back as is.
	sw := ansi.StringWidth(s)
	if sw == w {
		return s
	}
	if sw > w {
		s = ansi.Truncate(s, w, "…")
		sw = ansi.StringWidth(s)
	}
	return s + strings.Repeat(" ", max(0, w-sw))
}

var lineBreaks = strings.NewReplacer("\n", " ", "\r", " ")

// oneLineText turns line breaks into spaces: a row holds one line, so a
// multi-line reason cannot push the rows below it off their click areas.
func oneLineText(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return lineBreaks.Replace(s)
}

// vstack puts blocks one under another, as wide as the widest; hits move
// with their blocks.
func vstack(parts ...block) block {
	w := 0
	for _, p := range parts {
		w = max(w, p.w)
	}
	out := block{w: w, exact: true}
	for _, p := range parts {
		y := len(out.lines)
		for _, line := range p.lines {
			out.lines = append(out.lines, p.fitted(line, w))
		}
		for _, h := range p.hits {
			h.y += y
			out.hits = append(out.hits, h)
		}
	}
	return out
}

// hstack puts blocks side by side, as high as the tallest; shorter ones are
// padded; hits shift horizontally.
func hstack(parts ...block) block {
	h := 0
	for _, p := range parts {
		h = max(h, len(p.lines))
	}
	out := block{lines: make([]string, h), exact: true}
	x := 0
	for _, p := range parts {
		for i := range out.lines {
			line := strings.Repeat(" ", p.w)
			if i < len(p.lines) {
				line = p.fitted(p.lines[i], p.w)
			}
			out.lines[i] += line
		}
		for _, hh := range p.hits {
			hh.x += x
			out.hits = append(out.hits, hh)
		}
		x += p.w
	}
	out.w = x
	return out
}

// panelStyles are the border and title styles of a panel: the focus colour
// (Accent) when focused, the Border role and the Brand title otherwise.
func panelStyles(rl roles, focused bool) (border, title lipgloss.Style) {
	bc, tc := rl.Border, rl.Brand
	if focused {
		bc, tc = rl.Accent, rl.Accent
	}
	return lipgloss.NewStyle().Foreground(bc), lipgloss.NewStyle().Bold(true).Foreground(tc)
}

// borderRow draws one full-width border line: open ╭ / ├ and shut ╮ / ┤ with
// a dash run between. title sits after the first dash (cut with … first),
// tag (already styled) at the right of the line: ╭─ title ───── tag ─╮.
func borderRow(open, shut, title, tag string, w int, border, text lipgloss.Style) string {
	tail, tailW := border.Render(shut), 1
	if tag != "" {
		tail = border.Render(" ") + tag + border.Render(" ─"+shut)
		tailW = lipgloss.Width(tag) + 4
	}
	head, headW := border.Render(open+"─"), 2
	if title != "" {
		room := max(0, w-5-tailW)
		t := title
		if lipgloss.Width(t) > room {
			t = ansi.Truncate(t, room, "…")
		}
		head = border.Render(open+"─ ") + text.Render(t) + border.Render(" ")
		headW = lipgloss.Width(t) + 4
	}
	fill := max(0, w-headW-tailW)
	return head + border.Render(strings.Repeat("─", fill)) + tail
}

// panelRows lays body between the side borders, one cell of padding each
// side: │ <inner> │. Exactly h rows, each w cells wide.
func panelRows(body block, w, h int, border lipgloss.Style) block {
	inner := blockWindow(body, 0, max(0, w-4), max(0, h))
	out := block{w: w, exact: w >= 4}
	side := border.Render("│")
	for _, ln := range inner.lines { // blockWindow made each exactly w-4 wide
		out.lines = append(out.lines, side+" "+ln+" "+side)
	}
	for _, hh := range inner.hits {
		hh.x += 2
		out.hits = append(out.hits, hh)
	}
	return out
}

// framedPanel draws a rounded, titled panel of w by h cells around body, which is cut to
// the inner space: ╭─ title ─────╮ / │ body │ / ╰─────╯. A styled tag is at the right of
// the top border and the pane's keys at the right of the bottom one.
func framedPanel(title, tag, keys string, body block, w, h int, border, text lipgloss.Style) block {
	top := block{w: w, lines: []string{borderRow("╭", "╮", title, tag, w, border, text)}}
	bottom := block{w: w, lines: []string{borderRow("╰", "╯", "", keys, w, border, border)}}
	out := vstack(top, panelRows(body, w, max(0, h-2), border), bottom)
	out.lines = clampLines(out.lines, h)
	out.hits = clampHits(out.hits, h)
	return out
}

// spread lays left and right on one row of w cells: right stays whole, left
// is cut with … first. The gap is drawn in fill (a selected row's background).
func spread(left, right string, w int, fill lipgloss.Style) string {
	rw := lipgloss.Width(right)
	if w <= 0 {
		return ""
	}
	if rw > w {
		return cellFill(right, w, fill)
	}
	lim := w - rw
	if rw > 0 {
		lim-- // one gap cell between the two
	}
	if lipgloss.Width(left) > lim {
		left = ansi.Truncate(left, max(0, lim), "…")
	}
	gap := w - lipgloss.Width(left) - rw
	return left + fill.Render(strings.Repeat(" ", gap)) + right
}

// cellFill makes s exactly w cells wide, padding with fill's background.
func cellFill(s string, w int, fill lipgloss.Style) string {
	if w <= 0 {
		return ""
	}
	s = oneLineText(s)
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + fill.Render(strings.Repeat(" ", max(0, w-lipgloss.Width(s))))
}

// blockWindow is the part of b from line y0 on, w cells wide and h lines
// high: what a scrolled pane shows. Hits are cut to it and move up to y0.
func blockWindow(b block, y0, w, h int) block {
	out := block{w: w, exact: true}
	for y := y0; y < y0+h; y++ {
		if y >= 0 && y < len(b.lines) {
			out.lines = append(out.lines, b.fitted(b.lines[y], w))
		} else {
			out.lines = append(out.lines, fit("", w))
		}
	}
	for _, hh := range b.hits {
		top, bottom := max(hh.y, y0), min(hh.y+hh.h, y0+h)
		hh.w = min(hh.w, w-hh.x)
		if bottom <= top || hh.w <= 0 {
			continue
		}
		hh.y, hh.h = top-y0, bottom-top
		out.hits = append(out.hits, hh)
	}
	return out
}

// clampLines keeps the first h lines, so a screen never grows past the
// terminal.
func clampLines(lines []string, h int) []string {
	if len(lines) > h {
		return lines[:h]
	}
	return lines
}
