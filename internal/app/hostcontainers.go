package app

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// statsBound bounds one stats sample: the Docker view and a container's
// page poll it, so a stuck daemon must not hold the poll.
const statsBound = 5 * time.Second

// containerRef is what a container may be named by: a docker ID (a hex prefix
// or the full one) or a container name. Anything else never reaches the runtime.
var containerRef = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`) })

// HostContainerLogs reads the newest tail lines of one container of host, any
// project (the Docker view). An unknown host is model.ErrNoHost, a runtime that
// cannot read containers by ID is model.ErrInventoryUnsupported, and an id
// that cannot be a container is model.ErrBadContainer.
func (c *Controller) HostContainerLogs(ctx context.Context, host, id string, tail int) ([]model.LogLine, error) {
	hc, err := c.hostContainers(host, id)
	if err != nil {
		return nil, err
	}
	return hc.ContainerLogs(ctx, id, tail)
}

// HostContainerStats takes one CPU and memory sample of a container of host,
// any project, bounded by statsBound. The errors are HostContainerLogs's, and a
// container that is not running is model.ErrNotRunning.
func (c *Controller) HostContainerStats(ctx context.Context, host, id string) (model.ContainerStats, error) {
	hc, err := c.hostContainers(host, id)
	if err != nil {
		return model.ContainerStats{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, statsBound)
	defer cancel()
	return hc.ContainerStats(ctx, id)
}

// hostContainers is the runtime of host when it reads containers by ID and id
// is a valid container reference.
func (c *Controller) hostContainers(host, id string) (runtime.HostContainers, error) {
	rt, ok := c.runtimeFor(host)
	if !ok {
		return nil, fmt.Errorf("%w: %q", model.ErrNoHost, host)
	}
	hc, ok := rt.(runtime.HostContainers)
	if !ok {
		return nil, model.ErrInventoryUnsupported
	}
	if !containerRef().MatchString(id) {
		return nil, fmt.Errorf("%w: %q", model.ErrBadContainer, id)
	}
	return hc, nil
}
