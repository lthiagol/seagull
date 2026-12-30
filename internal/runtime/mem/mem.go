// Package mem is the in-memory runtime: a deterministic docker/compose
// simulator used by the default test suite. It implements the same Runtime
// interface as the real docker backend and emulates the compose semantics
// seagull relies on:
//
//   - up creates missing services, recreates services whose config changed,
//     and removes orphans (containers whose service no longer exists)
//   - compose-generated labels and container naming (<project>-<service>-1)
//   - down removes everything in the project
//
// Failure injection (FailUp, KillContainer) lets tests exercise error paths
// and self-healing without a real daemon.
package mem

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	orc "github.com/lthiagol/seagull/internal/sync"
)

type Runtime struct {
	mu         sync.Mutex
	next       int
	ephemeral  int                         // last ephemeral host port handed out
	containers map[string]*model.Container // id -> container
	// specs is the compose keys (model.ComposeProject.Specs) each container was
	// made from. Unknown keys never differ: compose recreates on a key change,
	// so the mock must too.
	specs    map[string]map[string]string
	networks map[string]time.Time       // project -> when its default network was made
	logs     map[string][]model.LogLine // container name -> lines appended by AppendLog
	volumes  map[string]model.Volume    // named volumes added by AddVolume
	// owners has the project whose Up made a network ("network/NAME") or volume
	// ("volume/NAME"), "" when it was only ever declared external: compose does not
	// make those, so they carry no project's label.
	owners map[string]string
	// MissingExternal simulates external networks that do not exist on the
	// host (HasNetwork). Up does not look: the reconciler checks first.
	MissingExternal map[string]bool
	// RemoteEndpoint simulates a daemon on another machine (ssh:// or tcp://):
	// the reconciler refuses relative and checkout bind sources.
	RemoteEndpoint bool
	// Images overrides InspectImage's synthetic answer per reference.
	Images  map[string]model.ImageInfo
	FailUp  error // if set, the next Up returns this error (then clears)
	UPCalls int
	// The same for UpNoPull, which UPCalls does not count.
	FailUpNoPull  error
	UpNoPullCalls int
}

func New() *Runtime {
	return &Runtime{
		containers: map[string]*model.Container{},
		specs:      map[string]map[string]string{},
		networks:   map[string]time.Time{},
		logs:       map[string][]model.LogLine{},
		volumes:    map[string]model.Volume{},
		owners:     map[string]string{},
	}
}

func (r *Runtime) Name() string { return "mem" }

// Remote reports the simulated endpoint (RemoteEndpoint).
func (r *Runtime) Remote() bool { return r.RemoteEndpoint }

func (r *Runtime) Up(_ context.Context, app model.App, proj *model.ComposeProject, composePath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.UPCalls++
	if r.FailUp != nil {
		err := r.FailUp
		r.FailUp = nil
		return err
	}
	return r.upLocked(app, proj, composePath)
}

// UpNoPull is Up (the mock pulls nothing) with its own counter and failure
// (runtime.Verifier).
func (r *Runtime) UpNoPull(_ context.Context, app model.App, proj *model.ComposeProject, composePath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.UpNoPullCalls++
	if r.FailUpNoPull != nil {
		err := r.FailUpNoPull
		r.FailUpNoPull = nil
		return err
	}
	return r.upLocked(app, proj, composePath)
}

