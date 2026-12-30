package tui

import "slices"

// lazyBody is a long tab body (an app's page, Compose, a log) that draws only
// the lines a frame shows: head lines, then n item lines built by item(i).
// draw, when set, stands for item and hit: it draws the lines [y0, y1) of all n, with
// their hits, for a body whose lines are not one by one.
// hit, when set, is item i's hit at its row. The line count is known without
// drawing a line, so the scroll offset never needs a full render. hits are those
// of the head lines.
type lazyBody struct {
	head []string
	n    int
	item func(i int) string
	hit  func(i int) hit
	hits []hit
	draw func(y0, y1 int) block
	// parts are tables and texts in the head whose lines are drawn as they come in
	// view; the head has an empty line for each of theirs.
	parts []bodyPart
}

// bodyPart is a part of a page's body: its first line, its lines, and what draws it
// with the lines from y0 to y1 filled in.
type bodyPart struct {
	line, n int
	draw    func(y0, y1 int) block
}

// fill draws the lines [y0, y1) of the parts into out, fitted to w (0: as they are).
func (b lazyBody) fill(out *block, w, y0, y1 int) {
	for _, p := range b.parts {
		from, to := max(0, y0-p.line), min(p.n, y1-p.line)
		if from >= to {
			continue
		}
		d := p.draw(from, to)
		for i := from; i < to; i++ {
			ln := d.lines[i]
			if w > 0 {
				ln = fit(ln, w)
			}
			out.lines[p.line+i] = ln
		}
		for _, h := range d.hits {
			h.y += p.line
			out.hits = append(out.hits, h)
		}
	}
}

func (b lazyBody) len() int { return len(b.head) + b.n }

func (b lazyBody) line(y int) string {
	if y < len(b.head) {
		return b.head[y]
	}
	return b.item(y - len(b.head))
}

// rows is the body with lines [y0, y1) drawn and fitted to w, the others
// left empty (a window never reads them), and the item hits in that range.
func (b lazyBody) rows(w, y0, y1 int) block {
	y0, y1 = max(0, y0), min(b.len(), y1)
	if b.draw != nil {
		out := b.draw(y0, y1)
		for y := y0; y < y1; y++ {
			out.lines[y] = fit(out.lines[y], w)
		}
		return out
	}
	out := block{w: w, lines: make([]string, b.len()), hits: slices.Clone(b.hits)}
	for y := y0; y < y1; y++ {
		out.lines[y] = fit(b.line(y), w)
	}
	b.fill(&out, w, y0, y1)
	if b.hit != nil {
		for i := max(0, y0-len(b.head)); i < min(b.n, y1-len(b.head)); i++ {
			out.hits = append(out.hits, b.hit(i))
		}
	}
	return out
}

// all is the whole body, every line drawn.
func (b lazyBody) all(w int) block { return b.rows(w, 0, b.len()) }

// lines is every line, unfitted.
func (b lazyBody) lines() []string {
	if b.draw != nil {
		return b.draw(0, b.n).lines
	}
	out := make([]string, 0, b.len())
	for y := 0; y < b.len(); y++ {
		out = append(out, b.line(y))
	}
	filled := block{lines: out}
	b.fill(&filled, 0, 0, b.len())
	return filled.lines
}
