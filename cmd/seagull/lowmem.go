package main

import (
	"os"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/lthiagol/seagull/internal/config"
)

// Low-footprint defaults: seagull runs on small hosts, often beside other
// services, so the process starts with a small resident set. Each default
// yields to the environment variable of the same runtime knob, and the docs
// (Memory) say so.

// lowGCPercent collects at 1.5x the live heap instead of 2x. The heaps here are
// a few MB, so the extra GC cycles cost next to no CPU.
const lowGCPercent = 50

// lowMaxProcs caps the scheduler, and so the parallel passes and the threads
// they keep alive.
const lowMaxProcs = 2

// lowMemLimit is a soft ceiling for the controller (serve, and the TUI with its
// embedded controller): the GC works harder as the heap nears it. It never
// fails an allocation.
const lowMemLimit = 64 << 20

// thpAction is what startup does about transparent huge pages (THP).
type thpAction int

const (
	thpNone   thpAction = iota // leave the process as it is
	thpReexec                  // set PR_SET_THP_DISABLE, then exec the same binary
)

// thpKeep: whether THP stays on. SEAGULL_THP wins when it is set, even empty
// (as GOGC counts when set): "on" keeps THP. When it is unset, memory.thp "on"
// in the config keeps THP.
func thpKeep(lookup func(string) (string, bool), cfgTHP string) bool {
	if env, ok := lookup("SEAGULL_THP"); ok {
		return env == "on"
	}
	return cfgTHP == "on"
}

// thpDecide picks the THP action. got is PR_GET_THP_DISABLE: 0 when THP is
// on for the process, 1 once it is off, -1 when it cannot be read (not Linux,
// or an error). keep is thpKeep. Only a process that still has THP on
// re-execs, and the flag survives exec, so the re-exec ends the loop.
func thpDecide(got int, keep bool) thpAction {
	if keep || got != 0 {
		return thpNone
	}
	return thpReexec
}

// lowMemSettings is what startup sets; a zero field is left alone.
type lowMemSettings struct {
	gcPercent int
	maxProcs  int
	memLimit  int64
}

// lowMemDefaults is the runtime settings for this process. lookup reports
// whether an environment variable is set (even empty): a set GOGC,
// GOMAXPROCS or GOMEMLIMIT wins over the config and the default. m is the
// memory: block; a value that does not parse counts as unset (Load reports it).
// controller says the process runs the controller, which is the only place the
// memory limit applies.
func lowMemDefaults(lookup func(string) (string, bool), numCPU int, controller bool, m config.Memory) lowMemSettings {
	var s lowMemSettings
	if _, ok := lookup("GOGC"); !ok {
		s.gcPercent = lowGCPercent
		if v, err := config.ParseGCPercent(m.GCPercent); err == nil {
			s.gcPercent = v
		}
	}
	if _, ok := lookup("GOMAXPROCS"); !ok {
		s.maxProcs = min(lowMaxProcs, numCPU)
		if m.MaxProcs > 0 && m.MaxProcs <= config.MaxProcsLimit {
			s.maxProcs = m.MaxProcs
		}
	}
	if _, ok := lookup("GOMEMLIMIT"); !ok && controller {
		s.memLimit = lowMemLimit
		if v, err := config.ParseMemoryLimit(m.MemoryLimit); err == nil {
			s.memLimit = v
		}
	}
	return s
}

// configArg is the -config value in args, in each form the flag package takes
// (-config X, --config X, -config=X, --config=X). The last one wins, as in
// flag.Parse. It is "" when there is none.
func configArg(args []string) string {
	val := ""
	for i := 1; i < len(args); i++ {
		name, ok := strings.CutPrefix(args[i], "-")
		if !ok {
			continue
		}
		name, _ = strings.CutPrefix(name, "-")
		if v, ok := strings.CutPrefix(name, "config="); ok {
			val = v
		} else if name == "config" && i+1 < len(args) {
			val = args[i+1]
			i++
		}
	}
	return val
}

// memoryConfig is the memory: block of the config file this run uses: the
// -config value, else the default lookup (config.Locate). Without a file the
// block is empty and the defaults apply.
func memoryConfig(args []string) config.Memory {
	path := configArg(args)
	if path == "" {
		var err error
		if path, err = config.Locate(); err != nil {
			return config.Memory{}
		}
	}
	return config.LoadMemory(path)
}

// skipsReexec: the one-shot modes (version and help) are not worth an exec.
// askpass is handled before this check; it is git's helper and exits at once.
func skipsReexec(args []string) bool {
	if len(args) < 2 {
		return false
	}
	switch args[1] {
	case "version", "-h", "-help", "--help", "help":
		return true
	}
	return false
}

// runsController: a bare seagull (the TUI, which embeds the controller unless it
// attaches) or serve. Flags come first, so a leading "-" is the TUI too.
func runsController(args []string) bool {
	return len(args) < 2 || args[1] == "serve" || strings.HasPrefix(args[1], "-")
}

// startLowMem applies the low-footprint defaults. main calls it first, so the
// THP flag is set before the heap grows; the re-exec then starts over with it.
func startLowMem(args []string) {
	// The one-shot modes skip the config file, as they skip the re-exec.
	var mem config.Memory
	if !skipsReexec(args) {
		mem = memoryConfig(args)
		if thpDecide(thpGet(), thpKeep(os.LookupEnv, mem.THP)) == thpReexec {
			if thpSet() == nil {
				reexec() // returns only if the exec failed: carry on as before
			}
		}
	}
	s := lowMemDefaults(os.LookupEnv, runtime.NumCPU(), runsController(args), mem)
	if s.gcPercent != 0 {
		debug.SetGCPercent(s.gcPercent)
	}
	if s.maxProcs != 0 {
		runtime.GOMAXPROCS(s.maxProcs)
	}
	if s.memLimit != 0 {
		debug.SetMemoryLimit(s.memLimit)
	}
}
