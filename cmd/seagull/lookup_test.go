package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// isolateConfig points HOME and XDG_CONFIG_HOME at a fresh temp tree and clears
// SEAGULL_CONFIG, so no real config file is found by the default lookup.
func isolateConfig(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv(config.EnvConfig, "")
	t.Cleanup(config.OverrideSystemConfig(filepath.Join(home, "etc", "seagull", "config.yaml")))
	return home
}

func TestResolveConfigFlagWins(t *testing.T) {
	t.Setenv(config.EnvConfig, filepath.Join(t.TempDir(), "missing.yaml"))
	got, err := resolveConfig("/etc/elsewhere.yaml")
	if err != nil || got != "/etc/elsewhere.yaml" {
		t.Fatalf("resolveConfig(flag) = %q, %v; want the flag value, no lookup", got, err)
	}
}

func TestPrintUsageLookupOrder(t *testing.T) {
	var buf bytes.Buffer
	printUsage(&buf)
	out := buf.String()
	for _, want := range []string{
		"seagull init", "notify-test [-config FILE]", "$SEAGULL_CONFIG",
		"$XDG_CONFIG_HOME/seagull/config.yaml", "~/.config/seagull/config.yaml",
		"/etc/seagull/config.yaml", "flags:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q:\n%s", want, out)
		}
	}
}

func TestInitMain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.yaml")
	if err := initMain([]string{"-path", path, "-app-name", "web"}); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("init wrote nothing: %v", err)
	}
	if err := initMain([]string{"-path", path}); err == nil || !strings.Contains(err.Error(), "-force") {
		t.Errorf("second init: err = %v, want the overwrite refusal", err)
	}
	if err := initMain([]string{"-path", path, "-force"}); err != nil {
		t.Fatalf("init -force: %v", err)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Errorf("init -force kept no .bak: %v", err)
	}
	if err := initMain([]string{"extra"}); err == nil {
		t.Error("positional argument accepted")
	}
}

func TestInitMainDefaultPath(t *testing.T) {
	home := isolateConfig(t)
	if err := initMain(nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "seagull", "config.yaml")); err != nil {
		t.Errorf("init did not write the user location: %v", err)
	}
}

// TestInitMainRefusesControlCharactersPerFlag: each prefill flag is wired to
// its value and refuses a newline, naming the flag; nothing is written.
func TestInitMainRefusesControlCharactersPerFlag(t *testing.T) {
	for _, flag := range []string{"-host-name", "-docker", "-app-name", "-repo", "-path-in-repo"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		err := initMain([]string{"-path", path, flag, "a\nb"})
		if err == nil || !strings.Contains(err.Error(), flag) {
			t.Errorf("%s with a newline: err = %v, want a refusal naming the flag", flag, err)
		}
		if _, statErr := os.Stat(path); statErr == nil {
			t.Errorf("%s with a newline wrote the file", flag)
		}
	}
}