// upLocked is compose up. Caller holds mu.
func (r *Runtime) upLocked(app model.App, proj *model.ComposeProject, composePath string) error {
	project := model.ProjectOf(app, proj)
	dir := composeDir(composePath)
	live := r.listLocked(project)

	// Remove orphans and changed services, mirroring compose up
	// --remove-orphans + recreate-on-config-change. Config comparison is
	// the same one the diff engine uses (over the same normalized service),
	// so the mock can never disagree with what the reconciler considers
	// drift.
	for _, c := range live {
		svc, ok := proj.Services[c.Service]
		if !ok {
			// A service of the file whose profiles are inactive is no orphan.
			if _, inFile := proj.Specs[c.Service]; !inFile {
				r.removeLocked(c.ID)
			}
			continue
		}
		norm := orc.NormalizeService(project, dir, proj, svc)
		if orc.ConfigDiff(&norm, &c) != "" || specsDiffer(r.specs[c.ID], proj.Specs[c.Service]) {
			r.removeLocked(c.ID)
		}
	}

	// Create services in name order. Existing containers with matching
	// config are (re)started, mirroring `compose up -d`; mismatched ones were
	// already recreated above. A paused one is refused, as docker does; compose
	// works on the services side by side, so the others are still handled and
	// the error comes at the end.
	var refused error
	for _, name := range sortedServices(proj) {
		if existing := r.findService(project, name); existing != nil {
			if existing.State == "paused" {
				if refused == nil {
					refused = fmt.Errorf("mem: up: service %q is paused, unpause it instead", name)
				}
				continue
			}
			if existing.State != "running" {
				existing.State = "running"
				existing.ExitCode = 0
				existing.StartedAt = time.Now()
				r.containers[existing.ID] = existing
			}
			continue
		}
		norm := orc.NormalizeService(project, dir, proj, proj.Services[name])
		r.createLocked(project, name, norm, proj)
	}

	// compose keeps exactly one container per service without --scale:
	// surplus replicas are removed (the diff reports them as Remove).
	for _, name := range sortedServices(proj) {
		count := 0
		for _, c := range r.listLocked(project) {
			if c.Service != name {
				continue
			}
			count++
			if count > 1 {
				r.removeLocked(c.ID)
			}
		}
	}

	// Compose creates the project's default network on first up.
	if _, ok := r.networks[project]; !ok {
		r.networks[project] = time.Now()
	}
	return refused
}

// composeDir extracts the directory of the compose file (normalization
// anchor); empty when unknown.
func composeDir(composePath string) string {
	if composePath == "" {
		return ""
	}
	return filepath.Dir(composePath)
}

// Down removes the project's containers and network. A volume only its
// containers mounted goes with them; docker keeps it.
func (r *Runtime) Down(_ context.Context, project string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.listLocked(project) {
		r.removeLocked(c.ID)
		delete(r.logs, c.Name)
	}
	delete(r.networks, project)
	return nil
}

// Logs returns the container's lines, oldest first, the last LogTail(tail) of
// them (Logger). Every container starts with three synthetic lines stamped at its
// start, so a fresh mock container has something to tail; AppendLog adds more.
func (r *Runtime) Logs(_ context.Context, project, name string, tail int) ([]model.LogLine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var c *model.Container
	for _, cc := range r.listLocked(project) {
		if cc.Name == name {
			c = &cc
			break
		}
	}
	if c == nil {
		return nil, fmt.Errorf("mem: no container %q in project %q", name, project)
	}
	return r.linesLocked(c, tail), nil
}

// ContainerLogs is Logs by ID or name, whatever project the container is in
// (runtime.HostContainers). A container the host does not have is
// model.ErrNoContainer.
func (r *Runtime) ContainerLogs(_ context.Context, id string, tail int) ([]model.LogLine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.findLocked(id)
	if c == nil {
		return nil, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
	}
	return r.linesLocked(c, tail), nil
}

// ContainerStats answers a fixed sample for a running or paused container
// (runtime.HostContainers); the numbers are synthetic and the same every time.
// A stopped one is model.ErrNotRunning.
func (r *Runtime) ContainerStats(_ context.Context, id string) (model.ContainerStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.findLocked(id)
	if c == nil {
		return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
	}
	if c.State != "running" && c.State != "paused" {
		return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNotRunning, id)
	}
	return model.ContainerStats{
		At:         time.Now().UTC(),
		CPUPercent: 1.5,
		MemUsage:   64 << 20,
		MemLimit:   512 << 20,
		MemPercent: 12.5,
		PIDs:       3,
		NetRx:      4096,
		NetTx:      2048,
		BlockRead:  8192,
	}, nil
}

// linesLocked is a container's log: its three synthetic start lines, then the
// ones AppendLog added, the newest LogTail(tail) of them.
func (r *Runtime) linesLocked(c *model.Container, tail int) []model.LogLine {
	at := c.StartedAt
	lines := []model.LogLine{
		{Time: at, Stream: "stdout", Text: "starting " + c.Name},
		{Time: at.Add(time.Second), Stream: "stdout", Text: "image " + c.Image},
		{Time: at.Add(2 * time.Second), Stream: "stderr", Text: "no healthcheck configured"},
	}
	lines = append(lines, r.logs[c.Name]...)
	if tail = runtime.LogTail(tail); len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return lines
}

