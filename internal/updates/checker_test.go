package updates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRegistry answers from maps and counts the calls per repository.
type fakeRegistry struct {
	mu      sync.Mutex
	tags    map[string][]string // repo -> tags
	digests map[string]string   // repo:tag -> digest
	limit   map[string]bool     // repo -> answer 429
	calls   map[string]int      // "tags repo" or "digest repo:tag" -> count
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{tags: map[string][]string{}, digests: map[string]string{}, limit: map[string]bool{}, calls: map[string]int{}}
}

func (f *fakeRegistry) Tags(_ context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["tags "+repo]++
	if f.limit[repo] {
		return nil, &RateLimitError{RetryAfter: 2 * time.Hour}
	}
	return f.tags[repo], nil
}

func (f *fakeRegistry) Digest(_ context.Context, repo, tag string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["digest "+repo+":"+tag]++
	d, ok := f.digests[repo+":"+tag]
	if !ok {
		return "", ErrNotFound
	}
	return d, nil
}

func (f *fakeRegistry) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fakeRegistry) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

// blockingRegistry holds every tag list until release is closed. entered
// receives once when a call is held.
type blockingRegistry struct {
	*fakeRegistry
	entered chan struct{}
	release chan struct{}
}

func (b *blockingRegistry) Tags(ctx context.Context, repo string) ([]string, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	return b.fakeRegistry.Tags(ctx, repo)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const (
	digestOld   = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	digestNew   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	digestOther = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
)

// clock is a settable time source for a checker.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestChecker(reg Registry, path string, c *clock) *Checker {
	k := New(reg, path, quiet)
	k.now = c.now
	k.rand = func() float64 { return 1 }
	return k
}

var day = 24 * time.Hour

func opts(force bool) Options {
	return Options{Force: force, Interval: day, Jitter: 0.1}
}

func TestRunLooksUpEachImageOnce(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	obs := []Observation{
		{App: "blog", Service: "web", Image: "nginx:1.27.1"},
		{App: "shop", Service: "web", Image: "nginx:1.27.1"},
	}
	res := k.Run(context.Background(), obs, opts(false))
	if res.Checked != 1 {
		t.Errorf("Checked = %d, want 1 (one lookup for two services)", res.Checked)
	}
	if n := reg.count("tags library/nginx"); n != 1 {
		t.Errorf("tags calls = %d, want 1", n)
	}
	for _, app := range []string{"blog", "shop"} {
		su, ok := k.Available(app, "web", "nginx:1.27.1", false)
		if !ok || su.Latest != "1.27.3" || su.Kind != "tag" || su.Current != "1.27.1" {
			t.Errorf("Available(%s) = %+v, %v; want tag 1.27.1 -> 1.27.3", app, su, ok)
		}
	}
}

func TestRunSkipsUnsupportedAndDigestPinned(t *testing.T) {
	reg := newFakeRegistry()
	k := newTestChecker(reg, "", &clock{t: time.Now()})
	res := k.Run(context.Background(), []Observation{
		{App: "a", Service: "s", Image: "ghcr.io/x/y:1.0.0"},
		{App: "a", Service: "t", Image: "nginx@sha256:abc"},
	}, opts(false))
	if res.Unsupported != 1 || res.Checked != 0 {
		t.Errorf("res = %+v, want 1 unsupported and no lookups", res)
	}
	if reg.total() != 0 {
		t.Errorf("registry calls = %d, want none", reg.total())
	}
}

func TestRunRespectsIntervalAndForce(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.2"}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}
	k.Run(context.Background(), obs, opts(false))

	c.t = c.t.Add(time.Hour)
	if res := k.Run(context.Background(), obs, opts(false)); res.Checked != 0 {
		t.Errorf("Checked inside the interval = %d, want 0", res.Checked)
	}
	if res := k.Run(context.Background(), obs, opts(true)); res.Checked != 1 {
		t.Errorf("forced Checked = %d, want 1", res.Checked)
	}
}

