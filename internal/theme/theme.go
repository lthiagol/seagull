// Package theme holds the TUI color palettes: Catppuccin flavors
// (macchiato is the default) and Dracula. Pure data — no deps — because we
// need a fixed set of ~17 semantic roles across very different families.
package theme

import (
	"fmt"
	"sort"
)

// Theme maps the semantic roles the TUI uses to hex
// colors. Field comments state each role so flavors stay consistent.
type Theme struct {
	Name string

	Crust    string // top/bottom bar background
	Base     string // main panel background
	Surface0 string // borders / dividers
	Surface2 string // selected row background
	Overlay0 string // bootstrap / not-reconciled
	Overlay1 string // host group headers, section titles
	Subtext0 string // dimmed text (host column, timestamps)
	Text     string // normal text
	Mauve    string // focus accent
	Green    string // synced / healthy / create
	Peach    string // out-of-sync / pending / update
	Yellow   string // degraded / warnings
	Red      string // errors / remove / unreachable
	Sky      string // info / orphans / start
	Blue     string // focus accent (focused panel border + title, marker)
}

// Default is the flavor seagull ships with.
func Default() Theme { return flavors[Macchiato] }

// Flavor names.
const (
	Macchiato = "macchiato"
	Latte     = "latte"
	Frappe    = "frappe"
	Mocha     = "mocha"
	Dracula   = "dracula"
)

var flavors = map[string]Theme{
	Macchiato: {
		Name:  Macchiato,
		Crust: "#181926", Base: "#24273a",
		Surface0: "#363a4f", Surface2: "#5b6078",
		Overlay0: "#6e738d", Overlay1: "#8087a2", Subtext0: "#a5adcb", Text: "#cad3f5",
		Mauve: "#c6a0f6",
		Green: "#a6da95", Peach: "#f5a97f", Yellow: "#eed49f", Red: "#ed8796", Sky: "#91d7e3", Blue: "#8aadf4",
	},
	Latte: {
		Name:  Latte,
		Crust: "#dce0e8", Base: "#eff1f5",
		Surface0: "#ccd0da", Surface2: "#acb0be",
		Overlay0: "#9ca0b0", Overlay1: "#8c8fa1", Subtext0: "#6c6f85", Text: "#4c4f69",
		Mauve: "#8839ef",
		Green: "#40a02b", Peach: "#fe640b", Yellow: "#df8e1d", Red: "#d20f39", Sky: "#04a5e5", Blue: "#1e66f5",
	},
	Frappe: {
		Name:  Frappe,
		Crust: "#232634", Base: "#303446",
		Surface0: "#414559", Surface2: "#626880",
		Overlay0: "#737994", Overlay1: "#838ba7", Subtext0: "#a5adce", Text: "#c6d0f5",
		Mauve: "#ca9ee6",
		Green: "#a6d189", Peach: "#ef9f76", Yellow: "#e5c890", Red: "#e78284", Sky: "#99d1db", Blue: "#8caaee",
	},
	Mocha: {
		Name:  Mocha,
		Crust: "#11111b", Base: "#1e1e2e",
		Surface0: "#313244", Surface2: "#585b70",
		Overlay0: "#6c7086", Overlay1: "#7f849c", Subtext0: "#a6adc8", Text: "#cdd6f4",
		Mauve: "#cba6f7",
		Green: "#a6e3a1", Peach: "#fab387", Yellow: "#f9e2af", Red: "#f38ba8", Sky: "#89dceb", Blue: "#89b4fa",
	},
	Dracula: {
		Name:  Dracula,
		Crust: "#191a21", Base: "#282a36",
		Surface0: "#44475a", Surface2: "#565a72",
		Overlay0: "#6272a4", Overlay1: "#6272a4", Subtext0: "#a2a9c8", Text: "#f8f8f2",
		Mauve: "#bd93f9",
		Green: "#50fa7b", Peach: "#ffb86c", Yellow: "#f1fa8c", Red: "#ff5555", Sky: "#8be9fd", Blue: "#8be9fd",
	},
}

// cycle is the order the TUI's theme key (T) steps through.
var cycle = []string{Macchiato, Mocha, Frappe, Latte, Dracula}

// Next returns the flavor after name in the T-key cycle, wrapping around. An
// unknown name starts the cycle at its first flavor.
func Next(name string) string {
	for i, n := range cycle {
		if n == name {
			return cycle[(i+1)%len(cycle)]
		}
	}
	return cycle[0]
}

// Names returns the available flavor names, sorted.
func Names() []string {
	out := make([]string, 0, len(flavors))
	for n := range flavors {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ByName looks a flavor up; unknown names error with the valid list.
func ByName(name string) (Theme, error) {
	t, ok := flavors[name]
	if !ok {
		return Theme{}, fmt.Errorf("unknown theme %q (available: %v)", name, Names())
	}
	return t, nil
}
