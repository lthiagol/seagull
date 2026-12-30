package app

import (
	"context"
	"sort"
	"strings"
	stdsync "sync"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

// orphanScanEvery is the background orphan scan's interval. A stale checkout
// must be seen stale by one scan and still stale a full interval later before
// it is removed.
const orphanScanEvery = time.Minute

// Orphans scans every host for compose-labelled networks/volumes that no
// configured app owns, and for checkouts a container binds, caches the result
// (sidebar alerts read the cache) and returns it. It never removes anything:
// the background scan does (see scanOrphans). Known projects include each
// app's compose-declared name (`name:`), which can differ from the app name, and
// the projects the apps hold a claim on.
func (c *Controller) Orphans(ctx context.Context) []model.Orphan {
	return c.orphanReport(ctx, false)
}

// orphanReport is one orphan scan. remove lets it delete stale checkouts.
func (c *Controller) orphanReport(ctx context.Context, remove bool) []model.Orphan {
	c.mu.Lock()
	apps := append([]model.App(nil), c.apps...)
	runtimes := make(map[string]runtime.Runtime, len(c.runtimes))
	for host, rt := range c.runtimes {
		runtimes[host] = rt
	}
	known := map[string]map[string]bool{} // host -> configured project names
	// A failed load leaves a status without the compose name, but the app still
	// holds its project.
	for key := range c.claims {
		host, project, _ := strings.Cut(key, "\x00")
		if known[host] == nil {
			known[host] = map[string]bool{}
		}
		known[host][project] = true
	}
	claimed := make(map[string]bool, len(c.claimOf)) // on the app's own host: a reload may have moved it
	for _, a := range apps {
		claimed[a.Name] = strings.HasPrefix(c.claimOf[a.Name], a.Host+"\x00")
	}
	c.mu.Unlock()
	// Hosts with an app that never loaded since the start: any project there may
	// be its own, so none is called an orphan (UnreconciledApps tells the user).
	unsure := map[string]bool{}
	for _, a := range apps {
		if known[a.Host] == nil {
			known[a.Host] = map[string]bool{}
		}
		known[a.Host][a.Name] = true
		if a.Project != "" {
			known[a.Host][a.Project] = true
		}
		if st, ok := c.Store.Get(a.Name); ok && st.Desired != nil && st.Desired.Name != "" {
			known[a.Host][st.Desired.Name] = true
		} else if !claimed[a.Name] && a.Project == "" {
			unsure[a.Host] = true
		}
	}

	// Hosts are scanned in parallel, each under its own deadline: a hung host
	// must not use up a healthy host's budget. A host that fails keeps its
	// entries from the last scan, so its alerts do not flap.
	c.mu.Lock()
	prev := c.orphans
	c.mu.Unlock()
	type hostScan struct {
		found    []model.Orphan
		binds    []model.Bind
		ok       bool // every scan the host supports worked
		bindsErr bool // the host's bind list failed: its checkouts are unknown
	}
	scans := make(map[string]hostScan, len(runtimes))
	var smu stdsync.Mutex
	var wg stdsync.WaitGroup
	for host, rt := range runtimes {
		ri, isRI := rt.(runtime.ResourceInspector)
		bl, isBL := rt.(runtime.BindLister)
		if !isRI && !isBL {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			hctx, cancel := context.WithTimeout(ctx, c.scanBound())
			defer cancel()
			sc := hostScan{ok: true}
			if isRI {
				var found []model.Orphan
				nets, nerr := ri.AllNetworks(hctx)
				for _, n := range nets {
					if n.Project != "" && !known[host][n.Project] && !unsure[host] {
						found = append(found, model.Orphan{Host: host, Kind: "network", Name: n.Name, Project: n.Project})
					}
				}
				vols, verr := ri.AllVolumes(hctx)
				for _, v := range vols {
					if v.Project != "" && !known[host][v.Project] && !unsure[host] {
						found = append(found, model.Orphan{Host: host, Kind: "volume", Name: v.Name, Project: v.Project})
					}
				}
				sc.found = found
				sc.ok = nerr == nil && verr == nil
			}
			if isBL {
				binds, berr := bl.AllBinds(hctx)
				sc.binds = binds
				sc.bindsErr = berr != nil
				sc.ok = sc.ok && berr == nil
			}
			smu.Lock()
			scans[host] = sc
			smu.Unlock()
		}()
	}
	wg.Wait()
	// A caller that left cut the scan short, which says nothing about the hosts:
	// the last report stays.
	if ctx.Err() != nil {
		return prev
	}
	var out []model.Orphan
	incomplete := false
	binds := map[string][]model.Bind{}
	bindsKnown := true
	for host, sc := range scans {
		binds[host] = sc.binds
		bindsKnown = bindsKnown && !sc.bindsErr
		if sc.ok {
			out = append(out, sc.found...)
			continue
		}
		// A host that fails to scan must not silently lose its orphan
		// entries — keep the last ones and surface the incompleteness.
		incomplete = true
		for _, o := range prev {
			// Checkouts are listed afresh from the binds that worked, below:
			// keeping last scan's too would list a dir twice.
			if o.Host != host || (o.Kind == "checkout" && !sc.bindsErr) {
				continue
			}
			out = append(out, o)
		}
	}
	// Checkouts are only seagull's own cache, so they need no host: the dirs
	// are listed after the hosts, and the owners are read after both.
	out = append(out, c.checkoutOrphans(c.git, c.checkoutDirs(c.git.CacheDir), binds, bindsKnown, remove)...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	c.mu.Lock()
	c.orphans = out
	c.orphansIncomplete = incomplete
	c.mu.Unlock()
	return out
}

// OrphansIncomplete reports whether the last orphan scan could not reach
// every host (the report is then a lower bound).
func (c *Controller) OrphansIncomplete() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.orphansIncomplete
}

// UnreconciledApps returns the number of configured apps with no successful
// reconcile yet — the orphan report may be incomplete for them.
func (c *Controller) UnreconciledApps() int {
	n := 0
	for _, a := range c.appList() {
		if st, ok := c.Store.Get(a.Name); !ok || st.Desired == nil {
			n++
		}
	}
	return n
}

// defaultScanTimeout bounds a background orphan scan, an image inspect or a
// read of a project's containers outside a pass: the
// docker client has no request timeout, and a host that hangs with its
// connection up would otherwise block the scan forever.
const defaultScanTimeout = 30 * time.Second

func (c *Controller) scanBound() time.Duration {
	if c.scanTimeout > 0 {
		return c.scanTimeout
	}
	return defaultScanTimeout
}

// listBounded reads a project's containers within scanBound.
func (c *Controller) listBounded(ctx context.Context, rt runtime.Runtime, project string) ([]model.Container, error) {
	ctx, cancel := context.WithTimeout(ctx, c.scanBound())
	defer cancel()
	return rt.ListContainers(ctx, project)
}

// scanOrphans is the poll loop's orphan scan: each host bounded by scanBound
// (see Orphans), and it removes stale checkouts. It is skipped while the
// previous one still runs, so a hung host cannot pile up a goroutine (and an
// ssh process) per minute.
func (c *Controller) scanOrphans(ctx context.Context) {
	if !c.orphanRun.CompareAndSwap(false, true) {
		return
	}
	defer c.orphanRun.Store(false)
	c.orphanReport(ctx, true)
}