func TestDueFollowsIntervalAndJitter(t *testing.T) {
	reg := newFakeRegistry()
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	if !k.Due(day) {
		t.Fatal("a checker that never ran is due")
	}
	k.Run(context.Background(), nil, Options{Interval: day, Jitter: 0.1, Complete: true}) // rand is 1: jitter 10%
	c.t = c.t.Add(day)
	if k.Due(day) {
		t.Error("due one interval after the run: the 10% jitter has not passed")
	}
	c.t = c.t.Add(day / 10)
	if !k.Due(day) {
		t.Error("not due after interval plus jitter")
	}
	if !k.Due(time.Hour) {
		t.Error("a shorter interval (reloaded config) is due sooner")
	}
}

// A 429 stops the run, and the next run waits for the registry's Retry-After
// (2h in the fake), even when the interval is shorter.
func TestRateLimitStopsRunAndBacksOff(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1"}
	reg.limit["library/nginx"] = true
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	res := k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:1.27.1"}}, opts(false))
	if !res.RateLimited || res.BackoffUntil.IsZero() {
		t.Fatalf("res = %+v, want RateLimited with a back-off", res)
	}
	c.t = c.t.Add(time.Hour)
	if k.Due(time.Hour) {
		t.Error("due during the registry back-off")
	}
	c.t = c.t.Add(90 * time.Minute)
	if !k.Due(time.Hour) {
		t.Error("not due after the back-off")
	}
}

// A forced run inside the back-off looks up nothing and says until when.
func TestForcedRunHonoursBackoff(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	reg.limit["library/nginx"] = true
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	obs := []Observation{{App: "a", Service: "web", Image: "nginx:1.27.1"}}
	first := k.Run(context.Background(), obs, opts(true))
	before := reg.total()

	c.t = c.t.Add(time.Minute)
	res := k.Run(context.Background(), obs, opts(true))
	if res.Checked != 0 || reg.total() != before {
		t.Errorf("forced run in the back-off looked up: checked %d, registry calls %d -> %d", res.Checked, before, reg.total())
	}
	if !res.BackoffUntil.Equal(first.BackoffUntil) {
		t.Errorf("BackoffUntil = %v, want %v", res.BackoffUntil, first.BackoffUntil)
	}
	if _, ok := k.Available("a", "web", "nginx:1.27.1", false); ok {
		t.Error("the back-off run answered nothing, so no update")
	}
}

func TestFloatingTagComparesDigests(t *testing.T) {
	reg := newFakeRegistry()
	reg.digests["library/nginx:latest"] = digestNew
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	k.Run(context.Background(), []Observation{
		{App: "blog", Service: "web", Image: "nginx:latest", RepoDigests: []string{"nginx@" + digestOld}},
		{App: "shop", Service: "web", Image: "nginx:latest", RepoDigests: []string{"nginx@" + digestNew}},
	}, opts(false))
	su, ok := k.Available("blog", "web", "nginx:latest", false)
	if !ok || su.Kind != "digest" || su.Current != "111111111111" || su.Latest != "222222222222" {
		t.Errorf("blog = %+v, %v; want a digest update", su, ok)
	}
	if _, ok := k.Available("shop", "web", "nginx:latest", false); ok {
		t.Error("shop runs the newest digest: no update")
	}
}

// The running image may carry several repo digests (a re-pull after the index
// moved), and foreign repos' digests name other images. The update is reported
// only when the tag's digest is none of the Hub repo's running digests.
func TestRunningDigestsAllCounted(t *testing.T) {
	cases := []struct {
		name        string
		repoDigests []string
		want        bool // an update is reported
	}{
		{"several digests, one is current", []string{"nginx@" + digestOld, "nginx@" + digestNew}, false},
		{"only an older digest", []string{"nginx@" + digestOld}, true},
		{"the long repo name is the same repo", []string{"docker.io/library/nginx@" + digestNew}, false},
		{"a foreign repo's digest is not the image", []string{"nginx@" + digestOld, "myreg/nginx@" + digestNew}, true},
		{"only foreign digests: nothing to compare", []string{"myreg/nginx@" + digestOld}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reg := newFakeRegistry()
			reg.digests["library/nginx:latest"] = digestNew
			k := newTestChecker(reg, "", &clock{t: time.Now()})
			k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:latest", RepoDigests: c.repoDigests}}, opts(false))
			_, ok := k.Available("a", "web", "nginx:latest", false)
			if ok != c.want {
				t.Errorf("Available = %v, want %v", ok, c.want)
			}
		})
	}
}

