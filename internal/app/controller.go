// Package app wires the reconcile loop: config apps + git source + docker
// runtimes + status store. It is the controller core both the TUI and any
// future headless mode drive.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/lthiagol/seagull/internal/atomicfile"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/draft"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/preview"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/docker"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/source"
	"github.com/lthiagol/seagull/internal/store"
	orc "github.com/lthiagol/seagull/internal/sync"
	"github.com/lthiagol/seagull/internal/updates"
)

type Controller struct {
	Store     *store.Store
	source    orc.Source
	git       *source.Git // the Git source inside c.source, for its credentials
	runtimes  map[string]runtime.Runtime
	bindState orc.BindStateStore
	applied   orc.AppliedStore
	stateDir  string
	apps      []model.App
	hosts     []config.Host
	log       *slog.Logger
	hist      *store.History

	pausedMu    stdsync.Mutex                                          // one write of paused.json at a time; taken before mu
	writePaused func(path string, data []byte, mode os.FileMode) error // atomicfile.Write, but in tests

	secrets           secretMemory // what to mask, with its own lock
	mu                stdsync.Mutex
	serious           bool                     // no gull= field on event log lines
	pruneHistory      bool                     // WithHistoryPrune; set once by New
	states            map[string]*appState     // what is kept per app: see appstate.go (guarded by mu)
	pollSem           chan struct{}            // one slot per poll pass running (pollLimit); see reconcile
	pollMoved         chan struct{}            // closed and replaced by a reload: wakes the polls that wait for a slot (guarded by mu)
	pollHosts         map[string]chan struct{} // host -> one slot per poll pass of its apps (pollHostLimit; guarded by mu)
	interval          time.Duration            // the config's git interval, 0: DefaultInterval (guarded by mu)
	rootCtx           context.Context
	orphans           []model.Orphan
	orphansIncomplete bool
	orphanRun         atomic.Bool          // a background orphan scan is running
	staleSince        map[string]time.Time // checkout dir -> when a scan first found it stale and unused (guarded by mu)
	scanTimeout       time.Duration        // bound on one background scan or short docker read; 0: defaultScanTimeout
	actionTimeout     time.Duration        // bound on one manual action that changes docker; 0: defaultActionTimeout
	checkTimeout      time.Duration        // bound on a pass until it applies; 0: defaultCheckTimeout
	applyTimeout      time.Duration        // bound on a pass that applies; 0: defaultApplyTimeout
	hostDown          map[string]bool      // last logged reachability per host
	notifier          Notifier             // nil: no notifications
	notifyCfg         config.Notify        // the notify block notifier was built from
	notifierFactory   NotifierFactory      // nil: a reload keeps the notifier
	reloadErr         string               // last failed reload, "" after a good one
	tracker           *tracker
	updCfg            config.Updates                // the updates block in effect (live reload)
	updWake           chan struct{}                 // wakes the update loop (a reload changed its settings)
	updRun            stdsync.Mutex                 // one update check at a time
	updReg            updates.Registry              // nil: Docker Hub
	updates           *updates.Checker              // image update check state
	firstPassWait     time.Duration                 // bound on the update loop's wait for the first passes; 0: defaultFirstPassWait
	drafts            *draft.Registry               // the drafts seagull owns (drafts.json)
	draftDir          string                        // working folders root (drafts.dir), read at start
	draftPerm         draft.Perm                    // folder permissions (drafts.group), read at start
	draftGroup        string                        // the drafts.group name the permissions came from
	draftMu           stdsync.Mutex                 // serializes draft folder and store writes
	draftNames        map[string]bool               // the apps that are drafts (guarded by mu)
	cfgApps           []config.App                  // the config apps in effect (guarded by mu)
	owned             map[string]bool               // drafts an app took over (guarded by mu)
	blocked           map[string]string             // draft names taken by a config app that does not run them: the error (guarded by mu)
	claims            map[string]string             // host NUL project -> the app or draft that owns it (guarded by mu)
	claimOf           map[string]string             // app or draft -> its claims key (guarded by mu)
	pubLocks          map[string]*stdsync.Mutex     // one publish per draft at a time (guarded by mu)
	previews          *preview.Registry             // branch previews (previews.json)
	previewMu         stdsync.Mutex                 // guards a read and write of the preview registry; never held over docker or git
	previewClashes    map[string][]model.DraftClash // last clash check per preview (guarded by mu)
	expiring          map[string]time.Time          // previews whose teardown started or failed: the time to retry (guarded by mu)
	now               func() time.Time              // expiry clock; nil: time.Now
	afterPreviewRead  func()                        // test seam: runs between a synced commit's read and write
	cfgPath           string                        // the config file add/remove edit ("": none, see WithConfigFile)
	cfgReload         func()                        // reloads the controller from cfgPath
	appEditMu         stdsync.Mutex                 // one add or remove at a time
	lsRemote          lsRemoteFunc                  // the credential test runner (nil: git ls-remote)
	inventories       map[string]inventoryEntry     // host -> its last inventory read (guarded by mu)
	viewMu            stdsync.Mutex                 // guards redacted; taken under mu, never around it
	redacted          map[string]redactedView       // app -> its snapshot Desired and Live, as Statuses hands them out
}

