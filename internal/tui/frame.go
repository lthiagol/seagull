package tui

// frame is one drawn screen: its text and every hit on it.
type frame struct {
	text string
	hits []hit
}

// frameMemo is the Overview's layout for the length of one frame: every "which app does
// this key act on" asks for it. draw and dialog start a new one on their own copy of the
// Model, which nothing changes meanwhile but its focus, and the layout does not depend on
// that. The Model that Update returns never has one.
type frameMemo struct {
	ok       bool
	sections []ovSection
	rows     []ovRow
	n        int
}

func newFrame(text string, hits []hit) *frame {
	return &frame{text: text, hits: hits}
}

// hitAt is the id of the hit drawn at (x, y), or "". First match wins —
// hits are appended in draw order and later panels overwrite earlier ones
// only if the view code says so.
func (f *frame) hitAt(x, y int) string {
	for _, h := range f.hits {
		if x >= h.x && x < h.x+h.w && y >= h.y && y < h.y+h.h {
			return h.id
		}
	}
	return ""
}
