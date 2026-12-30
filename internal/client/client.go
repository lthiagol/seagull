// Package client is the seam between the seagull TUI and a controller: the
// TUI is a pure front-end over Backend, so it can later attach to the
// planned headless `seagull serve` API (docs/patterns.md "Planned v0.2+")
// without touching the views. No bubbletea, no lipgloss here.
//
// Implementations: internal/client/local, an adapter over *app.Controller
// (the only TUI-side importer of internal/app), and internal/client/remote,
// which talks to `seagull serve` over its unix socket.
package client

import (
	"context"
	"errors"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

// ErrUnreachable wraps every error that means the backend could not be
// reached (transport failure or timeout), as opposed to a command that ran
// and failed. The TUI shows the backend as disconnected on it.
var ErrUnreachable = errors.New("backend unreachable")

// ErrOldDaemon is a command the daemon is too old to take.
var ErrOldDaemon = errors.New("this seagull daemon is too old for that: update it")

// APIVersion is the generation of the /v1 API this client speaks. A server
// stamps it on its snapshot; the clients refuse actions on a daemon that
// reports another one (client/multi, client/remote).
const APIVersion = 1

// Snapshot is a consistent-enough view of everything the TUI renders: the
// host pills, every app's status, and the counters the panels show.
type Snapshot struct {
	Hosts             []model.HostPill
	Apps              []model.AppStatus
	Drafts            []model.DraftInfo
	Previews          []model.PreviewInfo
	EventTotal        int
	Unreconciled      int
	OrphansIncomplete bool
	At                time.Time
	// Notify is the notify channels configured, by name only (never the URL,
	// topic or token). Nil when none is.
	Notify []string `json:"notify,omitempty"`
	// ConfigApps is how many apps the config has, whether or not they have a
	// status yet. Nil from an older server, or a multi-daemon client that
	// could not count every daemon's.
	ConfigApps *int `json:"configApps,omitempty"`
	// GitInterval is the git interval of the apps that set none ("30m"). Empty
	// from an older server, and from a multi-daemon client, where each daemon
	// has its own (see DaemonStatus).
	GitInterval string `json:"gitInterval,omitempty"`
	// API and Version are the server's (set by `seagull serve`; zero from a
	// local backend). Daemons is set only by a multi-daemon client.
	API     int            `json:"api,omitempty"`
	Version string         `json:"version,omitempty"`
	Daemons []DaemonStatus `json:"daemons,omitempty"`
	// Tag is the server's content tag of this snapshot, set by a remote read
	// (empty from a local backend). Two values with the
	// same tag hold the same state, so a caller that holds one may keep it.
	// Never encoded.
	Tag string `json:"-"`
}

// KnownNotify is Notify with "none" told apart from "not known": empty but not
// nil when the server has no channel, nil when it is too old to say. Servers
// send ConfigApps since the release that Notify came with.
func (s Snapshot) KnownNotify() []string {
	if len(s.Notify) == 0 && s.ConfigApps != nil {
		return []string{}
	}
	return s.Notify
}

// Daemon states in a multi-daemon snapshot.
const (
	DaemonConnected    = "connected"
	DaemonReconnecting = "reconnecting" // a read failed recently; the watch keeps retrying
	DaemonUnreachable  = "unreachable"
)

// DaemonStatus is one attached daemon as a multi-daemon client sees it.
type DaemonStatus struct {
	Name      string    `json:"name"`
	Transport string    `json:"transport"` // "socket" or "ssh"
	State     string    `json:"state"`
	Version   string    `json:"version,omitempty"`
	API       int       `json:"api,omitempty"`
	Warning   string    `json:"warning,omitempty"` // version skew
	Err       string    `json:"err,omitempty"`     // why the last read failed
	Since     time.Time `json:"since,omitempty"`   // last good snapshot (zero: never)
	// GitInterval is the daemon's Snapshot.GitInterval.
	GitInterval string `json:"gitInterval,omitempty"`
	// Notify is the daemon's Snapshot.Notify, by name only. Empty but not nil
	// when it has none; nil when that is not known (see KnownNotify).
	Notify []string `json:"notify,omitzero"`
}

// EventQuery selects events: an empty App means all apps, an empty Host
// means all hosts, Limit <= 0 means no limit.
type EventQuery struct {
	App   string
	Host  string
	Limit int
}

// Backend is everything the TUI needs from a controller. Reads return plain
// data; commands return an error when the action failed (the outcome is also
// visible through the next Snapshot).
type Backend interface {
	// Snapshot reads the whole renderable state.
	Snapshot(ctx context.Context) (Snapshot, error)
	// Events reads up to Limit events matching the query, newest first,
	// plus the total count of matching events.
	Events(ctx context.Context, q EventQuery) ([]model.Event, int, error)
	// Orphans lists compose-labelled resources no configured app owns.
	// incomplete is true when a host could not be scanned (the list is then
	// a lower bound).
	Orphans(ctx context.Context) (orphans []model.Orphan, incomplete bool, err error)

	// Sync applies the app's pending changes (compose pull + up).
	Sync(ctx context.Context, app string) error
	// Refresh re-diffs the app without applying.
	Refresh(ctx context.Context, app string) error
	// Lifecycle runs a manual container action: stop, start, pause,
	// unpause or restart.
	Lifecycle(ctx context.Context, app, action string) error
	// SetPaused pauses or resumes reconciliation for the app.
	SetPaused(ctx context.Context, app string, paused bool) error
	// Logs reads up to tail lines of one of the app's containers, oldest
	// first (tail <= 0 = the default; the runtime caps it, see runtime.LogTail).
	Logs(ctx context.Context, app, container string, tail int) ([]model.LogLine, error)

	// Image reads the metadata of the image one of the app's containers
	// runs, secrets redacted (model.ErrImageUnsupported when the runtime
	// cannot inspect images).
	Image(ctx context.Context, app, container string) (model.ImageInfo, error)
	// Inventory lists everything on one host (containers in any state, images,
	// volumes, networks) with each container's owner. host is the name the
	// snapshot gives it. model.ErrNoHost when the host is unknown,
	// model.ErrInventoryUnsupported when its runtime cannot list it.
	Inventory(ctx context.Context, host string) (model.HostInventory, error)
	// HostContainerLogs reads the newest tail lines of one container of a host,
	// any project (managed or not), by ID or name. HostContainerStats takes one
	// CPU and memory sample of it. Errors: model.ErrNoHost, ErrNoContainer,
	// ErrNotRunning (stats only), ErrBadContainer, ErrInventoryUnsupported.
	HostContainerLogs(ctx context.Context, host, id string, tail int) ([]model.LogLine, error)
	HostContainerStats(ctx context.Context, host, id string) (model.ContainerStats, error)

	// Compose reads the app's compose file: as committed and rendered
	// (interpolated, secrets masked) with drift marks.
	Compose(ctx context.Context, app string) (model.ComposeView, error)

	// CheckUpdates runs an image update check now (report only). It returns
	// model.ErrUpdatesDisabled when the updates block is off.
	CheckUpdates(ctx context.Context) error

	// Watch returns a channel that receives a value whenever something may
	// have changed (coalesced: one value covers any number of changes). The
	// TUI still polls on its tick as a fallback.
	Watch(ctx context.Context) (<-chan struct{}, error)

	// CreateDraft makes a draft (not sealed, so nothing deploys yet).
	CreateDraft(ctx context.Context, spec model.DraftSpec) (model.DraftInfo, error)
	// DraftDetail reads a draft's files, seals and pending changes.
	DraftDetail(ctx context.Context, draft string) (model.DraftDetail, error)
	// DraftRead reads one file of a draft, with the version a write must name.
	DraftRead(ctx context.Context, draft, path string) (model.DraftFile, error)
	// DraftWrite replaces a file (version "" creates it); it returns the new
	// version. A stale version is an error ("file changed, reopen").
	DraftWrite(ctx context.Context, draft, path, content, version string) (string, error)
	// DraftRemove deletes a file or an empty folder of a draft.
	DraftRemove(ctx context.Context, draft, path string) error
	// DraftMkdir creates a folder in a draft.
	DraftMkdir(ctx context.Context, draft, path string) error
	// SealPreview is the first step of a seal: changes and a token.
	SealPreview(ctx context.Context, draft string) (model.SealPreview, error)
	// SealDraft commits the state the preview's token names.
	SealDraft(ctx context.Context, draft, token, message string) (model.DraftSeal, error)
	// RollbackDraft restores the folder to a seal (files only). confirm must
	// be the draft's name.
	RollbackDraft(ctx context.Context, draft, seal, confirm string) error
	// SetDraftAutoSync turns the draft's autoSync on or off.
	SetDraftAutoSync(ctx context.Context, draft string, on bool) error
	// DiscardDraft removes a draft; confirm must be its name.
	DiscardDraft(ctx context.Context, draft, confirm string) error
	// PublishDraft pushes a draft's sealed history to a repo and records it;
	// spec.Confirm must be the draft's name.
	PublishDraft(ctx context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error)

	// CheckApp runs the pre-check of a new config app (clone, compose load,
	// clashes, dry diff, secretEnv readable). Problems are in the result.
	CheckApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error)
	// AddApp checks again and writes the app to the config file (autoSync
	// off); a failed check refuses it.
	AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error)
	// RemoveApp deletes a config app from the config file; its containers
	// keep running. confirm must be its name.
	RemoveApp(ctx context.Context, name, confirm string) error
	// SetApp changes a config app's autoSync and interval in the config file
	// and reloads; a nil field is left as it is.
	SetApp(ctx context.Context, name string, s model.AppSettings) error
	// SetSettings changes the daemon's own settings in the config file and
	// reloads; a nil field is left as it is. app only tells a multi-daemon
	// client which daemon is meant (one with a single daemon takes ""); a
	// single backend ignores it. ErrOldDaemon from a daemon without it.
	SetSettings(ctx context.Context, app string, s model.Settings) error

	// Credentials lists the git.credentials in effect (never a token).
	Credentials(ctx context.Context) ([]model.Credential, error)
	// CheckCredential checks a credential and tries its token with git
	// ls-remote. Problems are in the result.
	CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error)
	// SaveCredential checks again, writes the token file and the config
	// entry (adding or replacing the host's); a failed check refuses it
	// with model.ErrCredRefused and the check.
	SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error)
	// RemoveCredential deletes the host's entry; confirm must be the host.
	RemoveCredential(ctx context.Context, host, confirm string) error

	// CreatePreview makes a branch preview of an app (nothing deploys until
	// it is synced).
	CreatePreview(ctx context.Context, spec model.PreviewSpec) (model.PreviewInfo, error)
	// SetPreviewExpiry sets when a preview expires ("" for none).
	SetPreviewExpiry(ctx context.Context, preview, expire string) error
	// DiscardPreview takes a preview down and removes it; confirm must be its name.
	DiscardPreview(ctx context.Context, preview, confirm string) error
}
