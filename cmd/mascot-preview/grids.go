package main

import (
	"fmt"
	"os"
	"strings"
)

// grid is one named pixel grid from a grids file.
type grid struct {
	name string
	rows []string
}

// pixels are the letters a grid may use: the mascot's roles, '.' transparent.
const pixels = "WBDEYRMKO."

// parseGrids reads the grids format: `## name` starts a section, then one
// row of pixel letters per line. Blank lines and `#` comments are skipped.
func parseGrids(src string) ([]grid, error) {
	var out []grid
	for i, line := range strings.Split(src, "\n") {
		n := i + 1
		t := strings.TrimSpace(line)
		switch {
		case t == "" || (strings.HasPrefix(t, "#") && t != "##" && !strings.HasPrefix(t, "## ")):
			continue
		case t == "##" || strings.HasPrefix(t, "## "):
			name := strings.TrimSpace(strings.TrimPrefix(t, "##"))
			if name == "" {
				return nil, fmt.Errorf("line %d: section has no name", n)
			}
			out = append(out, grid{name: name})
			continue
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("line %d: row %q before any ## section", n, t)
		}
		cur := &out[len(out)-1]
		for _, c := range t {
			if !strings.ContainsRune(pixels, c) {
				return nil, fmt.Errorf("line %d: section %q: unknown pixel %q", n, cur.name, c)
			}
		}
		if len(cur.rows) > 0 && len(t) != len(cur.rows[0]) {
			return nil, fmt.Errorf("line %d: section %q: row is %d pixels, want %d", n, cur.name, len(t), len(cur.rows[0]))
		}
		cur.rows = append(cur.rows, t)
	}
	for _, g := range out {
		if len(g.rows) == 0 {
			return nil, fmt.Errorf("section %q has no rows", g.name)
		}
	}
	return out, nil
}

// loadGrids reads and parses the grids file at path.
func loadGrids(path string) ([]grid, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	gs, err := parseGrids(string(src))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return gs, nil
}
