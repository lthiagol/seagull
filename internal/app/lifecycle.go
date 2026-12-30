package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// Lifecycle runs a manual container lifecycle action (stop, start, pause,
// unpause, restart) over the app's services and refreshes the status
// honestly: the diff and health reflect the new live state, so a stopped
// app shows as drifted (its Start item heals it on the next sync).
//
// Drift policy: stop/pause auto-pause reconciliation for the app (an
// operator is hands-on; autoSync would undo them) — `P` in the TUI resumes.
// start/unpause/restart converge by themselves and never pause. The pause is
// set before the runtime call: a stop cut short, by a time limit or by the end
// of seagull itself, may have stopped something already. It stays when the call
// fails: docker finishes a stop whose client is gone, so containers that still
// run may be about to exit.
func (c *Controller) Lifecycle(ctx context.Context, name, action string) *model.AppStatus {
	switch action {
	case "stop", "start", "pause", "unpause", "restart":
	default:
		return c.actionError(name, action, fmt.Sprintf("unknown lifecycle action %q", action))
	}
	// Same per-app guard as Reconcile: a lifecycle action must never race an
	// in-flight reconcile (an autoSync Up would silently undo a stop).
	if !c.begin(name, action, false, true) {
		return c.actionError(name, action, "reconcile in progress for this app — retry when it finishes")
	}
	defer c.end(name)
	readCtx := ctx // the read after the action has its own bound: the action may use up its time
	ctx, cancel := c.withActionBound(ctx)
	defer cancel()
	fail := func(msg string, observeFailed bool) *model.AppStatus {
		return c.actionErrorObserve(name, action, msg, observeFailed, c.slotTook(name))
	}

	app, found := c.slotApp(name)
	if !found {
		return fail("unknown app", false)
	}
	rt, ok := c.runtimeFor(app.Host)
	if !ok {
		return fail(errUnknownHost(app.Name, app.Host).Error(), false)
	}
	lc, ok := rt.(runtime.Lifecycle)
	if !ok {
		return fail("runtime does not support lifecycle actions", false)
	}

	// Desired state from the checkout on disk: the service list and compose
	// file path the compose CLI needs. No fetch: a stop/start must work
	// while the git remote is down, and must not reset edited tracked files.
	load := c.source.Load
	if el, ok := c.source.(existingLoader); ok {
		load = el.LoadExisting
	}
	proj, path, err := load(ctx, app)
	if err != nil {
		return fail(scrubSecrets(fmt.Sprintf("load desired state: %v", c.gaveUp(ctx, err)), c.secrets.of(app)), false)
	}
	services := make([]string, 0, len(proj.Services))
	for s := range proj.Services {
		services = append(services, s)
	}
	sort.Strings(services)

	// Drift policy: stopping or pausing pauses reconciliation.
	project := orc.EffectiveProject(app, proj)
	holds := action == "stop" || action == "pause"
	wasPaused := c.IsPaused(name)
	unsaved := "" // the warning when the pause, or what is being stopped, could not be saved
	if holds {
		if err := c.setPaused(name, true); err != nil {
			unsaved = fmt.Sprintf("the pause is not saved, a restart of seagull forgets it: %v", err)
		}
	}

	// Before the action, for the same reason. A restart cut short between its
	// stop and its start leaves a stopped container too.
	if action == "stop" || action == "restart" {
		if err := c.markStopped(ctx, rt, name, project); err != nil {
			if unsaved != "" {
				unsaved += "; "
			}
			unsaved += fmt.Sprintf("a sync may not start a container again that ends with code 0: %v", err)
		}
	}

	if err := lcDispatch(ctx, lc, action, app, proj, path, services); err != nil {
		msg := c.gaveUp(ctx, err).Error()
		if holds && !wasPaused && c.IsPaused(name) {
			msg += "; some containers may have stopped, so the app stays paused until you resume it"
		}
		if unsaved != "" {
			msg += "; " + unsaved
		}
		// What runs now is not known, and docker may still be at work: the next
		// checks look, also when paused.
		c.mu.Lock()
		s := c.stateLocked(name)
		s.looked, s.unsettled = false, c.clock().Add(settleTime)
		c.mu.Unlock()
		return fail(scrubSecrets(msg, c.secrets.of(app)), false)
	}

	// Observe honestly after the action.
	live, err := c.listBounded(readCtx, rt, project)
	if err != nil {
		msg := fmt.Sprintf("observe after %s: %v", action, err)
		if unsaved != "" {
			msg += "; " + unsaved
		}
		return fail(scrubSecrets(msg, c.secrets.of(app)), true)
	}
	// Unreadable records say nothing about what finished: the next pass reports them.
	if records, err := c.applied.LoadApplied(name); err == nil {
		orc.MarkFinished(proj, live, records)
	}
	diff := orc.Diff(project, proj, live, filepath.Dir(path))

	stat := &model.AppStatus{
		App:      app.Name,
		Host:     app.Host,
		AutoSync: app.AutoSync,
		Sync:     model.SyncSynced,
		Health:   orc.HealthOf(proj, live),
		Diff:     diff,
		Desired:  proj,
		Live:     live,
		LastSync: time.Now(),
		Paused:   c.IsPaused(name),
	}
	if !diff.Empty() {
		stat.Sync = model.SyncOutOfSync
	}
	// A lifecycle action reads no new revision: the last pass's stays.
	if prev, ok := c.Store.Get(name); ok {
		stat.Revision = prev.Revision
	}
	summary := fmt.Sprintf("%s %s — %d pending change(s)", action, strings.Join(services, ","), len(diff.Items))
	if unsaved != "" {
		stat.Warnings = append(stat.Warnings, unsaved)
		summary += "; " + unsaved
	}
	scrubStatus(stat, c.secrets.of(app))
	c.storeStatus(stat)
	c.appendEventHealth(model.Event{
		Time:    time.Now(),
		App:     name,
		Action:  action,
		Result:  "ok",
		Summary: summary,
		TookMs:  c.slotTook(name),
		By:      model.ByRequest,
	}, stat.Health)
	return stat
}

