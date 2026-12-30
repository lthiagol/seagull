package config

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata/starter-*.golden.yaml")

// TestStarterGolden pins the whole file of each variant: placeholders, every
// value filled in, no example app, and values that need quoting or look like
// one of the file's own fields (those are written as given).
func TestStarterGolden(t *testing.T) {
	filled := Starter{HostName: "box", Docker: "ssh://deploy@box", AppName: "web",
		Repo: "git@git.example:o/web.git", PathInRepo: "deploy/compose.yml"}
	noApp := filled
	noApp.NoExampleApp = true
	for name, s := range map[string]Starter{
		"empty":        {},
		"filled":       filled,
		"no-app":       noApp,
		"no-app-empty": {NoExampleApp: true},
		"quoted": {HostName: "{{.Docker}}", Docker: "tcp://10.0.0.5:2375 # x", AppName: "{{.Repo}}",
			Repo: "/srv/git/it's $1.git", PathInRepo: "a: b/{{.HostName}}.yml"},
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := WriteStarter(path, s, false); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		golden := filepath.Join("testdata", "starter-"+name+".golden.yaml")
		if *update {
			if err := os.WriteFile(golden, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("read golden (run with -update to write it): %v", err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: the starter differs from %s; run with -update after reading the change", name, golden)
		}
	}
}

func TestWriteStarterNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.yaml")
	if err := WriteStarter(path, Starter{}, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
	// A raw starter deploys nothing: Load refuses the placeholders.
	_, err = Load(path)
	if err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Fatalf("Load of raw starter: err = %v, want a placeholder error", err)
	}
	if !strings.Contains(err.Error(), placeholder) {
		t.Errorf("placeholder error %q does not name the value", err)
	}
}

func TestWriteStarterRefusesOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteStarter(path, Starter{}, false)
	if err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("err = %v, want a refusal that names -force", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "mine\n" {
		t.Errorf("existing file changed: %q", got)
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Errorf("refused write left a .bak")
	}
}

func TestWriteStarterForceKeepsBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStarter(path, Starter{HostName: "box"}, true); err != nil {
		t.Fatalf("force: %v", err)
	}
	bak, err := os.ReadFile(path + ".bak")
	if err != nil || string(bak) != "mine\n" {
		t.Fatalf(".bak = %q, %v; want the old content", bak, err)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "name: box") {
		t.Errorf("forced file lacks the new content: %s", got)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("forced file mode = %o, want 600", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".config-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestStarterLoadsWhenFilled: the prefilled values load through Load, and
// the fields land where the flags put them.
func TestStarterLoadsWhenFilled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	s := Starter{
		HostName:   "box",
		Docker:     "ssh://deploy@box",
		AppName:    "web",
		Repo:       "git@git.example:o/web.git",
		PathInRepo: "deploy/compose.yml",
	}
	if err := WriteStarter(path, s, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load of filled starter: %v", err)
	}
	if cfg.Theme != "macchiato" || cfg.Icons != "nerd" || cfg.TUI.Serious {
		t.Errorf("UI defaults: theme=%q icons=%q serious=%v", cfg.Theme, cfg.Icons, cfg.TUI.Serious)
	}
	if len(cfg.Hosts) != 1 || cfg.Hosts[0].Name != "box" || cfg.Hosts[0].Docker != "ssh://deploy@box" {
		t.Errorf("hosts = %+v", cfg.Hosts)
	}
	if len(cfg.Apps) != 1 {
		t.Fatalf("apps = %+v", cfg.Apps)
	}
	a := cfg.Apps[0]
	if a.Name != "web" || a.Repo != s.Repo || a.Path != "deploy/compose.yml" || a.Host != "box" || a.AutoSync {
		t.Errorf("app = %+v", a)
	}
	// The interval is the global one; the app's is only a commented example.
	if time.Duration(cfg.Interval) != 30*time.Minute || a.Interval != 0 {
		t.Errorf("interval = %v, the app's = %v, want 30m and none", time.Duration(cfg.Interval), time.Duration(a.Interval))
	}
	if cfg.Notify.Ntfy != nil {
		t.Errorf("notify block is on in a starter file")
	}
}

func TestStarterDefaultsAndQuoting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	s := Starter{HostName: "box", AppName: "web", Repo: "/srv/git/web.git"}
	if err := WriteStarter(path, s, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Hosts[0].Docker != "" {
		t.Errorf("docker default = %q, want the ambient docker", cfg.Hosts[0].Docker)
	}
	if cfg.Apps[0].Path != "docker-compose.yml" {
		t.Errorf("path default = %q", cfg.Apps[0].Path)
	}

	// A value with YAML syntax in it is quoted, not parsed as YAML.
	s = Starter{HostName: "box", AppName: "web", Repo: "/srv/git/web.git", Docker: "tcp://10.0.0.5:2375 # x"}
	if err := WriteStarter(path, s, true); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Hosts[0].Docker != "tcp://10.0.0.5:2375 # x" {
		t.Errorf("docker = %q, want the value as given", cfg.Hosts[0].Docker)
	}
}

func TestStarterRejectsBadRepo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := WriteStarter(path, Starter{Repo: "https://u:pa/ss@host/x"}, false)
	if err == nil || !strings.Contains(err.Error(), "-repo") {
		t.Fatalf("err = %v, want a -repo error", err)
	}
	if strings.Contains(err.Error(), "pa/ss") {
		t.Errorf("error echoes the URL userinfo: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Errorf("a refused starter still wrote the file")
	}
}

func TestLoadRefusesPlaceholders(t *testing.T) {
	for name, body := range map[string]string{
		"host": "hosts:\n  - name: CHANGE-ME-host\napps: []\n",
		"app":  "hosts: []\napps:\n  - name: web\n    repo: /srv/git/web.git\n    host: CHANGE-ME-host\n",
		"repo": "hosts: []\napps:\n  - name: web\n    host: mock\n    repo: CHANGE-ME-repo\n",
	} {
		_, err := Load(writeCfg(t, body))
		if err == nil || !strings.Contains(err.Error(), "placeholder") {
			t.Errorf("%s placeholder: err = %v", name, err)
		}
	}
}

// TestStarterRefusesControlCharacters: every prefill value is checked, so a
// newline, tab, bidi override or other invisible character is refused naming
// its flag, and no file is written.
func TestStarterRefusesControlCharacters(t *testing.T) {
	valid := Starter{HostName: "box", Docker: "ssh://u@box", AppName: "web", Repo: "/srv/git/web.git", PathInRepo: "compose.yml"}
	fields := map[string]func(*Starter, string){
		"-host-name":    func(s *Starter, v string) { s.HostName = v },
		"-docker":       func(s *Starter, v string) { s.Docker = v },
		"-app-name":     func(s *Starter, v string) { s.AppName = v },
		"-repo":         func(s *Starter, v string) { s.Repo = v },
		"-path-in-repo": func(s *Starter, v string) { s.PathInRepo = v },
	}
	bad := []string{
		"x\ny",
		"x\r\ny",
		"x\ty",
		"x\u0085y", // C1 NEL
		"x\u202ey", // bidi override
		"x\u2066y", // bidi isolate
		"x\u200by", // zero-width space
		"x\u2028y", // line separator
		"x\x00y",   // NUL
	}
	for flag, set := range fields {
		for _, v := range bad {
			s := valid
			set(&s, v)
			path := filepath.Join(t.TempDir(), "config.yaml")
			err := WriteStarter(path, s, false)
			if err == nil || !strings.Contains(err.Error(), flag) {
				t.Errorf("%s %q: err = %v, want a refusal naming the flag", flag, v, err)
			}
			if _, statErr := os.Stat(path); statErr == nil {
				t.Errorf("%s %q: a refused starter wrote the file", flag, v)
			}
		}
	}
}

// TestStarterPlainValuesStillWrite: ordinary punctuation and unicode letters
// pass the character check.
func TestStarterPlainValuesStillWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	s := Starter{HostName: "caixa-ção", Docker: "tcp://10.0.0.5:2375", AppName: "web: v2 # x", Repo: "/srv/git/web.git", PathInRepo: "a b/compose.yml"}
	if err := WriteStarter(path, s, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Hosts[0].Name != "caixa-ção" || cfg.Apps[0].Name != "web: v2 # x" || cfg.Apps[0].Path != "a b/compose.yml" {
		t.Errorf("values changed: %+v %+v", cfg.Hosts, cfg.Apps)
	}
}

// TestStarterNoExampleApp: seagull setup's starter has no apps and loads as
// written, with only the host filled in.
func TestStarterNoExampleApp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := WriteStarter(path, Starter{HostName: "box", NoExampleApp: true}, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "\napps: []  # add apps with: seagull app add …\n") || strings.Contains(string(raw), "CHANGE-ME-app") {
		t.Errorf("starter:\n%s", raw)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Apps) != 0 || len(cfg.Hosts) != 1 || cfg.Hosts[0].Name != "box" {
		t.Errorf("hosts %+v apps %+v", cfg.Hosts, cfg.Apps)
	}
}
