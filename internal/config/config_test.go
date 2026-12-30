package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/theme"
)

func writeCfg(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "seagull.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestThemeDefaultsAndValidation(t *testing.T) {
	// No theme key: defaults to macchiato.
	cfg, err := Load(writeCfg(t, "hosts: []\napps: []\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Theme != theme.Macchiato {
		t.Errorf("default theme = %q, want %q", cfg.Theme, theme.Macchiato)
	}

	// Known flavor: accepted.
	cfg, err = Load(writeCfg(t, "theme: dracula\nhosts: []\napps: []\n"))
	if err != nil {
		t.Fatalf("load dracula: %v", err)
	}
	if cfg.Theme != theme.Dracula {
		t.Errorf("theme = %q, want dracula", cfg.Theme)
	}

	// Unknown flavor: rejected with the valid list.
	_, err = Load(writeCfg(t, "theme: solarized\nhosts: []\napps: []\n"))
	if err == nil || !strings.Contains(err.Error(), "unknown theme") {
		t.Errorf("unknown theme: err = %v, want unknown-theme error", err)
	}
}

func TestDuplicateAppNameRejected(t *testing.T) {
	_, err := Load(writeCfg(t, "hosts: []\napps:\n  - name: a\n    host: mock\n    repo: /srv/git/a.git\n  - name: a\n    host: mock\n    repo: /srv/git/a.git\n"))
	if err == nil || !strings.Contains(err.Error(), "duplicate app name") {
		t.Errorf("err = %v, want duplicate app name", err)
	}
}

// An app needs a name, host and repo, and a host needs a name: an empty one is
// refused with the field and the app's index, not loaded to fail later.
func TestEmptyRequiredFieldsRefused(t *testing.T) {
	const okApp = "    host: mock\n    repo: /srv/git/x.git\n"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"app name", "hosts: []\napps:\n  - name: a\n" + okApp + "  - host: mock\n    repo: /srv/git/y.git\n", "app 2: name is empty"},
		{"app host", "hosts: []\napps:\n  - name: a\n    repo: /srv/git/x.git\n", `app "a": host is empty`},
		{"app repo", "hosts: []\napps:\n  - name: a\n    host: mock\n", `app "a": repo is empty`},
		{"host name", "hosts:\n  - runtime: mem\napps: []\n", "host 1: name is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeCfg(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg")
	t.Setenv("HOME", "/home/u")
	t.Setenv("SEAGULL_STATE_DIR", "")
	t.Setenv("STATE_DIRECTORY", "")
	fallback := "/xdg/seagull"
	if os.Geteuid() == 0 {
		fallback = "/var/lib/seagull"
	}
	if got := StateDir(); got != fallback {
		t.Errorf("fallback: got %q, want %q", got, fallback)
	}
	if got := DefaultCacheDir(); got != fallback+"/repos" {
		t.Errorf("cache dir moved: %q", got)
	}
	if got := DefaultSocketPath(); got != fallback+"/seagull.sock" {
		t.Errorf("socket moved: %q", got)
	}
	if os.Geteuid() != 0 {
		t.Setenv("XDG_STATE_HOME", "")
		if got := StateDir(); got != "/home/u/.local/state/seagull" {
			t.Errorf("home fallback: %q", got)
		}
	}
	t.Setenv("STATE_DIRECTORY", "/var/lib/sd:/var/lib/other")
	if got := StateDir(); got != "/var/lib/sd" {
		t.Errorf("STATE_DIRECTORY: got %q", got)
	}
	t.Setenv("SEAGULL_STATE_DIR", "/explicit")
	if got := StateDir(); got != "/explicit" {
		t.Errorf("SEAGULL_STATE_DIR: got %q", got)
	}
}

// TestRepoForms: the repo forms git takes load; a URL without a scheme and
// host, or one that does not parse, is refused without echoing its userinfo.
func TestRepoForms(t *testing.T) {
	for _, repo := range []string{
		"https://git.example/x.git",
		"https://TOKEN@git.example/x.git",
		"ssh://git@git.example/x.git",
		"git@git.example:o/x.git",
		"file:///srv/git/x.git",
		"/srv/git/x.git",
		"./x",
		"../x",
		"relative/x",
	} {
		if _, err := Load(writeCfg(t, appRepo(repo))); err != nil {
			t.Errorf("repo %q: %v", repo, err)
		}
	}
	for _, repo := range []string{
		"https://u:pa/ss@host/x",
		"https://u:p#w@host/x",
		"https://ghp_SECRET@/x",
		"https:///x",
		"https://host:port/x",
		"https://u:1234/5678@h/x",
		"https://u:12?w@h/x",
	} {
		_, err := Load(writeCfg(t, appRepo(repo)))
		if err == nil || !strings.Contains(err.Error(), "not a valid URL") {
			t.Errorf("repo %q: err = %v, want not-a-valid-URL", repo, err)
			continue
		}
		for _, secret := range []string{"pa/ss", "p#w", "ghp_SECRET", "u:p", "host:port", "1234/5678", "12?w"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("repo %q: error echoes %q: %v", repo, secret, err)
			}
		}
	}
}

