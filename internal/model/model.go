// Package model defines the core domain types shared by every layer:
// desired state (compose projects), observed state (containers),
// diffs, and app status.
package model

import (
	"errors"
	"sort"
	"time"
)

// Service is one service entry from a compose file.
type Service struct {
	Image         string
	Command       []string
	Entrypoint    []string
	Env           map[string]string
	Ports         []Port
	Volumes       []string // raw short-syntax entries, e.g. "./data:/var/lib/data"
	Networks      []string
	DependsOn     []string // nothing reads it; the parser tests compare it with compose's own answer
	Restart       string
	Labels        map[string]string
	ContainerName string
	// Files are the paths, as written, of the files compose reads for the
	// service: env_file, label_file and the file: of its configs and secrets.
	Files []string
	// FileMounts are the file-backed configs and secrets, as "file:target":
	// compose mounts them like binds, though volumes: does not list them.
	FileMounts []string
}

// Port is a short-syntax port mapping.
type Port struct {
	Host   int
	HostHi int // desired only: Host..HostHi is a host range for one container port
	HostIP string
	Ctl    int
	Proto  string // "tcp" unless specified
}

// Specs keys for the top-level definitions of the configs and secrets a
// service uses. Compose leaves these out of the config hash it compares, so a
// change to one reaches a container only when it is recreated.
const (
	SpecConfigDefs = "configs (top level)"
	SpecSecretDefs = "secrets (top level)"
)

// ComposeProject is the parsed desired state of one app.
type ComposeProject struct {
	Name     string                 // compose project name; empty means "derive from app name"
	Services map[string]Service     `json:"services,omitempty"`
	Networks map[string]NetworkSpec `json:"networks,omitempty"`
	Volumes  map[string]VolumeSpec  `json:"volumes,omitempty"`
	// Specs is the digest of each key a service sets in the compose file
	// (service → key → digest), so a change to any key counts as drift even
	// where the diff does not compare it. Env and label values never appear:
	// those keys carry only their names. Not serialized; nil when unknown.
	Specs map[string]map[string]string `json:"-"`
	// LocalEdits are the absolute paths of tracked files that were edited
	// in the checkout and reset by the load that produced this project.
	LocalEdits []string `json:"-"`
}

// NetworkSpec is a top-level network declaration.
type NetworkSpec struct {
	External bool
	RealName string // target network name when aliased (`external: name=x`)
}

// VolumeSpec is a top-level named-volume declaration.
type VolumeSpec struct {
	External bool
	RealName string // explicit `name:` override
}

// ExternalNetworksUsed returns the host names of the external networks
// referenced by services (the RealName when aliased/overridden, otherwise
// the compose key) — what a preflight existence check must actually query.
func (p *ComposeProject) ExternalNetworksUsed() []string {
	seen := map[string]bool{}
	var out []string
	for _, svc := range p.Services {
		for _, n := range svc.Networks {
			spec, ok := p.Networks[n]
			if !ok || !spec.External {
				continue
			}
			host := n
			if spec.RealName != "" {
				host = spec.RealName
			}
			if !seen[host] {
				seen[host] = true
				out = append(out, host)
			}
		}
	}
	sort.Strings(out)
	return out
}

// App is the GitOps configuration for one application.
type App struct {
	Name      string // compose project name and app id
	Repo      string
	Ref       string // branch or tag; empty = default
	Path      string // path to the compose file inside the repo
	Host      string // which configured docker host to deploy to
	AutoSync  bool
	Interval  time.Duration // git poll interval; 0 = controller default
	SecretEnv string        // env file copied next to the compose file as .env before diff/apply
	// Project, when set, is the compose project the app deploys as (a
	// preview's own name), whatever the compose file's name: says.
	Project string
}

// ProjectOf is the compose project an app deploys as: its Project override,
// else the compose file's top-level name:, else the app name. Observe, apply
// and destroy all resolve the project through it (see sync.effectiveProject).
func ProjectOf(app App, proj *ComposeProject) string {
	if app.Project != "" {
		return app.Project
	}
	if proj != nil && proj.Name != "" {
		return proj.Name
	}
	return app.Name
}

