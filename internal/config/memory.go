package config

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxProcsLimit bounds memory.maxProcs: a typo such as 20000 would start that
// many scheduler threads in every seagull command before it reads its flags.
const MaxProcsLimit = 256

// Memory is the memory: block, the runtime knobs seagull sets at startup
// (cmd/seagull lowmem.go). Each field is optional. The environment variable of
// the same knob wins over it (SEAGULL_THP, GOGC, GOMAXPROCS, GOMEMLIMIT), and
// the built-in default applies when neither is set. Startup reads the block
// once: a config reload does not change these settings.
type Memory struct {
	THP         string `yaml:"thp"`         // "off" (default) or "on": on keeps transparent huge pages
	GCPercent   string `yaml:"gcPercent"`   // GOGC: 1 to 1000, or "off" (no GC until the memory limit)
	MaxProcs    int    `yaml:"maxProcs"`    // GOMAXPROCS: 1 to MaxProcsLimit; 0 = default
	MemoryLimit string `yaml:"memoryLimit"` // GOMEMLIMIT syntax: "64MiB", "1GiB", "512KiB", bytes, or "off"
}

// GCPercentOff is the gcPercent value that disables the GC (GOGC=off).
const GCPercentOff = -1

// MemoryLimitOff is the memoryLimit value that removes the soft limit.
const MemoryLimitOff = math.MaxInt64

// ParseGCPercent reads a gcPercent value: an integer from 1 to 1000, or "off".
func ParseGCPercent(v string) (int, error) {
	if v == "off" {
		return GCPercentOff, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 1000 {
		return 0, fmt.Errorf("memory.gcPercent %q: want 1 to 1000, or off", v)
	}
	return n, nil
}

// memUnits are the suffixes GOMEMLIMIT takes. The longest match comes first,
// so "64MiB" is not read as "64" plus a bare "B".
var memUnits = []struct {
	suffix string
	mult   int64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}, {"", 1},
}

// ParseMemoryLimit reads a memoryLimit value in the GOMEMLIMIT syntax: a whole
// number of bytes with an optional B, KiB, MiB, GiB or TiB suffix, or "off".
func ParseMemoryLimit(v string) (int64, error) {
	if v == "off" {
		return MemoryLimitOff, nil
	}
	for _, u := range memUnits {
		num, ok := strings.CutSuffix(v, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(num, 10, 64)
		if err != nil || n < 1 || n > math.MaxInt64/u.mult {
			break
		}
		return n * u.mult, nil
	}
	return 0, fmt.Errorf("memory.memoryLimit %q: want a size such as 64MiB or 1GiB, or off", v)
}

// check validates the block. Load runs it; LoadMemory does not, so a bad
// value there counts as unset and this error is the one the user sees.
func (m Memory) check() error {
	switch m.THP {
	case "", "off", "on":
	default:
		return fmt.Errorf("memory.thp %q: want on or off", m.THP)
	}
	if m.GCPercent != "" {
		if _, err := ParseGCPercent(m.GCPercent); err != nil {
			return err
		}
	}
	if m.MaxProcs < 0 || m.MaxProcs > MaxProcsLimit {
		return fmt.Errorf("memory.maxProcs %d: want 1 to %d (0 = default)", m.MaxProcs, MaxProcsLimit)
	}
	if m.MemoryLimit != "" {
		if _, err := ParseMemoryLimit(m.MemoryLimit); err != nil {
			return err
		}
	}
	return nil
}

// LoadMemory reads only the memory block of the config file at path. Startup
// needs it before flags are parsed and before anything can report an error, so
// a missing, unreadable or unparsable file gives the zero block (the defaults):
// the normal Load reports those problems. Values are not checked here.
func LoadMemory(path string) Memory {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Memory{}
	}
	var f struct {
		Memory Memory `yaml:"memory"`
	}
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return Memory{}
	}
	return f.Memory
}