// Option configures New.
type Option func(*Controller)

// WithLogger sets the controller's logger (default: discard — the
// in-process TUI must never write to stderr).
func WithLogger(l *slog.Logger) Option {
	return func(c *Controller) {
		if l != nil {
			c.log = l
		}
	}
}

// WithHistoryPrune deletes the histories of names that are gone for historyKeep. Only
// the daemon sets it: it is the one process on its state dir. A TUI with another
// config would take the daemon's apps for gone.
func WithHistoryPrune() Option {
	return func(c *Controller) { c.pruneHistory = true }
}

// WithSerious drops the gull= field from event log lines (tui.serious and
// seagull serve -serious).
func WithSerious(on bool) Option {
	return func(c *Controller) { c.serious = on }
}

// New builds a controller from the config. gitCacheDir is the checkout root
// (…/seagull/repos); bind-file hash state lives in a sibling …/seagull/state
// directory and event history in …/seagull/events — outside the repos, per
// docs/patterns.md. Persisted history of configured apps is loaded here.
func New(cfg *config.Config, gitCacheDir string, opts ...Option) (*Controller, error) {
	runtimes, err := newRuntimes(cfg.Hosts)
	if err != nil {
		return nil, err
	}
	c := &Controller{
		Store:          store.New(),
		runtimes:       runtimes,
		applied:        orc.FileAppliedState{Dir: filepath.Join(filepath.Dir(gitCacheDir), "state")},
		stateDir:       filepath.Dir(gitCacheDir),
		states:         map[string]*appState{},
		pollSem:        make(chan struct{}, pollLimit),
		pollMoved:      make(chan struct{}),
		pollHosts:      map[string]chan struct{}{},
		interval:       time.Duration(cfg.Interval),
		staleSince:     map[string]time.Time{},
		rootCtx:        context.Background(),
		hosts:          cfg.Hosts,
		notifyCfg:      cfg.Notify,
		log:            slog.New(slog.DiscardHandler),
		hostDown:       map[string]bool{},
		redacted:       map[string]redactedView{},
		tracker:        newTracker(),
		updCfg:         cfg.Updates,
		updWake:        make(chan struct{}, 1),
		draftNames:     map[string]bool{},
		owned:          map[string]bool{},
		blocked:        map[string]string{},
		claims:         map[string]string{},
		claimOf:        map[string]string{},
		pubLocks:       map[string]*stdsync.Mutex{},
		previewClashes: map[string][]model.DraftClash{},
		expiring:       map[string]time.Time{},
		writePaused:    atomicfile.Write,
		inventories:    map[string]inventoryEntry{},
	}
	c.bindState = orc.FileBindState{Dir: filepath.Join(c.stateDir, "state"), Apps: c.Names}
	for _, o := range opts {
		o(c)
	}
	c.updates = c.newUpdateChecker()
	c.git = source.NewGit(gitCacheDir)
	c.git.SetCredentials(cfg.Git.Creds())
	c.source = &fetchLogSource{Source: c.git, log: c.log, claim: c.claimProject}
	for _, a := range cfg.Apps {
		if _, ok := runtimes[a.Host]; !ok {
			return nil, errUnknownHost(a.Name, a.Host)
		}
	}
	if err := c.loadDrafts(cfg); err != nil {
		return nil, err
	}
	if err := c.loadPaused(); err != nil {
		return nil, err
	}
	c.hist = store.NewHistory(filepath.Join(filepath.Dir(gitCacheDir), "events"), c.log)
	c.loadHistory("") // the app-less history (config reloads)
	for name := range c.startNames() {
		c.loadHistory(name)
	}
	c.Store.SetHistory(c.hist)
	// After the histories, so that a handover found now is written to its app's, and
	// before lastDeployIn, which reads it there.
	if err := c.startDrafts(); err != nil {
		return nil, err
	}
	for _, name := range c.Names() {
		if at := lastDeployIn(c.Store.Events(name, 0)); !at.IsZero() {
			c.stateLocked(name).lastDeploy = at
		}
	}
	if c.pruneHistory {
		keep := c.startNames()
		keep[""] = true // the app-less history
		c.hist.Prune(keep, c.clock(), historyKeep)
	}
	return c, nil
}