// Network is an observed docker network belonging to a compose project.
type Network struct {
	Name    string
	Project string
}

// Volume is an observed docker volume belonging to a compose project.
type Volume struct {
	Name    string
	Project string
	Driver  string
}

// Bind is a bind-mount source of one container on a host, in any state: a
// checkout some container binds is in use and is not removed.
type Bind struct {
	Project   string
	Container string
	Source    string
}

// Mount is one mount of a container: Source on the host's disk (a bind's path,
// or where a volume is stored), Destination inside the container.
type Mount struct {
	Source      string
	Destination string
}

// Orphan is a compose-labelled resource no configured app owns — surfaced by
// the orphan report (read-only; cleanup is always explicit).
type Orphan struct {
	Host    string `json:"host"`
	Kind    string `json:"kind"` // "network" | "volume" | "checkout"
	Name    string `json:"name"`
	Project string `json:"project"`
}

// Container is the observed live state of one container. The fields a
// snapshot leaves out (no client reads them) are omitempty on the wire.
type Container struct {
	ID            string `json:",omitempty"`
	Name          string
	Project       string `json:",omitempty"`
	Service       string
	Image         string
	State         string            // created, running, paused, restarting, exited, dead
	Command       []string          `json:",omitempty"`
	Env           map[string]string `json:",omitempty"`
	Ports         []Port
	Labels        map[string]string `json:",omitempty"`
	StartedAt     time.Time
	Health        string   // "", "starting", "healthy", "unhealthy" (docker healthcheck)
	Entrypoint    []string `json:",omitempty"`
	RestartPolicy string   // docker restart policy name ("" = none)
	Volumes       []string // normalized "source:destination[:ro]"
	Networks      []string // normalized network names the container is attached to
	// ExitCode is what the last run ended with, 0 while it runs.
	ExitCode int `json:",omitempty"`
	// Finished is a container that ended on purpose and is left ended: exit
	// code 0, and a compose file that does not ask for a restart. The runtimes
	// do not set it: it takes the desired state (sync.MarkFinished).
	Finished bool `json:",omitempty"`
	// Undesired is set in a snapshot only, when the app's compose file was read:
	// the file does not name the service, or its profiles are inactive. No
	// lifecycle action reaches the container.
	Undesired bool `json:",omitempty"`
}

