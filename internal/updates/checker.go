package updates

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lthiagol/seagull/internal/atomicfile"
	"github.com/lthiagol/seagull/internal/model"
)

// maxConcurrent bounds the registry requests in flight.
const maxConcurrent = 2

// retryWait is how long after a run that missed something the next one comes,
// when the registry named no delay.
const retryWait = time.Hour

// minBackoff is the shortest back-off after a rate limit, whatever the
// registry's Retry-After says.
const minBackoff = time.Minute

// maxBackoff is the longest: one odd reply must not switch the check off.
const maxBackoff = 24 * time.Hour

// Observation is one service's image as the controller sees it. RepoDigests
// are the repo digests ("repo@sha256:...") of the image its running container
// uses; empty when unknown or not needed.
type Observation struct {
	App         string
	Service     string
	Image       string
	RepoDigests []string
	// Unseen says the service's container could not be read, so having no
	// RepoDigests does not mean that nothing runs.
	Unseen bool
}

// Options are the settings of one run.
type Options struct {
	// Force checks every image now, not only those last checked an
	// interval ago.
	Force    bool
	Interval time.Duration
	// Jitter is the most a run's next due time may slip, as a fraction of
	// Interval; each run draws its own.
	Jitter float64
	// Complete says the observations cover every configured app. Only then
	// are the answers and the reported keys of images no observed service
	// runs dropped: an app that did not load, or was not looked at yet, would
	// otherwise lose its updates and have them reported again. A run that is
	// not complete is followed by another after retryWait.
	Complete bool
}

// Result counts what a run did.
type Result struct {
	Checked     int  // images looked up
	Unsupported int  // images outside Docker Hub, skipped
	RateLimited bool // the registry asked to slow down during this run
	// BackoffUntil is set while the registry's back-off holds (this run or an
	// earlier one). A run inside it looks up nothing, forced or not.
	BackoffUntil time.Time
}

// Checker finds newer images and keeps the answers. Results persist in one
// JSON file (atomic writes), so a restart does not look again inside the
// interval. Nothing is pulled or changed.
//
// Registry I/O runs without mu: a run plans under mu, looks up unlocked and
// merges under mu again. State is written to disk without mu too, so a
// blocked registry never stalls Available, Due or MarkNotified.
type Checker struct {
	reg  Registry
	path string // "" keeps the state in memory only
	log  *slog.Logger
	now  func() time.Time
	rand func() float64

	runMu  sync.Mutex // one run at a time
	saveMu sync.Mutex // one file write at a time (taken before mu)
	mu     sync.Mutex // guards st
	st     state
}

// state is the persisted check state.
type state struct {
	// LastRun is what the next run counts from: the last run, or after one
	// that missed nothing the oldest answer it left in place.
	LastRun time.Time `json:"lastRun"`
	RetryAt time.Time `json:"retryAt"`
	Jitter  float64   `json:"jitter"` // this run's slip, as a fraction of the interval
	// Missed says the last run left something out: a lookup that failed or
	// was not reached, or an app it could not see.
	Missed bool `json:"missed,omitempty"`
	// Images are keyed by the image reference as written.
	Images map[string]*imageEntry `json:"images"`
	// Locals are the digests of the running images' repo digests that name
	// the image's Hub repo, keyed by localKey.
	Locals map[string][]string `json:"locals"`
	// Notified holds the keys already reported (ntfy and events), so each
	// update is reported once.
	Notified map[string]bool `json:"notified"`
}

// imageEntry is what the registry said about one image.
type imageEntry struct {
	CheckedAt    time.Time `json:"checkedAt"`
	Latest       string    `json:"latest,omitempty"`       // newest same-major tag (pinned tags)
	Major        string    `json:"major,omitempty"`        // newest higher-major tag (pinned tags)
	RemoteDigest string    `json:"remoteDigest,omitempty"` // tag digest (floating tags)
}

