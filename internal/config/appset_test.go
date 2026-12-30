package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSetAppSettingsSplices(t *testing.T) {
	on := true
	d30, d0, d1m := Duration(30*time.Second), Duration(0), Duration(time.Minute)
	for _, tc := range []struct {
		name     string
		in, want string
		auto     *bool
		interval *Duration
	}{
		{"replace keeps the comment",
			"apps:\n  - name: web\n    repo: /srv/git/web\n    host: local\n    autoSync: false   # diff only\n",
			"apps:\n  - name: web\n    repo: /srv/git/web\n    host: local\n    autoSync: true   # diff only\n",
			&on, nil},
		{"replace on the dash line",
			"apps:\n  - autoSync: false\n    name: web\n    repo: /r\n    host: local\n",
			"apps:\n  - autoSync: true\n    name: web\n    repo: /r\n    host: local\n",
			&on, nil},
		{"replace in a file with no final newline",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    autoSync: false",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    autoSync: true",
			&on, nil},
		{"insert in a file with no final newline",
			"apps:\n  - name: web\n    repo: /r\n    host: local",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 30s",
			nil, &d30},
		{"delete in a file with no final newline",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 1m",
			"apps:\n  - name: web\n    repo: /r\n    host: local",
			nil, &d0},
		{"insert after the last body line, before the blank line",
			"apps:\n  - name: web\n    repo: /srv/git/web\n    host: local\n\n# after\nhosts: []\n",
			"apps:\n  - name: web\n    repo: /srv/git/web\n    host: local\n    autoSync: true\n    interval: 1m\n\n# after\nhosts: []\n",
			&on, &d1m},
		{"replace interval in place",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 1m  # poll\n",
			"apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 30s  # poll\n",
			nil, &d30},
		{"interval 0 deletes its line",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n  - name: web\n    repo: /r/web\n    host: local\n    interval: 1m\n# end\n",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n  - name: web\n    repo: /r/web\n    host: local\n# end\n",
			nil, &d0},
		{"only the named app changes",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n  - name: web\n    repo: /r/web\n    host: local\n",
			"apps:\n  - name: a\n    repo: /r/a\n    host: local\n  - name: web\n    repo: /r/web\n    host: local\n    interval: 30s\n",
			nil, &d30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, tc.in)
			if err := SetAppSettings(p, "web", tc.auto, tc.interval); err != nil {
				t.Fatal(err)
			}
			wantFile(t, p, tc.want)
		})
	}
}

// TestSetAppSettingsNoChangeWritesNothing: a false autoSync over an absent key,
// and an interval 0 over an absent one, change nothing and leave the file (and
// its mtime) alone.
func TestSetAppSettingsNoChangeWritesNothing(t *testing.T) {
	in := "apps:\n  - name: web\n    repo: /r\n    host: local\n"
	p := editFile(t, in)
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	off, zero := false, Duration(0)
	if err := SetAppSettings(p, "web", &off, &zero); err != nil {
		t.Fatal(err)
	}
	wantUnchanged(t, p, in, old)
}

// TestSetAppSettingsSameValueKeepsLine: a key that already holds the requested
// value keeps its line, in another spelling too: no write, and the mtime too.
func TestSetAppSettingsSameValueKeepsLine(t *testing.T) {
	on, m1, s90 := true, Duration(time.Minute), Duration(90*time.Second)
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, in string
		auto     *bool
		interval *Duration
	}{
		{"1m over 1m", "apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 1m\n", nil, &m1},
		{"90s over 1m30s", "apps:\n  - name: web\n    repo: /r\n    host: local\n    interval: 1m30s  # poll\n", nil, &s90},
		{"true over yes", "apps:\n  - name: web\n    repo: /r\n    host: local\n    autoSync: yes\n", &on, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, tc.in)
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
			if err := SetAppSettings(p, "web", tc.auto, tc.interval); err != nil {
				t.Fatal(err)
			}
			wantUnchanged(t, p, tc.in, old)
		})
	}
}

func TestSetAppSettingsRefusals(t *testing.T) {
	on, d0 := true, Duration(0)
	for _, tc := range []struct {
		name, in, why string
		interval      *Duration
	}{
		{"flow list", "apps: [{name: web, repo: /r, host: local}]\n", "write it as a block list", nil},
		{"flow entry", "apps:\n  - {name: web, repo: /r, host: local}\n", "flow entry", nil},
		{"unknown app", "apps:\n  - name: a\n    repo: /r\n    host: local\n", "no app named", nil},
		{"key shares the dash line", "apps:\n  - interval: 1m\n    name: web\n    repo: /r\n    host: local\n", "shares its line", &d0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editFile(t, tc.in)
			err := SetAppSettings(p, "web", &on, tc.interval)
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("want %q, got %v", tc.why, err)
			}
			wantFile(t, p, tc.in)
		})
	}
}

// TestDurationTextDropsZeroTails: the config gets "1m", not Go's "1m0s", and
// every form parses back to the same duration.
func TestDurationTextDropsZeroTails(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{time.Minute, "1m"}, {90 * time.Second, "1m30s"}, {time.Hour, "1h"},
		{90 * time.Minute, "1h30m"}, {time.Hour + time.Second, "1h0m1s"},
		{30 * time.Second, "30s"}, {1500 * time.Millisecond, "1.5s"}, {10 * time.Minute, "10m"},
	} {
		got := DurationText(tc.in)
		if got != tc.want {
			t.Errorf("DurationText(%v) = %q, want %q", tc.in, got, tc.want)
		}
		if back, err := time.ParseDuration(got); err != nil || back != tc.in {
			t.Errorf("%q parses to %v, %v; want %v", got, back, err, tc.in)
		}
	}
}
