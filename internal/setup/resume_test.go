package setup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// installedLongAgo is a host fully set up whose service has run for an hour:
// any file written from here on is newer than it.
func installedLongAgo(t *testing.T) testEnv {
	t.Helper()
	e := newEnv(t)
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	e.run.started = time.Now().Add(-time.Hour)
	nextRun(e)
	return e
}

// nextRun makes e a new setup process on the same host.
func nextRun(e testEnv) {
	e.changed, e.restarted, e.stateBlocked = false, false, false
	e.run.calls = nil
}

var restartCmds = []string{"systemctl daemon-reload", "systemctl enable seagull", "systemctl restart seagull"}

// wantPlan checks that -print shows the plan and runs nothing, that the run then
// runs just cmds, and that the run after it does nothing.
func wantPlan(t *testing.T, e testEnv, printed string, cmds []string) {
	t.Helper()
	var out bytes.Buffer
	Print(context.Background(), e.Env, &out)
	if !strings.Contains(out.String(), printed) {
		t.Errorf("print:\n%s\nwant in it:\n%s", out.String(), printed)
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("print ran %q", got)
	}
	nextRun(e)
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := e.run.mutating(); !slices.Equal(got, cmds) {
		t.Errorf("ran %q, want %q", got, cmds)
	}
	nextRun(e)
	out.Reset()
	Print(context.Background(), e.Env, &out)
	if out.String() != allDone {
		t.Errorf("print once restarted:\n%s", out.String())
	}
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := e.run.mutating(); len(got) != 0 {
		t.Errorf("up to date, yet ran %q", got)
	}
}

const outdatedPlan = "· service running: started before the installed files changed\n    systemctl daemon-reload\n    systemctl enable seagull\n    systemctl restart seagull\n"

func TestStoppedUpgradeRestartsNextRun(t *testing.T) {
	e := installedLongAgo(t)
	good, err := os.ReadFile(e.P(ConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.Exe, []byte("binary v2"), 0o755)
	os.WriteFile(e.P(ConfigPath), []byte("hosts: [\n"), 0o660)
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err == nil {
		t.Fatal("a broken config did not stop the upgrade")
	}
	if got, want := e.run.mutating(), []string{"install -m 0755 " + e.Exe + " " + e.P(BinPath)}; !slices.Equal(got, want) {
		t.Fatalf("stopped upgrade ran %q, want %q", got, want)
	}
	os.WriteFile(e.P(ConfigPath), good, 0o660)
	nextRun(e)
	wantPlan(t, e, "✓ systemd unit\n✓ state dir /var/lib/seagull: fresh: systemd creates it as seagull\n"+outdatedPlan, restartCmds)
}

func TestFailedDaemonReloadRunsNextRun(t *testing.T) {
	e := installedLongAgo(t)
	old := []byte("[Unit]\n")
	os.WriteFile(e.P(UnitPath), old, 0o644)
	e.run.loaded = old
	e.run.fail["systemctl daemon-reload"] = "boom\n"
	if err := RunAll(context.Background(), e.Env, &bytes.Buffer{}); err == nil {
		t.Fatal("a failed daemon-reload did not stop the upgrade")
	}
	nextRun(e)
	wantPlan(t, e, "· systemd unit\n    systemctl daemon-reload\n", restartCmds)
}

func TestOutdated(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		file    string
		mtime   time.Time
		started time.Time
		want    bool
	}{
		"newer binary":             {BinPath, now, now.Add(-time.Hour), true},
		"newer unit":               {UnitPath, now, now.Add(-time.Hour), true},
		"older binary":             {BinPath, now, now.Add(time.Hour), false},
		"older unit":               {UnitPath, now, now.Add(time.Hour), false},
		"no start time":            {BinPath, now, time.Time{}, false},
		"binary with an old mtime": {BinPath, now.Add(-48 * time.Hour), now.Add(-time.Hour), true},
	} {
		if name == "binary with an old mtime" && runtime.GOOS != "linux" {
			continue // only the mtime is read there
		}
		e := newEnv(t)
		e.run.started = tc.started
		p := e.P(tc.file)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, tc.mtime, tc.mtime); err != nil {
			t.Fatal(err)
		}
		if got := outdated(context.Background(), e.Env); got != tc.want {
			t.Errorf("%s: outdated %v, want %v", name, got, tc.want)
		}
	}
}