func TestFloatingTagWithNothingRunningIsNotLookedUp(t *testing.T) {
	reg := newFakeRegistry()
	k := newTestChecker(reg, "", &clock{t: time.Now()})
	k.Run(context.Background(), []Observation{{App: "blog", Service: "web", Image: "nginx:latest"}}, opts(false))
	if reg.total() != 0 {
		t.Errorf("registry calls = %d, want none without a running digest", reg.total())
	}
}

func TestAllowMajor(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.2", "2.0.0"}
	k := newTestChecker(reg, "", &clock{t: time.Now()})
	k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:1.27.1"}}, opts(false))
	if su, ok := k.Available("a", "web", "nginx:1.27.1", false); !ok || su.Latest != "1.27.2" || su.Major != "" {
		t.Errorf("default = %+v, %v; want 1.27.2 and no major", su, ok)
	}
	if su, ok := k.Available("a", "web", "nginx:1.27.1", true); !ok || su.Latest != "1.27.2" || su.Major != "2.0.0" {
		t.Errorf("allow_major = %+v, %v; want 1.27.2 with major 2.0.0", su, ok)
	}
}

// Only a higher major is newer: Latest stays empty and Major carries it.
func TestOnlyNewMajorIsReportedAsMajor(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "2.0.0"}
	k := newTestChecker(reg, "", &clock{t: time.Now()})
	k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:1.27.1"}}, opts(false))
	if _, ok := k.Available("a", "web", "nginx:1.27.1", false); ok {
		t.Error("a new major without allow_major is no update")
	}
	su, ok := k.Available("a", "web", "nginx:1.27.1", true)
	if !ok || su.Latest != "" || su.Major != "2.0.0" {
		t.Errorf("allow_major = %+v, %v; want Latest empty and Major 2.0.0", su, ok)
	}
}

func TestMissingTagThenPresent(t *testing.T) {
	reg := newFakeRegistry() // no digest yet: the first lookup is not found
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	k := newTestChecker(reg, path, c)
	k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:latest", RepoDigests: []string{"nginx@" + digestOld}}}, opts(false))
	if _, ok := k.Available("a", "web", "nginx:latest", false); ok {
		t.Error("no remote digest yet: no update")
	}
	reg.digests["library/nginx:latest"] = digestNew
	c.t = c.t.Add(2 * day)
	k.Run(context.Background(), []Observation{{App: "a", Service: "web", Image: "nginx:latest", RepoDigests: []string{"nginx@" + digestOld}}}, opts(false))
	if _, ok := k.Available("a", "web", "nginx:latest", false); !ok {
		t.Error("the digest moved: want an update")
	}
}

// The saved answers and the reported keys survive a restart, so a restart
// neither looks again inside the interval nor reports an update twice.
func TestStateSurvivesRestart(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}

	k := newTestChecker(reg, path, c)
	k.Run(context.Background(), obs, opts(false))
	if fresh := k.MarkNotified([]string{"ntfy nginx:1.27.1 → 1.27.3"}); !fresh[0] {
		t.Fatal("first MarkNotified = false, want true")
	}

	c.t = c.t.Add(time.Hour)
	k2 := newTestChecker(reg, path, c)
	if res := k2.Run(context.Background(), obs, opts(false)); res.Checked != 0 {
		t.Errorf("restart looked again inside the interval: Checked = %d", res.Checked)
	}
	if su, ok := k2.Available("blog", "web", "nginx:1.27.1", false); !ok || su.Latest != "1.27.3" {
		t.Errorf("after restart Available = %+v, %v", su, ok)
	}
	if fresh := k2.MarkNotified([]string{"ntfy nginx:1.27.1 → 1.27.3"}); fresh[0] {
		t.Error("the same update was reported again after a restart")
	}
	if n := reg.count("tags library/nginx"); n != 1 {
		t.Errorf("tags calls = %d, want 1 across the restart", n)
	}
}

