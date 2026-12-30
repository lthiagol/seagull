package app

import (
	"slices"
	"strings"
	stdsync "sync"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
)

// Notifier receives the events of the reconcile passes. Notify must not
// block.
type Notifier interface {
	Notify(notify.Event)
}

// WithNotifier sends the controller's events to n.
func WithNotifier(n Notifier) Option {
	return func(c *Controller) {
		c.notifier = n
	}
}

// notifyState is what the tracker keeps per app between passes.
type notifyState struct {
	rev       string // git revision of the last pass
	syncedRev string // git revision of the last pass that ended Synced
	drift     string // pending set of the open drift episode; "" when none
	failure   string // key of the open failure; "" when none
}

// tracker turns pass results into events. Only a pass that found something
// new (passChanged) raises an event, and each condition raises one event:
//
//   - drift: OutOfSync at the revision of the previous pass, or with no
//     previous revision (the first pass after start), once per pending set (a
//     new set, or Synced in between, notifies again).
//   - healed: a pass applied changes at the revision last synced, so the
//     sync fixed live drift. A git-driven deploy (new revision) does not.
//   - failed: a new failure key (error text or degraded health). Recovery
//     raises nothing.
//
// Every pass still moves the state, so revisions stay current.
type tracker struct {
	mu   stdsync.Mutex
	apps map[string]*notifyState
}

func newTracker() *tracker {
	return &tracker{apps: map[string]*notifyState{}}
}

// forget drops an app's pass history, so a name that comes back starts afresh.
func (t *tracker) forget(app string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.apps, app)
}

// observe records one pass. rev is the git revision the pass read ("" when
// unknown); changed is whether the pass found something new.
func (t *tracker) observe(stat *model.AppStatus, rev string, changed bool) []notify.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.apps[stat.App]
	if st == nil {
		st = &notifyState{}
		t.apps[stat.App] = st
	}
	event := func(k notify.Kind) notify.Event {
		return notify.Event{Kind: k, App: stat.App, Host: stat.Host, Summary: eventSummary(stat, rev)}
	}
	var evs []notify.Event

	failure := failureKey(stat)
	if changed && failure != "" && failure != st.failure {
		ev := event(notify.Failed)
		ev.Degraded = stat.Sync != model.SyncError
		switch {
		case ev.Degraded:
			ev.Summary = "containers degraded"
		case stat.Error != "":
			ev.Summary, ev.Warnings = stat.Error, slices.Clone(stat.Warnings)
		}
		evs = append(evs, ev)
	}
	st.failure = failure

	if changed && len(stat.Applied) > 0 && rev != "" && rev == st.syncedRev {
		ev := event(notify.Healed)
		for _, ch := range stat.Applied {
			ev.Changes = append(ev.Changes, ch.Service+" · "+ch.Field)
		}
		evs = append(evs, ev)
	}

	switch stat.Sync {
	case model.SyncSynced:
		st.drift = ""
	case model.SyncOutOfSync:
		// A pass without a revision cannot place the drift yet: the first pass
		// with one decides, and records the episode.
		if key := pendingKey(stat); rev != "" && key != st.drift {
			// No previous revision (the first pass after start, or one that
			// failed to read) counts as the start of the episode.
			if changed && (st.rev == "" || rev == st.rev) {
				ev := event(notify.Drift)
				ev.Changes = pendingNames(stat)
				evs = append(evs, ev)
			}
			st.drift = key
		}
	}

	if stat.Sync == model.SyncSynced && rev != "" {
		st.syncedRev = rev
	}
	st.rev = rev
	return evs
}

// failureKey names what is failing: a sync error text (masked as errorKey
// masks it) and degraded health. "" when nothing fails.
func failureKey(st *model.AppStatus) string {
	var parts []string
	if st.Sync == model.SyncError {
		parts = append(parts, "error "+errorKey(st.Error))
	}
	if st.Health == model.HealthDegraded {
		parts = append(parts, "degraded")
	}
	return strings.Join(parts, "; ")
}

// pendingNames lists the pending changes as "service · field". Items without
// field changes name their lifecycle action.
func pendingNames(st *model.AppStatus) []string {
	if st.Diff == nil {
		return nil
	}
	var out []string
	for _, it := range st.Diff.Items {
		if len(it.Changes) == 0 {
			out = append(out, it.Service+" · "+lifecycleWord(it.Type))
			continue
		}
		for _, ch := range it.Changes {
			if ch.Field == model.FieldBindEdited {
				// Drift nobody committed: name the file.
				out = append(out, it.Service+" · "+strings.Join(ch.Keys, ", ")+" edited on disk")
				continue
			}
			out = append(out, it.Service+" · "+ch.Field)
		}
	}
	return out
}

// lifecycleWord is the name of a pending item that carries no field changes.
func lifecycleWord(t model.DiffType) string {
	switch t {
	case model.DiffCreate:
		return "created"
	case model.DiffRemove:
		return "removed"
	case model.DiffStart:
		return "started"
	}
	return strings.ToLower(string(t))
}

// NotifyChannels names the notify channels in effect ("ntfy"), never their
// URL, topic or token: the TUI's setup checklist shows only the names.
func (c *Controller) NotifyChannels() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.notifyCfg.Ntfy != nil {
		out = append(out, "ntfy")
	}
	return out
}
