package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/preview"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// A branch preview runs another branch of a config app's repo beside the app,
// as its own app and compose project (named like the preview, whatever the
// compose file's name: says). It is an app of its own: its checkout is under
// the repos dir, never in the app's checkout. It is never synced by itself:
// a new commit on its branch is drift until a human syncs it. Creating one
// deploys nothing. It keeps running when its source app leaves the config
// (its status says so) and can still be discarded.
//
// Expiry is checked on the poll tick: at expiry the project is taken down
// without volumes, and the checkout and registry entry are removed.

// previewModel is the app a preview runs: the source app's repo and compose
// path and git interval, the preview's branch, host and project, and the
// source's secretEnv only when the preview references it.
func previewModel(src model.App, e preview.Entry) model.App {
	app := model.App{Name: e.Name, Repo: src.Repo, Ref: e.Branch, Path: src.Path, Host: e.Host, Project: e.Project, Interval: src.Interval}
	if e.AppSecret {
		app.SecretEnv = src.SecretEnv
	}
	return app
}

// previewApp is a registry entry as an app for placement, and the reason it
// is blocked ("" when it runs). Callers hold c.mu.
func (c *Controller) previewApp(e preview.Entry) (model.App, string) {
	app := model.App{Name: e.Name, Host: e.Host, Ref: e.Branch, Project: e.Project}
	src := c.cfgApp(e.App)
	switch {
	case src == nil:
		return app, fmt.Sprintf("source app %s is no longer in the config", e.App)
	case c.cfgApp(e.Name) != nil:
		return app, fmt.Sprintf("name %s is now a config app: discard the preview or rename the app", e.Name)
	}
	return previewModel(src.ToModel(), e), ""
}

// isPreview reports whether name is a branch preview.
func (c *Controller) isPreview(name string) bool {
	_, ok := c.previews.Get(name)
	return ok
}

// clock is the time expiry uses.
func (c *Controller) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// previewInfo is a registry entry as the API shows it.
func (c *Controller) previewInfo(e preview.Entry) model.PreviewInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return model.PreviewInfo{
		Name: e.Name, App: e.App, Branch: e.Branch, Host: e.Host, Project: e.Project,
		ExpiresAt: e.ExpiresAt, AppSecret: e.AppSecret, CreatedAt: e.CreatedAt, Synced: e.Synced,
		SourceGone: c.cfgApp(e.App) == nil, Clashes: c.previewClashes[e.Name],
	}
}

// Previews lists the branch previews, by name. It reads the registry only.
func (c *Controller) Previews() []model.PreviewInfo {
	var out []model.PreviewInfo
	for _, e := range c.previews.List() {
		out = append(out, c.previewInfo(e))
	}
	return out
}

