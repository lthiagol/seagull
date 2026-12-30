package app

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// slot is what holds an app's in-flight slot: when it took it, the action, and the
// key of the checkout it uses ("" when none, see slotApp).
type slot struct {
	start    time.Time
	action   string
	checkout string
}

// took is the time since start in ms, for Event.TookMs: at least 1, as 0 means
// not known. time.Time keeps the monotonic clock, so a changed wall clock does
// not count.
func (c *Controller) took(start time.Time) int64 {
	return max(1, c.clock().Sub(start).Milliseconds())
}

// slotTook is how long the holder of the app's slot has run, 0 when none holds it.
func (c *Controller) slotTook(name string) int64 {
	c.mu.Lock()
	s := c.peekLocked(name).slot
	c.mu.Unlock()
	if s == nil {
		return 0
	}
	return c.took(s.start)
}

// begin takes the per-app in-flight slot for action; false means a pass is already
// running (queueSyncIfBusy records a pending sync so end() re-runs it, as a
// manual pass when manual is set). end releases the slot and runs a queued
// sync if one was requested while the slot was held. Both notify
// subscribers: the in-flight flag is part of what the TUI shows.
func (c *Controller) begin(name, action string, queueSyncIfBusy, manual bool) bool {
	c.mu.Lock()
	s := c.stateLocked(name)
	if s.slot != nil {
		if queueSyncIfBusy {
			queued := syncAuto
			if manual {
				queued = syncByHand
			}
			s.pending = max(s.pending, queued)
		}
		c.mu.Unlock()
		return false
	}
	s.slot = &slot{start: c.clock(), action: action}
	c.mu.Unlock()
	c.Store.Notify()
	return true
}

func (c *Controller) end(name string) {
	c.mu.Lock()
	s := c.stateLocked(name)
	queued, held := s.pending, s.pollHeld
	s.pending, s.pollHeld = syncNone, nil
	if queued == syncNone {
		s.slot = nil
		c.forgetIfGoneLocked(name)
		c.mu.Unlock()
		if held != nil {
			c.releasePollSlot(held)
		}
		c.Store.Notify()
		return
	}
	// A sync is queued: the slot passes straight to it, so the app is
	// never idle between the two passes and no other caller takes the slot
	// in between. A poll slot is released here, not handed over: a queued
	// replay never takes a poll slot (queuedPass).
	ctx := c.rootCtx
	s.slot = &slot{start: c.clock(), action: "sync"}
	c.mu.Unlock()
	if held != nil {
		c.releasePollSlot(held)
	}
	c.Store.Notify()
	go c.queuedPass(ctx, name, queued == syncByHand)
}

// queuedPass runs a queued sync with the slot already held, and releases it
// through end (so a sync queued meanwhile still runs).
func (c *Controller) queuedPass(ctx context.Context, name string, manual bool) {
	defer c.end(name)
	c.mu.Lock()
	if s := c.stateLocked(name); s.paused {
		// Paused means no reconciliation: drop the queued sync, and anything
		// queued since, so the slot is not handed back to itself forever.
		s.pending = syncNone
		c.mu.Unlock()
		return
	}
	// A queued autoSync pass syncs only if the app still asks for it: a
	// reload in between may have removed it or turned autoSync off. A queued
	// manual sync always runs.
	if !manual {
		a, ok := c.appLocked(name)
		if !ok || !a.AutoSync {
			c.mu.Unlock()
			return
		}
	}
	c.mu.Unlock()
	// No poll slot here, even for an autoSync replay: it is one per app already
	// (see pollQueued), and a manual sync queued behind it must not wait for a
	// slot that polls hold.
	c.pass(ctx, name, true, !manual)
}

// Reconcile runs one manual pass for an app (check, or sync when doSync is
// set). Every manual pass is recorded in the store's event history. Passes
// for the same app are serialized: a request while one is running is dropped
// — unless it asks for a sync, which is queued and runs when the current pass
// finishes (so a manual sync during an autoSync poll is never lost).
// Reconcile skips apps whose reconciliation is paused (manual operations
// window) and returns nil when the request was dropped/queued. A paused app with
// no good look yet is still checked, never synced (see needsLook): without a
// status nobody would see what it is.
func (c *Controller) Reconcile(ctx context.Context, name string, doSync bool) *model.AppStatus {
	return c.reconcile(ctx, name, doSync, false)
}