// markStopped records what runs now as stopped by seagull (orc.MarkStopped). When
// docker cannot be read, what the last pass saw running is the best there is.
func (c *Controller) markStopped(ctx context.Context, rt runtime.Runtime, name, project string) error {
	live, err := c.listBounded(ctx, rt, project)
	if err != nil {
		st, ok := c.Store.Get(name)
		if !ok || len(st.Live) == 0 {
			return err
		}
		live = st.Live
	}
	return orc.MarkStopped(c.applied, name, live)
}

func lcDispatch(ctx context.Context, lc runtime.Lifecycle, action string, app model.App, proj *model.ComposeProject, path string, services []string) error {
	switch action {
	case "stop":
		return lc.Stop(ctx, app, proj, path, services)
	case "start":
		return lc.Start(ctx, app, proj, path, services)
	case "pause":
		return lc.Pause(ctx, app, proj, path, services)
	case "unpause":
		return lc.Unpause(ctx, app, proj, path, services)
	case "restart":
		return lc.Restart(ctx, app, proj, path, services)
	}
	return fmt.Errorf("unknown lifecycle action %q", action)
}

// actionError records an action that was refused before it took the app's slot.
func (c *Controller) actionError(name, action, msg string) *model.AppStatus {
	return c.actionErrorObserve(name, action, msg, false, 0)
}

// actionErrorObserve is actionError for an action that ran for took ms and whose
// failure may be the runtime's: observeFailed marks the status so HostPills
// counts the host unreachable.
func (c *Controller) actionErrorObserve(name, action, msg string, observeFailed bool, took int64) *model.AppStatus {
	// Lifecycle masks with the app it ran for (a reload may drop the app
	// mid-action); this catches the rest.
	if app, ok := c.appFor(name); ok {
		msg = scrubSecrets(msg, c.secrets.of(app))
	}
	stat := &model.AppStatus{App: name, Sync: model.SyncError, Error: msg, ObserveFailed: observeFailed, LastSync: time.Now()}
	if st, ok := c.Store.Get(name); ok {
		// The action failed: the app's operational state is unknown-ish, so
		// surface SyncError instead of the stale (possibly green) status.
		st.Sync = model.SyncError
		st.Error = msg
		st.ObserveFailed = observeFailed
		st.Paused = c.IsPaused(name)
		st.LastSync = time.Now()
		c.storeStatus(st)
		stat = st
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: action, Result: string(model.SyncError), Summary: msg,
		TookMs: took, By: model.ByRequest})
	return stat
}

// defaultActionTimeout bounds manual docker work that changes something: a
// lifecycle action, or the compose down of a discard or an expiry. It holds the
// app's slot, and a host that hangs would hold it until seagull restarts. It is
// longer than a check has, for containers with a long stop_grace_period; it pulls
// nothing, so it needs less than an apply.
const defaultActionTimeout = 10 * time.Minute

// errActionLimit is the cause of a ctx that withActionBound ended.
var errActionLimit = errors.New("action time limit")

func (c *Controller) actionBound() time.Duration {
	if c.actionTimeout > 0 {
		return c.actionTimeout
	}
	return defaultActionTimeout
}

// withActionBound bounds the docker work of a manual action, from where it
// takes the app's slot.
func (c *Controller) withActionBound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, c.actionBound(), errActionLimit)
}

// gaveUp says in plain words that err came from the time limit of ctx (see
// withActionBound): the error itself is only a killed command or an ended
// context. Any other error is returned as it is.
func (c *Controller) gaveUp(ctx context.Context, err error) error {
	if !errors.Is(context.Cause(ctx), errActionLimit) {
		return err
	}
	return fmt.Errorf("gave up after %s: %w", limitText(c.actionBound()), err)
}

func limitText(d time.Duration) string {
	if m := d / time.Minute; m > 1 {
		return fmt.Sprintf("%d minutes", m)
	}
	return d.String()
}