// findLocked is the container with the given ID or name, of any project, or
// nil. The caller holds r.mu.
func (r *Runtime) findLocked(idOrName string) *model.Container {
	for _, c := range r.containers {
		if c.ID == idOrName || c.Name == idOrName {
			cp := *c
			return &cp
		}
	}
	return nil
}

// InspectImage answers the metadata of the image a container of the project
// runs (ImageInspector): Images[image] when set, else synthetic metadata
// derived from the image reference so it is stable.
func (r *Runtime) InspectImage(_ context.Context, project, name string) (model.ImageInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ref := ""
	for _, c := range r.listLocked(project) {
		if c.Name == name {
			ref = c.Image
			break
		}
	}
	if ref == "" {
		return model.ImageInfo{}, fmt.Errorf("mem: no container %q in project %q", name, project)
	}
	if info, ok := r.Images[ref]; ok {
		return info, nil
	}
	id := imageID(ref)
	sum := strings.TrimPrefix(id, "sha256:")
	repo := ref
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		repo = ref[:i]
	}
	return model.ImageInfo{
		ID:           id,
		Digest:       repo + "@sha256:" + sum,
		RepoDigests:  []string{repo + "@sha256:" + sum},
		Created:      time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Cmd:          []string{"/bin/sh", "-c", "run " + repo},
		ExposedPorts: []string{"8080/tcp"},
		Labels:       map[string]string{"org.opencontainers.image.source": "https://example.invalid/" + repo},
		EnvNames:     []string{"PATH"},
		Size:         int64(len(ref)) << 20,
	}, nil
}

// imageID is the synthetic image ID of an image reference (InspectImage and
// the inventory agree on it, so a container's image is the one listed).
func imageID(ref string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(ref)))
}

// AppendLog adds lines after a container's synthetic ones (test helper).
func (r *Runtime) AppendLog(container string, lines ...model.LogLine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs[container] = append(r.logs[container], lines...)
}

// HasNetwork reports whether the named network exists (NetworkChecker);
// names in MissingExternal simulate absent external networks.
func (r *Runtime) HasNetwork(_ context.Context, name string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.MissingExternal[name], nil
}

// ListNetworks reports the project's default network (EnvInspector).
func (r *Runtime) ListNetworks(_ context.Context, project string) ([]model.Network, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.networks[project]; !ok {
		return nil, nil
	}
	return []model.Network{{Name: project + "_default", Project: project}}, nil
}

// AllNetworks lists the networks of every project (ResourceInspector), as
// Inventory sees them. One without a project has no compose label in docker, so
// it is left out.
func (r *Runtime) AllNetworks(ctx context.Context) ([]model.Network, error) {
	inv, err := r.Inventory(ctx)
	var out []model.Network
	for _, n := range inv.Networks {
		if n.Project != "" {
			out = append(out, model.Network{Name: n.Name, Project: n.Project})
		}
	}
	return out, err
}

// AllVolumes is AllNetworks for the volumes.
func (r *Runtime) AllVolumes(ctx context.Context) ([]model.Volume, error) {
	inv, err := r.Inventory(ctx)
	var out []model.Volume
	for _, v := range inv.Volumes {
		if v.Project != "" {
			out = append(out, model.Volume{Name: v.Name, Project: v.Project, Driver: v.Driver})
		}
	}
	return out, err
}

// AllBinds lists the bind mounts of every simulated container (BindLister). A
// volume entry has no absolute source, so only bind sources are listed.
func (r *Runtime) AllBinds(_ context.Context) ([]model.Bind, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []model.Bind
	for _, c := range r.containers {
		for _, v := range c.Volumes {
			src, _, _ := strings.Cut(v, ":")
			if !strings.HasPrefix(src, "/") {
				continue
			}
			out = append(out, model.Bind{Project: c.Project, Container: c.Name, Source: src})
		}
	}
	return out, nil
}