// CreatePreview makes a preview of spec.Branch of config app spec.App. The
// branch must exist on the remote and its compose file must load; the name
// must be free as an app, draft or preview and as a compose project on the
// host. The clash check runs now, and its result is returned.
func (c *Controller) CreatePreview(ctx context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	if err := draft.CheckBranch(spec.Branch); err != nil {
		return model.PreviewInfo{}, err
	}
	c.mu.Lock()
	src, ok := c.appLocked(spec.App)
	isDraft := c.draftNames[spec.App]
	c.mu.Unlock()
	if c.isPreview(spec.App) {
		return model.PreviewInfo{}, draft.Invalid("app %q is a preview: preview its config app instead", spec.App)
	}
	if isDraft {
		return model.PreviewInfo{}, draft.Invalid("app %q is a draft: a preview is of a config app", spec.App)
	}
	if !ok {
		return model.PreviewInfo{}, draft.Invalid("app %q: no such app to preview", spec.App)
	}
	start := c.clock()
	name := spec.Name
	if name == "" {
		name = preview.DefaultName(src.Name, spec.Branch)
	}
	if err := draft.CheckName(name); err != nil {
		return model.PreviewInfo{}, err
	}
	host := spec.Host
	if host == "" {
		host = src.Host
	}
	dur, err := preview.ParseExpire(spec.Expire)
	if err != nil {
		return model.PreviewInfo{}, err
	}
	if spec.AppSecret && src.SecretEnv == "" {
		return model.PreviewInfo{}, draft.Invalid("app %s has no secretEnv to reference", src.Name)
	}
	if _, taken := c.appFor(name); taken {
		return model.PreviewInfo{}, draft.Invalid("name %q is already an app, draft or preview", name)
	}
	rt, ok := c.runtimeFor(host)
	if !ok {
		return model.PreviewInfo{}, errUnknownHost(name, host)
	}
	live, err := c.listBounded(ctx, rt, name)
	if err != nil {
		return model.PreviewInfo{}, fmt.Errorf("observe host %s: %w", host, err)
	}
	if len(live) > 0 {
		return model.PreviewInfo{}, draft.Invalid("a compose project %q already runs on host %s", name, host)
	}
	if owner, held := c.claimedBy(host, name); held && owner != name {
		return model.PreviewInfo{}, draft.Invalid("project %s owned by %s on host %s", name, owner, host)
	}

	now := c.clock().UTC().Truncate(time.Second)
	e := preview.Entry{Name: name, App: src.Name, Branch: spec.Branch, Host: host, Project: name,
		AppSecret: spec.AppSecret, CreatedAt: now}
	if dur > 0 {
		e.ExpiresAt = now.Add(dur)
	}
	app := previewModel(src, e)
	e.Checkout = c.git.CheckoutKey(app)
	// The fetch and the compose load are the branch check: a missing branch
	// or compose file refuses the preview.
	proj, _, err := c.git.Load(ctx, app)
	if err != nil {
		return model.PreviewInfo{}, draft.Invalid("branch %q of app %s: %v", spec.Branch, src.Name, scrubSecrets(err.Error(), c.secrets.of(app)))
	}
	cl, err := c.clashesOf(ctx, orc.Deploy{Name: name, Host: host, Project: proj, Override: name})
	if err != nil {
		return model.PreviewInfo{}, fmt.Errorf("clash check: %w", err)
	}

	took := c.took(start)
	c.previewMu.Lock()
	defer c.previewMu.Unlock()
	// The clone took a while: an app may have taken the name or the project. The
	// claim is made here, so that none takes it before the entry is placed.
	if err := c.reserveName(host, name); err != nil {
		return model.PreviewInfo{}, err
	}
	if err := c.previews.Put(e); err != nil {
		c.mu.Lock()
		c.releaseClaimLocked(name)
		c.mu.Unlock()
		return model.PreviewInfo{}, err
	}
	c.mu.Lock()
	c.previewClashes[name] = cl
	c.placeDrafts()
	c.mu.Unlock()
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "preview-create", Result: "ok",
		Summary: "preview of " + src.Name + " at branch " + spec.Branch + ", not synced: nothing deployed yet",
		TookMs:  took, By: model.ByRequest})
	return c.previewInfo(e), nil
}

// SetPreviewExpiry sets when a preview expires from now ("" for none).
func (c *Controller) SetPreviewExpiry(name, expire string) error {
	dur, err := preview.ParseExpire(expire)
	if err != nil {
		return err
	}
	c.previewMu.Lock()
	defer c.previewMu.Unlock()
	e, ok := c.previews.Get(name)
	if !ok {
		return fmt.Errorf("%w %q", preview.ErrNoPreview, name)
	}
	// Its containers may be gone already: a new expiry would not keep it.
	if c.tearingDown(name) {
		return draft.Invalid("preview %s is being removed", name)
	}
	e.ExpiresAt = time.Time{}
	state := "no expiry"
	if dur > 0 {
		e.ExpiresAt = c.clock().Add(dur).UTC().Truncate(time.Second)
		state = "expires " + e.ExpiresAt.Format(time.RFC3339)
	}
	if err := c.previews.Put(e); err != nil {
		return err
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "preview-expiry", Result: "ok", Summary: state, By: model.ByRequest})
	return nil
}