// New builds a checker over reg. path is the state file ("" for memory
// only). A state file that does not parse is moved aside to path+".corrupt"
// (logged at WARN) and the checker starts empty. One that cannot be read is left
// alone: the checker starts empty and saves nothing.
func New(reg Registry, path string, log *slog.Logger) *Checker {
	k := &Checker{
		reg:  reg,
		path: path,
		log:  log,
		now:  time.Now,
		rand: rand.Float64,
		st:   emptyState(),
	}
	if path == "" {
		return k
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return k
	}
	if err != nil {
		// The file may be good: a save would replace it with less.
		log.Error("read update checks, this run keeps them in memory only", "err", err)
		k.path = ""
		return k
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		moved := path + ".corrupt"
		if rerr := os.Rename(path, moved); rerr != nil {
			log.Error("update checks corrupt and not movable, starting empty", "file", path, "err", err, "rename_err", rerr)
		} else {
			log.Warn("update checks corrupt, moved aside, starting empty", "file", moved, "err", err)
		}
		return k
	}
	if st.Images == nil {
		st.Images = map[string]*imageEntry{}
	}
	if st.Locals == nil {
		st.Locals = map[string][]string{}
	}
	if st.Notified == nil {
		st.Notified = map[string]bool{}
	}
	k.st = st
	return k
}

func emptyState() state {
	return state{Images: map[string]*imageEntry{}, Locals: map[string][]string{}, Notified: map[string]bool{}}
}

// localKey names one service's running image digests.
func localKey(app, service, image string) string {
	return app + "/" + service + " " + image
}

// hubDigests are the digests among repoDigests whose repo is the Hub repo
// repo (docker.io/library/nginx and nginx both name library/nginx). Other
// repos, and other registries, are not the image the tag names.
func hubDigests(repo string, repoDigests []string) []string {
	var out []string
	for _, rd := range repoDigests {
		name, digest, ok := strings.Cut(rd, "@")
		if !ok {
			continue
		}
		if ref, err := ParseHub(name); err == nil && ref.Repo == repo {
			out = append(out, digest)
		}
	}
	return out
}

// ahead reports whether the saved time t is still to come. One more than limit
// away was saved by a clock that has been corrected since: it counts as passed.
func ahead(now, t time.Time, limit time.Duration) bool {
	return now.Before(t) && !t.After(now.Add(limit))
}

// Due reports whether a run is due: interval (plus this run's jitter) has
// passed since the oldest answer. After a rate limit it is due when the back-off is
// over, and after a run that missed something once retryWait has passed.
func (k *Checker) Due(interval time.Duration) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	if !k.st.RetryAt.IsZero() {
		return !ahead(now, k.st.RetryAt, maxBackoff)
	}
	wait := time.Duration(float64(interval) * (1 + k.st.Jitter))
	if k.st.Missed {
		wait = retryWait
	}
	return !ahead(now, k.st.LastRun.Add(wait), wait)
}