func appRepo(repo string) string {
	return fmt.Sprintf("hosts: []\napps:\n  - name: a\n    host: mock\n    repo: %q\n", repo)
}

func TestClientSocketPath(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("SEAGULL_STATE_DIR", stateDir)
	sys := filepath.Join(t.TempDir(), "seagull.sock")
	legacy := filepath.Join(t.TempDir(), "seagull.sock")
	t.Cleanup(func() { systemSocketPath, legacySocketPath = SystemSocketPath, LegacySystemSocketPath })
	systemSocketPath, legacySocketPath = sys, legacy
	user := filepath.Join(stateDir, "seagull.sock")
	touch := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name       string
		userSocket bool
		sysSocket  bool
		legacy     bool
		want       string
	}{
		{"both exist: user's", true, true, false, user},
		{"only system: system's", false, true, false, sys},
		{"only user: user's", true, false, false, user},
		{"system and legacy: system's", false, true, true, sys},
		{"only legacy: legacy's", false, false, true, legacy},
		{"neither: user's, so the error names it", false, false, false, user},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Remove(user)
			_ = os.Remove(sys)
			_ = os.Remove(legacy)
			if tt.userSocket {
				touch(user)
			}
			if tt.sysSocket {
				touch(sys)
			}
			if tt.legacy {
				touch(legacy)
			}
			if got := ClientSocketPath(); got != tt.want {
				t.Errorf("ClientSocketPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestClientSocketPathDenied: a system socket the user cannot reach (its dir
// is 0000, so stat is EACCES) is returned, so the dial names it and the hint
// says how to get access; the user's own path is not picked over it.
func TestClientSocketPathDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 dir")
	}
	t.Setenv("SEAGULL_STATE_DIR", t.TempDir())
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(locked, "seagull.sock")
	if err := os.WriteFile(sys, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	t.Cleanup(func() { systemSocketPath, legacySocketPath = SystemSocketPath, LegacySystemSocketPath })
	systemSocketPath = sys
	legacySocketPath = filepath.Join(t.TempDir(), "absent.sock")
	if got := ClientSocketPath(); got != sys {
		t.Errorf("ClientSocketPath() = %q, want the denied system socket %q", got, sys)
	}
}

// TestClientSocketPathStoppedService: the service is stopped (/run/seagull is
// gone) and the legacy path is denied, as /var/lib/seagull (0700) always is to
// other users. The CLI dials the current path, not the legacy one.
func TestClientSocketPathStoppedService(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 dir")
	}
	t.Setenv("SEAGULL_STATE_DIR", t.TempDir())
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	t.Cleanup(func() { systemSocketPath, legacySocketPath = SystemSocketPath, LegacySystemSocketPath })
	systemSocketPath = filepath.Join(t.TempDir(), "absent", "seagull.sock")
	legacySocketPath = filepath.Join(locked, "seagull.sock")
	if got := ClientSocketPath(); got != systemSocketPath {
		t.Errorf("ClientSocketPath() = %q, want the current system path %q", got, systemSocketPath)
	}
}

// A mistyped key is refused at every level of the file, with its line and key
// named, instead of being silently ignored.
func TestLoadRefusesUnknownKeys(t *testing.T) {
	const base = "hosts:\n  - name: mock\n    runtime: mem\n"
	cases := []struct {
		name, body, want string
	}{
		{"top level", "themes: x\n" + base + "apps: []\n", "line 1: field themes not found"},
		{"app", base + "apps:\n  - name: gitea\n    repo: /srv/gitea\n    host: mock\n    secret_env: /x\n", "line 8: field secret_env not found"},
		{"host", "hosts:\n  - name: mock\n    docker_host: x\n", "line 3: field docker_host not found"},
		{"notify.ntfy", base + "notify:\n  ntfy:\n    server: https://ntfy.example.com\n    topic: seagull\n    tokenfile: /x\n", "line 8: field tokenfile not found"},
		{"git credential", base + "git:\n  credentials:\n    - host: git.example.com\n      user: x\n", "line 7: field user not found"},
		{"updates", base + "updates:\n  intervl: 1h\n", "line 5: field intervl not found"},
		{"drafts", base + "drafts:\n  directory: /x\n", "line 5: field directory not found"},
		{"tui", base + "tui:\n  serous: true\n", "line 5: field serous not found"},
		{"attach", base + "attach:\n  - target: /run/x.sock\n    nme: x\n", "line 6: field nme not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Load(writeCfg(t, c.body))
			if err == nil {
				t.Fatal("unknown key accepted")
			}
			if !strings.Contains(err.Error(), "parse config") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want %q with parse config", err, c.want)
			}
		})
	}
}