// ImageInfo is the metadata of a container's image. Digest is the first
// repo digest; EnvNames holds the image's env names only, never values.
// Served to front-ends with Entrypoint, Cmd, Command and label values redacted.
type ImageInfo struct {
	ID     string `json:"id"`
	Digest string `json:"digest,omitempty"`
	// RepoDigests are all the image's repo digests ("repo@sha256:..."), not
	// only the first: an image pulled again can carry several.
	RepoDigests  []string          `json:"repoDigests,omitempty"`
	Created      time.Time         `json:"created"`
	Entrypoint   []string          `json:"entrypoint,omitempty"`
	Cmd          []string          `json:"cmd,omitempty"`
	ExposedPorts []string          `json:"exposedPorts,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	EnvNames     []string          `json:"envNames,omitempty"`
	Size         int64             `json:"size"`
	// Command is the container's own argv, entrypoint and command, as the last
	// observation has it (redacted too). nil: not known, or an older daemon.
	Command []string `json:"command,omitempty"`
}

// ErrUpdatesDisabled is returned for a check requested while the updates
// block is off.
var ErrUpdatesDisabled = errors.New("image update checks are disabled")

// ErrUpdatesBackoff is returned for a check requested while the registry's
// rate-limit back-off holds. The message names when the next check may run.
var ErrUpdatesBackoff = errors.New("image update check is rate limited by the registry")

// ErrImageUnsupported is returned for image metadata when the app's runtime
// cannot inspect images.
var ErrImageUnsupported = errors.New("image info not available for this runtime")

// LogLine is one line of a container's log. Stream is "stdout" or "stderr";
// Time is zero when the runtime did not stamp the line.
type LogLine struct {
	Time   time.Time `json:"time"`
	Stream string    `json:"stream"`
	Text   string    `json:"text"`
}

// SyncStatus mirrors ArgoCD's sync phase.
type SyncStatus string

const (
	SyncUnknown   SyncStatus = "Unknown"
	SyncOutOfSync SyncStatus = "OutOfSync"
	SyncSynced    SyncStatus = "Synced"
	SyncError     SyncStatus = "Error"
)

// Health is the runtime health of the app's containers.
type Health string

const (
	HealthMissing  Health = "Missing"
	HealthHealthy  Health = "Healthy"
	HealthDegraded Health = "Degraded"
	// HealthUnknown: the pass ended before live state was observed, so there
	// is nothing to say about the containers yet.
	HealthUnknown Health = "Unknown"
)

// DiffType is the action needed to converge one container.
type DiffType string

const (
	DiffCreate DiffType = "Create"
	DiffUpdate DiffType = "Update"
	DiffRemove DiffType = "Remove"
	DiffStart  DiffType = "Start"
)

// DiffItem is one pending change.
type DiffItem struct {
	Service   string
	Container string // live container name (empty for Create)
	Type      DiffType
	Reason    string
	// Changes are the structured field differences behind an Update, in
	// the order Reason names them. Empty for Create, Remove and Start.
	Changes []FieldChange `json:"changes,omitempty"`
	// Image is the image a Create starts, without credentials; "" for the
	// other types and from an older daemon.
	Image string `json:"image,omitempty"`
}

// FieldChange is one field that differs between the live container (Old)
// and the compose file (New). Env and labels never carry values: Keys lists
// the changed or missing keys and Old/New stay empty.
type FieldChange struct {
	Field string   `json:"field"`
	Old   string   `json:"old,omitempty"`
	New   string   `json:"new,omitempty"`
	Keys  []string `json:"keys,omitempty"`
	// Added are the ones of Keys that the live container does not have at all.
	// Without it (an older daemon) Keys does not say which are new.
	Added []string `json:"added,omitempty"`
}

// FieldBindEdited is the field of a watched file edited on disk in the
// checkout: the container still has the edited copy, which is in no commit.
const FieldBindEdited = "file edited on disk"

// Diff is the full set of pending changes for an app.
type Diff struct {
	App   string
	Items []DiffItem
}

func (d *Diff) Empty() bool {
	return d == nil || len(d.Items) == 0
}

// EventChange is one field change a sync applied, with its service. The
// values are the redacted FieldChange of the pass's pending diff.
type EventChange struct {
	Service string `json:"service"`
	FieldChange
}

// Who asked for what an event records (Event.By).
const (
	ByRequest = "request" // a client: the TUI, the CLI or a signal
	ByDaemon  = "auto"    // seagull itself: a poll, an expiry, a changed config file
)

// Event is one recorded reconcile outcome, shown in the app's history.
type Event struct {
	Time    time.Time `json:"time"`
	App     string    `json:"app"`
	Action  string    `json:"action"`  // "check" (diff only) or "sync" (applied)
	Result  string    `json:"result"`  // SyncStatus at the end of the pass
	Summary string    `json:"summary"` // human-readable: changes applied, no changes, error
	// Revision is the full git commit the pass read, when known.
	Revision string `json:"revision,omitempty"`
	// Changes are the field changes a sync applied. ChangesMore counts those
	// dropped from the event (the cap, or the history line size).
	Changes     []EventChange `json:"changes,omitempty"`
	ChangesMore int           `json:"changesMore,omitempty"`
	// TookMs is how long the pass or the action ran, without its wait for the app's
	// slot; 0 when not known or when the event is of an instant.
	TookMs int64 `json:"tookMs,omitempty"`
	// By is ByRequest or ByDaemon, "" when not known (an older seagull's event).
	By string `json:"by,omitempty"`
}

// AppStatus is the reconciled view of one app, what the API and CLI show.
type AppStatus struct {
	App      string `json:"app"`
	Host     string `json:"host"`
	AutoSync bool   `json:"autoSync"`
	// Interval is a config app's own git interval ("15m"), "" when it uses the
	// global one. Set on the snapshot the controller hands out (not stored).
	Interval string `json:"interval,omitempty"`
	// Repo (credentials redacted) and Ref are the app's source, set on the
	// snapshot the controller hands out (not stored).
	Repo     string          `json:"repo,omitempty"`
	Ref      string          `json:"ref,omitempty"`
	Paused   bool            `json:"paused"` // reconciliation paused (manual operations window)
	Sync     SyncStatus      `json:"sync"`
	Health   Health          `json:"health"`
	Diff     *Diff           `json:"diff,omitempty"`
	Desired  *ComposeProject `json:"desired,omitempty"`
	Live     []Container     `json:"live,omitempty"`
	LastSync time.Time       `json:"lastSync,omitempty"`
	// Revision is the git revision the last pass loaded; empty when that pass
	// failed (it may not have loaded this one) or no pass has run.
	Revision string `json:"revision,omitempty"`
	Error    string `json:"error,omitempty"`
	// ObserveFailed is true when the pass could not list the app's containers:
	// the runtime, and so the host, could not be reached. The host pill reads
	// it; error text is not a signal. Not part of the wire form.
	ObserveFailed bool `json:"-"`
	// Warnings are advisory findings that do not change Sync (e.g. a bind
	// mount under the state dir). They are not drift.
	Warnings []string `json:"warnings,omitempty"`
	// InFlight is true while a reconcile or lifecycle pass runs for the app
	// (set on the snapshot the controller hands out, not stored).
	InFlight bool `json:"inFlight,omitempty"`
	// InFlightSince is when that pass began, on the daemon's clock, and
	// InFlightAction what it is: check, sync, a lifecycle action, discard or
	// preview-expire. Set as InFlight is.
	InFlightSince  time.Time `json:"inFlightSince,omitzero"`
	InFlightAction string    `json:"inFlightAction,omitempty"`
	// LastDeploy is the end of the last sync that applied changes or was asked for
	// by hand, and did not fail; zero when not known. Set on the snapshot the
	// controller hands out (not stored).
	LastDeploy time.Time `json:"lastDeploy,omitzero"`
	// Applied are the field changes the last sync pass applied. The controller
	// copies them into the pass's event; they are not part of the wire form.
	Applied []EventChange `json:"-"`
	// Updates are the services whose image has a newer version (report only).
	Updates []ServiceUpdate `json:"updates,omitempty"`
}

// ServiceUpdate is a newer image found for one service by the update check.
// Kind "tag": Current is the tag; Latest the newest same-major tag (empty when
// only a new major exists) and Major the newest higher major, when allowed.
// Kind "digest": a floating tag whose digest moved; Current and Latest are
// the short digests.
type ServiceUpdate struct {
	Service   string    `json:"service"`
	Image     string    `json:"image"`
	Kind      string    `json:"kind"`
	Current   string    `json:"current"`
	Latest    string    `json:"latest"`
	Major     string    `json:"major,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// HostPill is one environment chip in the TUI top bar.
type HostPill struct {
	Name        string `json:"name"`
	Transport   string `json:"transport"` // mem, ssh, tcp, socket, local
	Unreachable bool   `json:"unreachable"`
}

// ComposeView is an app's compose file for the Compose tab: Raw is the file
// as committed, Rendered the interpolated file with secrets masked, Marks the
// rendered lines with pending drift. Err is set when rendering failed (Raw
// is still served). The .env / secret file itself is never part of it.
type ComposeView struct {
	Path     string        `json:"path"`
	Raw      string        `json:"raw"`
	Rendered string        `json:"rendered"`
	Marks    []ComposeMark `json:"marks,omitempty"`
	Err      string        `json:"err,omitempty"`
}

// ComposeMark is one rendered line (1-based) touched by a pending change:
// the service's key (Field empty) or the changed field's key.
type ComposeMark struct {
	Line    int    `json:"line"`
	Service string `json:"service"`
	Field   string `json:"field,omitempty"`
}
