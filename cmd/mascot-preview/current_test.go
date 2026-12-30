package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/tui"
)

const currentFile = "current.txt"

// formatGrids writes gs in the grids format.
func formatGrids(gs []tui.GullGrid) string {
	var b strings.Builder
	b.WriteString("# The gull's grids as internal/tui/mascot.go draws them.\n")
	b.WriteString("# Regenerate: MASCOT_UPDATE=1 go test ./cmd/mascot-preview -run TestCurrentGridsMatchMascot\n")
	for _, g := range gs {
		b.WriteString("\n## " + g.Name + "\n")
		for _, row := range g.Rows {
			b.WriteString(row + "\n")
		}
	}
	return b.String()
}

// TestCurrentGridsMatchMascot fails when current.txt drifts from the grids
// in mascot.go. MASCOT_UPDATE=1 rewrites current.txt first.
func TestCurrentGridsMatchMascot(t *testing.T) {
	want := tui.CurrentGulls()
	if os.Getenv("MASCOT_UPDATE") == "1" {
		if err := os.WriteFile(currentFile, []byte(formatGrids(want)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := loadGrids(currentFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("%s has %d grids, mascot.go has %d", currentFile, len(got), len(want))
	}
	for i := range want {
		if got[i].name != want[i].Name || !slices.Equal(got[i].rows, want[i].Rows) {
			t.Errorf("%s drifted from mascot.go at grid %q; regenerate with MASCOT_UPDATE=1", currentFile, want[i].Name)
		}
	}
}
