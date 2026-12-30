package app

import (
	"fmt"
	"io"
	"reflect"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// NotifierFactory builds the notifier for a notify block, nil when the block
// has no channel. serious is the effective plain-text setting.
type NotifierFactory func(n config.Notify, serious bool) Notifier

// WithNotifierFactory lets a reload rebuild the notifier when the notify block
// or the serious setting changes.
func WithNotifierFactory(f NotifierFactory) Option {
	return func(c *Controller) { c.notifierFactory = f }
}

// ReloadSummary counts what a reload changed.
type ReloadSummary struct {
	AppsAdded, AppsRemoved, AppsChanged, HostsChanged int
}

func (s ReloadSummary) String() string {
	return fmt.Sprintf("%d app(s) added, %d removed, %d changed; %d host(s) changed",
		s.AppsAdded, s.AppsRemoved, s.AppsChanged, s.HostsChanged)
}

// ReloadBy applies a new config to the running controller. An invalid config
// changes nothing and is recorded by ReloadFailedBy. Otherwise:
//
//   - apps added start polling; apps removed stop polling, keep their
//     containers (their networks and volumes show as orphans) and lose their status;
//   - apps changed poll again at once with the new settings; their event
//     history and bind-file state stay;
//   - a host that changed gets a new runtime; an app on a host the config no
//     longer has is an error status until fixed;
//   - a changed notify block or serious setting swaps the notifier (the old
//     one drains, up to its drain time).
//
// An in-flight pass finishes with the settings it started with; the new ones
// apply from the next pass. serious is the effective plain-text setting. by is
// the events' By.
func (c *Controller) ReloadBy(by string, cfg *config.Config, serious bool) (ReloadSummary, error) {
	built, err := newRuntimes(cfg.Hosts)
	if err != nil {
		c.ReloadFailedBy(by, err)
		return ReloadSummary{}, err
	}
	// The drafts folder root and group are read at start: a change keeps the
	// running values until a restart.
	if cfg.Drafts.DirOrDefault() != c.draftDir || cfg.Drafts.Group != c.draftGroup {
		c.log.Warn("drafts.dir/drafts.group changed: needs a restart", "dir", c.draftDir, "group", c.draftGroup,
			"new_dir", cfg.Drafts.DirOrDefault(), "new_group", cfg.Drafts.Group)
	}
	// A handover the config now matches is recorded first: it takes draftMu,
	// which is never taken under c.mu.
	c.draftMu.Lock()
	herr := c.recordHandovers(cfg.Apps, by)
	c.draftMu.Unlock()
	if herr != nil {
		c.ReloadFailedBy(by, herr)
		return ReloadSummary{}, herr
	}
	var sum ReloadSummary
	var added, unpaused []string
	var oldNotifier Notifier

	c.mu.Lock()
	oldHosts := map[string]config.Host{}
	for _, h := range c.hosts {
		oldHosts[h.Name] = h
	}
	runtimes := make(map[string]runtime.Runtime, len(cfg.Hosts))
	newHosts := map[string]bool{}
	for _, h := range cfg.Hosts {
		newHosts[h.Name] = true
		if old, ok := oldHosts[h.Name]; ok && old == h {
			runtimes[h.Name] = c.runtimes[h.Name]
			continue
		}
		runtimes[h.Name] = built[h.Name]
		sum.HostsChanged++
	}
	for name := range oldHosts {
		if !newHosts[name] {
			sum.HostsChanged++
		}
	}

	// Drafts are not in the config: they stay as they are (see drafts.go). A
	// config app named like a draft is placed with that draft (placeDrafts).
	oldApps := map[string]model.App{}
	for _, a := range c.apps {
		if !c.draftNames[a.Name] && !c.isPreview(a.Name) {
			oldApps[a.Name] = a
		}
	}
	newApps := map[string]bool{}
	for _, a := range cfg.Apps {
		m := a.ToModel()
		newApps[m.Name] = true
		if c.isPreview(m.Name) {
			continue
		}
		if c.draftNames[m.Name] {
			// An app that owns the draft polls again at once when its settings change.
			if c.owned[m.Name] {
				for _, oa := range c.apps {
					if oa.Name == m.Name && oa != m {
						sum.AppsChanged++
						c.states[m.Name].newSettings()
					}
				}
			}
			continue
		}
		old, ok := oldApps[m.Name]
		switch {
		case !ok:
			sum.AppsAdded++
			added = append(added, m.Name)
		case old != m:
			// placeDrafts drops what only a new source ends.
			sum.AppsChanged++
			c.states[m.Name].newSettings()
		}
	}
	for name := range oldApps {
		if !newApps[name] {
			sum.AppsRemoved++
			if c.forgetAppLocked(name) {
				unpaused = append(unpaused, name)
			}
			c.dropStatus(name)
			c.releaseClaimLocked(name)
		}
	}

	// Runtimes not carried over are closed after the swap, outside the lock:
	// the docker runtime keeps a client (and on ssh:// its helper) per host.
	var dropped []runtime.Runtime
	for name, rt := range c.runtimes {
		if runtimes[name] != rt {
			dropped = append(dropped, rt)
		}
	}
	c.cfgApps, c.hosts, c.runtimes = cfg.Apps, cfg.Hosts, runtimes
	// No app polls again for this one: both clocks read the current value.
	c.interval = time.Duration(cfg.Interval)
	c.placeDrafts()
	// The polls that wait for a slot look again where their app is now.
	close(c.pollMoved)
	c.pollMoved = make(chan struct{})
	// Always set: a removed entry must stop being used.
	if c.git != nil {
		c.git.SetCredentials(cfg.Git.Creds())
	}
	if c.notifierFactory != nil && (!reflect.DeepEqual(c.notifyCfg, cfg.Notify) || c.serious != serious) {
		oldNotifier = c.notifier
		c.notifier = c.notifierFactory(cfg.Notify, serious)
		c.notifyCfg = cfg.Notify
	}
	c.serious = serious
	updChanged := !reflect.DeepEqual(c.updCfg, cfg.Updates)
	c.updCfg = cfg.Updates
	for _, a := range c.apps {
		if _, ok := runtimes[a.Host]; !ok {
			c.putStatus(&model.AppStatus{
				App: a.Name, Host: a.Host, AutoSync: a.AutoSync, Sync: model.SyncError,
				Error: errUnknownHost(a.Name, a.Host).Error(), LastSync: time.Now(),
			})
		}
	}
	c.reloadErr = ""
	c.mu.Unlock()

	c.saveForgotten(unpaused...)
	for _, name := range added {
		c.loadHistory(name)
	}
	c.log.Info("config reloaded", "apps_added", sum.AppsAdded, "apps_removed", sum.AppsRemoved,
		"apps_changed", sum.AppsChanged, "hosts_changed", sum.HostsChanged)
	c.appendEvent(model.Event{Time: time.Now(), Action: "reload", Result: "ok", Summary: "config reloaded: " + sum.String(), By: by})
	closeNotifier(oldNotifier)
	for _, rt := range dropped {
		if cl, ok := rt.(io.Closer); ok {
			_ = cl.Close()
		}
	}
	if updChanged {
		c.refreshUpdates(cfg.Updates)
	}
	select {
	case c.updWake <- struct{}{}:
	default:
	}
	return sum, nil
}

// ReloadFailedBy records a config reload that did not apply (the running config
// stays). The ERROR log is per attempt; the history event is recorded once per
// distinct error, until a reload succeeds. by is the event's By.
func (c *Controller) ReloadFailedBy(by string, err error) {
	msg := err.Error()
	c.mu.Lock()
	again := c.reloadErr == msg
	c.reloadErr = msg
	c.mu.Unlock()
	c.log.Error("config reload failed, keeping the running config", "err", err)
	if again {
		return
	}
	c.appendEvent(model.Event{Time: time.Now(), Action: "reload", Result: string(model.SyncError),
		Summary: "config reload failed: " + msg, By: by})
}

// Close drains the notifier at shutdown.
func (c *Controller) Close() {
	c.mu.Lock()
	n := c.notifier
	c.mu.Unlock()
	closeNotifier(n)
}

// closeNotifier drains n when it can be closed (ntfy posts its queue first).
func closeNotifier(n Notifier) {
	if cl, ok := n.(interface{ Close() }); ok {
		cl.Close()
	}
}
