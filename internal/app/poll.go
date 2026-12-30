package app

import (
	"context"
	"hash/fnv"
	"time"

	"github.com/lthiagol/seagull/internal/gitlocal"
	"github.com/lthiagol/seagull/internal/model"
)

// DefaultInterval is the git interval of an app when neither the app nor the
// config sets one.
const DefaultInterval = 30 * time.Minute

// CheckInterval is how often a polled app's containers are checked against its
// last fetched commit. An app with a shorter git interval is checked at that.
const CheckInterval = 30 * time.Second

// pollLimit is how many poll passes run at once across all apps. At start
// every app is due, and each pass clones or fetches: unbounded, a host with
// many apps keeps as many git processes and threads, and one git outage makes
// them all hang together. Manual passes never take a slot.
const pollLimit = 4

// pollHostLimit is how many of them the apps of one host may hold. A host that
// hangs keeps each pass until its time limit: it must leave slots to the others.
// With one host there are no others, and it may have them all.
const pollHostLimit = max(1, pollLimit/2)

// takePollSlot waits for one of the app's host's slots, then for one of the
// pollLimit poll slots, so that an app that waits for its host keeps no slot from
// the others. Both are given in the order they were asked for; a reload makes all
// that wait ask again, as it may have moved their app or changed the limit. host is
// what releasePollSlot needs; false means ctx ended first, and no slot is held.
func (c *Controller) takePollSlot(ctx context.Context, name string) (host chan struct{}, ok bool) {
	for {
		// Read before the host's slots, so that no reload in between is missed.
		c.mu.Lock()
		moved := c.pollMoved
		c.mu.Unlock()
		host = c.hostSlots(name)
		select {
		case host <- struct{}{}:
		case <-moved:
			continue
		case <-ctx.Done():
			return nil, false
		}
		select {
		case c.pollSem <- struct{}{}:
		case <-moved:
			<-host
			continue
		case <-ctx.Done():
			<-host
			return nil, false
		}
		if host == c.hostSlots(name) {
			return host, true
		}
		// A reload moved the app just now: its pass runs on the new host.
		c.releasePollSlot(host)
	}
}

func (c *Controller) releasePollSlot(host chan struct{}) {
	<-c.pollSem
	<-host
}

// hostSlots is the poll slots of the host the app is on now.
func (c *Controller) hostSlots(name string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, _ := c.appLocked(name) // an app that is gone has the slots of host ""
	limit := pollHostLimit
	if len(c.runtimes) < 2 {
		limit = pollLimit
	}
	// A reload can change the limit: the passes that run give back the old slots.
	if cap(c.pollHosts[a.Host]) != limit {
		c.pollHosts[a.Host] = make(chan struct{}, limit)
	}
	return c.pollHosts[a.Host]
}

// clearPollQueued ends an app's booked poll (see pollDue).
func (c *Controller) clearPollQueued(name string) {
	c.mu.Lock()
	if s := c.states[name]; s != nil {
		s.pollQueued = false
		// While a slot is held, end does it: a discard has its app out of c.apps for
		// a moment, and the app that takes the name up keeps its pause.
		if s.slot == nil {
			c.forgetIfGoneLocked(name)
		}
	}
	c.mu.Unlock()
}

// pollDue reports whether the app's poll is due, and books the next one. An app
// with no clock (new at start or by reload, or cleared by a triggered pass) is
// due now, and its next poll falls at its offset (see pollOffset). Later polls
// advance by the check period: CheckInterval, or a shorter git interval.
// Whether that pass also fetches is bookFetch's decision.
//
// An app whose poll is still waiting for a slot or running is not due: at most
// one poll per app waits or runs, so a slow host cannot pile up waiters.
func (c *Controller) pollDue(a model.App) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	interval := min(CheckInterval, c.gitIntervalLocked(a))
	// One poll per app, waiting or running; and none booked while the app's
	// own pass runs: a poll would only queue a replay, which runs without a
	// poll slot, so replays could chain past the limit. The app polls on the
	// first tick after its pass ends.
	s := c.stateLocked(a.Name)
	if s.pollQueued || s.slot != nil {
		return false
	}
	if s.pollAt.IsZero() {
		next := pollOffset(a, interval)
		// An offset under a tick would find the app due again on the next tick,
		// next to this pass: one interval later instead.
		if next < time.Second {
			next += interval
		}
		// The clock is the last poll's start, so back-date it to put the next
		// poll at next.
		s.pollAt = time.Now().Add(next - interval)
		s.pollQueued = true
		return true
	}
	if time.Since(s.pollAt) < interval {
		return false
	}
	s.pollAt = time.Now()
	s.pollQueued = true
	return true
}