// MarkNotified answers per key: a key already marked is not new, a new key is.
func TestMarkNotifiedPerKey(t *testing.T) {
	k := newTestChecker(newFakeRegistry(), "", &clock{t: time.Now()})
	got := k.MarkNotified([]string{"a", "b"})
	if !got[0] || !got[1] {
		t.Fatalf("first marks = %v, want both new", got)
	}
	got = k.MarkNotified([]string{"b", "c"})
	if got[0] || !got[1] {
		t.Errorf("second marks = %v, want [false true]", got)
	}
}

// A run that does not see every app (a restart before the first passes) keeps
// the reported keys. The next complete run, with the image back, reports
// nothing again.
func TestPartialRunKeepsNotifiedKeys(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}
	keys := []string{"event blog/web nginx:1.27.1 → 1.27.3", "ntfy nginx:1.27.1 → 1.27.3"}

	k := newTestChecker(reg, path, c)
	k.Run(context.Background(), obs, opts(false))
	k.MarkNotified(keys)

	c.t = c.t.Add(2 * day)
	k2 := newTestChecker(reg, path, c)
	k2.Run(context.Background(), nil, opts(false))
	if n := len(k2.st.Notified); n != 2 {
		t.Fatalf("partial run kept %d keys, want 2", n)
	}

	full := opts(false)
	full.Complete = true
	k2.Run(context.Background(), obs, full)
	for i, fresh := range k2.MarkNotified(keys) {
		if fresh {
			t.Errorf("key %q was reported again after the partial run", keys[i])
		}
	}
}

// A complete run drops the keys of images no service runs, and the state it
// writes has none of them; the keys of the image still run stay.
func TestCompleteRunDropsKeysOfUnobservedImages(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	k := newTestChecker(reg, path, c)
	k.MarkNotified([]string{
		"event blog/web nginx:1.27.1 → 1.27.3", "ntfy nginx:1.27.1 → 1.27.3",
		"event old/web nginx:1.20.0 → 1.27.3", "ntfy nginx:1.20.0 → 1.27.3",
	})

	full := opts(false)
	full.Complete = true
	k.Run(context.Background(), []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}, full)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"event blog/web nginx:1.27.1 → 1.27.3": true, "ntfy nginx:1.27.1 → 1.27.3": true}
	if !reflect.DeepEqual(st.Notified, want) {
		t.Errorf("notified on disk = %v, want %v", st.Notified, want)
	}
}

// The prune is saved even when the back-off holds the run: the early return
// comes after it.
func TestCompleteRunPrunesDuringBackoff(t *testing.T) {
	reg := newFakeRegistry()
	reg.limit["library/nginx"] = true
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}
	k := newTestChecker(reg, path, c)
	k.Run(context.Background(), obs, opts(false)) // rate limited: back-off for 2h
	k.MarkNotified([]string{"ntfy nginx:1.20.0 → 1.27.3"})

	c.t = c.t.Add(time.Hour)
	full := opts(false)
	full.Complete = true
	res := k.Run(context.Background(), obs, full)
	if res.BackoffUntil.IsZero() || res.Checked != 0 {
		t.Fatalf("res = %+v, want the back-off to hold with no lookups", res)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "nginx:1.20.0") {
		t.Errorf("state saved during the back-off still holds the dropped key: %s", raw)
	}
}

// quotaRegistry answers left tag lists and refuses the rest with refusal.
type quotaRegistry struct {
	*fakeRegistry
	qmu     sync.Mutex
	left    int
	refusal error
}

func (q *quotaRegistry) Tags(ctx context.Context, repo string) ([]string, error) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	if q.left == 0 {
		return nil, q.refusal
	}
	q.left--
	return q.fakeRegistry.Tags(ctx, repo)
}

func (q *quotaRegistry) set(left int, refusal error) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	q.left, q.refusal = left, refusal
}

