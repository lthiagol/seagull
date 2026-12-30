package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSetIntervalSplices(t *testing.T) {
	d15, d90, d0 := Duration(15*time.Minute), Duration(90*time.Second), Duration(0)
	const apps = "apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 1m # its own\n"
	for _, tc := range []struct {
		name     string
		in, want string
		set      Duration
	}{
		{"present keeps the comment",
			"theme: mocha\ninterval: 1h   # how often git is fetched\n" + apps,
			"theme: mocha\ninterval: 15m   # how often git is fetched\n" + apps, d15},
		{"quoted value",
			"interval: \"1h\" # git\n" + apps,
			"interval: 15m # git\n" + apps, d15},
		{"present below apps",
			apps + "interval: 1h\n",
			apps + "interval: 15m\n", d15},
		{"a bare key takes the value",
			"interval:   # git\napps: []\n",
			"interval: 15m   # git\napps: []\n", d15},
		{"absent goes right before apps",
			"theme: mocha\nhosts:\n  - name: local\n\n" + apps,
			"theme: mocha\nhosts:\n  - name: local\n\ninterval: 1m30s\n" + apps, d90},
		{"absent goes above the comment of apps",
			"hosts:\n  - name: local\n\n# apps: one per project\n# more\napps: []\n",
			"hosts:\n  - name: local\n\ninterval: 15m\n# apps: one per project\n# more\napps: []\n", d15},
		{"an indented comment stays in its block",
			"hosts:\n  - name: local\n    # docker: ssh://u@h\n# apps\napps: []\n",
			"hosts:\n  - name: local\n    # docker: ssh://u@h\ninterval: 15m\n# apps\napps: []\n", d15},
		{"a commented key is not the key",
			"# interval: 1h\napps: []\n",
			"interval: 15m\n# interval: 1h\napps: []\n", d15},
		{"a commented key above another key",
			"# interval: 1h\ntheme: mocha\napps: []\n",
			"# interval: 1h\ntheme: mocha\ninterval: 15m\napps: []\n", d15},
		{"no apps: at the end",
			"theme: mocha\nhosts:\n  - name: local\n# tail\n",
			"theme: mocha\nhosts:\n  - name: local\n# tail\ninterval: 15m\n", d15},
		{"no apps: and no final newline",
			"theme: mocha",
			"theme: mocha\ninterval: 15m", d15},
		{"insert keeps a missing final newline",
			"apps: []",
			"interval: 15m\napps: []", d15},
		{"only comments",
			"# nothing yet\n",
			"# nothing yet\ninterval: 15m\n", d15},
		{"0 deletes the line",
			"theme: mocha\ninterval: 1h # git\n" + apps,
			"theme: mocha\n" + apps, d0},
		{"0 deletes the last line",
			"apps: []\ninterval: 1h",
			"apps: []", d0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, tc.in)
			if err := SetInterval(p, tc.set); err != nil {
				t.Fatal(err)
			}
			wantFile(t, p, tc.want)
			cfg, err := Load(p)
			if err != nil || cfg.Interval != tc.set {
				t.Errorf("loads %v, %v; want %v", cfg, err, time.Duration(tc.set))
			}
		})
	}
}

// The value the file already holds, and 0 without the key, write nothing: the
// file's time stays.
func TestSetIntervalNoChangeWritesNothing(t *testing.T) {
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for in, set := range map[string]time.Duration{
		"interval: 90s\napps: []\n": 90 * time.Second,
		"apps: []\n":                0,
	} {
		p := editFile(t, in)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		if err := SetInterval(p, Duration(set)); err != nil {
			t.Fatal(err)
		}
		wantFile(t, p, in)
		if fi, err := os.Stat(p); err != nil || !fi.ModTime().Equal(old) {
			t.Errorf("%q: the file was rewritten", in)
		}
	}
}

func TestSetIntervalRefusals(t *testing.T) {
	d15, d2 := Duration(15*time.Minute), Duration(2*time.Second)
	for _, tc := range []struct {
		name, in, want string
		set            Duration
	}{
		{"flow mapping with the key", "{interval: 1h, apps: []}\n", "flow mapping", d15},
		{"flow mapping without it", "{apps: []}\n", "flow mapping", d15},
		{"CRLF", "interval: 1h\r\napps: []\r\n", "CRLF", d15},
		{"value on its own line", "interval:\n  1h\napps: []\n", "the top-level interval is not a one-line value", d15},
		{"under the minimum", "apps: []\n", "at least 5s", d2},
		{"a file that does not load", "interval: soon\n", "does not load", d15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, tc.in)
			err := SetInterval(p, tc.set)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			wantFile(t, p, tc.in)
		})
	}
}

// A file changed under the edit is not written over.
func TestSetIntervalFileChanged(t *testing.T) {
	p := editFile(t, "apps: []\n")
	const other = "theme: latte\napps: []\n"
	beforeRename = func() {
		if err := os.WriteFile(p, []byte(other), 0o660); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { beforeRename = nil }()
	if err := SetInterval(p, Duration(time.Hour)); err == nil || !strings.Contains(err.Error(), "changed while editing") {
		t.Errorf("err = %v", err)
	}
	wantFile(t, p, other)
}

// The shipped example sets the global interval, not one per app.
func TestExampleConfigInterval(t *testing.T) {
	cfg, err := Load(editFile(t, exampleText(t)))
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(cfg.Interval) != 30*time.Minute || len(cfg.Apps) != 1 || cfg.Apps[0].Interval != 0 {
		t.Errorf("interval = %v, apps = %+v, want 30m and an app with none", time.Duration(cfg.Interval), cfg.Apps)
	}
}
