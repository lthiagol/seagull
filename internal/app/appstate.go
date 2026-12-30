package app

import "time"

// appState is what the controller keeps for one app besides its status. Its
// fields are in groups by what ends them, so that a new field goes with its
// group and no list of fields has to be kept. A missing entry and the zero value
// mean the same. Everything here is guarded by Controller.mu.
type appState struct {
	// What the pass or action that runs now owns. It outlives the app: a reload may
	// remove the app meanwhile, and end must still find it.
	slot     *slot         // nil: nothing runs
	pending  queuedSync    // the sync that runs when it ends
	pollHeld chan struct{} // the slots of its host, when it holds a poll slot

	ownState
}

// ownState goes with the app, whatever runs for it (see appState.gone).
type ownState struct {
	paused      bool
	pollQueued  bool   // its poll waits for a slot or runs: pollDue books no second one
	gitDown     bool   // its last load found git unreachable (see noteGit)
	gitDownHost string // the repo host of that load
	pollClocks
	applyState
	sourceState
}

// pollClocks also go when the settings or the source change: the app polls on
// the next tick, and that pass fetches.
type pollClocks struct {
	pollAt  time.Time // the last poll's start, zero: due now
	fetchAt time.Time // the last fetch's start, zero: the next pass fetches (see bookFetch)
}

// applyState also goes when the settings change: the next pass tries at once.
type applyState struct {
	notConverged string       // the pending set its last apply left unchanged (see settleHold)
	failed       *failedApply // its last apply, when that failed (see backoff.go)
}

// sourceState also goes when the source changes (see sameSource): nothing was
// deployed from the new one yet, and a paused app gets one more look.
type sourceState struct {
	goodRev    string    // the revision its last pass that ended Synced ran (an Error status names it)
	lastDeploy time.Time // the end of its last sync that counts (see deployed)
	looked     bool      // its last pass read both git and docker (see needsLook)
	unsettled  time.Time // after a failed action: until when a look is not the last one (see needsLook)
	muted      bool      // paused with an alert held back; the first pass after the resume tells it
}

// queuedSync is the sync that waits for an app's running pass to end.
type queuedSync int

const (
	syncNone   queuedSync = iota
	syncAuto              // an autoSync poll asked for it
	syncByHand            // a request asked for it, a poll may have too
)

// gone drops all that goes with the app. What the running pass owns stays, until
// end gives it back.
func (s *appState) gone() { s.ownState = ownState{} }

// newSettings is for an app whose settings changed. s is nil when it has no entry,
// here and in newSource.
func (s *appState) newSettings() {
	if s != nil {
		s.pollClocks, s.applyState = pollClocks{}, applyState{}
	}
}

// newSource is for an app that deploys from elsewhere now. The pause stays. So does
// what is known of its applies: a handover runs the same project, and a change of
// the settings drops that itself. The git outage mark is the old repo's: with
// another repo it goes, or its host would never be back.
func (s *appState) newSource(otherRepo bool) {
	if s == nil {
		return
	}
	s.pollClocks, s.sourceState = pollClocks{}, sourceState{}
	if otherRepo {
		s.gitDown, s.gitDownHost = false, ""
	}
}

// stateLocked is the app's entry, made when it has none: for a caller that writes.
// Callers hold c.mu.
func (c *Controller) stateLocked(name string) *appState {
	s := c.states[name]
	if s == nil {
		s = &appState{}
		c.states[name] = s
	}
	return s
}

// peekLocked is a copy of the app's entry for a caller that only reads: it makes
// none. Callers hold c.mu.
func (c *Controller) peekLocked(name string) appState {
	if s := c.states[name]; s != nil {
		return *s
	}
	return appState{}
}

// forgetAppLocked drops the state an app keeps outside its status once the app is
// gone for good (removed from the config, a draft or preview discarded): its entry,
// its pass history and its last loaded revision. While a pass or action still runs
// for it, the entry stays for that, and end calls this again. The caller of a
// removal calls saveForgotten when the app was paused, once it let go of c.mu.
// Callers hold c.mu.
func (c *Controller) forgetAppLocked(name string) (wasPaused bool) {
	if s := c.states[name]; s != nil {
		wasPaused = s.paused
		s.gone()
		if s.slot == nil {
			delete(c.states, name)
		}
	}
	c.tracker.forget(name)
	if fs, ok := c.source.(*fetchLogSource); ok {
		fs.forget(name)
	}
	return wasPaused
}

// forgetIfGoneLocked is forgetAppLocked for what ends after its app may have left:
// it can have written to the entry again. Callers hold c.mu.
func (c *Controller) forgetIfGoneLocked(name string) {
	if _, ok := c.appLocked(name); !ok {
		c.forgetAppLocked(name)
	}
}