// AddContainer puts a container on the host that up did not create, such as a
// standalone one (test helper). An empty ID or State gets a fresh ID and
// "running".
func (r *Runtime) AddContainer(c model.Container) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.ID == "" {
		r.next++
		c.ID = fmt.Sprintf("mem%012x", r.next)
	}
	if c.State == "" {
		c.State = "running"
	}
	r.containers[c.ID] = &c
}

// AddVolume puts a named volume on the host (test helper). Nothing has to
// mount it, so the inventory shows it unused.
func (r *Runtime) AddVolume(v model.Volume) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.volumes[v.Name] = v
}

// memEpoch is when what no app made on the simulated host was made: its images,
// the networks docker always has and the volumes of AddVolume.
var memEpoch = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// Inventory is the simulated host's Docker view (runtime.Inventorier): the
// containers it runs, the image each runs (synthesized, Size 0), the volumes
// they mount and the networks they attach to: each project's default network
// and the builtin ones docker always has.
func (r *Runtime) Inventory(_ context.Context) (model.HostInventory, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var inv model.HostInventory
	images := map[string]model.InvImage{}
	vols := map[string]model.InvVolume{}
	nets := map[string]model.InvNetwork{
		"bridge": {Name: "bridge", Driver: "bridge", Builtin: true, Created: memEpoch},
		"host":   {Name: "host", Driver: "host", Builtin: true, Created: memEpoch},
		"none":   {Name: "none", Driver: "null", Builtin: true, Created: memEpoch},
	}
	for _, v := range r.volumes {
		driver := v.Driver
		if driver == "" {
			driver = "local"
		}
		vols[v.Name] = model.InvVolume{Name: v.Name, Driver: driver, Project: v.Project, Size: -1, Created: memEpoch}
	}
	for project, made := range r.networks {
		name := project + "_default"
		nets[name] = model.InvNetwork{Name: name, Driver: "bridge", Project: project, Created: made}
	}
	for _, c := range r.containers {
		ic := model.InvContainer{
			ID: c.ID, Name: c.Name, Image: c.Image, ImageID: imageID(c.Image), State: c.State,
			Health: c.Health, Project: c.Project, Service: c.Service, Ports: c.Ports, StartedAt: c.StartedAt,
			Networks: append([]string(nil), c.Networks...),
		}
		// Compose attaches every service to its project's default network, and
		// makes the project's other networks and its volumes with it.
		made, ok := r.networks[c.Project]
		if !ok {
			made = c.StartedAt
		}
		if ok && c.Project != "" {
			ic.Networks = append(ic.Networks, c.Project+"_default")
		}
		for _, n := range ic.Networks {
			if _, ok := nets[n]; !ok {
				nets[n] = model.InvNetwork{Name: n, Driver: "bridge", Project: r.ownerLocked("network/"+n, c.Project), Created: made}
			}
		}
		for _, v := range c.Volumes {
			// "source:destination[:ro]": a source with no leading slash is a named volume.
			parts := strings.Split(v, ":")
			if len(parts) < 2 {
				continue
			}
			if strings.HasPrefix(parts[0], "/") {
				ic.Volumes = append(ic.Volumes, "bind:"+parts[1])
				continue
			}
			ic.Volumes = append(ic.Volumes, parts[0])
			if _, ok := vols[parts[0]]; !ok {
				vols[parts[0]] = model.InvVolume{Name: parts[0], Driver: "local", Project: r.ownerLocked("volume/"+parts[0], c.Project), Size: -1, Created: made}
			}
		}
		inv.Containers = append(inv.Containers, ic)
		if _, ok := images[ic.ImageID]; !ok {
			images[ic.ImageID] = model.InvImage{ID: ic.ImageID, Tags: []string{c.Image},
				Created: memEpoch}
		}
	}
	for _, img := range images {
		inv.Images = append(inv.Images, img)
	}
	for _, v := range vols {
		inv.Volumes = append(inv.Volumes, v)
	}
	for _, n := range nets {
		inv.Networks = append(inv.Networks, n)
	}
	inv.LinkUsage()
	return inv, nil
}