// Run looks up the images of obs that are due (all of them with opts.Force)
// and saves the answers. Each image is looked up once however many services
// use it, the oldest answer first. A rate limit stops the run; the next run
// waits for the registry's Retry-After, or retryWait when it named none, and
// asks the images this one did not reach. While a back-off holds,
// Run looks up nothing and reports it in Result.BackoffUntil.
func (k *Checker) Run(ctx context.Context, obs []Observation, opts Options) Result {
	k.runMu.Lock()
	defer k.runMu.Unlock()

	k.mu.Lock()
	now := k.now()
	var res Result
	locals := map[string][]string{}
	var order []string
	seen := map[string]bool{}
	// A floating tag is looked up only when some service runs it: without a
	// running digest there is nothing to compare.
	running := map[string]bool{}
	read := map[string]bool{} // the localKeys whose containers this run read
	for _, o := range obs {
		ref, err := ParseHub(o.Image)
		if errors.Is(err, ErrDigestPinned) {
			continue
		}
		if err != nil {
			if !seen[o.Image] {
				res.Unsupported++
			}
			seen[o.Image] = true
			continue
		}
		if !pinned(ref.Tag) {
			key := localKey(o.App, o.Service, o.Image)
			read[key] = !o.Unseen
			if d := hubDigests(ref.Repo, o.RepoDigests); len(d) > 0 {
				locals[key] = d
				running[o.Image] = true
			}
		}
		if !seen[o.Image] {
			seen[o.Image] = true
			order = append(order, o.Image)
		}
	}
	if res.Unsupported > 0 {
		k.log.Debug("update check: images skipped (not Docker Hub)", "count", res.Unsupported)
	}

	// Entries of images no longer observed are dropped, once every app is seen.
	images := make(map[string]*imageEntry, len(order))
	if !opts.Complete {
		maps.Copy(images, k.st.Images)
	}
	// The digest of a service whose container could not be read stays, and in a
	// run that is not complete so does that of a service that is not in obs.
	for key, d := range k.st.Locals {
		wasRead, observed := read[key]
		if (observed && !wasRead) || (!observed && !opts.Complete) {
			locals[key] = d
		}
	}
	var due, asked []string // asked: every image that is looked up when due
	for _, img := range order {
		e := k.st.Images[img]
		if e == nil {
			e = &imageEntry{}
		}
		images[img] = e
		if ref, err := ParseHub(img); err == nil && !pinned(ref.Tag) && !running[img] {
			continue // floating, and no service runs it: nothing to compare
		}
		asked = append(asked, img)
		if opts.Force || !ahead(now, e.CheckedAt.Add(opts.Interval), opts.Interval) {
			due = append(due, img)
		}
	}
	// A run that a rate limit stops must not leave out the same images each time.
	slices.SortStableFunc(due, func(a, b string) int {
		return images[a].CheckedAt.Compare(images[b].CheckedAt)
	})
	k.st.Images, k.st.Locals = images, locals
	// Before the back-off return, so the state saved below keeps the prune.
	if opts.Complete {
		k.pruneNotifiedLocked(obs)
	}
	if ahead(now, k.st.RetryAt, maxBackoff) {
		res.BackoffUntil = k.st.RetryAt
		k.mu.Unlock()
		k.log.Debug("update check: registry back-off holds, no lookups", "until", res.BackoffUntil)
		k.save()
		return res
	}
	k.mu.Unlock()

	found, rl := k.lookup(ctx, due, now, &res)

	k.mu.Lock()
	for img, e := range found {
		k.st.Images[img] = e
	}
	k.st.LastRun = now
	k.st.Jitter = opts.Jitter * k.rand()
	k.st.RetryAt = time.Time{}
	k.st.Missed = len(found) < len(due) || !opts.Complete
	if !k.st.Missed {
		// A run that only asked what an earlier one missed must not make the
		// other answers wait a whole interval more.
		for _, img := range asked {
			if at := k.st.Images[img].CheckedAt; at.Before(k.st.LastRun) {
				k.st.LastRun = at
			}
		}
	}
	if rl != nil {
		res.RateLimited = true
		wait := retryWait
		if rl.RetryAfter > 0 {
			wait = min(max(rl.RetryAfter, minBackoff), maxBackoff)
		}
		k.st.RetryAt = now.Add(wait)
		res.BackoffUntil = k.st.RetryAt
		k.log.Warn("update check: registry rate limit, next check later", "retry_after", wait)
	}
	k.mu.Unlock()
	k.save()
	return res
}

// lookup fetches the due images with maxConcurrent requests in flight, without
// holding mu. It returns the entries it got and the rate-limit error that
// stopped the run, if any. Entries of images it did not reach are absent.
func (k *Checker) lookup(ctx context.Context, due []string, now time.Time, res *Result) (map[string]*imageEntry, *RateLimitError) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex // guards res, out and rl
		rl  *RateLimitError
		sem = make(chan struct{}, maxConcurrent)
		out = map[string]*imageEntry{}
	)
	for _, img := range due {
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(img string) {
			defer wg.Done()
			defer func() { <-sem }()
			e := &imageEntry{}
			err := k.fetch(ctx, img, e, now)
			mu.Lock()
			defer mu.Unlock()
			res.Checked++
			var r *RateLimitError
			switch {
			case err == nil:
				out[img] = e
			case errors.Is(err, ErrNotFound):
				e.CheckedAt = now
				out[img] = e
				k.log.Debug("update check: image not found", "image", img)
			case errors.As(err, &r):
				if rl == nil {
					rl = r
					cancel()
				}
			default:
				k.log.Warn("update check failed", "image", img, "err", err)
			}
		}(img)
	}
	wg.Wait()
	return out, rl
}

