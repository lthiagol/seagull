// Package runtime defines the seam between seagull and a docker host.
//
// Everything the controller does goes through this interface, which lets the
// whole test suite run against an in-memory mock (internal/runtime/mem) with
// no docker installed, and the same suite run against real docker
// (internal/runtime/docker) when a daemon is available.
package runtime

import (
	"context"

	"github.com/lthiagol/seagull/internal/model"
)

// Observer reads live state from a docker host (Engine API in production).
type Observer interface {
	// ListContainers returns all containers belonging to a compose project.
	ListContainers(ctx context.Context, project string) ([]model.Container, error)
}

// Applier changes live state (docker compose CLI in production).
type Applier interface {
	// Up applies the desired project: docker compose up -d --remove-orphans.
	// composePath is the file on disk; runtimes that shell out to compose
	// need it, mock runtimes ignore it.
	Up(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string) error
	// Down removes the project's containers and networks: docker compose down.
	// Named volumes stay: their data outlives the app.
	Down(ctx context.Context, project string) error
}

// Runtime is one deploy target.
type Runtime interface {
	Observer
	Applier
	// Name identifies the backend in logs and tests ("mem", "docker").
	Name() string
}

// Chaos is an optional capability only the tests use: force-stop one service's
// container to observe recovery.
type Chaos interface {
	KillContainer(ctx context.Context, project, service string) error
}

// Recreator force-recreates specific services even when compose considers
// their config unchanged — needed when bind-mounted file contents changed
// (compose only reacts to config changes, not to file edits).
type Recreator interface {
	Recreate(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
}

// Verifier runs compose up without pulling first: compose compares the config
// of each container with the file and keeps those that match. An Up would also
// pull, and so deploy a tag that moved although git did not change.
type Verifier interface {
	UpNoPull(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string) error
}

// Remote is implemented by runtimes whose daemon runs on another machine
// (ssh:// or tcp:// endpoint). Bind sources then resolve on that machine's
// disk, not in the checkout the controller hashed.
type Remote interface {
	Remote() bool
}

// Lifecycle supports per-service container lifecycle actions (stop, start,
// pause, unpause, restart) over the whole service list of an app.
type Lifecycle interface {
	Stop(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
	Start(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
	Pause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
	Unpause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
	Restart(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error
}

// Logger reads the log lines of one container of a project (oldest first),
// the newest tail of them as LogTail bounds it. Runtimes that cannot read logs
// do not implement it; the controller reports that as an error.
type Logger interface {
	Logs(ctx context.Context, project, container string, tail int) ([]model.LogLine, error)
}

// ImageInspector reads the metadata of the image one container of a project
// runs (by the image ID the container was created from, not its tag).
// Runtimes that cannot do so do not implement it; the controller reports
// model.ErrImageUnsupported. Env values are never returned, only names.
type ImageInspector interface {
	InspectImage(ctx context.Context, project, container string) (model.ImageInfo, error)
}

// Log read bounds: a tail <= 0 reads DefaultLogTail lines, and no read returns
// more than MaxLogTail.
const (
	DefaultLogTail = 200
	MaxLogTail     = 1000
)

// LogTail is the number of lines a log read of tail returns.
func LogTail(tail int) int {
	if tail <= 0 {
		return DefaultLogTail
	}
	return min(tail, MaxLogTail)
}

// EnvInspector reports project-scoped environment resources (networks).
// Only the tests use it, to verify a teardown; the orphan report reads
// ResourceInspector. Runtimes that cannot model networks may not implement it.
type EnvInspector interface {
	ListNetworks(ctx context.Context, project string) ([]model.Network, error)
}

// NetworkChecker reports whether a named network (e.g. an external ingress
// network referenced by a compose file) exists on the host.
type NetworkChecker interface {
	HasNetwork(ctx context.Context, name string) (bool, error)
}

// ResourceInspector lists all compose-labelled networks and volumes on a
// host (for the orphan report). Runtimes that cannot model them may not
// implement it.
type ResourceInspector interface {
	AllNetworks(ctx context.Context) ([]model.Network, error)
	AllVolumes(ctx context.Context) ([]model.Volume, error)
}

// BindLister lists the bind-mount sources of every container on the host, in
// any state and of any project, so the controller can tell which checkouts are
// in use. Runtimes that cannot list them do not implement it.
type BindLister interface {
	AllBinds(ctx context.Context) ([]model.Bind, error)
}

// MountInspector reads the mounts of one container of the host by ID. seagull
// running in a container uses it on itself (app.CheckHostPaths). An unknown ID
// is model.ErrNoContainer.
type MountInspector interface {
	ContainerMounts(ctx context.Context, id string) ([]model.Mount, error)
}

// Inventorier lists every container, image, volume and network on the host
// (the Docker view). Runtimes that cannot do so do not implement it. The
// result is unclassified: the controller sets each container's owner.
type Inventorier interface {
	Inventory(ctx context.Context) (model.HostInventory, error)
}

// HostContainers reads one container of the host by ID or name, whatever
// project it belongs to (the Docker view). Runtimes that cannot do so do not
// implement it. Errors wrap model.ErrNoContainer, model.ErrNotRunning (stats
// only) or model.ErrBadContainer when they apply.
type HostContainers interface {
	ContainerLogs(ctx context.Context, id string, tail int) ([]model.LogLine, error)
	ContainerStats(ctx context.Context, id string) (model.ContainerStats, error)
}
