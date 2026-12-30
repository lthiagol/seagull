package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/config"
)

// envDir is the one folder with everything a seagull container keeps:
// etc/config.yaml, etc/secrets, state/ and drafts/.
const envDir = "SEAGULL_DIR"

// inImage reports whether this runs in the container image, which sets
// SEAGULL_CONTAINER=1 (0 only turns the host path check off).
func inImage() bool { return os.Getenv("SEAGULL_CONTAINER") != "" }

// containerEnv points the config, state and data at $SEAGULL_DIR in the
// container image, and HOME at its state, so a ~ or ${HOME} in a compose file is
// a folder the host has too. A variable that is set wins. It runs before every command,
// so one under `docker exec` finds the same files as serve.
func containerEnv() error {
	dir := os.Getenv(envDir)
	if !inImage() || dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s=%s: must be an absolute path", envDir, dir)
	}
	for _, v := range [][2]string{
		{config.EnvConfig, filepath.Join(dir, "etc", "config.yaml")},
		{"SEAGULL_STATE_DIR", filepath.Join(dir, "state")},
		{"SEAGULL_DATA_DIR", filepath.Clean(dir)},
	} {
		if os.Getenv(v[0]) == "" {
			if err := os.Setenv(v[0], v[1]); err != nil {
				return err
			}
		}
	}
	if os.Getenv("HOME") == rootHome { // docker's own default
		return os.Setenv("HOME", config.StateDir())
	}
	return nil
}

// rootHome is the home of the image's user. ssh reads it from /etc/passwd, and
// commands under `docker exec` get it as HOME.
const rootHome = "/root"

// serveSocket is serve's default socket and its mode. With $SEAGULL_DIR it is
// the one the ssh container relays to, open to its group.
func serveSocket() (path, mode string) {
	if inImage() && os.Getenv(envDir) != "" {
		return config.SystemSocketPath, "0660"
	}
	return config.DefaultSocketPath(), "0600"
}

// firstStart writes a starter config with no apps when the container image
// has none at path ("" = $SEAGULL_CONFIG), so an install needs no file made by
// hand. It never touches an existing one, and refuses a path that is not on a
// mount: that config would be lost with the container. A config that marker
// says was there before is not a first start: its disk may not be mounted yet,
// so it fails and the restart policy tries again.
func firstStart(path, marker, mountinfoFile string, logger *slog.Logger) error {
	if path == "" {
		path = os.Getenv(config.EnvConfig)
	}
	if !inImage() || path == "" {
		return nil
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil // there, or unreadable: loading it reports why
	}
	if seen, err := os.ReadFile(marker); err == nil && string(seen) == path {
		return fmt.Errorf("the config %s is gone: is its disk mounted? To start over with an empty one, delete %s (or the volume it is in)", path, marker)
	}
	if os.Getenv("SEAGULL_CONTAINER") == "1" {
		mountinfo, err := os.ReadFile(mountinfoFile)
		if err != nil {
			return err
		}
		if !app.OnMount(string(mountinfo), path) {
			return fmt.Errorf("no config at %s, and that folder is not mounted: mount it from the host, at the same path on both sides", path)
		}
	}
	// Private: they hold tokens, docker logins and ssh keys.
	etc, state := filepath.Dir(path), config.StateDir()
	for _, d := range []string{filepath.Join(etc, "secrets"), state, filepath.Join(state, ".ssh")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("first start: %w", err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return fmt.Errorf("first start: %w", err)
		}
	}
	host := hostName()
	if err := config.WriteStarter(path, config.Starter{HostName: host, NoExampleApp: true}, false); err != nil {
		return fmt.Errorf("first start: %w", err)
	}
	logger.Info("first start: no config found, wrote a new one without apps", "config", path, "host", host)
	return nil
}

// configMarker is the file beside the socket that names the last config serve
// loaded. The socket's volume is docker's own, so it is there when the folder's
// disk is not.
func configMarker(socket string) string {
	return filepath.Join(filepath.Dir(socket), "last-config")
}

// markConfig records path in marker, in the container image only.
func markConfig(path, marker string, logger *slog.Logger) {
	if !inImage() {
		return
	}
	if err := os.WriteFile(marker, []byte(path), 0o600); err != nil {
		logger.Warn("cannot record the config's path", "err", err)
	}
}

var containerID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// hostName names the docker host after the container's hostname:, or "local"
// when that is the container ID docker gives by default.
func hostName() string {
	h, err := os.Hostname()
	if err != nil || h == "" || containerID.MatchString(h) {
		return "local"
	}
	return h
}

// linkHome keeps the docker logins and ssh keys of the container's root in the
// state dir, across upgrades: home/.docker and home/.ssh become links to it.
// Only with $SEAGULL_DIR: older compose files set HOME and mount .ssh instead.
// What it cannot link it only warns about: seagull runs without.
func linkHome(home string, logger *slog.Logger) {
	if !inImage() || os.Getenv(envDir) == "" {
		return
	}
	for _, name := range []string{".docker", ".ssh"} {
		link, target := filepath.Join(home, name), filepath.Join(config.StateDir(), name)
		err := os.MkdirAll(target, 0o700)
		if err == nil {
			err = os.Symlink(target, link)
		}
		if err != nil && !(errors.Is(err, fs.ErrExist) && sameFile(link, target)) {
			logger.Warn("not kept in the state dir, and lost with the container", "folder", link, "err", err)
		}
	}
}

func sameFile(a, b string) bool {
	fa, _ := os.Stat(a)
	fb, _ := os.Stat(b)
	return os.SameFile(fa, fb)
}