// tearingDown reports whether a discard or an expiry of preview name runs now.
func (c *Controller) tearingDown(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.peekLocked(name).slot
	return s != nil && (s.action == discardAction || s.action == expireAction)
}

// The actions that hold a preview's slot while it is removed.
const (
	discardAction = "discard"
	expireAction  = "preview-expire"
)

// DiscardPreview removes a preview: compose down (volumes kept), then its
// checkout and registry entry. confirm must be the preview's name. A failed
// compose down keeps the preview. A project another app owns is not taken down.
func (c *Controller) DiscardPreview(ctx context.Context, name, confirm string) error {
	if _, ok := c.previews.Get(name); !ok {
		return fmt.Errorf("%w %q", preview.ErrNoPreview, name)
	}
	if confirm != name {
		return draft.Invalid("type the preview name %q to discard it", name)
	}
	took, left, err := c.removePreview(ctx, name, discardAction)
	if err != nil {
		return err
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "preview-discard", Result: "ok",
		Summary: "preview discarded: " + downText(left) + "; checkout and registry entry removed",
		TookMs:  took, By: model.ByRequest})
	return nil
}

// downText says what a discard or an expiry did to the compose project: left is
// the app or draft that owns it, "" when the project was the draft's or preview's own.
func downText(left string) string {
	if left != "" {
		return "its project belongs to " + left + ", whose containers are left alone"
	}
	return "compose down, volumes kept"
}

// removePreview takes a preview's project down without volumes, then removes
// its checkout, registry entry and claim, and places the apps again. Each step
// is retried safely: a failure before the registry entry goes keeps it. action names
// what holds the app's slot; took is how long it held it, 0 when it was busy.
// A project another app owns is not taken down: left is that app. The slot keeps
// passes and other removals off the preview, so previewMu is held only for the
// registry, never over the compose down.
func (c *Controller) removePreview(ctx context.Context, name, action string) (took int64, left string, err error) {
	gone := fmt.Errorf("%w %q", preview.ErrNoPreview, name)
	if !c.isPreview(name) {
		return 0, "", gone
	}
	if !c.begin(name, action, false, true) {
		return 0, "", fmt.Errorf("reconcile in progress for this preview — retry when it finishes")
	}
	defer c.end(name)
	defer func() { took = c.slotTook(name) }()
	ctx, cancel := c.withActionBound(ctx)
	defer cancel()
	c.previewMu.Lock()
	e, ok := c.previews.Get(name) // another removal may have ended just before the slot was taken
	c.previewMu.Unlock()
	if !ok {
		return 0, "", gone
	}
	// The expiry may have been extended between the tick that found it passed and
	// this one. From here on SetPreviewExpiry refuses, as the slot is taken.
	if action == expireAction && !expired(e, c.clock()) {
		return 0, "", errNotExpired
	}
	if left = c.takeProject(e.Host, e.Project, name); left == "" {
		rt, ok := c.runtimeFor(e.Host)
		if !ok {
			return 0, "", errUnknownHost(name, e.Host)
		}
		if err := rt.Down(ctx, e.Project); err != nil {
			return 0, "", fmt.Errorf("compose down %s: %w (the preview is kept)", name, c.gaveUp(ctx, err))
		}
	}
	if err := c.git.Forget(e.Checkout); err != nil {
		return 0, "", err
	}
	// The entry and the claim go under one lock: a create never sees one without
	// the other.
	c.previewMu.Lock()
	defer c.previewMu.Unlock()
	if !c.isPreview(name) {
		return 0, "", gone
	}
	if err := c.previews.Delete(name); err != nil {
		return 0, "", err
	}
	c.mu.Lock()
	delete(c.previewClashes, name)
	delete(c.expiring, name)
	c.releaseClaimLocked(name)
	wasPaused := c.forgetAppLocked(name)
	c.placeDrafts()
	c.mu.Unlock()
	if wasPaused {
		c.saveForgotten(name)
	}
	c.dropStatus(name)
	return 0, left, nil
}

