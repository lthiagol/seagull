package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/lthiagol/seagull/internal/atomicfile"
)

// placeholder marks the values `seagull init` writes for the user to fill in.
// Load refuses any name or repo that still carries it, so a raw starter file
// deploys nothing.
const placeholder = "CHANGE-ME"

// Starter holds the values `seagull init` prefills. An empty field keeps its
// placeholder, except Docker (empty means the ambient docker) and PathInRepo
// (empty means docker-compose.yml).
type Starter struct {
	HostName   string
	Docker     string
	AppName    string
	Repo       string
	PathInRepo string
	// NoExampleApp writes `apps: []` instead of the CHANGE-ME app, so the
	// file loads as written (seagull setup: apps come from `seagull app add`).
	NoExampleApp bool
}

// The commented starter file is starterHead, one of the two apps blocks, then
// starterTail. starterText fills in the {{.Field}} marks with YAML scalars. No
// text/template: it would make the binary a sixth larger.
const starterHead = `# seagull configuration, written by seagull init.
#
# Found without -config: $SEAGULL_CONFIG, then ~/.config/seagull/config.yaml,
# then /etc/seagull/config.yaml. Edit every CHANGE-ME value before seagull
# loads this file.
#
# theme: TUI color flavor — macchiato (default), latte, frappe, mocha, dracula
theme: macchiato
# icons: nerd (default; needs a Nerd Font) or unicode (plain fallback)
icons: nerd
# tui.serious: plain toast texts instead of the mascot's MINE!/SQUAWK! (or -serious)
tui:
  serious: false

# hosts: docker endpoints the controller can deploy to.
#   docker: empty = ambient DOCKER_HOST, else the local socket (docker contexts are not followed)
#     unix:///run/user/1001/docker.sock   rootless daemon
#     ssh://user@host                     remote host over SSH (key auth, known_hosts filled in advance)
#     tcp://10.0.0.5:2375                 remote daemon over TCP
hosts:
  - name: {{.HostName}}
    docker: {{.Docker}}

# interval: how often git is fetched, for every app; an app may set its own.
interval: 30m

# apps: one entry per compose project. See docs/patterns.md for the
# conventions. Start new apps with autoSync: false and review the diff first.
`

const starterNoApps = `apps: []  # add apps with: seagull app add …
`

const starterExampleApp = `apps:
  - name: {{.AppName}}
    repo: {{.Repo}}          # git URL: scheme://host/path, user@host:path or a local path
    ref: main
    path: {{.PathInRepo}}    # compose file inside the repo
    host: {{.HostName}}
    autoSync: false          # diff-only until you trust it
    # interval: 5m           # git interval of this app only
    # secretEnv: /etc/seagull/secrets/app.env   # copied next to the compose file as .env (mode 600)
`

const starterTail = `
# notify: push notifications. Off unless the ntfy block is present.
# Titles carry the gull's mood; tui.serious makes them plain.
# notify:
#   ntfy:
#     server: https://ntfy.example.com     # https://, or http:// for localhost only
#     topic: seagull
#     token_file: /etc/seagull/ntfy.token  # optional; bearer token, mode 0600 (never in this file)
#     events: [drift, failed, healed, update]  # optional; default all four
# memory: runtime knobs read at startup (docs/configuration.md, Memory). Each is optional; the
# env var of the same knob (SEAGULL_THP, GOGC, GOMAXPROCS, GOMEMLIMIT) wins.
# memory:
#   thp: off            # on keeps transparent huge pages
#   gcPercent: 50       # 1 to 1000, or off
#   maxProcs: 2         # at least 1
#   memoryLimit: 64MiB  # serve and the TUI; off removes the soft limit
`

// starterText renders the starter file for s, placeholders included.
func starterText(s Starter) ([]byte, error) {
	var pairs []string
	for _, f := range []struct{ mark, value string }{
		{"{{.HostName}}", orDefault(s.HostName, placeholder+"-host")},
		{"{{.Docker}}", s.Docker},
		{"{{.AppName}}", orDefault(s.AppName, placeholder+"-app")},
		{"{{.Repo}}", orDefault(s.Repo, placeholder+"-repo")},
		{"{{.PathInRepo}}", orDefault(s.PathInRepo, "docker-compose.yml")},
	} {
		q, err := yaml.Marshal(f.value)
		if err != nil {
			return nil, err
		}
		pairs = append(pairs, f.mark, string(bytes.TrimSuffix(q, []byte("\n"))))
	}
	apps := starterExampleApp
	if s.NoExampleApp {
		apps = starterNoApps
	}
	// One pass, so a value that looks like a mark is written as given.
	return []byte(strings.NewReplacer(pairs...).Replace(starterHead + apps + starterTail)), nil
}

// checkPrefill refuses a prefill value that could break a YAML line: control,
// invisible format characters (bidi overrides included) and line or
// paragraph separators.
func checkPrefill(flag, value string) error {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return fmt.Errorf("%s %q: contains a control or invisible character (U+%04X), use plain text", flag, value, r)
		}
	}
	return nil
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// WriteStarter writes the starter config to path with mode 0600, in a
// directory created 0700 when missing. An existing file is refused unless
// force, which keeps it as path.bak. The file is written whole (temp file,
// then rename), so a failed write leaves the old one in place.
func WriteStarter(path string, s Starter, force bool) error {
	for _, v := range []struct{ flag, value string }{
		{"-host-name", s.HostName}, {"-docker", s.Docker}, {"-app-name", s.AppName},
		{"-repo", s.Repo}, {"-path-in-repo", s.PathInRepo},
	} {
		if err := checkPrefill(v.flag, v.value); err != nil {
			return err
		}
	}
	if s.Repo != "" {
		if err := checkRepo(s.Repo); err != nil {
			return fmt.Errorf("-repo: %w", err)
		}
	}
	text, err := starterText(s)
	if err != nil {
		return err
	}
	// The file must parse as the loader reads it, or it is refused here.
	if err := decodeStrict(text, &Config{}); err != nil {
		return fmt.Errorf("starter file would not parse, check the prefill values: %w", err)
	}
	_, statErr := os.Lstat(path)
	switch {
	case statErr == nil && !force:
		return fmt.Errorf("%s exists; use -force to overwrite it (the old file is kept as %s.bak)", path, path)
	case statErr != nil && !errors.Is(statErr, fs.ErrNotExist):
		return statErr
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed into place
	if err := atomicfile.Fill(tmp, text, 0o600, nil); err != nil {
		return err
	}
	if statErr == nil {
		if err := os.Rename(path, path+".bak"); err != nil {
			return err
		}
	}
	return atomicfile.Rename(tmp.Name(), path)
}
