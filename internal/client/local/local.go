// Package local is the client.Backend implementation over an in-process
// *app.Controller. It is the only TUI-side importer of internal/app: the
// TUI itself knows nothing about the controller.
package local

import (
	"context"
	"fmt"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

// Backend drives a *app.Controller in this process.
type Backend struct {
	ctrl *app.Controller
}

// New wraps a controller.
func New(ctrl *app.Controller) *Backend {
	return &Backend{ctrl: ctrl}
}

// actionErr turns a failed command's status into an error for the TUI.
func actionErr(stat *model.AppStatus) error {
	if stat != nil && stat.Sync == model.SyncError && stat.Error != "" {
		return fmt.Errorf("%s", stat.Error)
	}
	return nil
}

// Snapshot reads the host pills, every app status and the counters.
func (b *Backend) Snapshot(_ context.Context) (client.Snapshot, error) {
	configApps := b.ctrl.ConfigAppCount()
	snap := client.Snapshot{
		Hosts:             b.ctrl.HostPills(),
		Apps:              b.ctrl.Statuses(),
		Drafts:            b.ctrl.Drafts(),
		Previews:          b.ctrl.Previews(),
		EventTotal:        b.ctrl.Store.EventCount(),
		Unreconciled:      b.ctrl.UnreconciledApps(),
		OrphansIncomplete: b.ctrl.OrphansIncomplete(),
		Notify:            b.ctrl.NotifyChannels(),
		ConfigApps:        &configApps,
		GitInterval:       config.DurationText(b.ctrl.GitInterval()),
		At:                time.Now(),
	}
	return snap, nil
}

// HasApp reports whether the config or the store has the app. One that was just
// added has no status, so is not in the Snapshot, until its first pass ends: it
// takes commands all the same.
func (b *Backend) HasApp(_ context.Context, name string) (bool, error) {
	if b.ctrl.HasApp(name) {
		return true, nil
	}
	_, ok := b.ctrl.Store.Get(name)
	return ok, nil
}

// Events reads up to Limit events newest first (App filters to one app,
// Host to the apps of that host), plus the total matching count.
func (b *Backend) Events(_ context.Context, q client.EventQuery) ([]model.Event, int, error) {
	var apps func(string) bool
	if q.App != "" || q.Host != "" {
		// An app counts for the host only while it has a status there.
		var onHost map[string]bool
		if q.Host != "" {
			onHost = map[string]bool{}
			for _, st := range b.ctrl.Store.List() {
				if st.Host == q.Host {
					onHost[st.App] = true
				}
			}
		}
		apps = func(app string) bool {
			if q.App != "" && app != q.App {
				return false
			}
			return onHost == nil || onHost[app]
		}
	}
	matching, total := b.ctrl.Store.EventsQuery(apps, q.Limit)
	return matching, total, nil
}

// Orphans scans every host; the bool is false when a host could not be
// scanned.
func (b *Backend) Orphans(ctx context.Context) ([]model.Orphan, bool, error) {
	return b.ctrl.Orphans(ctx), b.ctrl.OrphansIncomplete(), nil
}

// Sync applies the app's pending changes.
func (b *Backend) Sync(ctx context.Context, appName string) error {
	return actionErr(b.ctrl.Reconcile(ctx, appName, true))
}

// Refresh re-diffs the app without applying.
func (b *Backend) Refresh(ctx context.Context, appName string) error {
	return actionErr(b.ctrl.Reconcile(ctx, appName, false))
}

// Lifecycle runs a manual container action (stop/start/pause/unpause/restart).
func (b *Backend) Lifecycle(ctx context.Context, appName, action string) error {
	return actionErr(b.ctrl.Lifecycle(ctx, appName, action))
}

// SetPaused pauses or resumes reconciliation for the app.
func (b *Backend) SetPaused(ctx context.Context, appName string, paused bool) error {
	return b.ctrl.SetReconcilePaused(appName, paused)
}

// CheckUpdates runs an image update check now.
func (b *Backend) CheckUpdates(ctx context.Context) error {
	return b.ctrl.CheckUpdates(ctx)
}

// Logs reads a container's log lines through the controller.
func (b *Backend) Logs(ctx context.Context, appName, container string, tail int) ([]model.LogLine, error) {
	return b.ctrl.Logs(ctx, appName, container, tail)
}

// Inventory lists a host's containers, images, volumes and networks through
// the controller.
func (b *Backend) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	return b.ctrl.Inventory(ctx, host)
}

// HostContainerLogs reads a container of any project on a host through the
// controller.
func (b *Backend) HostContainerLogs(ctx context.Context, host, id string, tail int) ([]model.LogLine, error) {
	return b.ctrl.HostContainerLogs(ctx, host, id, tail)
}

// HostContainerStats takes one stats sample of a container of any project on a
// host through the controller.
func (b *Backend) HostContainerStats(ctx context.Context, host, id string) (model.ContainerStats, error) {
	return b.ctrl.HostContainerStats(ctx, host, id)
}

// Image reads a container's image metadata through the controller.
func (b *Backend) Image(ctx context.Context, appName, container string) (model.ImageInfo, error) {
	return b.ctrl.Image(ctx, appName, container)
}

// Compose reads the app's compose file through the controller.
func (b *Backend) Compose(ctx context.Context, appName string) (model.ComposeView, error) {
	return b.ctrl.Compose(ctx, appName)
}

