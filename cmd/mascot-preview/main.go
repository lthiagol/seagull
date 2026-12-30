// Command mascot-preview is a dev-only preview of the sidebar gull's pixel
// grids, drawn by the TUI's own renderer, to judge a new hat before it is
// copied into internal/tui/mascot.go. Run it with `make mascot`; it is not
// part of the seagull binary.
package main

import (
	"flag"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
)

func main() {
	grids := flag.String("grids", "cmd/mascot-preview/current.txt", "grids file to preview")
	flag.Parse()
	if _, err := tea.NewProgram(newPreviewModel(*grids)).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "mascot-preview:", err)
		os.Exit(1)
	}
}
