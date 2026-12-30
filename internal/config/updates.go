package config

import (
	"fmt"
	"time"
)

// Updates is the image update check: once per interval, Docker Hub images
// only, report only (nothing is pulled or changed).
type Updates struct {
	Enabled    *bool    `yaml:"enabled"`     // default true
	Interval   Duration `yaml:"interval"`    // default 24h, at least 1h
	Jitter     *float64 `yaml:"jitter"`      // default 0.1: up to this fraction of the interval extra per run, 0 to 0.5
	AllowMajor bool     `yaml:"allow_major"` // also report a newer major version
}

// Defaults of the updates block.
const (
	DefaultUpdatesInterval = 24 * time.Hour
	MinUpdatesInterval     = time.Hour
	DefaultUpdatesJitter   = 0.1
)

// On reports whether the check runs.
func (u Updates) On() bool {
	return u.Enabled == nil || *u.Enabled
}

// Every is the interval between checks.
func (u Updates) Every() time.Duration {
	if u.Interval <= 0 {
		return DefaultUpdatesInterval
	}
	return time.Duration(u.Interval)
}

// Slip is the jitter fraction.
func (u Updates) Slip() float64 {
	if u.Jitter == nil {
		return DefaultUpdatesJitter
	}
	return *u.Jitter
}

// checkUpdates validates the block.
func (u Updates) check() error {
	if u.Interval != 0 && time.Duration(u.Interval) < MinUpdatesInterval {
		return fmt.Errorf("updates.interval %s is under the minimum %s", time.Duration(u.Interval), MinUpdatesInterval)
	}
	if u.Jitter != nil && (*u.Jitter < 0 || *u.Jitter > 0.5) {
		return fmt.Errorf("updates.jitter %g is out of range (want 0 to 0.5)", *u.Jitter)
	}
	return nil
}
