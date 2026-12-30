package app

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime"
	orc "github.com/lthiagol/seagull/internal/sync"
	"github.com/lthiagol/seagull/internal/updates"
)

// updateTick is how often the update loop looks at the clock. A run starts
// once the interval (and its jitter) has passed.
const updateTick = time.Minute

// defaultFirstPassWait is the longest the update loop waits at start for every
// app's first pass: an app that hangs must not hold the check for ever.
const defaultFirstPassWait = 5 * time.Minute

// newUpdateChecker builds the checker over the state dir (updates.json).
func (c *Controller) newUpdateChecker() *updates.Checker {
	reg := c.updReg
	if reg == nil {
		reg = updates.NewHub(c.log)
	}
	return updates.New(reg, filepath.Join(c.stateDir, "updates.json"), c.log)
}

// updateLoop runs the image update check until ctx is cancelled. It is the
// low-priority loop: it reads the observed images and never holds a reconcile.
func (c *Controller) updateLoop(ctx context.Context) {
	tick := time.NewTicker(updateTick)
	defer tick.Stop()
	waited := false
	for {
		switch {
		case len(c.updateApps()) == 0:
			// Nothing to look up: a run now would use up the day's check. The
			// reload that adds the first app wakes the loop.
			waited = false
		case !waited:
			c.waitFirstPasses(ctx)
			if ctx.Err() != nil {
				return
			}
			waited = true
			continue // a reload may have removed the apps meanwhile
		default:
			c.maybeCheckUpdates(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-c.updWake:
		}
	}
}

// waitFirstPasses returns once every configured app has a status, whatever it
// says, or after firstPassWait: a check before that sees no images.
func (c *Controller) waitFirstPasses(ctx context.Context) {
	wait := c.firstPassWait
	if wait <= 0 {
		wait = defaultFirstPassWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	changed, stop := c.Subscribe()
	defer stop()
	for !c.allPassed() {
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// allPassed reports whether every configured app has a status. A pass stores
// one even when it failed or the host did not answer.
func (c *Controller) allPassed() bool {
	for _, name := range c.updateApps() {
		if _, ok := c.Store.Get(name); !ok {
			return false
		}
	}
	return true
}

// updateApps are the apps an update check must see to be complete. Drafts and
// previews do not count: an unsealed draft has no desired state and would keep
// every run incomplete.
func (c *Controller) updateApps() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for _, a := range c.apps {
		if c.isPreview(a.Name) || (c.draftNames[a.Name] && !c.owned[a.Name]) {
			continue
		}
		names = append(names, a.Name)
	}
	return names
}

// maybeCheckUpdates runs a check when the block is on and one is due.
func (c *Controller) maybeCheckUpdates(ctx context.Context) {
	c.mu.Lock()
	cfg := c.updCfg
	c.mu.Unlock()
	if !cfg.On() || !c.updates.Due(cfg.Every()) {
		return
	}
	if !c.updRun.TryLock() {
		return
	}
	defer c.updRun.Unlock()
	_, _ = c.runUpdates(ctx, cfg, false) // the error is a stop
}

// CheckUpdates runs an image update check now, whatever the interval (TUI U,
// POST /v1/updates/check). It waits for a check already running. It returns
// model.ErrUpdatesDisabled when the updates block is off. With no apps, drafts or
// previews there is nothing to check, and a run would use up the day's check (see
// updateLoop).
func (c *Controller) CheckUpdates(ctx context.Context) error {
	c.mu.Lock()
	cfg := c.updCfg
	c.mu.Unlock()
	if !cfg.On() {
		return model.ErrUpdatesDisabled
	}
	if len(c.appList()) == 0 {
		return nil
	}
	c.updRun.Lock()
	defer c.updRun.Unlock()
	res, err := c.runUpdates(ctx, cfg, true)
	if err != nil {
		return err
	}
	if !res.BackoffUntil.IsZero() {
		return fmt.Errorf("%w; next check after %s", model.ErrUpdatesBackoff, res.BackoffUntil.Format(time.RFC3339))
	}
	return nil
}

// runUpdates is one check: look up the due images, then refresh every app's
// updates and report the ones not reported before. The caller holds updRun.
// When ctx ends before the lookups it returns the ctx error and saves nothing.
func (c *Controller) runUpdates(ctx context.Context, cfg config.Updates, force bool) (updates.Result, error) {
	obs, complete := c.observations(ctx)
	if err := ctx.Err(); err != nil {
		return updates.Result{}, err
	}
	res := c.updates.Run(ctx, obs, updates.Options{Force: force, Interval: cfg.Every(), Jitter: cfg.Slip(), Complete: complete})
	c.log.Debug("update check", "checked", res.Checked, "unsupported", res.Unsupported, "rate_limited", res.RateLimited)
	c.refreshUpdates(cfg)
	return res, nil
}

// observations reads every service's image from the statuses. For a floating
// tag it also reads the digest of the image the service's running container
// uses. The runtime call is made without any lock held.
//
// A service is Unseen unless its container was really read: by the app's last
// pass (see containersRead) and, for a floating tag, by the inspect here.
// complete is true when there are configured apps, and every one has a desired
// state and no service that is Unseen. Drafts and previews are observed too,
// when they have a desired state, but do not count: a check asked for with only
// those must not use up the day's check of the first app.
func (c *Controller) observations(ctx context.Context) ([]updates.Observation, bool) {
	var obs []updates.Observation
	statuses := c.Store.List()
	seen := make(map[string]bool, len(statuses))
	for _, st := range statuses {
		if st.Desired == nil {
			continue
		}
		read := containersRead(st)
		seen[st.App] = read
		live := map[string]string{} // service -> one of its containers
		for _, ct := range st.Live {
			if _, ok := live[ct.Service]; !ok {
				live[ct.Service] = ct.Name
			}
		}
		for _, svc := range sortedServices(st.Desired) {
			image := st.Desired.Services[svc].Image
			o := updates.Observation{App: st.App, Service: svc, Image: image, Unseen: !read}
			if name, ok := live[svc]; ok && updates.Floating(image) {
				digests, ok := c.runningRepoDigests(ctx, st.App, st.Host, st.Desired, name)
				o.RepoDigests = digests
				if !ok {
					o.Unseen, seen[st.App] = true, false
				}
			}
			obs = append(obs, o)
		}
	}
	names := c.updateApps()
	complete := len(names) > 0
	for _, name := range names {
		if !seen[name] {
			complete = false
		}
	}
	return obs, complete
}

// containersRead reports whether st holds what the app's containers were at its
// last pass. A pass can end in an error before it looks at them, or without
// keeping what it saw: then no containers does not mean that nothing runs.
func containersRead(st *model.AppStatus) bool {
	return !st.ObserveFailed && (st.Error == "" || len(st.Live) > 0)
}

// runningRepoDigests are every repo digest of a container's image. False means
// that the image could not be read. The mock runtime's digests are synthetic,
// so it is never compared with a registry: it has none.
func (c *Controller) runningRepoDigests(ctx context.Context, app, host string, proj *model.ComposeProject, container string) ([]string, bool) {
	a, ok := c.appFor(app)
	if !ok {
		return nil, false
	}
	rt, ok := c.runtimeFor(host)
	if !ok {
		return nil, false
	}
	ii, ok := rt.(runtime.ImageInspector)
	if !ok || rt.Name() == "mem" {
		return nil, true
	}
	// Bounded: a hung inspect would hold updRun and skip every later check.
	ctx, cancel := context.WithTimeout(ctx, c.scanBound())
	defer cancel()
	info, err := ii.InspectImage(ctx, orc.EffectiveProject(a, proj), container)
	if err != nil {
		return nil, false
	}
	if len(info.RepoDigests) > 0 {
		return info.RepoDigests, true
	}
	if info.Digest != "" {
		return []string{info.Digest}, true
	}
	return nil, true
}

// serviceUpdates is the pending updates of an app's services, by name.
func (c *Controller) serviceUpdates(app string, proj *model.ComposeProject, cfg config.Updates) []model.ServiceUpdate {
	if proj == nil || !cfg.On() {
		return nil
	}
	var out []model.ServiceUpdate
	for _, svc := range sortedServices(proj) {
		if su, ok := c.updates.Available(app, svc, proj.Services[svc].Image, cfg.AllowMajor); ok {
			out = append(out, su)
		}
	}
	return out
}

// refreshUpdates sets every app's updates from the saved answers, then reports
// the ones not reported before: an app event and an ntfy message for each new
// target, the newest same-major tag and the new major when allowed. The
// statuses are set under c.mu; the keys are marked (one state write) and the
// messages sent after it is released.
func (c *Controller) refreshUpdates(cfg config.Updates) {
	type target struct {
		app, host string
		su        model.ServiceUpdate
		value     string // the version: a tag, or a short digest
		major     bool   // the target is a new major
	}
	var targets []target
	c.mu.Lock()
	for _, st := range c.Store.List() {
		if _, ok := c.appLocked(st.App); !ok {
			continue
		}
		cp := *st
		cp.Updates = c.serviceUpdates(st.App, st.Desired, cfg)
		c.putStatus(&cp)
		for _, su := range cp.Updates {
			if su.Latest != "" {
				targets = append(targets, target{app: st.App, host: st.Host, su: su, value: su.Latest})
			}
			if su.Major != "" {
				targets = append(targets, target{app: st.App, host: st.Host, su: su, value: su.Major, major: true})
			}
		}
	}
	c.mu.Unlock()
	if len(targets) == 0 {
		return
	}

	keys := make([]string, 0, 2*len(targets))
	for _, t := range targets {
		label := t.value
		if t.major {
			label = "major " + label
		}
		keys = append(keys, "event "+t.app+"/"+t.su.Service+" "+t.su.Image+" → "+label,
			"ntfy "+t.su.Image+" → "+label)
	}
	fresh := c.updates.MarkNotified(keys)
	now := time.Now()
	for i, t := range targets {
		summary := "svc " + t.su.Service + " " + t.su.Current + " → " + t.value
		if t.major {
			summary += " (new major)"
		}
		if fresh[2*i] {
			c.appendEvent(model.Event{Time: now, App: t.app, Action: "update", Result: "ok",
				Summary: "update available: " + summary, By: model.ByDaemon})
		}
		if fresh[2*i+1] {
			c.notify([]notify.Event{{Kind: notify.Update, App: t.app, Host: t.host, Summary: summary,
				Changes: []string{t.su.Image}}})
		}
	}
}

// sortedServices lists a project's service names in order.
func sortedServices(p *model.ComposeProject) []string {
	names := make([]string, 0, len(p.Services))
	for n := range p.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
