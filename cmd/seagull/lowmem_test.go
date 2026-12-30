package main

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/lthiagol/seagull/internal/config"
)

// envLookup is os.LookupEnv over a fixed map.
func envLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// TestTHPDecide: THP is turned off once, and only when it is still on and not
// kept. A process that already has it off (the re-exec) does nothing, which is
// what ends the loop; an unreadable flag does nothing.
func TestTHPDecide(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  int
		keep bool
		want thpAction
	}{
		{"on, not kept: disable and re-exec", 0, false, thpReexec},
		{"already off after the re-exec: nothing", 1, false, thpNone},
		{"kept (SEAGULL_THP=on or memory.thp on): nothing", 0, true, thpNone},
		{"unreadable flag: nothing", -1, false, thpNone},
	} {
		if got := thpDecide(tc.got, tc.keep); got != tc.want {
			t.Errorf("%s: thpDecide(%d, %v) = %v, want %v", tc.name, tc.got, tc.keep, got, tc.want)
		}
	}
}

// TestTHPKeep: SEAGULL_THP wins when set (even empty, which disables THP as it
// always did); memory.thp "on" keeps THP only when SEAGULL_THP is unset.
func TestTHPKeep(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		cfg  string
		want bool
	}{
		{"nothing set: THP off", nil, "", false},
		{"config on, env unset: kept", nil, "on", true},
		{"config off: THP off", nil, "off", false},
		{"env on: kept", map[string]string{"SEAGULL_THP": "on"}, "", true},
		{"env off beats config on", map[string]string{"SEAGULL_THP": "off"}, "on", false},
		{"env empty beats config on", map[string]string{"SEAGULL_THP": ""}, "on", false},
	} {
		if got := thpKeep(envLookup(tc.env), tc.cfg); got != tc.want {
			t.Errorf("%s: thpKeep = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestLowMemDefaults: each default applies unless its variable is set, and the
// memory limit only where a controller runs. The memory: block replaces a
// default; the env var still wins over it.
func TestLowMemDefaults(t *testing.T) {
	for _, tc := range []struct {
		name       string
		env        map[string]string
		numCPU     int
		controller bool
		mem        config.Memory
		want       lowMemSettings
	}{
		{"no env, many CPUs, controller", nil, 8, true, config.Memory{},
			lowMemSettings{gcPercent: 50, maxProcs: 2, memLimit: 64 << 20}},
		{"one CPU caps at the CPU count", nil, 1, true, config.Memory{},
			lowMemSettings{gcPercent: 50, maxProcs: 1, memLimit: 64 << 20}},
		{"no controller: no memory limit", nil, 8, false, config.Memory{},
			lowMemSettings{gcPercent: 50, maxProcs: 2}},
		{"GOGC set: runtime keeps its own", map[string]string{"GOGC": "100"}, 8, true, config.Memory{},
			lowMemSettings{maxProcs: 2, memLimit: 64 << 20}},
		{"GOGC set empty still counts as set", map[string]string{"GOGC": ""}, 8, true, config.Memory{},
			lowMemSettings{maxProcs: 2, memLimit: 64 << 20}},
		{"GOMAXPROCS set: no cap", map[string]string{"GOMAXPROCS": "8"}, 8, true, config.Memory{},
			lowMemSettings{gcPercent: 50, memLimit: 64 << 20}},
		{"GOMEMLIMIT set: no soft limit", map[string]string{"GOMEMLIMIT": "1GiB"}, 8, true, config.Memory{},
			lowMemSettings{gcPercent: 50, maxProcs: 2}},
		{"config gcPercent", nil, 8, true, config.Memory{GCPercent: "100"},
			lowMemSettings{gcPercent: 100, maxProcs: 2, memLimit: 64 << 20}},
		{"config gcPercent off: GC disabled", nil, 8, true, config.Memory{GCPercent: "off"},
			lowMemSettings{gcPercent: config.GCPercentOff, maxProcs: 2, memLimit: 64 << 20}},
		{"config gcPercent under env GOGC: env wins", map[string]string{"GOGC": "75"}, 8, true, config.Memory{GCPercent: "100"},
			lowMemSettings{maxProcs: 2, memLimit: 64 << 20}},
		{"config maxProcs is not capped at the CPU count", nil, 1, true, config.Memory{MaxProcs: 4},
			lowMemSettings{gcPercent: 50, maxProcs: 4, memLimit: 64 << 20}},
		{"config maxProcs over the limit is ignored", nil, 8, true, config.Memory{MaxProcs: 20000},
			lowMemSettings{gcPercent: 50, maxProcs: 2, memLimit: 64 << 20}},
		{"config maxProcs under env GOMAXPROCS: env wins", map[string]string{"GOMAXPROCS": "3"}, 8, true, config.Memory{MaxProcs: 4},
			lowMemSettings{gcPercent: 50, memLimit: 64 << 20}},
		{"config memoryLimit", nil, 8, true, config.Memory{MemoryLimit: "128MiB"},
			lowMemSettings{gcPercent: 50, maxProcs: 2, memLimit: 128 << 20}},
		{"config memoryLimit off: no soft limit", nil, 8, true, config.Memory{MemoryLimit: "off"},
			lowMemSettings{gcPercent: 50, maxProcs: 2, memLimit: math.MaxInt64}},
		{"config memoryLimit without a controller: ignored", nil, 8, false, config.Memory{MemoryLimit: "128MiB"},
			lowMemSettings{gcPercent: 50, maxProcs: 2}},
		{"config memoryLimit under env GOMEMLIMIT: env wins", map[string]string{"GOMEMLIMIT": "1GiB"}, 8, true, config.Memory{MemoryLimit: "128MiB"},
			lowMemSettings{gcPercent: 50, maxProcs: 2}},
		// A value that does not parse counts as unset: Load reports it.
		{"bad config values fall back to the defaults", nil, 8, true,
			config.Memory{GCPercent: "5000", MaxProcs: -1, MemoryLimit: "12 potatoes"},
			lowMemSettings{gcPercent: 50, maxProcs: 2, memLimit: 64 << 20}},
	} {
		if got := lowMemDefaults(envLookup(tc.env), tc.numCPU, tc.controller, tc.mem); got != tc.want {
			t.Errorf("%s: lowMemDefaults = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestConfigArg: the -config value in each flag form, the last one wins, and
// none is "".
func TestConfigArg(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"seagull"}, ""},
		{[]string{"seagull", "-config", "/a.yaml"}, "/a.yaml"},
		{[]string{"seagull", "--config", "/a.yaml"}, "/a.yaml"},
		{[]string{"seagull", "-config=/a.yaml"}, "/a.yaml"},
		{[]string{"seagull", "--config=/a.yaml"}, "/a.yaml"},
		{[]string{"seagull", "serve", "-config", "/a.yaml", "-socket", "/s"}, "/a.yaml"},
		{[]string{"seagull", "-config", "/a.yaml", "-config", "/b.yaml"}, "/b.yaml"},
		{[]string{"seagull", "-attach", "-serious"}, ""},
	} {
		if got := configArg(tc.args); got != tc.want {
			t.Errorf("configArg(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// TestMemoryConfigPath: the block comes from the -config file when one is
// given, else from the default lookup (SEAGULL_CONFIG); a missing file gives
// the zero block.
func TestMemoryConfigPath(t *testing.T) {
	dir := t.TempDir()
	flagFile := filepath.Join(dir, "flag.yaml")
	envFile := filepath.Join(dir, "env.yaml")
	for path, body := range map[string]string{
		flagFile: "memory:\n  thp: on\n",
		envFile:  "memory:\n  gcPercent: 80\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(config.EnvConfig, envFile)
	t.Setenv("XDG_CONFIG_HOME", dir)
	restore := config.OverrideSystemConfig(filepath.Join(dir, "absent.yaml"))
	defer restore()

	wantFlag := config.Memory{THP: "on"}
	for _, args := range [][]string{
		{"seagull", "-config", flagFile},
		{"seagull", "--config=" + flagFile},
		{"seagull", "serve", "-config=" + flagFile},
	} {
		if got := memoryConfig(args); !reflect.DeepEqual(got, wantFlag) {
			t.Errorf("memoryConfig(%q) = %+v, want %+v (the -config file, not %s)", args, got, wantFlag, config.EnvConfig)
		}
	}
	if got := memoryConfig([]string{"seagull"}); !reflect.DeepEqual(got, config.Memory{GCPercent: "80"}) {
		t.Errorf("no -config: memoryConfig = %+v, want the %s file", got, config.EnvConfig)
	}
	t.Setenv(config.EnvConfig, filepath.Join(dir, "missing.yaml"))
	if got := memoryConfig([]string{"seagull"}); got != (config.Memory{}) {
		t.Errorf("missing default config: memoryConfig = %+v, want the defaults", got)
	}
}

// TestSkipsReexec: one-shot modes skip the re-exec; a server or a TUI does not.
func TestSkipsReexec(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"seagull"}, false},
		{[]string{"seagull", "version"}, true},
		{[]string{"seagull", "-h"}, true},
		{[]string{"seagull", "help"}, true},
		{[]string{"seagull", "serve"}, false},
		{[]string{"seagull", "dial-stdio"}, false},
		{[]string{"seagull", "-attach"}, false},
	} {
		if got := skipsReexec(tc.args); got != tc.want {
			t.Errorf("skipsReexec(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// TestRunsController: a bare seagull, flags alone and serve run the controller;
// a subcommand client does not.
func TestRunsController(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"seagull"}, true},
		{[]string{"seagull", "-config", "x.yaml"}, true},
		{[]string{"seagull", "serve"}, true},
		{[]string{"seagull", "app", "ls"}, false},
	} {
		if got := runsController(tc.args); got != tc.want {
			t.Errorf("runsController(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