// reconcile is Reconcile for both manual passes and the periodic poll. A poll
// records its event only when passChanged says it found something.
func (c *Controller) reconcile(ctx context.Context, name string, doSync, poll bool) *model.AppStatus {
	if poll {
		// The poll pollDue booked is over when this returns, on every path: a
		// slot wait cut short by ctx, a busy or paused app, or a finished pass.
		defer c.clearPollQueued(name)
	}
	// A poll waits for a poll slot before it takes the app's in-flight slot,
	// so a poll waiting its turn is not InFlight: it is not running yet. Manual
	// passes take no slot and never wait behind polls.
	var slots chan struct{}
	if poll {
		var ok bool
		if slots, ok = c.takePollSlot(ctx, name); !ok {
			return nil
		}
	}
	c.mu.Lock()
	paused := c.peekLocked(name).paused
	c.mu.Unlock()
	if paused && (poll || !doSync) && c.needsLook(name) {
		paused, doSync = false, false
	}
	if paused || !c.begin(name, passAction(doSync), doSync, !poll) {
		if poll {
			c.releasePollSlot(slots)
		} else {
			// A manual check is dropped, but not what it asked for: the pass that
			// runs may not fetch, so the next check does.
			c.mu.Lock()
			if s := c.states[name]; s != nil {
				s.fetchAt = time.Time{}
			}
			c.mu.Unlock()
		}
		return nil
	}
	if poll {
		c.mu.Lock()
		c.stateLocked(name).pollHeld = slots
		c.mu.Unlock()
	}
	defer c.end(name)
	return c.pass(ctx, name, doSync, poll)
}

// passAction is the action a pass's event names.
func passAction(doSync bool) string {
	if doSync {
		return "sync"
	}
	return "check"
}

// pass is one reconcile pass; the caller holds the app's in-flight slot.
func (c *Controller) pass(ctx context.Context, name string, doSync, poll bool) *model.AppStatus {
	c.mu.Lock()
	blockedMsg := c.blocked[name]
	// A manual sync always applies; other passes (a queued autoSync one too)
	// hold a set that an earlier apply left unchanged. Read under the slot,
	// so the hold the previous pass set is seen.
	hold := ""
	if !(doSync && !poll) {
		hold = c.peekLocked(name).notConverged
	}
	c.mu.Unlock()

	a, ok := c.slotApp(name)
	if !ok {
		// Unknown app: an explicit error status (not nil, which the TUI reads as
		// "busy/queued").
		return &model.AppStatus{App: name, Sync: model.SyncError, Error: "unknown app"}
	}
	passCtx, applies, cancel := c.withPassBound(ctx)
	defer cancel()
	// An app on a host the config no longer has fails until fixed (see ReloadBy).
	err := errUnknownHost(a.Name, a.Host)
	var stat *model.AppStatus
	var rec *orc.Reconciler
	var src *passSource
	var fellBack string  // the fallback warning when git was unreachable
	var unreachable bool // the pass's load failed because git was unreachable
	tries := c.newApplyTries(a, doSync, poll)
	if blockedMsg != "" {
		// A draft's name taken by a config app that does not run it: nothing is
		// reconciled under that name, and the containers are left alone.
		stat, err = &model.AppStatus{App: a.Name, Host: a.Host, Sync: model.SyncError, Error: blockedMsg}, nil
	} else if c.unsealed(a.Name) {
		stat, err = unsealedStatus(a), nil
	} else if rt, ok := c.runtimeFor(a.Host); ok {
		src = &passSource{Source: c.source, fetch: c.bookFetch(a, poll)}
		rec = &orc.Reconciler{Source: src, Runtime: rt, BindState: c.bindState, Applied: c.applied, StateDir: c.stateDir, Hold: hold}
		rec.Fallback = c.fallback(&fellBack, &unreachable)
		if c.isPreview(a.Name) {
			rec.Vet = func(ctx context.Context, proj *model.ComposeProject) error {
				return c.vetPreview(ctx, a, proj)
			}
		}
		tries.revision = func() string { return c.revisionOf(a.Name) }
		tries.gitDown = func() bool { return unreachable }
		rec.Wait = func(pending, desired string) bool {
			// The host has answered: what is left of a sync is its apply.
			if doSync {
				applies()
			}
			return tries.wait(pending, desired)
		}
		stat, err = rec.Reconcile(passCtx, a, doSync)
		if src.failed {
			// Whatever failed, a push or the network coming back may fix it:
			// the next check fetches again.
			c.mu.Lock()
			c.stateLocked(a.Name).fetchAt = time.Time{}
			c.mu.Unlock()
		}
	}
	if err != nil {
		stat = &model.AppStatus{App: a.Name, Host: a.Host, Sync: model.SyncError, Error: err.Error()}
	}
	var limit passLimit
	if stat.Error != "" && errors.As(context.Cause(passCtx), &limit) {
		stat.Error = limit.Error() + ": " + stat.Error
	}
	if tries.waiting {
		stat.Sync, stat.Error = model.SyncError, tries.last.text()
	}
	scrubStatus(stat, c.secrets.of(a))
	c.settleTries(a, tries, rec, stat)
	if c.isPreview(a.Name) {
		c.previewStatus(a, stat, doSync)
	}
	stat.AutoSync = a.AutoSync
	c.settleHold(a.Name, hold, rec)
	// A P pressed mid-pass must survive the status write.
	stat.Paused = c.IsPaused(a.Name)
	prev, seen := c.Store.Get(a.Name)
	// rev is the last revision a load read: a pass that failed may not have
	// loaded this one, so its event names none. The status of a failed pass
	// names the revision the containers still run, which is the last one a
	// pass ended Synced on: a check that found the new revision OutOfSync
	// deployed nothing.
	rev := c.revisionOf(a.Name)
	evRev := rev
	if stat.Error != "" {
		evRev = ""
	}
	stat.Revision = evRev
	c.mu.Lock()
	s := c.stateLocked(a.Name)
	// Only for the app as this pass ran it: a reload that moved or removed it
	// mid-pass has already dropped its revision.
	if cur, ok := c.appLocked(a.Name); ok && sameSource(cur, a) && stat.Error == "" && stat.Sync == model.SyncSynced && rev != "" {
		s.goodRev = rev
	}
	if stat.Error != "" {
		stat.Revision = s.goodRev
	}
	// A pass that fell back to the old checkout did not read git, and the
	// health is known once docker answered.
	if cur, ok := c.appLocked(a.Name); ok && sameSource(cur, a) {
		s.looked = src != nil && !src.failed && stat.Health != "" && stat.Health != model.HealthUnknown
	}
	c.mu.Unlock()
	// Error statuses come back without a time; the pass still ran now.
	if stat.LastSync.IsZero() {
		stat.LastSync = time.Now()
	}
	c.storeStatus(stat)
	changed := passChanged(prev, seen, stat)
	c.mu.Lock()
	muted := c.peekLocked(a.Name).muted
	c.mu.Unlock()
	if muted && !stat.Paused {
		c.tracker.forget(a.Name)
	}
	evs := c.tracker.observe(stat, rev, changed || muted && !stat.Paused)
	if stat.Paused {
		// Someone may have stopped it: that its containers are down is no news
		// now. If they still are after the resume, it is.
		all := len(evs)
		evs = slices.DeleteFunc(evs, func(e notify.Event) bool { return e.Kind == notify.Drift || e.Degraded })
		muted = muted || len(evs) < all
	} else {
		muted = false
	}
	c.mu.Lock()
	c.stateLocked(a.Name).muted = muted
	c.mu.Unlock()
	c.notify(evs)
	// A pass from the last fetched commit says nothing about the git host.
	if src != nil && src.fetched {
		c.noteGit(a, unreachable, fellBack)
	}
	if !poll || changed {
		ev := model.Event{
			Time:     c.clock(),
			App:      a.Name,
			Action:   passAction(doSync),
			Result:   string(stat.Sync),
			Revision: evRev,
			Summary:  eventSummary(stat, evRev),
			TookMs:   c.slotTook(name),
			By:       model.ByRequest,
		}
		if poll {
			ev.By = model.ByDaemon
		}
		if doSync {
			ev.Changes, ev.ChangesMore = capChanges(stat.Applied)
		}
		if deployed(ev) {
			c.mu.Lock()
			// As for goodRev: not for an app that moved or left mid-pass.
			if cur, ok := c.appLocked(a.Name); ok && sameSource(cur, a) {
				c.stateLocked(a.Name).lastDeploy = ev.Time
			}
			c.mu.Unlock()
		}
		c.appendEventHealth(ev, stat.Health)
	}
	c.noteHosts()
	return stat
}

