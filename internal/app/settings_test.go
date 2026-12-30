package app

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// TestSetSettingsWritesAndReloads: the global interval is written before apps:
// and is live at once; 0 takes the line out and the default comes back.
func TestSetSettingsWritesAndReloads(t *testing.T) {
	e := newAppEditEnv(t, true)
	before := string(e.file(t))
	if got := e.c.GitInterval(); got != DefaultInterval {
		t.Fatalf("interval before any set = %v", got)
	}
	every := "15m"
	if err := e.c.SetSettings(model.Settings{Interval: &every}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(before, "apps:\n", "interval: 15m\napps:\n", 1)
	if string(e.file(t)) != want || e.reloads != 1 {
		t.Errorf("file:\n%s\nwant:\n%s\nreloads = %d", e.file(t), want, e.reloads)
	}
	if got := e.c.GitInterval(); got != 15*time.Minute {
		t.Errorf("interval after set = %v, want 15m", got)
	}
	zero := "0"
	if err := e.c.SetSettings(model.Settings{Interval: &zero}); err != nil {
		t.Fatal(err)
	}
	if string(e.file(t)) != before || e.c.GitInterval() != DefaultInterval {
		t.Errorf("after 0: interval %v, file:\n%s", e.c.GitInterval(), e.file(t))
	}
	if err := e.c.SetSettings(model.Settings{}); err != nil || e.reloads != 2 {
		t.Errorf("set of nothing: %v, reloads = %d, want 2", err, e.reloads)
	}
}

// TestStatusesShowOwnInterval: a status carries the app's own interval, "" for
// the global one, as soon as SetApp changes it; the global one is not it.
func TestStatusesShowOwnInterval(t *testing.T) {
	e := newAppEditEnv(t, true)
	global, own, zero := "15m", "90s", "0"
	if err := e.c.SetSettings(model.Settings{Interval: &global}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ set, want string }{{"", ""}, {own, "1m30s"}, {zero, ""}} {
		if tc.set != "" {
			if err := e.c.SetApp("web", model.AppSettings{Interval: &tc.set}); err != nil {
				t.Fatal(err)
			}
		}
		if got := statusOf(t, e.c, "web").Interval; got != tc.want {
			t.Errorf("after set %q: Interval = %q, want %q", tc.set, got, tc.want)
		}
	}
}

func TestSetSettingsRefusals(t *testing.T) {
	e := newAppEditEnv(t, true)
	before := string(e.file(t))
	for in, want := range map[string]string{
		"4s":   "interval 4s: at least 5s, or 0 for the default",
		"-1m":  "interval -1m: at least 5s, or 0 for the default",
		"soon": `interval "soon": want a duration like 30m, or 0 for the default`,
	} {
		err := e.c.SetSettings(model.Settings{Interval: &in})
		if err == nil || err.Error() != want {
			t.Errorf("set %s: %v, want %q", in, err, want)
		}
	}
	if string(e.file(t)) != before || e.reloads != 0 {
		t.Error("a refused set changed the file or reloaded")
	}
	min := config.MinInterval.String()
	if err := e.c.SetSettings(model.Settings{Interval: &min}); err != nil || e.c.GitInterval() != config.MinInterval {
		t.Errorf("set the minimum: %v, interval %v", err, e.c.GitInterval())
	}
	if err := newAppEditEnv(t, false).c.SetSettings(model.Settings{Interval: &min}); !errors.Is(err, model.ErrNoConfigFile) {
		t.Errorf("no config file: %v", err)
	}
}

// A reload that leaves the old interval in effect is an error that says so.
func TestSetSettingsReloadMustApply(t *testing.T) {
	e := newAppEditEnv(t, true)
	e.c.cfgReload = func() {}
	every := "15m"
	err := e.c.SetSettings(model.Settings{Interval: &every})
	if err == nil || !strings.Contains(err.Error(), "the reload did not apply it") {
		t.Fatalf("set with a reload that does nothing: %v", err)
	}
}
