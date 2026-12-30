package model

import (
	"errors"
	"time"
)

// ErrNoContainer is returned for a container ID or name the host does not
// have (in any state, of any project).
var ErrNoContainer = errors.New("no such container")

// ErrNotRunning is returned for a stats sample of a container that is not
// running: a stopped one has no CPU or memory to sample.
var ErrNotRunning = errors.New("container not running")

// ErrBadContainer is returned for a container ID or name that cannot be one.
var ErrBadContainer = errors.New("invalid container id")

// ContainerStats is one CPU and memory sample of a running container. Memory
// usage leaves out the page cache (docker's rule for its own stats), so a
// reader sees what the container holds. Block and network counters are totals
// since the container started. Bytes are bytes; percentages are of the
// container's CPUs and memory limit.
type ContainerStats struct {
	At         time.Time `json:"at"`
	CPUPercent float64   `json:"cpuPercent"`
	MemUsage   uint64    `json:"memUsage"`
	MemLimit   uint64    `json:"memLimit"`
	MemPercent float64   `json:"memPercent"`
	PIDs       uint64    `json:"pids"`
	NetRx      uint64    `json:"netRx"`
	NetTx      uint64    `json:"netTx"`
	BlockRead  uint64    `json:"blockRead"`
	BlockWrite uint64    `json:"blockWrite"`
}
