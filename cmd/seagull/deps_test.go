package main

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestDaemonBuildLinksNoTUI: the notui build (make build-daemon) links no
// Bubble Tea, no lipgloss and no internal/tui. The normal build does, so the
// list cannot pass by being empty.
func TestDaemonBuildLinksNoTUI(t *testing.T) {
	needGo(t)
	if got := tuiDeps(t); len(got) == 0 {
		t.Fatal("the normal build links no TUI package: the check below proves nothing")
	}
	if got := tuiDeps(t, "-tags", "notui"); len(got) != 0 {
		t.Errorf("the notui build links TUI packages: %q", got)
	}
}

// TestNoTextTemplate: neither build links text/template. It looks methods up
// by name, so with it the linker keeps every exported method of every
// reachable type, and the binaries grow by about a sixth.
func TestNoTextTemplate(t *testing.T) {
	needGo(t)
	for _, flags := range [][]string{nil, {"-tags", "notui"}} {
		deps := buildDeps(t, flags...)
		// Known to be in both builds, so an empty list cannot pass.
		if !slices.Contains(deps, "net/http") {
			t.Fatalf("go list %v shows no net/http: the check below proves nothing", flags)
		}
		if slices.Contains(deps, "text/template") {
			t.Errorf("the build with flags %v links text/template; use strings.NewReplacer", flags)
		}
	}
}

func needGo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain to list the build's packages")
	}
}

// tuiDeps is the TUI packages in the dependencies of cmd/seagull for the build
// flags given.
func tuiDeps(t *testing.T, flags ...string) []string {
	t.Helper()
	var tui []string
	for _, p := range buildDeps(t, flags...) {
		if strings.HasPrefix(p, "charm.land/") || strings.HasSuffix(p, "/internal/tui") {
			tui = append(tui, p)
		}
	}
	return tui
}

// buildDeps is every package cmd/seagull links for the build flags given.
func buildDeps(t *testing.T, flags ...string) []string {
	t.Helper()
	cmd := exec.Command("go", append(append([]string{"list", "-deps"}, flags...), "./cmd/seagull")...)
	cmd.Dir = "../.." // the module root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %v: %v", flags, err)
	}
	return strings.Fields(string(out))
}
