package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// statsProbe records the deadline its stats read ran under.
type statsProbe struct {
	*mem.Runtime
	deadline time.Time
}

func (p *statsProbe) ContainerStats(ctx context.Context, id string) (model.ContainerStats, error) {
	p.deadline, _ = ctx.Deadline()
	return p.Runtime.ContainerStats(ctx, id)
}

// TestHostContainersReadAnyProjectByID: a container no app runs (standalone)
// is read by its ID through the host's runtime: its log lines come back, and a
// running one has a stats sample while a stopped one is model.ErrNotRunning.
func TestHostContainersReadAnyProjectByID(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	rt, _ := c.RuntimeFor("mock")
	m := rt.(*mem.Runtime)
	m.AddContainer(model.Container{ID: "abc123", Name: "loose", Image: "busybox:1.37", State: "running"})
	m.AddContainer(model.Container{ID: "def456", Name: "stopped", Image: "busybox:1.37", State: "exited"})
	m.AppendLog("loose", model.LogLine{Stream: "stdout", Text: "hello"})

	lines, err := c.HostContainerLogs(ctx, "mock", "abc123", 1)
	if err != nil {
		t.Fatalf("HostContainerLogs: %v", err)
	}
	if len(lines) != 1 || lines[0].Text != "hello" {
		t.Errorf("lines = %+v, want the newest one, hello", lines)
	}

	st, err := c.HostContainerStats(ctx, "mock", "abc123")
	if err != nil {
		t.Fatalf("HostContainerStats: %v", err)
	}
	if st.MemUsage == 0 || st.MemLimit == 0 {
		t.Errorf("stats = %+v, want a memory sample", st)
	}
	if _, err := c.HostContainerStats(ctx, "mock", "def456"); !errors.Is(err, model.ErrNotRunning) {
		t.Errorf("stopped container: err = %v, want ErrNotRunning", err)
	}
	if _, err := c.HostContainerLogs(ctx, "mock", "ffff00", 0); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("missing container: err = %v, want ErrNoContainer", err)
	}
}

// TestHostContainersRefusals: an unknown host is model.ErrNoHost, a runtime
// that cannot read containers by ID is model.ErrInventoryUnsupported, and an id
// that cannot be a container is model.ErrBadContainer before the runtime runs.
func TestHostContainersRefusals(t *testing.T) {
	c, _ := newPreviewEnv(t)
	ctx := context.Background()
	if _, err := c.HostContainerLogs(ctx, "nowhere", "abc", 0); !errors.Is(err, model.ErrNoHost) {
		t.Errorf("logs of unknown host: err = %v, want ErrNoHost", err)
	}
	if _, err := c.HostContainerStats(ctx, "nowhere", "abc"); !errors.Is(err, model.ErrNoHost) {
		t.Errorf("stats of unknown host: err = %v, want ErrNoHost", err)
	}

	rt, _ := c.RuntimeFor("mock")
	c.runtimes["mock"] = noLogs{rt}
	if _, err := c.HostContainerLogs(ctx, "mock", "abc", 0); !errors.Is(err, model.ErrInventoryUnsupported) {
		t.Errorf("runtime without host containers: err = %v, want ErrInventoryUnsupported", err)
	}
	if _, err := c.HostContainerStats(ctx, "mock", "abc"); !errors.Is(err, model.ErrInventoryUnsupported) {
		t.Errorf("stats on runtime without host containers: err = %v, want ErrInventoryUnsupported", err)
	}

	c.runtimes["mock"] = rt
	for _, id := range []string{"", "-abc", "a b", "a/b", "a;rm", strings.Repeat("a", 129)} {
		if _, err := c.HostContainerLogs(ctx, "mock", id, 0); !errors.Is(err, model.ErrBadContainer) {
			t.Errorf("logs of id %q: err = %v, want ErrBadContainer", id, err)
		}
		if _, err := c.HostContainerStats(ctx, "mock", id); !errors.Is(err, model.ErrBadContainer) {
			t.Errorf("stats of id %q: err = %v, want ErrBadContainer", id, err)
		}
	}
	if _, err := c.HostContainerLogs(ctx, "mock", strings.Repeat("a", 128), 0); errors.Is(err, model.ErrBadContainer) {
		t.Error("a 128-character id is a valid reference, not a bad one")
	}
}

// TestHostContainerStatsBounded: a stats sample runs under a deadline of
// statsBound (five seconds), whatever deadline the caller gave.
func TestHostContainerStatsBounded(t *testing.T) {
	c, _ := newPreviewEnv(t)
	rt, _ := c.RuntimeFor("mock")
	m := rt.(*mem.Runtime)
	m.AddContainer(model.Container{ID: "abc123", Name: "loose", State: "running"})
	probe := &statsProbe{Runtime: m}
	c.runtimes["mock"] = probe

	before := time.Now()
	if _, err := c.HostContainerStats(context.Background(), "mock", "abc123"); err != nil {
		t.Fatalf("HostContainerStats: %v", err)
	}
	if got := probe.deadline.Sub(before); got < statsBound-time.Second || got > statsBound+time.Second {
		t.Errorf("stats deadline in %v, want about %v", got, statsBound)
	}
}