// An empty file and a comments-only file decode as before: no keys, defaults.
func TestLoadEmptyFileStillLoads(t *testing.T) {
	for _, body := range []string{"", "# nothing here yet\n# apps: []\n"} {
		cfg, err := Load(writeCfg(t, body))
		if err != nil {
			t.Fatalf("load %q: %v", body, err)
		}
		if cfg.Theme == "" || len(cfg.Apps) != 0 {
			t.Errorf("load %q: theme %q, apps %d", body, cfg.Theme, len(cfg.Apps))
		}
	}
}

// What follows a second --- would not be read, so the file is refused. One
// document with its own --- line loads.
func TestLoadRefusesSecondDocument(t *testing.T) {
	const hosts = "hosts:\n  - name: mock\n    runtime: mem\n"
	const apps = "apps:\n  - name: gitea\n    repo: /srv/gitea\n    host: mock\n"
	const want = "parse config: a second YAML document starts at a --- line: keep everything in one"
	for _, body := range []string{hosts + "---\n" + apps, "---\n# seagull\n---\n" + hosts + apps} {
		if _, err := Load(writeCfg(t, body)); err == nil || err.Error() != want {
			t.Errorf("load %q: error = %v, want %q", body, err, want)
		}
	}
	cfg, err := Load(writeCfg(t, "---\n"+hosts+apps))
	if err != nil || len(cfg.Apps) != 1 {
		t.Errorf("one document after ---: %+v, %v", cfg, err)
	}
}

// LoadUI stays lenient: a full file with an unknown key still attaches.
func TestLoadUIIgnoresUnknownKeys(t *testing.T) {
	path := writeCfg(t, "theme: dracula\nsecret_env: /x\nhosts:\n  - name: mock\n    runtime: mem\napps:\n  - name: gitea\n    secret_env: /x\n")
	cfg, err := LoadUI(path)
	if err != nil {
		t.Fatalf("LoadUI: %v", err)
	}
	if cfg.Theme != "dracula" {
		t.Errorf("theme = %q, want dracula", cfg.Theme)
	}
}

// The shipped example must load, or the first thing a user copies is broken.
func TestExampleConfigLoads(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "config.example.yaml")); err != nil {
		t.Fatalf("config.example.yaml: %v", err)
	}
}

// The top-level interval is the git interval of every app without its own. A
// value under 5s is refused; an app's own value is not checked here.
func TestGlobalInterval(t *testing.T) {
	const rest = "hosts:\n  - name: mock\napps:\n  - name: a\n    repo: /srv/git/a.git\n    host: mock\n    interval: 2s\n"
	for _, tc := range []struct {
		line string
		want time.Duration
		err  string
	}{
		{"", 0, ""},
		{"interval: 0s\n", 0, ""},
		{"interval: 5s\n", 5 * time.Second, ""},
		{"interval: 1h30m\n", 90 * time.Minute, ""},
		{"interval: 2s\n", 0, "interval 2s: at least 5s"},
		{"interval: -1m\n", 0, "interval -1m0s: at least 5s"},
	} {
		cfg, err := Load(writeCfg(t, tc.line+rest))
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("%q: err = %v, want %q", tc.line, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.line, err)
			continue
		}
		if got := time.Duration(cfg.Interval); got != tc.want {
			t.Errorf("%q: interval = %v, want %v", tc.line, got, tc.want)
		}
		if got := time.Duration(cfg.Apps[0].Interval); got != 2*time.Second {
			t.Errorf("%q: the app's interval = %v, want its own 2s", tc.line, got)
		}
	}
}
