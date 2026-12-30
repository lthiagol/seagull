package app

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/source"
)

// checkoutOrphans decides the checkouts under the repos dir (dirs, as listed).
// One that an app or preview owns is left alone. One that a container binds is
// listed, per host. The rest are stale: a stale checkout is removed by the
// background scan (remove) once the previous scan, one interval earlier, found
// it stale too. A failed removal is listed. While a host's binds are unknown
// (bindsKnown false) nothing is removed, since that host may hold a dir.
func (c *Controller) checkoutOrphans(g *source.Git, dirs []string, binds map[string][]model.Bind, bindsKnown, remove bool) []model.Orphan {
	now := c.clock()
	reposBase := reposNames(g.CacheDir)
	var out []model.Orphan
	var doomed []string
	c.mu.Lock()
	owned := c.ownedKeysLocked(g)
	listed := map[string]bool{}
	for _, dir := range dirs {
		listed[dir] = true
		key := filepath.Base(dir)
		if owned[key] {
			delete(c.staleSince, dir)
			continue
		}
		if held := holders(dir, key, reposBase, binds); len(held) > 0 {
			delete(c.staleSince, dir)
			out = append(out, held...)
			continue
		}
		if !bindsKnown {
			continue
		}
		first, seen := c.staleSince[dir]
		if !seen {
			c.staleSince[dir] = now
			continue
		}
		if remove && now.Sub(first) >= orphanScanEvery && !recentlyWritten(dir, now) {
			doomed = append(doomed, dir)
		}
	}
	for dir := range c.staleSince {
		if !listed[dir] {
			delete(c.staleSince, dir)
		}
	}
	c.mu.Unlock()

	for _, dir := range doomed {
		removed, err := g.ForgetIf(filepath.Base(dir), func() bool { return c.stillStale(g, dir) })
		if err == nil {
			// Not removed: it was claimed or written since the decision. The
			// next scan decides again.
			if removed {
				c.log.Info("removed stale checkout", "dir", dir)
				c.mu.Lock()
				delete(c.staleSince, dir)
				c.mu.Unlock()
			}
			continue
		}
		// The dir stays stale, so the next scan retries and lists it again.
		c.log.Warn("remove stale checkout failed", "dir", dir, "err", err)
		out = append(out, model.Orphan{Kind: "checkout", Name: dir, Project: "remove failed: " + err.Error()})
	}
	return out
}

// slotApp is appFor for the holder of the app's in-flight slot that is about to
// use its checkout. The checkout of the app as it is now belongs to the slot until
// end gives that back: a reload may move or remove the app meanwhile, while compose
// still reads the files. The use may leave containers that bind the checkout, so a
// scan that found it stale before starts over.
func (c *Controller) slotApp(name string) (model.App, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.appLocked(name)
	if !ok {
		return a, false
	}
	key := c.git.CheckoutKey(a)
	if s := c.states[name]; s != nil && s.slot != nil {
		s.slot.checkout = key
	}
	delete(c.staleSince, filepath.Join(c.git.CacheDir, key))
	return a, true
}

// ownedKeysLocked are the checkout keys the config apps, the previews and the
// passes and actions that run now own. The caller holds c.mu.
func (c *Controller) ownedKeysLocked(g *source.Git) map[string]bool {
	owned := map[string]bool{}
	for _, a := range c.apps {
		owned[g.CheckoutKey(a)] = true
	}
	for _, e := range c.previews.List() {
		owned[e.Checkout] = true
	}
	for _, s := range c.states {
		if s.slot != nil {
			owned[s.slot.checkout] = true
		}
	}
	return owned
}

// stillStale re-checks a doomed checkout under its key's lock (ForgetIf): nothing
// owns it, nothing used it since the scan decided, and it is still quiet. A use
// that begins after this check loads first, which waits for the key's lock: it
// finds no checkout, so a pass clones anew and a stop or start is refused.
func (c *Controller) stillStale(g *source.Git, dir string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, stale := c.staleSince[dir]
	return stale && !c.ownedKeysLocked(g)[filepath.Base(dir)] && !recentlyWritten(dir, c.clock())
}

