package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// tableText is a drawn table's lines without styles. It fails unless each is
// exactly w cells wide.
func tableText(t *testing.T, b block, w int) []string {
	t.Helper()
	var out []string
	for i, line := range b.lines {
		if got := ansi.StringWidth(line); got != w || b.w != w {
			t.Errorf("w=%d: line %d is %d cells in a block of %d: %q", w, i, got, b.w, line)
		}
		out = append(out, ansi.Strip(line))
	}
	return out
}

// wantTable fails unless the table's lines are exactly want.
func wantTable(t *testing.T, what string, b block, w int, want ...string) {
	t.Helper()
	got := tableText(t, b, w)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s, w=%d:\ngot\n%s\nwant\n%s", what, w, strings.Join(got, "|\n"), strings.Join(want, "|\n"))
	}
}

// TestTableDropsWholeColumns: each column goes at the width where the row stops
// fitting, lowest drop number first, head and cells alike; then the columns
// that always stay are cut from the last one on.
func TestTableDropsWholeColumns(t *testing.T) {
	cols := []column{
		{head: "app"},
		{head: "git", drop: 2},
		{head: "cpu", drop: 1, right: true},
		{head: "note", min: 5, flex: true},
		{head: "last", drop: 3},
	}
	// Widths 4, 6, 3, 5 (the flex minimum) and 4, with a gap of 2.
	rows := []tableRow{
		{cells: []string{"blog", "a1b2c3", "9%", "ok", "1h"}},
		{cells: []string{"shop", "", "12%", "a long note", "2m"}},
	}
	m := Model{}
	for _, c := range []struct {
		w    int
		want []string
	}{
		{36, []string{
			"app   git     cpu  note         last",
			"────────────────────────────────────",
			"blog  a1b2c3   9%  ok           1h  ",
			"shop          12%  a long note  2m  "}},
		{30, []string{
			"app   git     cpu  note   last",
			"──────────────────────────────",
			"blog  a1b2c3   9%  ok     1h  ",
			"shop          12%  a lo…  2m  "}},
		{29, []string{
			"app   git     note       last",
			"─────────────────────────────",
			"blog  a1b2c3  ok         1h  ",
			"shop          a long n…  2m  "}},
		{25, []string{
			"app   git     note   last",
			"─────────────────────────",
			"blog  a1b2c3  ok     1h  ",
			"shop          a lo…  2m  "}},
		{24, []string{
			"app   note          last",
			"────────────────────────",
			"blog  ok            1h  ",
			"shop  a long note   2m  "}},
		{17, []string{
			"app   note   last",
			"─────────────────",
			"blog  ok     1h  ",
			"shop  a lo…  2m  "}},
		{16, []string{
			"app   note      ",
			"────────────────",
			"blog  ok        ",
			"shop  a long no…"}},
		{11, []string{
			"app   note ",
			"───────────",
			"blog  ok   ",
			"shop  a lo…"}},
		{8, []string{
			"app   n…",
			"────────",
			"blog  ok",
			"shop  a…"}},
		{7, []string{
			"app   …",
			"───────",
			"blog  …",
			"shop  …"}},
		{5, []string{
			"a…  …",
			"─────",
			"b…  …",
			"s…  …"}},
		{4, []string{
			"…  …",
			"────",
			"…  …",
			"…  …"}},
		{3, []string{
			"app",
			"───",
			"bl…",
			"sh…"}},
		{1, []string{"…", "─", "…", "…"}},
		{0, []string{"", "", "", ""}},
	} {
		wantTable(t, "drops", m.tableBlock(cols, rows, 2, c.w), c.w, c.want...)
	}
}

