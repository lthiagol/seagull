package main

import (
	"slices"
	"strings"
	"testing"
)

func TestParseGridsGood(t *testing.T) {
	src := `# a comment
## big
..MM..
WWEWW.

## small
# comment inside a section
.MM.
WW.W
`
	gs, err := parseGrids(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 2 || gs[0].name != "big" || gs[1].name != "small" {
		t.Fatalf("sections = %+v", gs)
	}
	if !slices.Equal(gs[0].rows, []string{"..MM..", "WWEWW."}) {
		t.Errorf("big rows = %q", gs[0].rows)
	}
	if !slices.Equal(gs[1].rows, []string{".MM.", "WW.W"}) {
		t.Errorf("small rows = %q", gs[1].rows)
	}
}

func TestParseGridsErrors(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      []string
	}{
		{"ragged", "## hat\nWWW\nWW\n", []string{`"hat"`, "line 3", "2 pixels"}},
		{"unknown letter", "## hat\nWWX\n", []string{`"hat"`, "line 2", `'X'`}},
		{"row before section", "WW\n## a\nWW\n", []string{"line 1", "before any ## section"}},
		{"empty section", "## a\n## b\nWW\n", []string{`"a"`, "no rows"}},
		{"no name", "##\nWW\n", []string{"line 1", "no name"}},
		{"lowercase letter", "## a\nw\n", []string{`'w'`}},
	} {
		_, err := parseGrids(c.src)
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q lacks %q", c.name, err, w)
			}
		}
	}
}

func TestLoadGridsMissingFile(t *testing.T) {
	if _, err := loadGrids(t.TempDir() + "/none.txt"); err == nil {
		t.Error("missing file: no error")
	}
}
