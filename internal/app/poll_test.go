package app

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// pollTestApps returns n apps on one ssh host, all on a one-minute interval.
func pollTestApps(n int) []model.App {
	apps := make([]model.App, n)
	for i := range apps {
		apps[i] = model.App{Name: fmt.Sprintf("app-%02d", i), Host: "ssh-host", Interval: time.Minute}
	}
	return apps
}

// observed reports whether every named app has a status, i.e. was observed.
func observed(c *Controller, names ...string) bool {
	for _, n := range names {
		if _, ok := c.Store.Get(n); !ok {
			return false
		}
	}
	return true
}

// nextPoll returns the app's next poll time, from its clock.
func nextPoll(t *testing.T, c *Controller, name string) time.Time {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	clock := c.peekLocked(name).pollAt
	if clock.IsZero() {
		t.Fatalf("%s has no poll clock", name)
	}
	return clock.Add(CheckInterval)
}

func TestPollOffsetSpreadsAndIsStable(t *testing.T) {
	seen := map[time.Duration]string{}
	for _, a := range pollTestApps(20) {
		off := pollOffset(a, time.Minute)
		if off < 0 || off >= time.Minute {
			t.Fatalf("%s offset %v is outside its interval", a.Name, off)
		}
		if prev, dup := seen[off]; dup {
			t.Errorf("%s and %s share offset %v", prev, a.Name, off)
		}
		seen[off] = a.Name
	}
	// FNV-1a 64 of "ssh-host\x00app-00", mod one minute, pinned: the offset
	// must not change between runs or builds.
	first := pollTestApps(1)[0]
	if got, want := pollOffset(first, time.Minute), 8121616948*time.Nanosecond; got != want {
		t.Fatalf("app-00 offset = %v, want %v", got, want)
	}
}

// TestStartSpreadsNextPollsAndObservesPromptly: at start every app is due at
// the first tick, and each app's next poll then falls at its own offset.
func TestStartSpreadsNextPollsAndObservesPromptly(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	cfg := &config.Config{Hosts: []config.Host{{Name: "mock", Runtime: "mem"}}}
	var names []string
	for _, a := range pollTestApps(20) {
		ra := reloadApp(a.Name, repo)
		ra.Interval = config.Duration(time.Minute)
		cfg.Apps = append(cfg.Apps, ra)
		names = append(names, a.Name)
	}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	go c.Start(ctx)

	// The first tick is one second in; allow a few seconds for the passes.
	waitUntil(t, "the first observe of every app", func() bool { return observed(c, names...) })
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("first observe took %v, want within ~1-2 s", el)
	}

	now := time.Now()
	buckets := map[int64]bool{}
	for _, name := range names {
		due := nextPoll(t, c, name)
		if !due.After(start) || due.Sub(now) > CheckInterval {
			t.Fatalf("%s next poll in %v, want after the start and within %v", name, due.Sub(now), CheckInterval)
		}
		buckets[due.Unix()] = true
	}
	// The poll loop ticks once a second, so apps in one second share a tick.
	// Lockstep would leave one bucket; the offsets give most apps their own.
	if len(buckets) < 10 {
		t.Fatalf("next polls fall in %d distinct seconds, want at least 10", len(buckets))
	}
}

// TestReloadAddedAppObservedThenSpread: an app added by reload is observed on
// the next tick, like at start, and then polls at its offset.
func TestReloadAddedAppObservedThenSpread(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	a := reloadApp("a", repo)
	a.Interval = config.Duration(time.Minute)
	c, err := New(&config.Config{Hosts: hosts, Apps: []config.App{a}}, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Start(ctx)
	waitUntil(t, "the first observe of a", func() bool { return observed(c, "a") })

	added := reloadApp("c", repo)
	added.Interval = config.Duration(time.Minute)
	start := time.Now()
	if _, err := c.Reload(&config.Config{Hosts: hosts, Apps: []config.App{a, added}}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	waitUntil(t, "the first observe of added app c", func() bool { return observed(c, "c") })
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("added app observed after %v, want within ~1-2 s", el)
	}
	if due := nextPoll(t, c, "c"); !due.After(start) || time.Until(due) > CheckInterval {
		t.Errorf("added app c next poll in %v, want after the reload and within %v", time.Until(due), CheckInterval)
	}
}

// TestTriggeredPassKeepsOffset: a triggered pass clears the clock, and the
// next poll falls at the app's offset, not one interval after the pass.
func TestTriggeredPassKeepsOffset(t *testing.T) {
	c := &Controller{states: map[string]*appState{}}
	for _, a := range pollTestApps(2) {
		c.mu.Lock()
		c.stateLocked(a.Name).pollAt = time.Time{}
		c.mu.Unlock()
		if !c.pollDue(a) {
			t.Fatalf("%s is not due at once after a trigger", a.Name)
		}
		if c.pollDue(a) {
			t.Fatalf("%s is due again straight after its pass", a.Name)
		}
		now := time.Now()
		want := now.Add(pollOffset(a, CheckInterval))
		if d := nextPoll(t, c, a.Name).Sub(want); d < -time.Second || d > time.Second {
			t.Errorf("%s next poll %v from now, want its offset %v", a.Name, nextPoll(t, c, a.Name).Sub(now), pollOffset(a, CheckInterval))
		}
	}
}

// TestSubSecondOffsetNotDueNextTick: an offset under a tick is not polled again
// on the next tick, next to the pass that seeded it.
func TestSubSecondOffsetNotDueNextTick(t *testing.T) {
	c := &Controller{states: map[string]*appState{}}
	// app-83 on host mock has an offset of 0.9 s in a check period.
	a := model.App{Name: "app-83", Host: "mock", Interval: time.Minute}
	if off := pollOffset(a, CheckInterval); off >= time.Second {
		t.Fatalf("app-83 offset = %v, want under a second", off)
	}
	if !c.pollDue(a) {
		t.Fatal("a missing clock is not due at once")
	}
	if c.pollDue(a) {
		t.Fatal("an app with a sub-second offset is due again on the next tick")
	}
	if until := nextPoll(t, c, a.Name).Sub(time.Now()); until <= time.Second {
		t.Errorf("next poll in %v, want one interval after the pass", until)
	}
}
