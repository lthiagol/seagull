package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// pausedFile lists the apps whose reconciliation is paused, under the state
// dir, so that a stopped app stays stopped when seagull restarts.
const pausedFile = "paused.json"

type pausedList struct {
	Apps []string `json:"apps"`
}

// loadPaused restores the paused apps. A name nothing runs under any more is
// dropped from the file too: an app added later under it must not start paused.
// An unreadable file is an error, as going on without it would start apps that
// someone stopped.
func (c *Controller) loadPaused() error {
	path := filepath.Join(c.stateDir, pausedFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("paused apps: %w", err)
	}
	var l pausedList
	if err := json.Unmarshal(data, &l); err != nil {
		return fmt.Errorf("corrupt paused apps file %s: %w", path, err)
	}
	names := c.startNames()
	c.mu.Lock()
	kept := 0
	for _, name := range l.Apps {
		if names[name] && !c.peekLocked(name).paused {
			c.stateLocked(name).paused = true
			kept++
		}
	}
	c.mu.Unlock()
	if kept == len(l.Apps) {
		return nil
	}
	return c.savePaused()
}

// savePaused writes the paused apps atomically. Callers changed them under c.mu
// and let go of it: a slow disk must not stop what else needs c.mu. pausedMu
// keeps the writes in order, and each one takes the apps as they are when it
// starts, so the last write has the last change.
func (c *Controller) savePaused() error {
	c.pausedMu.Lock()
	defer c.pausedMu.Unlock()
	c.mu.Lock()
	l := pausedList{Apps: []string{}} // never null in the file
	for name, s := range c.states {
		if s.paused {
			l.Apps = append(l.Apps, name)
		}
	}
	c.mu.Unlock()
	sort.Strings(l.Apps)
	data, err := json.Marshal(l)
	if err == nil {
		err = os.MkdirAll(c.stateDir, 0o750)
	}
	if err == nil {
		err = c.writePaused(filepath.Join(c.stateDir, pausedFile), append(data, '\n'), 0o600)
	}
	if err != nil {
		return fmt.Errorf("save paused apps: %w", err)
	}
	return nil
}

// saveForgotten saves the pauses once those of the apps names were dropped.
func (c *Controller) saveForgotten(names ...string) {
	if len(names) == 0 {
		return
	}
	if err := c.savePaused(); err != nil {
		c.log.Error("forget paused app", "app", strings.Join(names, ", "), "err", err)
	}
}

// settleTime is how long after a failed action a paused app is still looked at:
// docker goes on with a stop whose client is gone, for up to the containers'
// stop_grace_period, which can be long.
const settleTime = time.Hour

// needsLook reports an app whose last pass since seagull started (or since a
// reload moved the app) did not read both git and docker, or whose last action
// failed or could not read docker. Its status is missing, old or an error that would stay
// for as long as the app is paused.
func (c *Controller) needsLook(name string) bool {
	st, ok := c.Store.Get(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.peekLocked(name)
	return !ok || st.Desired == nil || st.ObserveFailed || !s.looked || c.clock().Before(s.unsettled)
}
