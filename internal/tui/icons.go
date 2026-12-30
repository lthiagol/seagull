package tui

import "os"

// Nerd Font icons — BMP Private Use Area only (U+E000–U+F8FF). Supplementary
// plane glyphs (nf-md, U+F0000+) measure inconsistently across terminals and
// break border alignment; each icon is followed by one space at the call
// site, never relying on a glyph being 2 cells.
type Icons struct {
	Docker, Check, Sync, Err, Warn, Miss, Host, Vol, Net, Sel, Search, Orphan, Pause, Play string
	// Extended set for the redesigned screens.
	Overview, App, Container, OutOfSync, Diff, Events, Detail, Create, Update, Remove, Live, Ops string
	// Log tab.
	Follow string
	// Compose tab.
	Compose string
	// ImageUpdate marks a newer image available (report only).
	ImageUpdate string
	// Draft marks a draft (a stack not in a repo yet) in the sidebar.
	Draft string
	// Preview marks a branch preview under its app in the sidebar.
	Preview string
	// Logo is the logo chip glyph: nf-fa-anchor (U+F13D), for the captain
	// theme; never a brand glyph. The unicode set uses >v< (a gull's face)
	// rather than the emoji, whose width varies.
	Logo string
}

// spinnerFrames are the in-flight spinner's frames: braille glyphs in the
// BMP, shared by both icon sets.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// spinGlyph is the spinner frame for a frame counter.
func spinGlyph(frame int) string { return spinnerFrames[frame%len(spinnerFrames)] }

var nerdIcons = Icons{
	Docker: "\uf308", Check: "\uf00c", Sync: "\uf01e", Err: "\uf00d", Warn: "\uf071",
	Miss: "\uf059", Host: "\uf233", Vol: "\uf1c0",
	Net: "\uf200", Sel: "\uf0da", Search: "\uf002", Orphan: "\uf02a",
	Pause: "\uf04c", Play: "\uf04b",
	// extended
	Overview: "\uf009", App: "\uf1b3", Container: "\uf1b2", OutOfSync: "\uf021",
	Diff: "\uf440", Events: "\uf1da", Detail: "\uf05a",
	Create: "\uf067", Update: "\uf040",
	Remove: "\uf068", Live: "\uf111", Ops: "\uf0ae",
	Follow:      "\uf063",
	Compose:     "\uf1c9",
	ImageUpdate: "\uf0aa",
	Draft:       "\uf044",
	Preview:     "\ue725",
	Logo:        "\uf13d",
}

var unicodeIcons = Icons{
	Docker: "◆", Check: "✓", Sync: "↻", Err: "✗", Warn: "⚠",
	Miss: "?", Host: "◈", Vol: "▤",
	Net: "∾", Sel: "▸", Search: "⌕", Orphan: "∅",
	Pause: "⏸", Play: "▶",
	Overview: "▤", App: "▣", Container: "▫", OutOfSync: "↻",
	Diff: "±", Events: "∿", Detail: "ℹ",
	Create: "+", Update: "~",
	Remove: "-", Live: "●", Ops: "☰",
	Follow:      "↓",
	Compose:     "≡",
	ImageUpdate: "^",
	Draft:       "✎",
	Preview:     "↳",
	Logo:        ">v<",
}

// PickIcons honours the config value, then $SEAGULL_ICONS, then defaults to
// nerd. Anything but "unicode" picks the nerd set.
func PickIcons(choice string) Icons {
	if choice == "" {
		choice = envLookup("SEAGULL_ICONS")
	}
	if choice == "unicode" {
		return unicodeIcons
	}
	return nerdIcons
}

// envLookup wraps os.Getenv for testability.
func envLookup(key string) string { return os.Getenv(key) }