// gitIntervalLocked is the app's git interval: its own, else the config's, else
// the default. Callers hold c.mu.
func (c *Controller) gitIntervalLocked(a model.App) time.Duration {
	switch {
	case a.Interval > 0:
		return a.Interval
	case c.interval > 0:
		return c.interval
	}
	return DefaultInterval
}

// bookFetch reports whether this pass of the app fetches, and books the fetch.
// The caller holds the app's in-flight slot and is about to load. A manual pass
// fetches, and so does an app with no fetch clock; a poll otherwise fetches
// once the git interval has passed. The fetch is booked here, not after the
// load, so that a reload which drops the clock mid-pass wins.
func (c *Controller) bookFetch(a model.App, poll bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.stateLocked(a.Name)
	// A reload since the pass read its settings dropped the clock for the new
	// ones: this pass books nothing in their place.
	if cur, ok := c.appLocked(a.Name); !ok || cur != a {
		s.fetchAt = time.Time{}
		return true
	}
	interval := c.gitIntervalLocked(a)
	if s.fetchAt.IsZero() {
		// As in pollDue: the next fetch falls at the app's offset, so apps
		// started together do not all fetch in the same minute forever.
		next := pollOffset(a, interval)
		if next < CheckInterval {
			next += interval
		}
		s.fetchAt = time.Now().Add(next - interval)
		return true
	}
	// Half a check of tolerance: a check that is due a moment before the
	// interval ends must not push the fetch a whole check later.
	if poll && interval > CheckInterval && !fetchIsLocal(a) && time.Since(s.fetchAt)+CheckInterval/2 < interval {
		return false
	}
	s.fetchAt = time.Now()
	return true
}

// fetchIsLocal reports an app that every check fetches: its repo is a path on
// this machine (a draft's store is), so a fetch costs no network, and it sets
// no interval of its own.
func fetchIsLocal(a model.App) bool {
	if a.Interval > 0 {
		return false
	}
	_, ok := gitlocal.RepoDir(a.Repo, "")
	return ok
}

// pollOffset is the app's stable place inside an interval. Apps seeded
// together would otherwise poll in the same tick forever. FNV is unseeded, so
// an app gets the same offset on every run.
func pollOffset(a model.App, interval time.Duration) time.Duration {
	h := fnv.New64a()
	h.Write([]byte(a.Host))
	h.Write([]byte{0})
	h.Write([]byte(a.Name))
	return time.Duration(h.Sum64() % uint64(interval))
}

// Start runs the poll loop until ctx is cancelled: apps whose check is due
// are reconciled (autoSync apps apply, others diff-only), and the
// orphan scan runs on start and every minute so sidebar alerts stay fresh.
func (c *Controller) Start(ctx context.Context) {
	c.mu.Lock()
	c.rootCtx = ctx
	c.mu.Unlock()
	tick := time.NewTicker(time.Second)
	scan := time.NewTicker(orphanScanEvery)
	defer tick.Stop()
	defer scan.Stop()
	go c.scanOrphans(ctx)
	go c.updateLoop(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-scan.C:
			go c.scanOrphans(ctx)
		case <-tick.C:
			c.expireDue(ctx)
			c.dispatchPolls(ctx)
		}
	}
}

// dispatchPolls starts a poll for each app that is due (see pollDue).
func (c *Controller) dispatchPolls(ctx context.Context) {
	for _, a := range c.appList() {
		if !c.pollDue(a) {
			continue
		}
		go c.reconcile(ctx, a.Name, a.AutoSync, true)
	}
}
