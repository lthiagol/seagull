// Package config loads the seagull controller configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/theme"
)

// Host is a docker endpoint the controller can deploy to.
type Host struct {
	Name    string `yaml:"name"`
	Docker  string `yaml:"docker"`  // DOCKER_HOST value; empty = ambient docker
	Runtime string `yaml:"runtime"` // "docker" (default) or "mem" (mock, for demos/tests)
}

// App is one managed application.
type App struct {
	Name      string   `yaml:"name"`
	Repo      string   `yaml:"repo"`
	Ref       string   `yaml:"ref"`
	Path      string   `yaml:"path"`
	Host      string   `yaml:"host"`
	AutoSync  bool     `yaml:"autoSync"`
	Interval  Duration `yaml:"interval"`
	SecretEnv string   `yaml:"secretEnv"`
}

// Config is the whole configuration file.
type Config struct {
	Theme    string   `yaml:"theme"`    // TUI flavor: macchiato (default), latte, frappe, mocha, dracula
	Icons    string   `yaml:"icons"`    // icon set: nerd (default) or unicode
	Interval Duration `yaml:"interval"` // git interval of every app without its own; 0 = the default (30m), at least 5s
	TUI      TUI      `yaml:"tui"`
	Notify   Notify   `yaml:"notify"`
	Updates  Updates  `yaml:"updates"`
	Drafts   Drafts   `yaml:"drafts"`
	Git      Git      `yaml:"git"`
	Memory   Memory   `yaml:"memory"`
	Attach   []Attach `yaml:"attach"`
	Hosts    []Host   `yaml:"hosts"`
	Apps     []App    `yaml:"apps"`
}

// MinInterval is the shortest git interval the top-level interval may set.
const MinInterval = 5 * time.Second

// Attach is one daemon the TUI attaches to (the attach: list): a unix socket
// path, or an ssh:// target, as `--attach` takes them. Name is how the TUI
// tells the daemons apart; it defaults to AttachName(Target).
type Attach struct {
	Name   string `yaml:"name"`
	Target string `yaml:"target"`
}

// AttachName is the name a daemon gets when its attach entry names none: the
// host of an ssh:// target, else "local" for a unix socket.
func AttachName(target string) string {
	if !strings.HasPrefix(target, "ssh://") {
		return "local"
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ParseAttach reads one --attach value: NAME=TARGET names the daemon, a bare
// TARGET keeps the default name. NAME is taken only when it is a well-formed
// name, so a socket path with an "=" in it is still a target.
func ParseAttach(v string) Attach {
	if name, target, ok := strings.Cut(v, "="); ok && name != "" && target != "" && validAttachName(name) {
		return Attach{Name: name, Target: target}
	}
	return Attach{Target: v}
}

// CheckAttach fills in the default names and validates the list: targets set,
// names well formed and unique.
func CheckAttach(list []Attach) ([]Attach, error) {
	out := make([]Attach, 0, len(list))
	seen := map[string]bool{}
	for i, a := range list {
		if strings.TrimSpace(a.Target) == "" {
			return nil, fmt.Errorf("attach[%d]: target is empty", i)
		}
		name := a.Name
		if name == "" {
			if name = AttachName(a.Target); name == "" {
				return nil, fmt.Errorf("attach[%d]: target %q has no host name (want ssh://[user@]host[:port][/socket])", i, a.Target)
			}
		}
		if !validAttachName(name) {
			return nil, fmt.Errorf("attach[%d]: name %q: want letters, digits, '.', '-' or '_'", i, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("attach: name %q is used twice: give each daemon its own name (--attach NAME=TARGET, or name: in attach:)", name)
		}
		seen[name] = true
		out = append(out, Attach{Name: name, Target: a.Target})
	}
	return out, nil
}

// validAttachName: a daemon name is a word that can sit in a key with
// client.KeySep, so it may not contain the separator or spaces.
func validAttachName(name string) bool {
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return name != ""
}

// TUI holds the terminal UI's behaviour settings.
type TUI struct {
	Serious bool `yaml:"serious"` // plain texts instead of the mascot's jokes
}

// checkUI defaults and validates the theme and icon set.
func (c *Config) checkUI() error {
	if c.Theme == "" {
		c.Theme = theme.Macchiato
	}
	if _, err := theme.ByName(c.Theme); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if c.Icons == "" {
		c.Icons = "nerd"
	}
	if c.Icons != "nerd" && c.Icons != "unicode" {
		return fmt.Errorf("config: unknown icons %q (available: nerd, unicode)", c.Icons)
	}
	return nil
}

// Duration parses "30s" style values in YAML.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == "" {
		return nil
	}
	v, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", n.Value, err)
	}
	*d = Duration(v)
	return nil
}