// sixImages are the observations of six pinned images, and their call keys.
func sixImages() (obs []Observation, keys []string) {
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		obs = append(obs, Observation{App: n, Service: "web", Image: n + ":1.0.0"})
		keys = append(keys, "tags library/"+n)
	}
	return obs, keys
}

func complete() Options {
	o := opts(false)
	o.Complete = true
	return o
}

// A rate limit leaves out half the images. The next run is due at the
// registry's Retry-After, not a day later, and asks only the other half.
func TestRunAfterRateLimitAsksTheMissedImages(t *testing.T) {
	reg := &quotaRegistry{fakeRegistry: newFakeRegistry()}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	obs, keys := sixImages()

	reg.set(3, &RateLimitError{RetryAfter: 90 * time.Second})
	if res := k.Run(context.Background(), obs, complete()); !res.RateLimited {
		t.Fatalf("res = %+v, want RateLimited", res)
	}
	c.t = c.t.Add(89 * time.Second)
	if k.Due(day) {
		t.Error("due before the Retry-After has passed")
	}
	c.t = c.t.Add(time.Second)
	if !k.Due(day) {
		t.Fatal("not due once the Retry-After has passed")
	}
	reg.set(6, nil)
	if res := k.Run(context.Background(), obs, complete()); res.Checked != 3 {
		t.Errorf("second run Checked = %d, want the 3 missed images", res.Checked)
	}
	for _, key := range keys {
		if n := reg.count(key); n != 1 {
			t.Errorf("%s answered %d times, want 1", key, n)
		}
	}
	c.t = c.t.Add(2 * time.Hour)
	if k.Due(day) {
		t.Error("due again 2h after a run that missed nothing")
	}
}

// With every answer out of date, a run asks the oldest answers first. The
// registry refuses a and b, one for each lookup in flight: asked first, they
// would stop the run before any other image.
func TestRunAsksOldestAnswersFirst(t *testing.T) {
	reg := newFakeRegistry()
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	obs, keys := sixImages()

	// d, e and f are answered an hour before a, b and c.
	k.Run(context.Background(), obs[3:], complete())
	c.t = c.t.Add(time.Hour)
	k.Run(context.Background(), obs, complete())

	c.t = c.t.Add(2 * day)
	reg.limit["library/a"], reg.limit["library/b"] = true, true
	k.Run(context.Background(), obs, complete())
	for _, key := range keys[3:] {
		if n := reg.count(key); n != 2 {
			t.Errorf("%s asked %d times, want 2", key, n)
		}
	}
}

// The back-off is Retry-After, a minute at least, a day at most, and an hour
// when the registry named none.
func TestBackoffLength(t *testing.T) {
	cases := []struct{ retryAfter, want time.Duration }{
		{0, time.Hour},
		{5 * time.Second, time.Minute},
		{10 * time.Minute, 10 * time.Minute},
		{365 * day, day},
	}
	for _, tc := range cases {
		reg := &quotaRegistry{fakeRegistry: newFakeRegistry(), refusal: &RateLimitError{RetryAfter: tc.retryAfter}}
		c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
		k := newTestChecker(reg, "", c)
		obs, _ := sixImages()
		res := k.Run(context.Background(), obs, complete())
		if got := res.BackoffUntil.Sub(c.t); got != tc.want {
			t.Errorf("Retry-After %v: back-off = %v, want %v", tc.retryAfter, got, tc.want)
		}
	}
}

// After failed lookups the next run comes in an hour, across a restart too,
// and a forced run need not wait for it.
func TestFailedRunIsRepeatedAfterAnHour(t *testing.T) {
	reg := &quotaRegistry{fakeRegistry: newFakeRegistry(), refusal: errors.New("registry request failed")}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "updates.json")
	obs, _ := sixImages()
	newTestChecker(reg, path, c).Run(context.Background(), obs, complete())

	k := newTestChecker(reg, path, c)
	c.t = c.t.Add(59 * time.Minute)
	if k.Due(day) {
		t.Error("due 59m after the failed run, want an hour")
	}
	c.t = c.t.Add(time.Minute)
	if !k.Due(day) {
		t.Error("not due an hour after the failed run")
	}
	forced := complete()
	forced.Force = true
	if res := k.Run(context.Background(), obs, forced); res.Checked != 6 || !res.BackoffUntil.IsZero() {
		t.Errorf("forced run = %+v, want 6 checked and no back-off", res)
	}
}