// ownerLocked is the project a network or volume is labelled with: the one that
// made it, whoever uses it. One no Up knows is of the project of the container
// that uses it. The caller holds r.mu.
func (r *Runtime) ownerLocked(key, project string) string {
	if owner, ok := r.owners[key]; ok {
		return owner
	}
	return project
}

// ownLocked records what project made for the container c: the networks and
// volumes it uses, but for those that its compose file declares external. The
// first owner stays, as its label does. The caller holds r.mu.
func (r *Runtime) ownLocked(c *model.Container, proj *model.ComposeProject) {
	external := map[string]bool{}
	for key, n := range proj.Networks {
		external["network/"+cmp.Or(n.RealName, key)] = n.External
	}
	for key, v := range proj.Volumes {
		external["volume/"+cmp.Or(v.RealName, key)] = v.External
	}
	own := func(key string) {
		if external[key] {
			r.owners[key] = r.owners[key] // known, and maybe nobody's
		} else {
			r.owners[key] = cmp.Or(r.owners[key], c.Project)
		}
	}
	for _, n := range c.Networks {
		own("network/" + n)
	}
	for _, v := range c.Volumes {
		if name, _, ok := strings.Cut(v, ":"); ok && !strings.HasPrefix(name, "/") {
			own("volume/" + name)
		}
	}
}

func (r *Runtime) ListContainers(_ context.Context, project string) ([]model.Container, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listLocked(project), nil
}

// Lifecycle actions: direct state transitions mirroring the compose verbs
// (stop → exited, start/pause-unpause/restart → running).
func (r *Runtime) lifecycle(ctx context.Context, app model.App, proj *model.ComposeProject, action string, services []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	project := model.ProjectOf(app, proj)
	for _, name := range services {
		svc, ok := proj.Services[name]
		if !ok {
			return fmt.Errorf("mem: %s: unknown service %q", action, name)
		}
		_ = svc
		c := r.findService(project, name)
		if c == nil {
			return fmt.Errorf("mem: %s: no container for service %q", action, name)
		}
		switch action {
		case "stop":
			if c.State != "exited" { // one that ended keeps its code
				c.State = "exited"
				c.ExitCode = exitTerm
			}
		case "start":
			if c.State == "paused" { // as docker does
				return fmt.Errorf("mem: start: service %q is paused, unpause it instead", name)
			}
			if c.State != "running" {
				c.State = "running"
				c.ExitCode = 0
				c.StartedAt = time.Now()
			}
		case "pause":
			if c.State == "paused" {
				return fmt.Errorf("mem: pause: service %q is already paused", name)
			}
			if c.State == "restarting" {
				return fmt.Errorf("mem: pause: service %q is restarting", name)
			}
			if c.State != "running" { // compose leaves a stopped one out
				continue
			}
			c.State = "paused"
		case "unpause":
			if c.State != "paused" && c.State != "running" { // as pause
				continue
			}
			if c.State != "paused" {
				return fmt.Errorf("mem: unpause: service %q is not paused", name)
			}
			c.State = "running"
		case "restart":
			c.State = "running"
			c.ExitCode = 0
			c.StartedAt = time.Now()
		default:
			return fmt.Errorf("mem: unknown lifecycle action %q", action)
		}
		r.containers[c.ID] = c
	}
	return nil
}

func (r *Runtime) Stop(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.lifecycle(ctx, app, proj, "stop", services)
}

func (r *Runtime) Start(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.lifecycle(ctx, app, proj, "start", services)
}

func (r *Runtime) Pause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.lifecycle(ctx, app, proj, "pause", services)
}

// Unpause resumes paused services; unpausing a non-paused service errors,
// matching `docker compose unpause`.
func (r *Runtime) Unpause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.lifecycle(ctx, app, proj, "unpause", services)
}

func (r *Runtime) Restart(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.lifecycle(ctx, app, proj, "restart", services)
}

// The exit codes docker reports for a program that a signal ended: a stop's
// SIGTERM and a kill's SIGKILL.
const (
	exitTerm = 143
	exitKill = 137
)

// KillContainer force-stops the service's container (Chaos interface):
// the container stays but leaves the running state.
func (r *Runtime) KillContainer(_ context.Context, project, service string) error {
	return r.EndContainer(project, service, exitKill)
}