// uiFile is the part of the config file the TUI reads.
type uiFile struct {
	Theme  string   `yaml:"theme"`
	Icons  string   `yaml:"icons"`
	TUI    TUI      `yaml:"tui"`
	Attach []Attach `yaml:"attach"`
}

// decodeStrict decodes a config file and refuses a key the struct does not
// name, so a mistyped key (secret_env: as secretEnv is) is not silently
// dropped. A second YAML document is refused for the same reason: only the
// first one is read. An empty file, or one of comments only, decodes to
// nothing, as yaml.Unmarshal did.
func decodeStrict(raw []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return errors.New("a second YAML document starts at a --- line: keep everything in one")
	}
	return nil
}

// LoadUI reads the theme, icons, tui and attach settings only, for `--attach
// -config`. The rest of the file is neither checked nor used: a broken hosts,
// apps or notify block, or a token file, does not matter to a client that only
// attaches. Unknown keys are not refused here: uiFile is a subset of the file,
// so every full config would fail.
func LoadUI(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var u uiFile
	if err := yaml.Unmarshal(raw, &u); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	c := &Config{Theme: u.Theme, Icons: u.Icons, TUI: u.TUI}
	if err := c.checkUI(); err != nil {
		return nil, err
	}
	if c.Attach, err = CheckAttach(u.Attach); err != nil {
		return nil, err
	}
	return c, nil
}

// Load reads and validates the config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := decodeStrict(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.checkUI(); err != nil {
		return nil, err
	}
	if c.Interval != 0 && time.Duration(c.Interval) < MinInterval {
		return nil, fmt.Errorf("interval %s: at least %s", time.Duration(c.Interval), MinInterval)
	}
	names := map[string]bool{}
	for i, a := range c.Apps {
		// The name is the label in every later message, so it is checked by
		// index; host and repo can name the app.
		if a.Name == "" {
			return nil, fmt.Errorf("app %d: name is empty", i+1)
		}
		if err := checkFilled("app name", a.Name); err != nil {
			return nil, err
		}
		if a.Host == "" {
			return nil, fmt.Errorf("app %q: host is empty", a.Name)
		}
		if err := checkFilled("app host", a.Host); err != nil {
			return nil, fmt.Errorf("app %q: %w", a.Name, err)
		}
		if a.Repo == "" {
			return nil, fmt.Errorf("app %q: repo is empty", a.Name)
		}
		if err := checkFilled("app repo", a.Repo); err != nil {
			return nil, fmt.Errorf("app %q: %w", a.Name, err)
		}
		if names[a.Name] {
			return nil, fmt.Errorf("duplicate app name %q", a.Name)
		}
		names[a.Name] = true
		if err := checkRepo(a.Repo); err != nil {
			return nil, fmt.Errorf("app %q: %w", a.Name, err)
		}
	}
	hostNames := map[string]bool{}
	for i, h := range c.Hosts {
		if h.Name == "" {
			return nil, fmt.Errorf("host %d: name is empty", i+1)
		}
		if err := checkFilled("host name", h.Name); err != nil {
			return nil, err
		}
		if hostNames[h.Name] {
			return nil, fmt.Errorf("duplicate host name %q", h.Name)
		}
		hostNames[h.Name] = true
	}
	if c.Notify.Ntfy != nil {
		if err := c.Notify.Ntfy.resolve(); err != nil {
			return nil, fmt.Errorf("notify.ntfy: %w", err)
		}
	}
	if err := c.Updates.check(); err != nil {
		return nil, err
	}
	if err := c.Drafts.check(); err != nil {
		return nil, err
	}
	if err := c.Git.check(); err != nil {
		return nil, err
	}
	if err := c.Memory.check(); err != nil {
		return nil, err
	}
	if c.Attach, err = CheckAttach(c.Attach); err != nil {
		return nil, err
	}
	return &c, nil
}