// historyKeep is how long the history of an app, draft or preview that is gone
// stays on disk after the first start that finds it gone.
const historyKeep = 30 * 24 * time.Hour

// newRuntimes builds one runtime per host, keyed by host name.
func newRuntimes(hosts []config.Host) (map[string]runtime.Runtime, error) {
	runtimes := map[string]runtime.Runtime{}
	for _, h := range hosts {
		switch h.Runtime {
		case "", "docker":
			runtimes[h.Name] = &docker.Runtime{DockerHost: h.Docker}
		case "mem":
			runtimes[h.Name] = mem.New()
		default:
			return nil, fmt.Errorf("host %q: unknown runtime %q (want docker or mem)", h.Name, h.Runtime)
		}
	}
	return runtimes, nil
}

// loadHistory restores an app's persisted events into the store. Informational:
// a failure starts with empty history rather than failing.
func (c *Controller) loadHistory(app string) {
	evs, err := c.hist.Load(app)
	if err != nil {
		c.log.Error("load event history", "app", app, "err", err)
		return
	}
	c.Store.LoadEvents(app, evs)
}

// appendEvent records an event in the store (and its persisted history)
// and logs it. Summaries come from redacted data only.
func (c *Controller) appendEvent(ev model.Event) {
	c.appendEventHealth(ev, "")
}

// appendEventHealth is appendEvent with the app's health, which can raise
// the log level to warn.
func (c *Controller) appendEventHealth(ev model.Event, health model.Health) {
	c.Store.AppendEvent(ev)
	c.mu.Lock()
	serious := c.serious
	c.mu.Unlock()
	attrs := []any{"app", ev.App, "action", ev.Action, "result", ev.Result, "summary", ev.Summary}
	if ev.Revision != "" {
		attrs = append(attrs, "rev", shortRev(ev.Revision))
	}
	if len(ev.Changes) > 0 {
		attrs = append(attrs, "services", strings.Join(changeServices(ev.Changes), ","))
	}
	if g := gullLog(ev, health); g != "" && !serious {
		attrs = append(attrs, "gull", g)
	}
	c.log.Log(context.Background(), eventLevel(ev.Result, health), "event", attrs...)
}

// gullLog is the mood an event's log line carries: SQUAWK! for an error or a
// degraded app, MINE! for a sync that applied changes and ended Synced, and
// "" otherwise.
func gullLog(ev model.Event, health model.Health) string {
	switch {
	case eventLevel(ev.Result, health) == slog.LevelError || health == model.HealthDegraded:
		return "SQUAWK!"
	case ev.Action == "sync" && ev.Result == string(model.SyncSynced) && (len(ev.Changes) > 0 || ev.ChangesMore > 0):
		return "MINE!"
	}
	return ""
}

// eventLevel is the level by result, raised to warn for degraded health.
func eventLevel(result string, health model.Health) slog.Level {
	lvl := slog.LevelInfo
	switch result {
	case string(model.SyncError), "error", "failed":
		lvl = slog.LevelError
	case string(model.SyncOutOfSync), "degraded":
		lvl = slog.LevelWarn
	}
	if health == model.HealthDegraded && lvl < slog.LevelWarn {
		lvl = slog.LevelWarn
	}
	return lvl
}