// fetch fills e from the registry: the newer tags of a pinned tag, or the
// digest of a floating one.
func (k *Checker) fetch(ctx context.Context, img string, e *imageEntry, now time.Time) error {
	ref, err := ParseHub(img)
	if err != nil {
		return err
	}
	if pinned(ref.Tag) {
		tags, err := k.reg.Tags(ctx, ref.Repo)
		if err != nil {
			return err
		}
		e.Latest, e.Major = Newer(ref.Tag, tags)
	} else {
		d, err := k.reg.Digest(ctx, ref.Repo, ref.Tag)
		if err != nil {
			return err
		}
		e.RemoteDigest = d
	}
	e.CheckedAt = now
	return nil
}

// Floating reports whether image is a Docker Hub tag that floats: not a
// patch-level pinned tag, and not pinned by digest. Its running digest is
// what the check compares.
func Floating(image string) bool {
	ref, err := ParseHub(image)
	return err == nil && !pinned(ref.Tag)
}

// Available is the pending update of one service's image, from the saved
// answers. Latest is the newest same-major tag; Major is the newest higher
// major, reported only with allowMajor. Latest is empty when only a new major
// exists. A floating tag reports when a running repo digest of its Hub repo
// is not the digest the tag resolves to now.
func (k *Checker) Available(app, service, image string, allowMajor bool) (model.ServiceUpdate, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	ref, err := ParseHub(image)
	if err != nil {
		return model.ServiceUpdate{}, false
	}
	e := k.st.Images[image]
	if e == nil {
		return model.ServiceUpdate{}, false
	}
	if pinned(ref.Tag) {
		major := ""
		if allowMajor {
			major = e.Major
		}
		if e.Latest == "" && major == "" {
			return model.ServiceUpdate{}, false
		}
		return model.ServiceUpdate{Service: service, Image: image, Kind: "tag", Current: ref.Tag,
			Latest: e.Latest, Major: major, CheckedAt: e.CheckedAt}, true
	}
	locals := k.st.Locals[localKey(app, service, image)]
	if len(locals) == 0 || e.RemoteDigest == "" || slices.Contains(locals, e.RemoteDigest) {
		return model.ServiceUpdate{}, false
	}
	return model.ServiceUpdate{Service: service, Image: image, Kind: "digest", Current: shortDigest(locals[0]),
		Latest: shortDigest(e.RemoteDigest), CheckedAt: e.CheckedAt}, true
}

// shortDigest is the first 12 hex digits of a sha256 digest.
func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}

// pruneNotifiedLocked drops the reported keys whose image no observed service
// runs any more, so the set does not grow with every update ever reported. A
// key that does not parse is kept: it can only forget an update by mistake.
// The caller holds mu.
func (k *Checker) pruneNotifiedLocked(obs []Observation) {
	observed := make(map[string]bool, len(obs))
	for _, o := range obs {
		observed[o.Image] = true
	}
	for key := range k.st.Notified {
		if img, ok := notifiedImage(key); ok && !observed[img] {
			delete(k.st.Notified, key)
		}
	}
}

// notifiedImage is the image a reported key names. Keys read
// "event app/service image → label" and "ntfy image → label"; an image holds
// no spaces, so it is the last word before " → ".
func notifiedImage(key string) (string, bool) {
	// The last arrow: an app name may hold one ("event a → b/svc image → x").
	i := strings.LastIndex(key, " → ")
	if i < 0 {
		return "", false
	}
	before := key[:i]
	return before[strings.LastIndex(before, " ")+1:], true
}

// MarkNotified marks each key as reported and returns, per key, whether it was
// new. The state is written once, when any key was new.
func (k *Checker) MarkNotified(keys []string) []bool {
	fresh := make([]bool, len(keys))
	changed := false
	k.mu.Lock()
	for i, key := range keys {
		if !k.st.Notified[key] {
			k.st.Notified[key] = true
			fresh[i] = true
			changed = true
		}
	}
	k.mu.Unlock()
	if changed {
		k.save()
	}
	return fresh
}

// save writes the state atomically. The JSON is taken under mu, the file is
// written without it, and writes are serialized by saveMu, so the last write
// holds the newest state.
func (k *Checker) save() {
	if k.path == "" {
		return
	}
	k.saveMu.Lock()
	defer k.saveMu.Unlock()
	k.mu.Lock()
	data, err := json.Marshal(k.st)
	k.mu.Unlock()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(k.path), 0o700)
	}
	if err == nil {
		err = atomicfile.Write(k.path, data, 0o600)
	}
	if err != nil {
		k.log.Warn("save update checks", "err", err)
	}
}