// holders are the orphan entries of a checkout dir (key is its base name) that
// containers bind: one per host, naming the projects of those containers.
func holders(dir, key string, reposBase []string, binds map[string][]model.Bind) []model.Orphan {
	var out []model.Orphan
	for host, list := range binds {
		held := false
		projects := map[string]bool{}
		for _, b := range list {
			if !bindHolds(b.Source, key, reposBase) {
				continue
			}
			held = true
			if b.Project != "" {
				projects[b.Project] = true
			}
		}
		if !held {
			continue
		}
		names := make([]string, 0, len(projects))
		for p := range projects {
			names = append(names, p)
		}
		sort.Strings(names)
		out = append(out, model.Orphan{Host: host, Kind: "checkout", Name: dir, Project: strings.Join(names, ", ")})
	}
	return out
}

// bindHolds reports whether the bind source src is inside the checkout called key:
// a path segment equals key and the segment before it is one of the repos
// dir's names (reposNames). Keys are random hex, so this cannot match an
// unrelated path. It needs no resolved paths: docker reports a source as
// compose sent it, which may go through a symlink or be relative.
func bindHolds(src, key string, reposBase []string) bool {
	seg := strings.Split(filepath.Clean(src), string(filepath.Separator))
	for i := 1; i < len(seg); i++ {
		if seg[i] != key {
			continue
		}
		for _, b := range reposBase {
			if seg[i-1] == b {
				return true
			}
		}
	}
	return false
}

// reposNames are the names the repos dir goes by: as configured, and as its
// symlinks resolve (repos may itself be a link to a dir named otherwise, and a
// bind spelled with the real path must still hold its checkout).
func reposNames(cacheDir string) []string {
	names := []string{filepath.Base(cacheDir)}
	if r, err := filepath.EvalSymlinks(cacheDir); err == nil && filepath.Base(r) != names[0] {
		names = append(names, filepath.Base(r))
	}
	return names
}

// checkoutDirs lists the checkouts under root: real directories named like a
// checkout key. A clone that was cut (source.CloneSuffix) counts as its
// checkout, which goes together with it. Symlinks, files and other names are
// not seagull's to remove.
func (c *Controller) checkoutDirs(root string) []string {
	ents, err := os.ReadDir(root)
	if err != nil {
		if !os.IsNotExist(err) {
			c.log.Warn("list checkouts", "dir", root, "err", err)
		}
		return nil
	}
	var out []string
	for _, e := range ents {
		key := strings.TrimSuffix(e.Name(), source.CloneSuffix)
		if !isCheckoutKey(key) {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(root, e.Name())); err != nil || !fi.IsDir() {
			continue
		}
		if dir := filepath.Join(root, key); !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return out
}

// isCheckoutKey: the 24 lowercase hex digits source.Git names a checkout by.
func isCheckoutKey(name string) bool {
	if len(name) != 24 {
		return false
	}
	for _, r := range name {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// checkoutQuiet is how long a checkout must go unwritten before it may be
// removed. A clone made for an app or preview that is not registered yet (a
// preview clones before its entry is saved; a reload adds an app after the
// owners were read) is fresh, so it is never taken for stale.
const checkoutQuiet = 10 * time.Minute

// recentlyWritten reports whether dir, the clone being made for it, or the .git
// of either was modified within checkoutQuiet of now. An unreadable dir counts
// as recent: when in doubt, keep it.
func recentlyWritten(dir string, now time.Time) bool {
	clone := dir + source.CloneSuffix
	for _, p := range []string{dir, filepath.Join(dir, ".git"), clone, filepath.Join(clone, ".git")} {
		fi, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return true
		}
		if now.Sub(fi.ModTime()) < checkoutQuiet {
			return true
		}
	}
	return false
}