// noteHosts logs host reachability transitions (once each, not per poll),
// with the same rule as HostPills.
func (c *Controller) noteHosts() {
	for _, p := range c.HostPills() {
		c.mu.Lock()
		was := c.hostDown[p.Name]
		c.hostDown[p.Name] = p.Unreachable
		c.mu.Unlock()
		switch {
		case p.Unreachable && !was:
			c.log.Warn("host unreachable", "host", p.Name)
		case !p.Unreachable && was:
			c.log.Info("host recovered", "host", p.Name)
		}
	}
}

// HostPills returns one environment chip per configured host, with an
// unreachable flag when any app on it failed to observe the daemon.
func (c *Controller) HostPills() []model.HostPill {
	c.mu.Lock()
	hosts := append([]config.Host(nil), c.hosts...)
	c.mu.Unlock()
	// One list for every host: it runs after every pass.
	down := map[string]bool{}
	for _, st := range c.Store.List() {
		if st.Sync == model.SyncError && st.ObserveFailed {
			down[st.Host] = true
		}
	}
	pills := make([]model.HostPill, 0, len(hosts))
	for _, h := range hosts {
		pills = append(pills, model.HostPill{Name: h.Name, Transport: hostTransport(h), Unreachable: down[h.Name]})
	}
	return pills
}

func hostTransport(h config.Host) string {
	if h.Runtime == "mem" {
		return "mem"
	}
	switch {
	case strings.HasPrefix(h.Docker, "ssh://"):
		return "ssh"
	case strings.HasPrefix(h.Docker, "tcp://"):
		return "tcp"
	case strings.HasPrefix(h.Docker, "unix://"):
		return "socket"
	default:
		return "local"
	}
}

// RuntimeFor returns the runtime backing a host (exposed for the tests of cmd/seagull).
func (c *Controller) RuntimeFor(host string) (runtime.Runtime, bool) {
	return c.runtimeFor(host)
}

// runtimeFor is the runtime of a configured host.
func (c *Controller) runtimeFor(host string) (runtime.Runtime, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rt, ok := c.runtimes[host]
	return rt, ok
}

// appFor is the configured app called name.
func (c *Controller) appFor(name string) (model.App, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.appLocked(name)
}

// HasApp reports whether an app called name is configured, with a status or not.
func (c *Controller) HasApp(name string) bool {
	_, ok := c.appFor(name)
	return ok
}

// appLocked is appFor for a caller that holds c.mu.
func (c *Controller) appLocked(name string) (model.App, bool) {
	for _, a := range c.apps {
		if a.Name == name {
			return a, true
		}
	}
	return model.App{}, false
}

// appList is a copy of the configured apps, in config order.
func (c *Controller) appList() []model.App {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]model.App(nil), c.apps...)
}

func errUnknownHost(app, host string) error {
	return &unknownHostError{app, host}
}

type unknownHostError struct{ app, host string }

func (e *unknownHostError) Error() string {
	return "app " + e.app + " references unknown host " + e.host
}

// Logs reads the log lines of one of the app's containers through its host
// runtime. The project comes from effectiveProject (the compose name the app
// runs as), and the runtime refuses containers outside it. Reads take no
// per-app slot: they change nothing.
func (c *Controller) Logs(ctx context.Context, name, container string, tail int) ([]model.LogLine, error) {
	app, found := c.appFor(name)
	if !found {
		return nil, fmt.Errorf("unknown app %q", name)
	}
	rt, ok := c.runtimeFor(app.Host)
	if !ok {
		return nil, errUnknownHost(app.Name, app.Host)
	}
	lg, ok := rt.(runtime.Logger)
	if !ok {
		return nil, fmt.Errorf("runtime %s does not support container logs", rt.Name())
	}
	var proj *model.ComposeProject
	if st, ok := c.Store.Get(name); ok {
		proj = st.Desired
	}
	return lg.Logs(ctx, orc.EffectiveProject(app, proj), container, tail)
}