// checkFilled refuses a value that still holds a `seagull init` placeholder.
func checkFilled(field, value string) error {
	if strings.Contains(value, placeholder) {
		return fmt.Errorf("%s %q is a placeholder from seagull init: edit the config first", field, value)
	}
	return nil
}

// checkRepo accepts what git takes as a repo: a local path, scp-style
// `user@host:path`, or a URL with a scheme and a host (file URLs need no
// host). Any other URL is refused. The error never echoes the URL: its
// userinfo may hold a token.
func checkRepo(repo string) error {
	if !strings.Contains(repo, "://") {
		return nil
	}
	if source.CredentialAfterAuthority(repo) {
		return fmt.Errorf("repo is not a valid URL: a credential after the host (want scheme://host/path, user@host:path or a local path)")
	}
	u, err := url.Parse(repo)
	if err == nil && u.Scheme != "" && (u.Host != "" || u.Scheme == "file") && u.Fragment == "" {
		return nil
	}
	return fmt.Errorf("repo is not a valid URL (want scheme://host/path, user@host:path or a local path)")
}

// ToModel converts the config entry to the domain type.
func (a App) ToModel() model.App {
	return model.App{
		Name:      a.Name,
		Repo:      a.Repo,
		Ref:       a.Ref,
		Path:      a.Path,
		Host:      a.Host,
		AutoSync:  a.AutoSync,
		Interval:  time.Duration(a.Interval),
		SecretEnv: a.SecretEnv,
	}
}

// DefaultSocketPath is `seagull serve`'s unix socket: seagull.sock in the state
// dir.
func DefaultSocketPath() string {
	return filepath.Join(StateDir(), "seagull.sock")
}

// SystemSocketPath is the systemd unit's socket: under /run/seagull (the
// unit's RuntimeDirectory, group seagull), so its members can attach.
const SystemSocketPath = "/run/seagull/seagull.sock"

// LegacySystemSocketPath is the socket of units before 0.6.1, in the state
// dir (0700, seagull only). It is still found so an install whose unit was
// not reinstalled keeps working.
const LegacySystemSocketPath = "/var/lib/seagull/seagull.sock"

// The system socket paths are vars so tests can point them at temp sockets.
var (
	systemSocketPath = SystemSocketPath
	legacySocketPath = LegacySystemSocketPath
)

// ClientSocketPath is the socket a CLI command dials by default. The user's
// (DefaultSocketPath) when it exists. Else the first system socket that
// exists. Else, when a system socket is denied (EACCES), the current system
// socket, so the dial error names the service socket and how to get access
// (or that the service is not running). Else the user's path, so the error names the usual
// place.
func ClientSocketPath() string {
	user := DefaultSocketPath()
	if _, err := os.Stat(user); err == nil {
		return user
	}
	system := []string{systemSocketPath, legacySocketPath}
	for _, p := range system {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// A denied system path means a systemd install this user cannot see
	// into. The legacy path is always denied to non-root users (its dir is
	// 0700), even when the service is merely stopped: dial the current path
	// then, so the error is either the group hint (EACCES) or "no such file"
	// (the service is not running), never the group hint on a dead path.
	for _, p := range system {
		if _, err := os.Stat(p); errors.Is(err, fs.ErrPermission) {
			return systemSocketPath
		}
	}
	return user
}

// DefaultCacheDir returns the persistent checkout location, repos/ under the
// state dir. Checkouts must be stable across restarts because relative bind
// mounts resolve inside them (see docs/patterns.md) — never use a temp dir.
func DefaultCacheDir() string {
	return filepath.Join(StateDir(), "repos")
}

// StateDir is the root of every persistent default (git cache, socket, bind
// hash state, event history). Precedence: SEAGULL_STATE_DIR, then
// systemd's STATE_DIRECTORY (first entry), then /var/lib/seagull for root, else
// the XDG state dir (~/.local/state/seagull).
func StateDir() string {
	if d := os.Getenv("SEAGULL_STATE_DIR"); d != "" {
		return d
	}
	if d, _, _ := strings.Cut(os.Getenv("STATE_DIRECTORY"), ":"); d != "" {
		return d
	}
	if os.Geteuid() == 0 {
		return "/var/lib/seagull"
	}
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return x + "/seagull"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/var/lib/seagull"
	}
	return home + "/.local/state/seagull"
}