// A run that does not see every app keeps the answers of the others, is
// repeated after an hour, and a complete run drops what nothing runs.
func TestPartialRunKeepsAnswers(t *testing.T) {
	reg := newFakeRegistry()
	reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	reg.digests["library/redis:latest"] = digestNew
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, "", c)
	k.Run(context.Background(), []Observation{
		{App: "blog", Service: "web", Image: "nginx:1.27.1"},
		{App: "shop", Service: "db", Image: "redis:latest", RepoDigests: []string{"redis@" + digestOld}},
	}, complete())
	known := func() (tag, digest bool) {
		_, tag = k.Available("blog", "web", "nginx:1.27.1", false)
		_, digest = k.Available("shop", "db", "redis:latest", false)
		return tag, digest
	}

	c.t = c.t.Add(2 * day)
	k.Run(context.Background(), nil, opts(false))
	if tag, digest := known(); !tag || !digest {
		t.Errorf("after a partial run: tag update %v, digest update %v; want both kept", tag, digest)
	}
	c.t = c.t.Add(time.Hour)
	if !k.Due(day) {
		t.Error("not due an hour after a partial run")
	}

	k.Run(context.Background(), nil, complete())
	if tag, digest := known(); tag || digest {
		t.Errorf("after a complete run: tag update %v, digest update %v; want both dropped", tag, digest)
	}
}

// A run that asks nothing, as every answer is still fresh, does not put the
// next check off: that counts from the oldest answer.
func TestNextCheckCountsFromOldestAnswer(t *testing.T) {
	reg := newFakeRegistry()
	start := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	c := &clock{t: start}
	k := newTestChecker(reg, "", c)
	obs, _ := sixImages()
	k.Run(context.Background(), obs, opts(false)) // one app is not seen

	c.t = start.Add(23 * time.Hour)
	// A floating tag that nothing runs has no answer, and must not count.
	obs = append(obs, Observation{App: "g", Service: "web", Image: "g:latest"})
	if res := k.Run(context.Background(), obs, complete()); res.Checked != 0 {
		t.Fatalf("Checked = %d, want none due", res.Checked)
	}
	c.t = start.Add(day + day/10 - time.Second) // rand is 1: jitter 10%
	if k.Due(day) {
		t.Error("due before the interval plus jitter")
	}
	c.t = start.Add(day + day/10)
	if !k.Due(day) {
		t.Error("not due an interval plus jitter after the oldest answer")
	}
}

// A partial run takes what it read over what was saved: a new digest, or no
// container at all. A service whose host did not answer keeps its digest.
func TestPartialRunTakesTheDigestJustRead(t *testing.T) {
	cases := []struct {
		name string
		now  Observation
		want bool // the update is still reported
	}{
		{"upgraded", Observation{RepoDigests: []string{"redis@" + digestNew}}, false},
		{"container gone", Observation{}, false},
		{"host did not answer", Observation{Unseen: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := newFakeRegistry()
			reg.digests["library/redis:latest"] = digestNew
			k := newTestChecker(reg, "", &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)})
			o := Observation{App: "shop", Service: "db", Image: "redis:latest", RepoDigests: []string{"redis@" + digestOld}}
			k.Run(context.Background(), []Observation{o}, complete())
			if _, ok := k.Available("shop", "db", "redis:latest", false); !ok {
				t.Fatal("no update to start with")
			}
			o.RepoDigests, o.Unseen = tc.now.RepoDigests, tc.now.Unseen
			k.Run(context.Background(), []Observation{o}, opts(false))
			if _, ok := k.Available("shop", "db", "redis:latest", false); ok != tc.want {
				t.Errorf("update reported = %v, want %v", ok, tc.want)
			}
			// A draft does not make a run incomplete: the same holds in a complete one.
			k.Run(context.Background(), []Observation{o}, complete())
			if _, ok := k.Available("shop", "db", "redis:latest", false); ok != tc.want {
				t.Errorf("after a complete run: update reported = %v, want %v", ok, tc.want)
			}
		})
	}
}