// EndContainer ends the service's container as if its program exited with code
// (tests and the demo). Nothing ends by itself in the mock.
func (r *Runtime) EndContainer(project, service string, code int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.findService(project, service)
	if c == nil {
		return fmt.Errorf("mem: no container for service %q in project %q", service, project)
	}
	c.State = "exited"
	c.ExitCode = code
	r.containers[c.ID] = c
	return nil
}

// Recreate removes and re-creates the listed services' containers, mirroring
// `docker compose up -d --force-recreate <services>` (Recreator interface).
func (r *Runtime) Recreate(_ context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	project := model.ProjectOf(app, proj)
	dir := composeDir(composePath)
	for _, name := range services {
		svc, ok := proj.Services[name]
		if !ok {
			return fmt.Errorf("mem: recreate: unknown service %q", name)
		}
		if c := r.findService(project, name); c != nil {
			r.removeLocked(c.ID)
		}
		norm := orc.NormalizeService(project, dir, proj, svc)
		r.createLocked(project, name, norm, proj)
	}
	return nil
}

// createLocked makes a fresh running container for one service. svc must be
// normalized (NormalizeService) — its Volumes/Networks are stored as-is.
// Caller holds mu.
func (r *Runtime) createLocked(project, name string, svc model.Service, proj *model.ComposeProject) {
	r.next++
	id := fmt.Sprintf("mem%012x", r.next)
	labels := map[string]string{
		"com.docker.compose.project": project,
		"com.docker.compose.service": name,
		"com.docker.compose.oneoff":  "False",
	}
	for k, v := range svc.Labels {
		labels[k] = v
	}
	// Like compose, mount the file-backed configs and secrets next to the volumes.
	volumes := slices.Clone(svc.Volumes)
	for _, m := range svc.FileMounts {
		volumes = append(volumes, m+":ro")
	}
	slices.Sort(volumes)
	c := &model.Container{
		ID:            id,
		Name:          containerName(svc, project, name),
		Project:       project,
		Service:       name,
		Image:         svc.Image,
		State:         "running",
		Command:       svc.Command,
		Entrypoint:    svc.Entrypoint,
		Env:           svc.Env,
		Ports:         orc.ReportedPorts(svc.Ports, r.ephemeralPort),
		Labels:        labels,
		RestartPolicy: svc.Restart,
		Volumes:       volumes,
		Networks:      svc.Networks,
		StartedAt:     time.Now(),
	}
	r.containers[id] = c
	r.specs[id] = proj.Specs[name]
	r.ownLocked(c, proj)
}

// removeLocked deletes a container and what the mock keeps about it. Caller
// holds mu.
func (r *Runtime) removeLocked(id string) {
	delete(r.containers, id)
	delete(r.specs, id)
}

// specsDiffer reports whether a container's compose keys differ from the
// desired ones, as compose's config hash sees them: that leaves out the
// top-level configs and secrets. Unknown on either side (nil) never differs.
func specsDiffer(have, want map[string]string) bool {
	if have == nil || want == nil {
		return false
	}
	hashed := func(m map[string]string) map[string]string {
		m = maps.Clone(m)
		delete(m, model.SpecConfigDefs)
		delete(m, model.SpecSecretDefs)
		return m
	}
	return !maps.Equal(hashed(have), hashed(want))
}

// ephemeralPort hands out host ports from docker's ephemeral range for
// container-only ports. Caller holds mu.
func (r *Runtime) ephemeralPort() int {
	if r.ephemeral == 0 {
		r.ephemeral = 32767
	}
	r.ephemeral++
	return r.ephemeral
}

func (r *Runtime) listLocked(project string) []model.Container {
	var out []model.Container
	for _, c := range r.containers {
		if c.Project == project {
			out = append(out, *c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *Runtime) findService(project, service string) *model.Container {
	for _, c := range r.listLocked(project) {
		if c.Service == service {
			cp := c
			return &cp
		}
	}
	return nil
}

func containerName(svc model.Service, project, service string) string {
	if svc.ContainerName != "" {
		return svc.ContainerName
	}
	return fmt.Sprintf("%s-%s-1", project, service)
}

func sortedServices(proj *model.ComposeProject) []string {
	names := make([]string, 0, len(proj.Services))
	for n := range proj.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
