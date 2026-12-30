package config

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseGCPercent: 1 to 1000, or off (-1, GOGC=off); anything else is refused.
func TestParseGCPercent(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
		bad  bool
	}{
		{"50", 50, false},
		{"1", 1, false},
		{"1000", 1000, false},
		{"off", GCPercentOff, false},
		{"0", 0, true},
		{"5000", 0, true},
		{"-5", 0, true},
		{"fifty", 0, true},
		{"", 0, true},
	} {
		got, err := ParseGCPercent(tc.in)
		if tc.bad {
			if err == nil || !strings.Contains(err.Error(), "memory.gcPercent") {
				t.Errorf("ParseGCPercent(%q) err = %v, want a memory.gcPercent error", tc.in, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseGCPercent(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
}

// TestParseMemoryLimit: the GOMEMLIMIT syntax. "64MB" and "12 potatoes" are
// refused: GOMEMLIMIT refuses them too.
func TestParseMemoryLimit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		bad  bool
	}{
		{"64MiB", 64 << 20, false},
		{"1GiB", 1 << 30, false},
		{"512KiB", 512 << 10, false},
		{"2TiB", 2 << 40, false},
		{"4096", 4096, false},
		{"4096B", 4096, false},
		{"off", MemoryLimitOff, false},
		{"0", 0, true},
		{"0MiB", 0, true},
		{"-1MiB", 0, true},
		{"64MB", 0, true},
		{"64M", 0, true},
		{"12 potatoes", 0, true},
		{"", 0, true},
		{"9999999999999TiB", 0, true}, // overflows int64
	} {
		got, err := ParseMemoryLimit(tc.in)
		if tc.bad {
			if err == nil || !strings.Contains(err.Error(), "memory.memoryLimit") {
				t.Errorf("ParseMemoryLimit(%q) err = %v, want a memory.memoryLimit error", tc.in, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseMemoryLimit(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	if MemoryLimitOff != math.MaxInt64 {
		t.Errorf("MemoryLimitOff = %d, want math.MaxInt64", MemoryLimitOff)
	}
}

// TestLoadMemory: the block decodes from a file with other keys in it, and
// every way of not having one gives the zero block, never an error.
func TestLoadMemory(t *testing.T) {
	got := LoadMemory(writeCfg(t, "theme: dracula\nmemory:\n  thp: on\n  gcPercent: 80\n  maxProcs: 3\n  memoryLimit: 128MiB\n"))
	want := Memory{THP: "on", GCPercent: "80", MaxProcs: 3, MemoryLimit: "128MiB"}
	if got != want {
		t.Errorf("LoadMemory = %+v, want %+v", got, want)
	}
	dir := t.TempDir()
	for name, path := range map[string]string{
		"missing":    filepath.Join(dir, "none.yaml"),
		"directory":  dir,
		"bad yaml":   writeCfg(t, "memory: [unclosed\n"),
		"wrong type": writeCfg(t, "memory: 5\n"),
		"no block":   writeCfg(t, "theme: dracula\n"),
	} {
		if got := LoadMemory(path); got != (Memory{}) {
			t.Errorf("%s: LoadMemory = %+v, want zero", name, got)
		}
	}
}

// TestLoadMemoryDoesNotCheck: LoadMemory keeps bad values for Load to refuse
// and the startup code to treat as unset.
func TestLoadMemoryDoesNotCheck(t *testing.T) {
	got := LoadMemory(writeCfg(t, "memory:\n  thp: maybe\n  maxProcs: -1\n"))
	if got.THP != "maybe" || got.MaxProcs != -1 {
		t.Errorf("LoadMemory = %+v, want the raw values", got)
	}
}

// TestLoadMemoryBlock: a valid block loads; each bad value is a config error
// that names its key, the way other config errors are reported.
func TestLoadMemoryBlock(t *testing.T) {
	cfg, err := Load(writeCfg(t, "memory:\n  thp: on\n  gcPercent: off\n  maxProcs: 1\n  memoryLimit: off\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Memory{THP: "on", GCPercent: "off", MaxProcs: 1, MemoryLimit: "off"}
	if cfg.Memory != want {
		t.Errorf("Memory = %+v, want %+v", cfg.Memory, want)
	}
	for _, tc := range []struct {
		body, want string
	}{
		{"memory:\n  thp: maybe\n", "memory.thp \"maybe\""},
		{"memory:\n  gcPercent: 5000\n", "memory.gcPercent \"5000\""},
		{"memory:\n  maxProcs: -1\n", "memory.maxProcs -1"},
		{"memory:\n  maxProcs: 257\n", "memory.maxProcs 257"},
		{"memory:\n  memoryLimit: 12 potatoes\n", "memory.memoryLimit \"12 potatoes\""},
	} {
		_, err := Load(writeCfg(t, tc.body))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Load(%q) err = %v, want it to contain %q", tc.body, err, tc.want)
		}
	}
	if _, err := Load(writeCfg(t, "memory:\n  gcpercent: 50\n")); err == nil || !strings.Contains(err.Error(), "field gcpercent not found") {
		t.Errorf("misspelled memory key: err = %v, want refused as an unknown key", err)
	}
}