// The saved digest of a service that is gone goes in a complete run, and stays
// in one that did not see every app.
func TestDigestOfGoneServiceIsDropped(t *testing.T) {
	reg := newFakeRegistry()
	reg.digests["library/redis:latest"] = digestNew
	k := newTestChecker(reg, "", &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)})
	o := Observation{App: "shop", Service: "db", Image: "redis:latest", RepoDigests: []string{"redis@" + digestOld}}
	k.Run(context.Background(), []Observation{o}, complete())
	k.Run(context.Background(), nil, opts(false))
	if len(k.st.Locals) != 1 {
		t.Errorf("after a run that did not see the app: digests = %v, want it kept", k.st.Locals)
	}
	k.Run(context.Background(), nil, complete())
	if len(k.st.Locals) != 0 {
		t.Errorf("after a complete run: digests = %v, want none", k.st.Locals)
	}
}

// A run while the clock was a year ahead does not hold the check once the
// clock is right again, and neither does a back-off it saved.
func TestCorrectedClockDoesNotHoldTheCheck(t *testing.T) {
	for _, limited := range []bool{false, true} {
		reg := newFakeRegistry()
		reg.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
		reg.limit["library/nginx"] = limited
		right := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
		c := &clock{t: right.Add(365 * day)}
		k := newTestChecker(reg, "", c)
		obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}
		k.Run(context.Background(), obs, complete())

		c.t = right
		reg.limit["library/nginx"] = false
		if !k.Due(day) {
			t.Errorf("limited %v: not due after the clock was corrected", limited)
		}
		if res := k.Run(context.Background(), obs, complete()); res.Checked != 1 || !res.BackoffUntil.IsZero() {
			t.Errorf("limited %v: res = %+v, want the image checked and no back-off", limited, res)
		}
		if k.Due(day) {
			t.Errorf("limited %v: due again straight after the run", limited)
		}
	}
}

func TestNotifiedImage(t *testing.T) {
	cases := map[string]string{
		"event blog/web nginx:1.27.1 → 1.27.3":    "nginx:1.27.1",
		"event blog/web nginx:1.27.1 → major 2.0": "nginx:1.27.1",
		"ntfy ghcr.io/x/y:1.0 → 1.1":              "ghcr.io/x/y:1.0",
		"ntfy nginx:latest → 3f2a9c1b7e44":        "nginx:latest",
		"event a → b/web nginx:1.27.1 → 1.27.3":   "nginx:1.27.1",
	}
	for key, want := range cases {
		if got, ok := notifiedImage(key); !ok || got != want {
			t.Errorf("notifiedImage(%q) = %q, %v; want %q", key, got, ok, want)
		}
	}
	if _, ok := notifiedImage("ntfy nginx"); ok {
		t.Error("a key without the arrow parses")
	}
}

