package theme

import "testing"

// TestBlueRolePinned: the Blue accent the TUI roles use, per flavor.
func TestBlueRolePinned(t *testing.T) {
	want := map[string]string{
		Macchiato: "#8aadf4",
		Latte:     "#1e66f5",
		Frappe:    "#8caaee",
		Mocha:     "#89b4fa",
	}
	for name, hex := range want {
		fl, err := ByName(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if fl.Blue != hex {
			t.Errorf("%s.Blue = %q, want %q", name, fl.Blue, hex)
		}
	}
	if Dracula != "" && flavors[Dracula].Blue != "#8be9fd" {
		t.Errorf("dracula.Blue = %q, want #8be9fd", flavors[Dracula].Blue)
	}
}
