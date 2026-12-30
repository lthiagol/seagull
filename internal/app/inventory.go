package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/updates"
)

// inventoryTTL is how long a host's inventory read answers later calls: the
// TUI polls, and listing a busy host each time is wasted work.
const inventoryTTL = 5 * time.Second

// inventoryBound bounds one host's inventory read.
const inventoryBound = 10 * time.Second

// inventoryEntry is a host's last inventory read and when it was taken.
type inventoryEntry struct {
	at  time.Time
	inv model.HostInventory
}

// Inventory lists everything on host (model.HostInventory), each container
// classified by owner. A read within inventoryTTL of the host's last one
// returns that copy. An unknown host is model.ErrNoHost; a runtime that cannot
// list the host is model.ErrInventoryUnsupported.
func (c *Controller) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	c.mu.Lock()
	c.dropStaleInventoriesLocked()
	c.mu.Unlock()
	rt, ok := c.runtimeFor(host)
	if !ok {
		return model.HostInventory{}, fmt.Errorf("%w: %q", model.ErrNoHost, host)
	}
	inv, ok := rt.(runtime.Inventorier)
	if !ok {
		return model.HostInventory{}, model.ErrInventoryUnsupported
	}
	c.mu.Lock()
	last, cached := c.inventories[host]
	c.mu.Unlock()
	if cached && c.clock().Sub(last.at) < inventoryTTL {
		return last.inv.Clone(), nil
	}

	// The read outlives the caller: a client that gave up still fills the cache
	// for the next poll. Only inventoryBound limits it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inventoryBound)
	defer cancel()
	raw, err := inv.Inventory(ctx)
	if err != nil {
		return model.HostInventory{}, err
	}
	out := c.classify(host, raw)
	c.mu.Lock()
	c.inventories[host] = inventoryEntry{at: out.At, inv: out.Clone()}
	c.mu.Unlock()
	return out, nil
}

// dropStaleInventoriesLocked forgets every host's inventory that is past its
// TTL, so a host no one polls any more does not keep its last read. It runs on
// each read (no timer). Callers hold c.mu.
func (c *Controller) dropStaleInventoriesLocked() {
	now := c.clock()
	for host, e := range c.inventories {
		if now.Sub(e.at) >= inventoryTTL {
			delete(c.inventories, host)
		}
	}
}

// classify sets the host and the read time, each container's owner and each
// image's update flag. A compose project belongs to the app that deploys it:
// first the project the controller's claim says each app holds, then the names
// an app loads under, and last the bare app names, for projects nothing else
// names. Other projects are the compose project's own; a container with none is
// standalone.
func (c *Controller) classify(host string, raw model.HostInventory) model.HostInventory {
	type claim struct {
		owner model.Owner
		name  string
	}
	type held struct {
		app   model.App
		owner model.Owner
	}
	c.mu.Lock()
	var apps []held
	for _, a := range c.apps {
		if a.Host != host {
			continue
		}
		owner := model.OwnerApp
		switch {
		case c.isPreview(a.Name):
			owner = model.OwnerPreview
		case c.draftNames[a.Name] && !c.owned[a.Name]:
			owner = model.OwnerDraft
		}
		apps = append(apps, held{app: a, owner: owner})
	}
	// The claims are the projects the apps load: the source orphanReport and
	// the reconcile path check against.
	claimed := map[string]string{} // project -> the app or draft that holds it
	for key, owner := range c.claims {
		if p, ok := strings.CutPrefix(key, host+"\x00"); ok {
			claimed[p] = owner
		}
	}
	c.mu.Unlock()

	byName := map[string]held{}
	for _, h := range apps {
		byName[h.app.Name] = h
	}
	claims := map[string]claim{}
	for p, owner := range claimed {
		if h, ok := byName[owner]; ok {
			claims[p] = claim{owner: h.owner, name: h.app.Name}
		}
	}
	// Without a claim (an app whose load failed), the names it loads under.
	for _, h := range apps {
		var desired *model.ComposeProject
		if st, ok := c.Store.Get(h.app.Name); ok {
			desired = st.Desired
		}
		names := []string{model.ProjectOf(h.app, desired), h.app.Project}
		if desired != nil {
			names = append(names, desired.Name)
		}
		for _, p := range names {
			if _, taken := claims[p]; p != "" && !taken {
				claims[p] = claim{owner: h.owner, name: h.app.Name}
			}
		}
	}
	// The bare app name is the last fallback, so an app named like another
	// app's project cannot take that project.
	for _, h := range apps {
		if _, taken := claims[h.app.Name]; !taken {
			claims[h.app.Name] = claim{owner: h.owner, name: h.app.Name}
		}
	}

	// An image is updatable when a service of an app on this host has a newer
	// version of its tag (the update check's answer, kept per app).
	updatable := map[string]bool{}
	for _, st := range c.Store.List() {
		if st.Host != host {
			continue
		}
		for _, su := range st.Updates {
			updatable[imageKey(su.Image)] = true
		}
	}

	for i := range raw.Containers {
		ct := &raw.Containers[i]
		switch cl, ok := claims[ct.Project]; {
		case ct.Project == "":
			ct.Owner = model.OwnerStandalone
		case ok:
			ct.Owner, ct.OwnerName = cl.owner, cl.name
		default:
			ct.Owner, ct.OwnerName = model.OwnerCompose, ct.Project
		}
	}
	for i := range raw.Images {
		for _, tag := range raw.Images[i].Tags {
			if updatable[imageKey(tag)] {
				raw.Images[i].Update = true
			}
		}
	}
	raw.Host = host
	raw.At = c.clock()
	return raw
}

// imageKey is the form an image reference is matched in. A Docker Hub reference
// reads the way docker lists it: redis, docker.io/library/redis:latest and
// redis:latest are one image. Any other reference is matched as written.
func imageKey(ref string) string {
	img, err := updates.ParseHub(ref)
	if err != nil {
		return ref
	}
	return img.Repo + ":" + img.Tag
}
