package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// EnvConfig names the config file explicitly, for when -config is not given.
const EnvConfig = "SEAGULL_CONFIG"

// systemConfig is the last default location. A var so tests can point it at
// a temp file.
var systemConfig = "/etc/seagull/config.yaml"

// ErrNoConfig means no default config file exists. It is not returned when
// $SEAGULL_CONFIG is set to a missing file: that one must fail, never fall
// through to the next location.
var ErrNoConfig = errors.New("no config file found")

// ErrUnreadableDefault wraps the error when a default location (not
// $SEAGULL_CONFIG) holds a config this user cannot read, such as the systemd
// install's /etc/seagull/config.yaml. Attach treats it like no config.
var ErrUnreadableDefault = errors.New("default config unreadable")

// OverrideSystemConfig points the last default location elsewhere and
// returns a restore func. For tests in other packages.
func OverrideSystemConfig(path string) (restore func()) {
	old := systemConfig
	systemConfig = path
	return func() { systemConfig = old }
}

// userConfigPath is the first user location: $XDG_CONFIG_HOME/seagull/config.yaml,
// else ~/.config/seagull/config.yaml. A relative XDG_CONFIG_HOME is ignored, as
// the XDG spec says.
func userConfigPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" || !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "seagull", "config.yaml"), nil
}

// DefaultWritePath is where `seagull init` writes: $SEAGULL_CONFIG when set,
// else the user location.
func DefaultWritePath() (string, error) {
	if env := os.Getenv(EnvConfig); env != "" {
		return env, nil
	}
	return userConfigPath()
}

// Locate returns the config file to use when -config is not given. The first
// that applies wins: $SEAGULL_CONFIG (which must exist), then the user
// location, then /etc/seagull/config.yaml. The error wraps ErrNoConfig and
// lists the paths tried.
func Locate() (string, error) {
	if env := os.Getenv(EnvConfig); env != "" {
		if _, err := os.Stat(env); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("%s=%s: %w", EnvConfig, env, unreadable(err))
			}
			return "", fmt.Errorf("%s=%s: no such file (unset it or point it at a config file)", EnvConfig, env)
		}
		return env, nil
	}
	tried := []string{"$" + EnvConfig + " (unset)"}
	var candidates []string
	if user, err := userConfigPath(); err == nil {
		candidates = append(candidates, user)
	}
	candidates = append(candidates, systemConfig)
	for _, p := range candidates {
		_, err := os.Stat(p)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			// It is there but this user cannot reach it (e.g. the systemd
			// install's /etc/seagull is root:seagull 0750): say so instead of
			// "not found", and never fall through to another file.
			return "", fmt.Errorf("%s: %w", p, &unreadableDefault{unreadable(err)})
		}
		tried = append(tried, p)
	}
	return "", fmt.Errorf("%w (looked in %s); pass -config FILE or run `seagull init`",
		ErrNoConfig, strings.Join(tried, ", "))
}

// unreadable explains a config path that exists but cannot be read.
func unreadable(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("exists but this user cannot read it (permission denied); pass -config FILE, or for a running seagull serve use --attach")
	}
	return err
}

// unreadableDefault carries the message and matches ErrUnreadableDefault
// without printing the sentinel's text.
type unreadableDefault struct{ err error }

func (e *unreadableDefault) Error() string   { return e.err.Error() }
func (e *unreadableDefault) Unwrap() []error { return []error{ErrUnreadableDefault, e.err} }