// errNotExpired ends the teardown of a preview that got a new expiry meanwhile.
var errNotExpired = errors.New("the preview has not expired")

func expired(e preview.Entry, now time.Time) bool {
	return !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt)
}

// expireDue starts the teardown of every preview whose expiry has passed. A
// teardown that failed is retried a minute later. A preview whose slot is taken
// waits for a later tick: a pass runs, or a teardown that is not over yet.
func (c *Controller) expireDue(ctx context.Context) {
	now := c.clock()
	var due []string
	c.mu.Lock()
	for _, e := range c.previews.List() {
		if !expired(e, now) {
			continue
		}
		if next, busy := c.expiring[e.Name]; c.peekLocked(e.Name).slot != nil || busy && now.Before(next) {
			continue
		}
		c.expiring[e.Name] = now.Add(time.Minute)
		due = append(due, e.Name)
	}
	c.mu.Unlock()
	for _, name := range due {
		go c.expirePreview(ctx, name)
	}
}

// expirePreview tears an expired preview down and records the outcome. A preview
// that is gone meanwhile was discarded, and one with a new expiry stays: there is
// nothing to record.
func (c *Controller) expirePreview(ctx context.Context, name string) {
	took, left, err := c.removePreview(ctx, name, expireAction)
	if errors.Is(err, preview.ErrNoPreview) {
		return
	}
	if errors.Is(err, errNotExpired) {
		c.mu.Lock()
		delete(c.expiring, name)
		c.mu.Unlock()
		return
	}
	if err != nil {
		c.mu.Lock()
		c.expiring[name] = c.clock().Add(time.Minute) // from its end: it may have run for longer
		c.mu.Unlock()
		c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "preview-expire", Result: "error",
			Summary: "preview expiry failed, retrying: " + err.Error(), TookMs: took, By: model.ByDaemon})
		return
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: "preview-expire", Result: "ok",
		Summary: "preview expired: " + downText(left) + "; checkout and registry entry removed",
		TookMs:  took, By: model.ByDaemon})
}

// previewStatus is a preview's sync state beyond its diff. A sync that applies
// records the branch commit it applied. A later commit on the branch is drift
// (out of sync) until a sync applies it. A refused or failed sync records
// nothing. Callers hold no lock.
func (c *Controller) previewStatus(a model.App, stat *model.AppStatus, doSync bool) {
	// The entry is read and written under previewMu, so an expiry change made
	// meanwhile is not written back over.
	c.previewMu.Lock()
	defer c.previewMu.Unlock()
	e, ok := c.previews.Get(a.Name)
	if !ok || stat.Error != "" || stat.Sync == model.SyncError {
		return
	}
	rev := c.revisionOf(a.Name)
	if rev == "" {
		return
	}
	if doSync && stat.Sync == model.SyncSynced {
		if e.Synced == rev {
			return
		}
		if c.afterPreviewRead != nil {
			c.afterPreviewRead()
		}
		e.Synced = rev
		if err := c.previews.Put(e); err != nil {
			stat.Sync = model.SyncError
			stat.Error = "record synced commit: " + err.Error()
		}
		return
	}
	if stat.Sync == model.SyncSynced && e.Synced != rev {
		stat.Sync = model.SyncOutOfSync
		stat.Warnings = append(stat.Warnings, "branch "+e.Branch+" has new commits: sync to apply them")
	}
}

// vetPreview is the clash check before a preview sync: it records the clashes
// for the API and refuses the sync when one blocks.
func (c *Controller) vetPreview(ctx context.Context, a model.App, proj *model.ComposeProject) error {
	cl, err := c.clashesOf(ctx, orc.Deploy{Name: a.Name, Host: a.Host, Project: proj, Override: a.Project})
	if err != nil {
		return fmt.Errorf("clash check: %w", err)
	}
	c.mu.Lock()
	c.previewClashes[a.Name] = cl
	c.mu.Unlock()
	if msg := blockingClashes(cl, "sync"); msg != "" {
		return fmt.Errorf("sync refused: %s", msg)
	}
	return nil
}
