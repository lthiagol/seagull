package app

import (
	"maps"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// The first wait after a failed apply, and the longest one.
const (
	firstRetry = time.Minute
	maxRetry   = 30 * time.Minute
)

// failedApply is an app's applies since the last one that worked, when they
// failed. Each try pulls every image of the app, so what failed is tried again
// after a wait that doubles. It is kept in memory only: a start of seagull tries
// at once.
type failedApply struct {
	desired string // the desired state that failed (see applyTries.wait)
	// tried is each pending set that failed for it. A set holds the live state, so
	// a container that crashes and starts gives several, in turn: none is new twice.
	tried map[string]bool
	count int       // how many times in a row an apply failed
	next  time.Time // when the next poll may try it
	err   string    // the last error, masked
}

// retryDelay is the wait after the count-th failure: 1, 2, 4 ... 30 minutes.
func retryDelay(count int) time.Duration {
	d := firstRetry
	for ; count > 1 && d < maxRetry; count-- {
		d *= 2
	}
	return min(d, maxRetry)
}

// text is the status error while the apply waits. It names a time, not how long
// is left, so it is the same at every check; and with seconds, as errorKey masks
// only such a time: the same failure at the next try is then no news.
func (f failedApply) text() string {
	return strings.TrimSpace(f.err) + "; next try at " + f.next.Format("15:04:05 MST")
}

// applyTries decides for one pass whether it may apply.
type applyTries struct {
	last     failedApply // the app's failed applies when the pass began
	autoSync bool
	manual   bool // a manual sync: it does not wait
	polls    bool // an automatic sync: it applies once the wait is over
	now      func() time.Time
	revision func() string // the commit the pass loaded
	gitDown  func() bool   // the pass shows the last checkout and applies nothing
	observed bool          // the pass got as far as wait
	pending  string        // what the pass has to apply
	desired  string        // the state it has to reach
	waiting  bool          // it failed before, and this pass leaves it
}

func (c *Controller) newApplyTries(a model.App, doSync, poll bool) *applyTries {
	c.mu.Lock()
	defer c.mu.Unlock()
	var last failedApply
	if f := c.peekLocked(a.Name).failed; f != nil {
		last = *f
	}
	return &applyTries{last: last, autoSync: a.AutoSync, manual: doSync && !poll, polls: doSync && poll, now: c.clock}
}

// wait is the Reconciler.Wait of the pass. A pass that applies nothing anyway (a
// check, or any while git is down) waits too, so that it shows the failure like
// the polls around it.
func (t *applyTries) wait(pending, desired string) bool {
	t.observed, t.pending, t.desired = true, pending, desired+"\x00"+t.revision()
	due := (t.manual || t.polls && !t.now().Before(t.last.next)) && !t.gitDown()
	t.waiting = t.autoSync && !due && t.desired == t.last.desired && t.last.tried[pending]
	return t.waiting
}

// settleTries keeps the app's failed applies in step with a pass. A failed apply
// is booked, and the status says when the next try is. The entry goes when an
// apply worked, when another state is desired, or when nothing was pending for
// long: a container that crashes and starts leaves nothing pending between two
// failures. A pass that failed before it could tell leaves it.
func (c *Controller) settleTries(a model.App, t *applyTries, rec *orc.Reconciler, stat *model.AppStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.stateLocked(a.Name)
	cur, ok := c.appLocked(a.Name)
	if !ok || cur != a || !cur.AutoSync || s.paused {
		// No poll applies it, or it changed during the pass: the next one tries at once.
		s.failed = nil
		if t.waiting {
			stat.Error = t.last.err
		}
		return
	}
	switch {
	case rec != nil && rec.ApplyFailed:
		f := &failedApply{desired: t.desired, tried: map[string]bool{}, count: 1, err: stat.Error}
		if t.desired == t.last.desired {
			f.count = t.last.count + 1
			maps.Copy(f.tried, t.last.tried)
		}
		f.tried[t.pending] = true
		f.next = c.clock().Add(retryDelay(f.count))
		s.failed = f
		stat.Error = f.text()
	case t.observed && (t.desired != t.last.desired || len(stat.Applied) > 0 ||
		stat.Diff.Empty() && c.clock().After(t.last.next.Add(maxRetry))):
		s.failed = nil
	}
}