// TestTableColumnWidths: a column is as wide as its widest cell or head within
// min and max, cells are cut to it, and what no flex column takes stays blank.
func TestTableColumnWidths(t *testing.T) {
	m := Model{}
	red := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff0000"))
	b := m.tableBlock([]column{
		{head: "n", min: 3, right: true},
		{head: "name", max: 5},
		{head: "image"},
	}, []tableRow{
		{cells: []string{red.Render("7"), red.Render("界界界"), "a\nb"}},
		{cells: []string{"12", "abcdef", red.Render("nginx:1")}},
		{cells: []string{"1234"}}, // cells left out are blank
	}, 1, 20)
	wantTable(t, "widths", b, 20,
		"   n name  image    ",
		"────────────────────",
		"   7 界界… a b      ",
		"  12 abcd… nginx:1  ",
		"1234                ")

	wantTable(t, "no rows", m.tableBlock([]column{{head: "app"}, {head: "note", flex: true}}, nil, 1, 9), 9,
		"app note ",
		"─────────")
	wantTable(t, "flex limit", m.tableBlock([]column{{head: "a", flex: true, max: 3}, {head: "b"}}, nil, 1, 9), 9,
		"a   b    ",
		"─────────")
	// Of two columns with the same turn, the last goes first.
	wantTable(t, "same turn", m.tableBlock([]column{{head: "aa", drop: 1}, {head: "bb", drop: 1}, {head: "cc"}}, nil, 1, 5), 5,
		"aa cc",
		"─────")
}

// TestTableStyles: the heads are bold and dim, the rule is in the border
// colour.
func TestTableStyles(t *testing.T) {
	m := Model{opts: Options{Theme: "macchiato"}}
	rl := r("macchiato")
	b := m.tableBlock([]column{{head: "app"}}, nil, 1, 3)
	if want := lipgloss.NewStyle().Bold(true).Foreground(rl.Dim).Render("app"); b.lines[0] != want {
		t.Errorf("head = %q, want %q", b.lines[0], want)
	}
	if want := lipgloss.NewStyle().Foreground(rl.Border).Render("───"); b.lines[1] != want {
		t.Errorf("rule = %q, want %q", b.lines[1], want)
	}
}

// TestTableSelectedRowAndHits: the selected row has the highlight on every
// cell, a chip keeps its own background, no other line has any; a hit covers
// its row where it is drawn.
func TestTableSelectedRowAndHits(t *testing.T) {
	m := Model{opts: Options{Theme: "macchiato"}}
	rl := r("macchiato")
	soft := lipgloss.NewStyle().Foreground(rl.Soft)
	cells := []string{soft.Render("7"), solidChip(rl, " ok ", rl.OK), "", soft.Render("two") + "\n" + soft.Render("lines"), "end"}
	cols := []column{{head: "num", right: true}, {head: "state", min: 6}, {head: "gone"}, {head: "note"}, {head: "last"}}
	rows := []tableRow{{cells: cells, hit: "a"}, {cells: cells}, {cells: cells, hit: "c", selected: true}}

	bgs := map[rune]string{'.': "", 'p': bgOf(lipgloss.NewStyle().Background(rl.Panel)), 'c': bgOf(lipgloss.NewStyle().Background(rl.OK))}
	b := m.tableBlock(cols, rows, 2, 40)
	wantBgs(t, "head", b.lines[0], strings.Repeat(".", 40), bgs)
	wantBgs(t, "plain row", b.lines[tableHead], "....."+"cccc"+strings.Repeat(".", 31), bgs)
	wantBgs(t, "selected row", b.lines[tableHead+2], "ppppp"+"cccc"+strings.Repeat("p", 31), bgs)
	// Cut in the note: the … and what follows are filled too.
	wantBgs(t, "cut selected row", m.tableBlock(cols, rows, 2, 26).lines[tableHead+2], "ppppp"+"cccc"+strings.Repeat("p", 17), bgs)

	want := []hit{{id: "a", x: 0, y: 2, w: 40, h: 1}, {id: "c", x: 0, y: 4, w: 40, h: 1}}
	if len(b.hits) != 2 || b.hits[0] != want[0] || b.hits[1] != want[1] {
		t.Errorf("hits = %+v, want %+v", b.hits, want)
	}
}