// settleHold keeps the per-app hold in step with a pass. A sync pass whose
// apply left the pending set unchanged sets it; a pass that held the same key
// keeps it; any other pass (the set or the desired state changed, it
// converged, or it had no desired state) drops it, so the next automatic pass
// applies again.
func (c *Controller) settleHold(name, hold string, rec *orc.Reconciler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case rec != nil && rec.NotConverged != "":
		c.stateLocked(name).notConverged = rec.NotConverged
	case rec != nil && hold != "" && rec.Key == hold:
	default:
		c.stateLocked(name).notConverged = ""
	}
}

// The time a pass has. A check, and all a sync does before it applies (load,
// observe), needs a git server and a docker host that answer. An apply pulls
// images, which takes long on a slow link; its limit counts from the pass's start.
const (
	defaultCheckTimeout = 5 * time.Minute
	defaultApplyTimeout = 30 * time.Minute
)

// passLimit is the cause of a pass's ctx that its time limit ended.
type passLimit time.Duration

func (l passLimit) Error() string { return "gave up after " + limitText(time.Duration(l)) }

// withPassBound bounds a pass: to the check limit, and from the call of applies
// on to the apply limit.
func (c *Controller) withPassBound(ctx context.Context) (bounded context.Context, applies func(), cancel context.CancelFunc) {
	check, apply := cmp.Or(c.checkTimeout, defaultCheckTimeout), cmp.Or(c.applyTimeout, defaultApplyTimeout)
	ctx, cancelApply := context.WithTimeoutCause(ctx, apply, passLimit(apply))
	ctx, cancelCheck := context.WithCancelCause(ctx)
	timer := time.AfterFunc(check, func() { cancelCheck(passLimit(check)) })
	return ctx, func() { timer.Stop() }, func() {
		timer.Stop()
		cancelCheck(nil)
		cancelApply()
	}
}
