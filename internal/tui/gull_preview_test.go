package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

// The preview hooks draw exactly what the sidebar draws.
func TestPreviewGullIsRenderGull(t *testing.T) {
	for _, g := range CurrentGulls() {
		got := PreviewGull("macchiato", g.Rows)
		want := renderGull(r("macchiato"), g.Rows)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: PreviewGull differs from renderGull", g.Name)
		}
	}
}

func TestCurrentGullsNamed(t *testing.T) {
	gs := CurrentGulls()
	if len(gs) != 8 {
		t.Fatalf("CurrentGulls = %d grids, want 8", len(gs))
	}
	if gs[0].Name != "big" || len(gs[0].Rows) != len(gullBig) {
		t.Errorf("first grid = %q with %d rows, want big with %d", gs[0].Name, len(gs[0].Rows), len(gullBig))
	}
}

func TestSidebarWidthIsReal(t *testing.T) {
	if got := SidebarWidth(120); got != sidebarDefaultW {
		t.Errorf("SidebarWidth(120) = %d, want the default %d", got, sidebarDefaultW)
	}
}

func TestPreviewSidebarShape(t *testing.T) {
	const w, h = 28, 22
	rows := PreviewSidebar("macchiato", "nerd", gullBig, w, h)
	if len(rows) != h {
		t.Fatalf("sidebar has %d rows, want %d", len(rows), h)
	}
	for i, ln := range rows {
		if lipgloss.Width(ln) != w {
			t.Errorf("row %d is %d cells, want %d: %q", i, lipgloss.Width(ln), w, ln)
		}
	}
	plain := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "APPS") || !strings.Contains(plain, "seagull") {
		t.Errorf("sidebar lacks its title or the mascot label:\n%s", plain)
	}
	for _, ln := range renderGull(r("macchiato"), gullBig) {
		if row := strings.TrimSpace(stripANSI(ln)); row != "" && !strings.Contains(plain, row) {
			t.Errorf("sidebar lacks gull row %q", row)
		}
	}
	// The mock apps sit above the mascot, which is at the bottom.
	if web, gull := strings.Index(plain, "web"), strings.Index(plain, "seagull"); web < 0 || web > gull {
		t.Errorf("mock apps not above the mascot (web %d, seagull %d)", web, gull)
	}
}

func TestPreviewSidebarIcons(t *testing.T) {
	nerd := strings.Join(PreviewSidebar("macchiato", "nerd", gullSmall, 28, 16), "\n")
	uni := strings.Join(PreviewSidebar("macchiato", "unicode", gullSmall, 28, 16), "\n")
	if !strings.Contains(nerd, PickIcons("nerd").Check) || !strings.Contains(uni, PickIcons("unicode").Check) {
		t.Fatalf("mock rows miss their icons")
	}
	if nerd == uni {
		t.Errorf("icons nerd and unicode draw the same sidebar")
	}
}
