package theme

import "testing"

func TestAllFlavorsComplete(t *testing.T) {
	for _, name := range Names() {
		fl, err := ByName(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		roles := map[string]string{
			"Crust": fl.Crust, "Base": fl.Base,
			"Surface0": fl.Surface0, "Surface2": fl.Surface2,
			"Overlay0": fl.Overlay0, "Overlay1": fl.Overlay1,
			"Subtext0": fl.Subtext0, "Text": fl.Text,
			"Mauve": fl.Mauve,
			"Green": fl.Green, "Peach": fl.Peach, "Yellow": fl.Yellow,
			"Red": fl.Red, "Sky": fl.Sky,
		}
		for role, hex := range roles {
			if len(hex) != 7 || hex[0] != '#' {
				t.Errorf("%s.%s = %q, want #rrggbb", name, role, hex)
			}
		}
		if fl.Name != name {
			t.Errorf("%s: Name = %q", name, fl.Name)
		}
	}
}

func TestByNameUnknownErrors(t *testing.T) {
	if _, err := ByName("solarized"); err == nil {
		t.Error("unknown theme: expected error, got nil")
	}
	if _, err := ByName(Macchiato); err != nil {
		t.Errorf("macchiato: %v", err)
	}
}

// TestNextCyclesAllFlavors: T steps macchiato → mocha → frappe → latte →
// dracula and wraps; every flavor is in the cycle once.
func TestNextCyclesAllFlavors(t *testing.T) {
	want := []string{Macchiato, Mocha, Frappe, Latte, Dracula, Macchiato}
	name := Macchiato
	for i := 1; i < len(want); i++ {
		name = Next(name)
		if name != want[i] {
			t.Fatalf("step %d: Next = %q, want %q", i, name, want[i])
		}
	}
	if len(cycle) != len(Names()) {
		t.Errorf("cycle has %d flavors, theme has %d", len(cycle), len(Names()))
	}
	if got := Next("solarized"); got != Macchiato {
		t.Errorf("Next(unknown) = %q, want %q", got, Macchiato)
	}
}

// TestFrappeText: the text colours are the palette's own.
func TestFrappeText(t *testing.T) {
	if fl, err := ByName(Frappe); err != nil || fl.Text != "#c6d0f5" || fl.Subtext0 != "#a5adce" {
		t.Errorf("Text = %q, Subtext0 = %q, %v; want #c6d0f5 and #a5adce", fl.Text, fl.Subtext0, err)
	}
}