// A blocked registry lookup holds no lock: the answers, the schedule and the
// reported keys stay readable and writable while it waits.
func TestBlockedLookupDoesNotHoldTheLock(t *testing.T) {
	inner := newFakeRegistry()
	inner.tags["library/nginx"] = []string{"1.27.1", "1.27.3"}
	reg := &blockingRegistry{fakeRegistry: inner, entered: make(chan struct{}, 1), release: make(chan struct{})}
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	k := newTestChecker(reg, filepath.Join(t.TempDir(), "updates.json"), c)
	obs := []Observation{{App: "blog", Service: "web", Image: "nginx:1.27.1"}}

	ran := make(chan Result, 1)
	go func() { ran <- k.Run(context.Background(), obs, opts(false)) }()
	select {
	case <-reg.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the lookup never reached the registry")
	}

	done := make(chan struct{})
	go func() {
		k.Available("blog", "web", "nginx:1.27.1", false)
		k.Due(day)
		k.MarkNotified([]string{"ntfy x"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("checker methods blocked behind a stuck registry lookup")
	}

	close(reg.release)
	select {
	case res := <-ran:
		if res.Checked != 1 {
			t.Errorf("Checked = %d, want 1", res.Checked)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not finish after release")
	}
	if su, ok := k.Available("blog", "web", "nginx:1.27.1", false); !ok || su.Latest != "1.27.3" {
		t.Errorf("after the run Available = %+v, %v", su, ok)
	}
}

// A state file that does not parse is moved aside to .corrupt with a WARN, and
// the checker starts empty; the next save writes a fresh file.
func TestCorruptStateMovedAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.json")
	const junk = "{not json"
	if err := os.WriteFile(path, []byte(junk), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	k := New(newFakeRegistry(), path, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	moved, err := os.ReadFile(path + ".corrupt")
	if err != nil || string(moved) != junk {
		t.Fatalf("moved aside = %q, %v; want the corrupt bytes", moved, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the corrupt file is still at its path: %v", err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), ".corrupt") {
		t.Errorf("log lacks a WARN naming the moved file: %s", logs.String())
	}
	if fresh := k.MarkNotified([]string{"x"}); !fresh[0] {
		t.Error("a corrupt state file must not stop the checker")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("no fresh state file after a save: %v", err)
	}
}

// A state file that cannot be read may still be good: it stays as it is, and the
// checker keeps what it finds in memory.
func TestUnreadableStateIsLeftAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.json")
	if err := os.Symlink("updates.json", path); err != nil { // a link to itself: no read works, root's neither
		t.Fatal(err)
	}
	k := New(newFakeRegistry(), path, quiet)
	if fresh := k.MarkNotified([]string{"x"}); !fresh[0] {
		t.Error("the first report is not new")
	}
	if fresh := k.MarkNotified([]string{"x"}); fresh[0] {
		t.Error("the second report is new: the state in memory is lost")
	}
	if to, err := os.Readlink(path); err != nil || to != "updates.json" {
		t.Errorf("the state file was replaced: %q, %v", to, err)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Errorf("files = %v, %v; want only the state file", left, err)
	}
}

// A file of v0.17.0 loads, and a save keeps its form. Nothing new to report
// writes nothing.
func TestStateFileOfV0170(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updates.json")
	const head = `{"lastRun":"2026-12-20T10:00:00Z","retryAt":"0001-01-01T00:00:00Z","jitter":0.05,` +
		`"images":{"nginx:1.27.1":{"checkedAt":"2026-12-20T10:00:00Z","latest":"1.27.3"}},` +
		`"locals":{"web/app redis:7":["sha256:aa"]},"notified":{"ntfy nginx:1.27.1 → 1.27.3":true`
	if err := os.WriteFile(path, []byte(head+"}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	k := New(newFakeRegistry(), path, quiet)
	if fresh := k.MarkNotified([]string{"ntfy nginx:1.27.1 → 1.27.3"}); fresh[0] {
		t.Error("a reported update is new again")
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("written with nothing new (%v)", err)
	}
	k.MarkNotified([]string{"x"})
	if raw, err := os.ReadFile(path); err != nil || string(raw) != head+`,"x":true}}` {
		t.Errorf("saved %s, %v", raw, err)
	}
}

func TestDigestHelpers(t *testing.T) {
	if got := shortDigest(digestNew); got != "222222222222" {
		t.Errorf("shortDigest = %q", got)
	}
	if !Floating("nginx:latest") || Floating("nginx:1.27.1") || Floating("ghcr.io/a/b:latest") {
		t.Error("Floating mismatch")
	}
	got := hubDigests("library/nginx", []string{"nginx@" + digestOld, "myreg/nginx@" + digestOther, "bad", "docker.io/library/nginx@" + digestNew})
	if len(got) != 2 || got[0] != digestOld || got[1] != digestNew {
		t.Errorf("hubDigests = %v, want the two library/nginx digests", got)
	}
}