// Image reads the metadata of the image one of the app's containers runs,
// redacted for display (orc.RedactImageInfo). The container must belong to
// the app's effective project (the runtime checks it, as for Logs). A runtime
// that cannot inspect images gives model.ErrImageUnsupported. Command is the
// container's own argv, from the last observation: the snapshot leaves it out.
func (c *Controller) Image(ctx context.Context, name, container string) (model.ImageInfo, error) {
	app, found := c.appFor(name)
	if !found {
		return model.ImageInfo{}, fmt.Errorf("unknown app %q", name)
	}
	rt, ok := c.runtimeFor(app.Host)
	if !ok {
		return model.ImageInfo{}, errUnknownHost(app.Name, app.Host)
	}
	ii, ok := rt.(runtime.ImageInspector)
	if !ok {
		return model.ImageInfo{}, model.ErrImageUnsupported
	}
	var proj *model.ComposeProject
	var argv []string
	if st, ok := c.Store.Get(name); ok {
		proj = st.Desired
		for _, lc := range st.Live {
			if lc.Name == container {
				// One list: a flag that ends the entrypoint masks the command's first item.
				// It is interpolated: a value from secretEnv may stand in it with no marker.
				if proj == nil && app.SecretEnv != "" {
					continue // nothing to tell an earlier value by
				}
				var svc model.Service
				if proj != nil {
					svc = proj.Services[lc.Service]
				}
				secrets := c.secrets.of(app)
				argv = slices.Concat(scrubArgv(lc.Entrypoint, svc.Entrypoint, secrets), scrubArgv(lc.Command, svc.Command, secrets))
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, c.scanBound())
	defer cancel()
	info, err := ii.InspectImage(ctx, orc.EffectiveProject(app, proj), container)
	if err != nil {
		return model.ImageInfo{}, err
	}
	info.Command = argv
	return orc.RedactImageInfo(info), nil
}

// Compose reads the app's compose file from the git object of the revision
// its status was last computed at (or, before any load, the checkout's
// current commit, no fetch) — never the worktree, which a reconcile may be
// resetting. Raw is the committed file; Rendered is interpolated with the
// env apply uses (see source.Git.ComposeAt), secrets masked, with marks on
// the lines of pending changes. A render failure is reported in
// ComposeView.Err with Raw still set. Reads take no per-app slot.
func (c *Controller) Compose(ctx context.Context, name string) (model.ComposeView, error) {
	app, found := c.appFor(name)
	if !found {
		return model.ComposeView{}, fmt.Errorf("unknown app %q", name)
	}
	view := model.ComposeView{Path: app.Path}
	rev := c.revisionOf(name)
	if rev == "" {
		var err error
		if rev, err = c.git.Revision(ctx, app); err != nil {
			return view, fmt.Errorf("compose file of %s not checked out yet: %w", name, err)
		}
	}
	raw, env, err := c.git.ComposeAt(ctx, app, rev)
	if err != nil {
		return view, err
	}
	view.Raw = string(raw)
	var items []model.DiffItem
	if st, ok := c.Store.Get(name); ok && st.Diff != nil {
		items = st.Diff.Items
	}
	view.Rendered, view.Marks, err = orc.RenderCompose(raw, env, items)
	if err != nil {
		view.Err = err.Error()
	}
	return view, nil
}

// setPaused flips the reconciliation pause flag and mirrors it on the
// stored status so the TUI shows the badge immediately. An error means that the
// flag is set but not saved: a restart brings the old one back.
func (c *Controller) setPaused(name string, paused bool) error {
	c.mu.Lock()
	// An app a reload removed has no pause to keep: it must not come back paused.
	if _, ok := c.appLocked(name); !ok {
		c.mu.Unlock()
		return nil
	}
	s := c.stateLocked(name)
	s.paused = paused
	// A paused app has no next try, and a resumed one is tried at once.
	failed := s.failed
	s.failed = nil
	if st, ok := c.Store.Get(name); ok {
		if failed != nil && st.Error == failed.text() {
			st.Error = failed.err
		}
		st.Paused = paused
		c.putStatus(st)
	}
	c.mu.Unlock()
	return c.savePaused()
}

// storeStatus writes an app's status, unless a reload removed the app while
// the pass that produced it was running.
func (c *Controller) storeStatus(stat *model.AppStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.appLocked(stat.App); ok {
		stat.Updates = c.serviceUpdates(stat.App, stat.Desired, c.updCfg)
		c.putStatus(stat)
	}
}

// putStatus writes an app's status and builds its snapshot view once, here, so
// a snapshot read does not rebuild it. Every write of an app's status goes
// through it (or dropStatus), except that a test may write the store directly:
// redactedFor catches that.
func (c *Controller) putStatus(st *model.AppStatus) {
	v := newRedactedView(st)
	c.viewMu.Lock()
	c.redacted[st.App] = v
	c.viewMu.Unlock()
	c.Store.Set(st)
}

// dropStatus removes an app's status and its masked view.
func (c *Controller) dropStatus(name string) {
	c.viewMu.Lock()
	delete(c.redacted, name)
	c.viewMu.Unlock()
	c.Store.Remove(name)
}

// redactedFor returns the snapshot view of st: the cached one while it belongs
// to st, else one built now and cached.
func (c *Controller) redactedFor(st *model.AppStatus) redactedView {
	c.viewMu.Lock()
	v, ok := c.redacted[st.App]
	c.viewMu.Unlock()
	if ok && v.matches(st) {
		return v
	}
	// Not cached: only putStatus and dropStatus write the map, so a status
	// dropped while this read ran cannot leave an entry behind.
	return newRedactedView(st)
}

// IsPaused reports whether reconciliation is paused for an app.
func (c *Controller) IsPaused(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLocked(name).paused
}

// SetReconcilePaused pauses or resumes reconciliation for an app (TUI `P`). An
// error means that it did, but a restart of seagull forgets it.
func (c *Controller) SetReconcilePaused(name string, paused bool) error {
	err := c.setPaused(name, paused)
	action, summary := "resume-reconcile", "reconciliation resumed"
	if paused {
		action, summary = "pause-reconcile", "reconciliation paused — manual operations window"
	}
	c.appendEvent(model.Event{Time: time.Now(), App: name, Action: action, Result: "ok", Summary: summary, By: model.ByRequest})
	return err
}

// Names returns the managed app names in stable order.
func (c *Controller) Names() []string {
	apps := c.appList()
	out := make([]string, 0, len(apps))
	for _, a := range apps {
		out = append(out, a.Name)
	}
	return out
}

// Statuses returns every app's status, in name order, with InFlight and LastDeploy set and
// AutoSync and Paused as they are now. Desired and Live are the snapshot copies
// (see snapshotProject): the store's own status is never touched.
func (c *Controller) Statuses() []model.AppStatus {
	list := c.Store.List()
	out := make([]model.AppStatus, 0, len(list))
	src := map[string]model.App{}
	for _, a := range c.appList() {
		src[a.Name] = a
	}
	for _, st := range list {
		cp := *st
		if a, ok := src[st.App]; ok {
			cp.Repo, cp.Ref = source.RedactURL(a.Repo), a.Ref
			// The stored copy of autoSync is written by a pass only: a SetApp
			// or a draft's toggle must show at once, before the next pass.
			cp.AutoSync = a.AutoSync
			if a.Interval > 0 {
				cp.Interval = config.DurationText(a.Interval)
			}
		}
		// One look at the slot, so its three fields are of one pass.
		c.mu.Lock()
		s := c.peekLocked(st.App)
		var runs slot
		if s.slot != nil {
			runs = *s.slot
		}
		c.mu.Unlock()
		cp.InFlight, cp.InFlightSince, cp.InFlightAction = s.slot != nil, runs.start, runs.action
		// Likewise a P or stop: the stored Paused can be a pass's older copy.
		cp.Paused = s.paused
		cp.LastDeploy = s.lastDeploy
		v := c.redactedFor(st)
		cp.Desired = v.outDesired
		cp.Live = v.outLive
		out = append(out, cp)
	}
	return out
}

// Subscribe returns a coalescing change channel: a value arrives after any
// status write, event, or in-flight start/end. The func unsubscribes.
func (c *Controller) Subscribe() (<-chan struct{}, func()) {
	return c.Store.Subscribe()
}

// notify hands the events of a pass to the notifier, if any. Notify does not
// block, so holding mu here keeps a reload from closing the notifier mid-hand-off.
func (c *Controller) notify(evs []notify.Event) {
	if len(evs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.notifier == nil {
		return
	}
	for _, ev := range evs {
		c.notifier.Notify(ev)
	}
}

// ConfigAppCount returns how many apps the config has. It counts them from the
// config, not the statuses: the first pass has not stored one yet at start.
func (c *Controller) ConfigAppCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.cfgApps)
}

// sameSource reports whether two settings of one app deploy the same thing to
// the same place: repo, ref, path and host.
func sameSource(a, b model.App) bool {
	return a.Repo == b.Repo && a.Ref == b.Ref && a.Path == b.Path && a.Host == b.Host
}
