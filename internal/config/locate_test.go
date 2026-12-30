package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// touch writes an empty config file at path, creating its directory.
func touch(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("hosts: []\napps: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// isolateLookup points HOME, XDG_CONFIG_HOME, SEAGULL_CONFIG and the /etc
// location at a fresh temp tree, so the real machine's files never count.
func isolateLookup(t *testing.T) (home, system string) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv(EnvConfig, "")
	prev := systemConfig
	system = filepath.Join(root, "etc", "seagull", "config.yaml")
	systemConfig = system
	t.Cleanup(func() { systemConfig = prev })
	return home, system
}

func TestLocateOrder(t *testing.T) {
	t.Run("env wins over every default", func(t *testing.T) {
		home, system := isolateLookup(t)
		env := touch(t, filepath.Join(t.TempDir(), "env.yaml"))
		touch(t, filepath.Join(home, ".config", "seagull", "config.yaml"))
		touch(t, system)
		t.Setenv(EnvConfig, env)
		if got, err := Locate(); err != nil || got != env {
			t.Fatalf("Locate = %q, %v; want %q", got, err, env)
		}
	})

	t.Run("env set to a missing file is an error, never a fall-through", func(t *testing.T) {
		home, system := isolateLookup(t)
		touch(t, filepath.Join(home, ".config", "seagull", "config.yaml"))
		touch(t, system)
		missing := filepath.Join(t.TempDir(), "nope.yaml")
		t.Setenv(EnvConfig, missing)
		_, err := Locate()
		if err == nil || !strings.Contains(err.Error(), EnvConfig) || !strings.Contains(err.Error(), missing) {
			t.Fatalf("err = %v, want a %s error naming %s", err, EnvConfig, missing)
		}
		if errors.Is(err, ErrNoConfig) {
			t.Errorf("a missing %s must not read as no-config (attach would fall back to defaults)", EnvConfig)
		}
	})

	t.Run("XDG_CONFIG_HOME before ~/.config", func(t *testing.T) {
		home, system := isolateLookup(t)
		xdg := filepath.Join(t.TempDir(), "xdg")
		want := touch(t, filepath.Join(xdg, "seagull", "config.yaml"))
		touch(t, filepath.Join(home, ".config", "seagull", "config.yaml"))
		touch(t, system)
		t.Setenv("XDG_CONFIG_HOME", xdg)
		if got, err := Locate(); err != nil || got != want {
			t.Fatalf("Locate = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("relative XDG_CONFIG_HOME is ignored", func(t *testing.T) {
		home, _ := isolateLookup(t)
		want := touch(t, filepath.Join(home, ".config", "seagull", "config.yaml"))
		t.Setenv("XDG_CONFIG_HOME", "relative/dir")
		if got, err := Locate(); err != nil || got != want {
			t.Fatalf("Locate = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("home when XDG is unset", func(t *testing.T) {
		home, system := isolateLookup(t)
		want := touch(t, filepath.Join(home, ".config", "seagull", "config.yaml"))
		touch(t, system)
		if got, err := Locate(); err != nil || got != want {
			t.Fatalf("Locate = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("/etc last", func(t *testing.T) {
		_, system := isolateLookup(t)
		touch(t, system)
		if got, err := Locate(); err != nil || got != system {
			t.Fatalf("Locate = %q, %v; want %q", got, err, system)
		}
	})

	t.Run("nothing found lists the paths tried", func(t *testing.T) {
		home, system := isolateLookup(t)
		_, err := Locate()
		if !errors.Is(err, ErrNoConfig) {
			t.Fatalf("err = %v, want ErrNoConfig", err)
		}
		user := filepath.Join(home, ".config", "seagull", "config.yaml")
		for _, want := range []string{EnvConfig, user, system, "seagull init", "-config"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %q", err, want)
			}
		}
	})
}

func TestDefaultWritePath(t *testing.T) {
	home, _ := isolateLookup(t)
	want := filepath.Join(home, ".config", "seagull", "config.yaml")
	if got, err := DefaultWritePath(); err != nil || got != want {
		t.Fatalf("DefaultWritePath = %q, %v; want %q", got, err, want)
	}
	env := filepath.Join(t.TempDir(), "mine.yaml")
	t.Setenv(EnvConfig, env)
	if got, err := DefaultWritePath(); err != nil || got != env {
		t.Fatalf("with %s: DefaultWritePath = %q, %v; want %q", EnvConfig, got, err, env)
	}
}

func TestLocateUnreadableIsNotMissing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	t.Run("system config behind a closed dir", func(t *testing.T) {
		_, system := isolateLookup(t)
		touch(t, system)
		dir := filepath.Dir(system)
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		_, err := Locate()
		if err == nil || errors.Is(err, ErrNoConfig) || !strings.Contains(err.Error(), system) || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("err = %v, want a permission error naming %s, not ErrNoConfig", err, system)
		}
	})
	t.Run("env pointing into a closed dir", func(t *testing.T) {
		isolateLookup(t)
		dir := t.TempDir()
		env := touch(t, filepath.Join(dir, "sub", "c.yaml"))
		if err := os.Chmod(filepath.Dir(env), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Dir(env), 0o755) })
		t.Setenv(EnvConfig, env)
		_, err := Locate()
		if err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("err = %v, want permission denied", err)
		}
	})
}