// Watch forwards the controller's change notifications (coalesced) until ctx
// is done, then closes the channel and unsubscribes.
func (b *Backend) Watch(ctx context.Context) (<-chan struct{}, error) {
	changes, unsub := b.ctrl.Subscribe()
	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		defer unsub()
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-changes:
				if !ok {
					return
				}
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out, nil
}

var _ client.Backend = (*Backend)(nil)

// CheckApp runs a new app's pre-check (see app.Controller.CheckApp).
func (b *Backend) CheckApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	return b.ctrl.CheckApp(ctx, spec)
}

// AddApp adds a config app (see app.Controller.AddApp).
func (b *Backend) AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	return b.ctrl.AddApp(ctx, spec)
}

// Credentials lists the git credentials (see app.Controller.Credentials).
func (b *Backend) Credentials(_ context.Context) ([]model.Credential, error) {
	return b.ctrl.Credentials(), nil
}

// CheckCredential checks a credential (see app.Controller.CheckCredential).
func (b *Backend) CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	return b.ctrl.CheckCredential(ctx, spec)
}

// SaveCredential saves a credential (see app.Controller.SaveCredential).
func (b *Backend) SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	return b.ctrl.SaveCredential(ctx, spec)
}

// RemoveCredential removes a credential (see app.Controller.RemoveCredential).
func (b *Backend) RemoveCredential(_ context.Context, host, confirm string) error {
	return b.ctrl.RemoveCredential(host, confirm)
}

// RemoveApp removes a config app (see app.Controller.RemoveApp).
func (b *Backend) RemoveApp(_ context.Context, name, confirm string) error {
	return b.ctrl.RemoveApp(name, confirm)
}

// SetApp changes a config app's autoSync and interval (see app.Controller.SetApp).
func (b *Backend) SetApp(_ context.Context, name string, s model.AppSettings) error {
	return b.ctrl.SetApp(name, s)
}

// SetSettings changes the config's own settings (see app.Controller.SetSettings).
func (b *Backend) SetSettings(_ context.Context, _ string, s model.Settings) error {
	return b.ctrl.SetSettings(s)
}

// CreateDraft makes a draft (see app.Controller.CreateDraft).
func (b *Backend) CreateDraft(ctx context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	return b.ctrl.CreateDraft(ctx, spec)
}

// DraftDetail reads a draft (see app.Controller.DraftDetail).
func (b *Backend) DraftDetail(_ context.Context, draft string) (model.DraftDetail, error) {
	return b.ctrl.DraftDetail(draft)
}

// DraftRead reads a draft file (see app.Controller.DraftRead).
func (b *Backend) DraftRead(_ context.Context, draft, path string) (model.DraftFile, error) {
	return b.ctrl.DraftRead(draft, path)
}

// DraftWrite writes a draft file (see app.Controller.DraftWrite).
func (b *Backend) DraftWrite(_ context.Context, draft, path, content, version string) (string, error) {
	return b.ctrl.DraftWrite(draft, path, content, version)
}

// DraftRemove removes a draft file or folder (see app.Controller.DraftRemove).
func (b *Backend) DraftRemove(_ context.Context, draft, path string) error {
	return b.ctrl.DraftRemove(draft, path)
}

// DraftMkdir creates a draft folder (see app.Controller.DraftMkdir).
func (b *Backend) DraftMkdir(_ context.Context, draft, path string) error {
	return b.ctrl.DraftMkdir(draft, path)
}

// SealPreview previews a seal (see app.Controller.SealPreview).
func (b *Backend) SealPreview(ctx context.Context, draft string) (model.SealPreview, error) {
	return b.ctrl.SealPreview(ctx, draft)
}

// SealDraft seals a draft (see app.Controller.SealDraft).
func (b *Backend) SealDraft(ctx context.Context, draft, token, message string) (model.DraftSeal, error) {
	return b.ctrl.SealDraft(ctx, draft, token, message)
}

// RollbackDraft restores a draft to a seal (see app.Controller.RollbackDraft).
func (b *Backend) RollbackDraft(_ context.Context, draft, seal, confirm string) error {
	return b.ctrl.RollbackDraft(draft, seal, confirm)
}

// SetDraftAutoSync turns a draft's autoSync on or off (see
// app.Controller.SetDraftAutoSync).
func (b *Backend) SetDraftAutoSync(_ context.Context, draft string, on bool) error {
	return b.ctrl.SetDraftAutoSync(draft, on)
}

// PublishDraft pushes a draft to a repo (see app.Controller.PublishDraft).
func (b *Backend) PublishDraft(ctx context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error) {
	return b.ctrl.PublishDraft(ctx, draft, spec)
}

// DiscardDraft removes a draft (see app.Controller.DiscardDraft).
func (b *Backend) DiscardDraft(ctx context.Context, draft, confirm string) error {
	return b.ctrl.DiscardDraft(ctx, draft, confirm)
}

// CreatePreview makes a branch preview (see app.Controller.CreatePreview).
func (b *Backend) CreatePreview(ctx context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	return b.ctrl.CreatePreview(ctx, spec)
}

// SetPreviewExpiry sets a preview's expiry (see app.Controller.SetPreviewExpiry).
func (b *Backend) SetPreviewExpiry(_ context.Context, preview, expire string) error {
	return b.ctrl.SetPreviewExpiry(preview, expire)
}

// DiscardPreview takes a preview down (see app.Controller.DiscardPreview).
func (b *Backend) DiscardPreview(ctx context.Context, preview, confirm string) error {
	return b.ctrl.DiscardPreview(ctx, preview, confirm)
}
