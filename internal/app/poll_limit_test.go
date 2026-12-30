package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	stdsync "sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
)

const pollLimitCompose = "services:\n  web:\n    image: busybox:1.37\n    command: [\"sleep\", \"infinity\"]\n"

// slotRuntime holds every observe (ListContainers) until release closes or
// the pass's ctx ends, and counts the passes inside it.
type slotRuntime struct {
	runtime.Runtime
	release chan struct{}
	// hold replaces release for a project: its observes wait on that channel,
	// so a closed one lets the project's passes run free.
	hold    map[string]chan struct{}
	mu      stdsync.Mutex
	running int
	peak    int
	calls   int
	entered map[string]int
}

func (r *slotRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	r.mu.Lock()
	r.running++
	r.calls++
	r.entered[project]++
	if r.running > r.peak {
		r.peak = r.running
	}
	gate := r.release
	if h, ok := r.hold[project]; ok {
		gate = h
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running--
		r.mu.Unlock()
	}()
	select {
	case <-gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.Runtime.ListContainers(ctx, project)
}

func (r *slotRuntime) counts() (running, peak, calls int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running, r.peak, r.calls
}

// entries is how many passes have observed the project so far.
func (r *slotRuntime) entries(project string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entered[project]
}

// pollLimitController has n apps spread over two "slow" hosts, whose one runtime
// is gated, so that together they can take every poll slot, and one app "m" on a
// host "fast" that is not gated.
func pollLimitController(t *testing.T, n int) (*Controller, *slotRuntime) {
	t.Helper()
	return slowHostsController(t, n, "slow", "slow2")
}

// slowHostsController is pollLimitController with the gated hosts named.
func slowHostsController(t *testing.T, n int, slow ...string) (*Controller, *slotRuntime) {
	t.Helper()
	repo := gitRepo(t, "app", pollLimitCompose)
	cfg := &config.Config{Hosts: []config.Host{{Name: "fast", Runtime: "mem"}}}
	for _, h := range slow {
		cfg.Hosts = append(cfg.Hosts, config.Host{Name: h, Runtime: "mem"})
	}
	for i := 0; i < n; i++ {
		cfg.Apps = append(cfg.Apps, config.App{Name: fmt.Sprintf("p%d", i), Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: slow[i%len(slow)]})
	}
	cfg.Apps = append(cfg.Apps, config.App{Name: "m", Repo: repo, Ref: "main", Path: "docker-compose.yml", Host: "fast"})
	c, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rt := &slotRuntime{Runtime: c.runtimes[slow[0]], release: make(chan struct{}), hold: map[string]chan struct{}{}, entered: map[string]int{}}
	for _, h := range slow {
		c.runtimes[h] = rt
	}
	// A replay runs on its own and writes state files: it has to end before the
	// test's folders go (cleanups run last first).
	t.Cleanup(func() {
		if t.Failed() {
			return // its passes may still be held
		}
		waitUntil(t, "every pass to end", func() bool {
			return !slices.ContainsFunc(cfg.Apps, func(a config.App) bool { return c.InFlight(a.Name) })
		})
	})
	return c, rt
}

// startPolls runs a poll for each named app, as the poll loop does, and
// returns a channel closed when all of them have returned.
func startPolls(ctx context.Context, c *Controller, names []string) <-chan struct{} {
	var wg stdsync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			c.reconcile(ctx, name, false, true)
		}(name)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

func waitClosed(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func appNames(n int) []string {
	var names []string
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("p%d", i))
	}
	return names
}

// TestPollPassesRunAtMostPollLimit: ten polls due at once run four at a time.
// The waiting ones are not InFlight, and every poll still runs once the
// running ones finish.
func TestPollPassesRunAtMostPollLimit(t *testing.T) {
	c, rt := pollLimitController(t, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startPolls(ctx, c, appNames(10))

	waitUntil(t, "pollLimit passes to run", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})
	time.Sleep(200 * time.Millisecond) // a fifth pass would start in this time
	running, peak, _ := rt.counts()
	if running != pollLimit || peak != pollLimit {
		t.Fatalf("running %d, peak %d; want %d and %d", running, peak, pollLimit, pollLimit)
	}
	inFlight := 0
	for _, name := range appNames(10) {
		if c.InFlight(name) {
			inFlight++
		}
	}
	if inFlight != pollLimit {
		t.Fatalf("%d apps InFlight, want %d: a poll waiting for a slot is not running", inFlight, pollLimit)
	}

	close(rt.release)
	waitClosed(t, "the polls to finish", done)
	if _, peak, calls := rt.counts(); peak != pollLimit || calls != 10 {
		t.Fatalf("peak %d, passes %d; want %d and 10", peak, calls, pollLimit)
	}
	wantNoSlots(t, c)
}

// wantNoSlots fails when a poll slot, of a host or of all, is still taken.
func wantNoSlots(t *testing.T, c *Controller) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	marked := 0
	for _, s := range c.states {
		if s.pollHeld != nil {
			marked++
		}
	}
	if len(c.pollSem) != 0 || marked != 0 {
		t.Errorf("poll slots left: %d held, %d marked; want 0 and 0", len(c.pollSem), marked)
	}
	for h, s := range c.pollHosts {
		if len(s) != 0 {
			t.Errorf("host %q has %d poll slots left, want 0", h, len(s))
		}
	}
}

// A host that hangs holds half of the poll slots: its other apps wait without
// one, so an app of another host is polled, and each of them runs once later.
func TestHungHostLeavesPollSlots(t *testing.T) {
	c, rt := slowHostsController(t, 6, "slow")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startPolls(ctx, c, appNames(6))
	waitUntil(t, "the hung host to fill its slots", func() bool {
		running, _, _ := rt.counts()
		return running == pollHostLimit
	})
	time.Sleep(50 * time.Millisecond) // the other polls reach their wait

	res := make(chan *model.AppStatus, 1)
	go func() { res <- c.reconcile(ctx, "m", false, true) }()
	select {
	case st := <-res:
		if st == nil || st.Sync != model.SyncOutOfSync {
			t.Fatalf("poll of another host = %+v, want OutOfSync", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hung host held up the poll of another host")
	}
	if n := len(c.pollSem); n != 2 {
		t.Fatalf("the hung host holds %d poll slots, want 2", n)
	}

	close(rt.release)
	waitClosed(t, "the polls to finish", done)
	for _, name := range appNames(6) {
		if n := rt.entries(name); n != 1 {
			t.Errorf("%s was polled %d times, want 1", name, n)
		}
	}
	if _, peak, _ := rt.counts(); peak != 2 {
		t.Errorf("%d polls ran at once on the host, want 2", peak)
	}
	wantNoSlots(t, c)
}

// With one host there is no other to leave slots to: it gets them all, and only
// half once a reload adds a second.
func TestOnlyHostGetsEveryPollSlot(t *testing.T) {
	c, rt := slowHostsController(t, 6, "slow")
	c.mu.Lock()
	fast := c.runtimes["fast"]
	delete(c.runtimes, "fast")
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startPolls(ctx, c, appNames(6))
	waitUntil(t, "the only host to fill every slot", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})
	c.mu.Lock()
	c.runtimes["fast"] = fast
	c.mu.Unlock()
	if n := cap(c.hostSlots("p0")); n != pollHostLimit {
		t.Errorf("%d slots for a host of two, want %d", n, pollHostLimit)
	}
	close(rt.release)
	waitClosed(t, "the polls to finish", done)
	wantNoSlots(t, c)
}

// An app that waits for its host's slot gets the next one, before an app that
// had one and asks again.
func TestPollsOfAHostTakeTurns(t *testing.T) {
	c, rt := slowHostsController(t, 3, "slow")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan struct{})
	rt.hold["p0"] = first
	p0 := startPolls(ctx, c, []string{"p0"})
	p1 := startPolls(ctx, c, []string{"p1"})
	waitUntil(t, "both slots to be taken", func() bool { return rt.entries("p0") == 1 && rt.entries("p1") == 1 })
	p2 := startPolls(ctx, c, []string{"p2"})
	time.Sleep(50 * time.Millisecond) // p2 reaches its wait
	again := startPolls(ctx, c, []string{"p0"})
	time.Sleep(50 * time.Millisecond) // and p0 its second one, behind it

	close(first)
	waitClosed(t, "p0's first poll", p0)
	waitUntil(t, "p2 to run", func() bool { return rt.entries("p2") == 1 })
	if n := rt.entries("p0"); n != 1 {
		t.Fatalf("p0 was polled %d times while p2 waited, want 1", n)
	}
	close(rt.release)
	for _, ch := range []<-chan struct{}{p1, p2, again} {
		waitClosed(t, "the polls to finish", ch)
	}
	wantNoSlots(t, c)
}

// An app that a reload moves while its poll waits takes a slot of the host its
// pass runs on.
func TestMovedAppTakesItsNewHostsSlot(t *testing.T) {
	c, rt := slowHostsController(t, 3, "slow", "slow2")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	move := func(name, host string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		apps := append([]model.App(nil), c.apps...)
		for i := range apps {
			if apps[i].Name == name {
				apps[i].Host = host
			}
		}
		c.apps = apps
	}
	move("p1", "slow") // p0, p1 and p2 are on it now
	first := make(chan struct{})
	rt.hold["p0"] = first
	p0 := startPolls(ctx, c, []string{"p0"})
	p1 := startPolls(ctx, c, []string{"p1"})
	waitUntil(t, "both slots to be taken", func() bool { return rt.entries("p0") == 1 && rt.entries("p1") == 1 })
	p2 := startPolls(ctx, c, []string{"p2"})
	time.Sleep(50 * time.Millisecond) // p2 reaches its wait
	move("p2", "slow2")
	close(first)
	waitClosed(t, "p0's poll", p0)
	waitUntil(t, "p2 to run", func() bool { return rt.entries("p2") == 1 })
	c.mu.Lock()
	slow, slow2 := len(c.pollHosts["slow"]), len(c.pollHosts["slow2"])
	c.mu.Unlock()
	if slow != 1 || slow2 != 1 || len(c.pollSem) != 2 {
		t.Errorf("slots held: slow %d, slow2 %d, all %d; want 1, 1 and 2", slow, slow2, len(c.pollSem))
	}
	close(rt.release)
	waitClosed(t, "p1's poll", p1)
	waitClosed(t, "p2's poll", p2)
	wantNoSlots(t, c)
}

// reloadOn reloads c with the hosts, and with its apps placed on them by name.
func reloadOn(t *testing.T, c *Controller, hosts []string, apps map[string]string) {
	t.Helper()
	cfg := &config.Config{}
	for _, h := range hosts {
		cfg.Hosts = append(cfg.Hosts, config.Host{Name: h, Runtime: "mem"})
	}
	c.mu.Lock()
	for _, a := range c.cfgApps {
		if h, ok := apps[a.Name]; ok {
			a.Host = h
			cfg.Apps = append(cfg.Apps, a)
		}
	}
	c.mu.Unlock()
	if _, err := c.Reload(cfg, false); err != nil {
		t.Fatalf("reload: %v", err)
	}
}

// slotsHeld is how many poll slots of host are held, and how many it has.
func slotsHeld(c *Controller, host string) (held, limit int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pollHosts[host]), cap(c.pollHosts[host])
}

// An app that a reload moves off a host that hangs is polled at once: its poll
// leaves the queue of the old host. One that stays keeps waiting there.
func TestReloadFreesAWaitingPollOfAHungHost(t *testing.T) {
	c, rt := slowHostsController(t, 4, "slow")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	held := startPolls(ctx, c, []string{"p0", "p1"})
	waitUntil(t, "both slots to be taken", func() bool { return rt.entries("p0") == 1 && rt.entries("p1") == 1 })
	p2 := startPolls(ctx, c, []string{"p2"})
	p3 := startPolls(ctx, c, []string{"p3"})
	time.Sleep(50 * time.Millisecond) // p2 and p3 reach their wait

	reloadOn(t, c, []string{"fast", "slow"}, map[string]string{"p0": "slow", "p1": "slow", "p2": "fast", "p3": "slow"})
	waitClosed(t, "the moved app's poll", p2)
	if st, ok := c.Store.Get("p2"); !ok || st.Host != "fast" || st.Sync != model.SyncOutOfSync {
		t.Errorf("p2 = %+v, want OutOfSync on fast", st)
	}
	if n, _ := slotsHeld(c, "slow"); n != 2 || rt.entries("p3") != 0 {
		t.Errorf("slow: %d slots held, p3 polled %d times; want 2 and 0", n, rt.entries("p3"))
	}

	close(rt.release)
	waitClosed(t, "the polls of the hung host", held)
	waitClosed(t, "the poll that stayed", p3)
	if n := rt.entries("p3"); n != 1 {
		t.Errorf("p3 was polled %d times, want 1", n)
	}
	wantNoSlots(t, c)
}

// A second host lowers the limit of the first one: a poll that waits asks for a
// slot under the new limit. A move while it waits for a general slot gives the old
// host's slot back.
func TestReloadMovesAWaitingPollToTheNewLimit(t *testing.T) {
	c, rt := slowHostsController(t, 5, "slow")
	all := map[string]string{"p0": "slow", "p1": "slow", "p2": "slow", "p3": "slow", "p4": "slow"}
	reloadOn(t, c, []string{"slow"}, all)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan struct{})
	rt.hold["p0"] = first
	p0 := startPolls(ctx, c, []string{"p0"})
	rest := startPolls(ctx, c, []string{"p1", "p2", "p3"})
	waitUntil(t, "the only host to fill every slot", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})
	p4 := startPolls(ctx, c, []string{"p4"})
	time.Sleep(50 * time.Millisecond) // p4 reaches its wait

	reloadOn(t, c, []string{"slow", "fast"}, all)
	waitUntil(t, "p4 to take a slot under the new limit", func() bool {
		held, limit := slotsHeld(c, "slow")
		return held == 1 && limit == pollHostLimit
	})
	all["p4"] = "fast"
	reloadOn(t, c, []string{"slow", "fast"}, all)
	waitUntil(t, "p4 to change its slot for one of the new host", func() bool {
		slow, _ := slotsHeld(c, "slow")
		fast, _ := slotsHeld(c, "fast")
		return slow == 0 && fast == 1
	})

	close(first)
	waitClosed(t, "p0's poll", p0)
	waitClosed(t, "p4's poll", p4)
	close(rt.release)
	waitClosed(t, "the other polls", rest)
	wantNoSlots(t, c)
}

// A poll with a sync queued behind it gives its slots back when it ends.
func TestPollWithAQueuedSyncReleasesItsSlots(t *testing.T) {
	c, rt := pollLimitController(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startPolls(ctx, c, []string{"p0"})
	waitUntil(t, "the poll to run", func() bool { return rt.entries("p0") == 1 })
	if st := c.Reconcile(ctx, "p0", true); st != nil {
		t.Fatalf("sync behind a poll = %+v, want it queued", st)
	}
	close(rt.release)
	waitClosed(t, "the poll to finish", done)
	waitUntil(t, "the queued sync to finish", func() bool { return !c.InFlight("p0") })
	if st, ok := c.Store.Get("p0"); !ok || st.Sync != model.SyncSynced {
		t.Errorf("p0 = %+v, want synced by the queued sync", st)
	}
	wantNoSlots(t, c)
}

// TestManualPassIgnoresPollLimit: with the poll slots all taken, a manual
// Reconcile of another app runs at once.
func TestManualPassIgnoresPollLimit(t *testing.T) {
	c, rt := pollLimitController(t, pollLimit)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := startPolls(ctx, c, appNames(pollLimit))
	waitUntil(t, "the slots to fill", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})

	res := make(chan *model.AppStatus, 1)
	go func() { res <- c.Reconcile(ctx, "m", true) }()
	select {
	case st := <-res:
		if st == nil || st.Sync != model.SyncSynced {
			t.Fatalf("manual sync behind the polls = %+v, want Synced", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("manual sync waited behind the polls")
	}

	close(rt.release)
	waitClosed(t, "the polls to finish", done)
}

// TestPollWaitReleasedByCancel: shutdown ends the polls waiting for a slot
// as well as the running ones, and leaves no slot taken.
func TestPollWaitReleasedByCancel(t *testing.T) {
	c, rt := pollLimitController(t, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := startPolls(ctx, c, appNames(10))
	waitUntil(t, "the slots to fill", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})

	cancel()
	waitClosed(t, "the polls to return after cancel", done)
	wantNoSlots(t, c)
	for _, name := range appNames(10) {
		if c.InFlight(name) {
			t.Fatalf("%s still InFlight after cancel", name)
		}
	}
}

// TestBusyPollReleasesSlot: a poll that finds its app busy gives its slot back
// at once, so it cannot hold a slot while nothing runs.
func TestBusyPollReleasesSlot(t *testing.T) {
	c, rt := pollLimitController(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	manual := make(chan *model.AppStatus, 1)
	go func() { manual <- c.Reconcile(ctx, "p0", false) }()
	waitUntil(t, "the manual pass to run", func() bool {
		running, _, _ := rt.counts()
		return running == 1
	})

	if st := c.reconcile(ctx, "p0", false, true); st != nil {
		t.Fatalf("poll behind a busy app = %+v, want nil", st)
	}
	wantNoSlots(t, c)
	close(rt.release)
	<-manual
}

// appNamed is the config app with the name.
func appNamed(t *testing.T, c *Controller, name string) model.App {
	t.Helper()
	for _, a := range c.appList() {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("no app %s", name)
	return model.App{}
}

// TestOnePollWaiterPerApp: an app whose poll waits for a slot has one waiter.
// A tick that finds it due again books nothing, and once that poll has run the
// next due poll is booked once, as usual.
func TestOnePollWaiterPerApp(t *testing.T) {
	c, rt := pollLimitController(t, 5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.dispatchPolls(ctx)
	waitUntil(t, "four polls to hold the slots", func() bool {
		running, _, _ := rt.counts()
		return running == pollLimit
	})
	var waiter string
	for _, name := range appNames(5) {
		if rt.entries(name) == 0 {
			waiter = name
		}
	}
	if waiter == "" {
		t.Fatal("no poll is waiting for a slot")
	}

	// Due again while it waits: the ticks dispatch nothing and book nothing.
	c.mu.Lock()
	c.stateLocked(waiter).pollAt = time.Now().Add(-time.Hour)
	c.mu.Unlock()
	c.dispatchPolls(ctx)
	c.dispatchPolls(ctx)
	c.mu.Lock()
	booked := c.peekLocked(waiter).pollAt
	c.mu.Unlock()
	if time.Since(booked) < time.Minute {
		t.Fatalf("%s was booked again while its poll waits", waiter)
	}

	close(rt.release)
	waitUntil(t, "the waiter's poll to run", func() bool { return rt.entries(waiter) == 1 })
	time.Sleep(200 * time.Millisecond) // a second waiter would run in this time
	if n := rt.entries(waiter); n != 1 {
		t.Fatalf("%s polled %d times, want 1", waiter, n)
	}
	c.mu.Lock()
	queued := c.peekLocked(waiter).pollQueued
	c.mu.Unlock()
	if queued {
		t.Fatalf("%s is still marked queued after its poll ran", waiter)
	}

	// The clock was set back while the poll waited, so the app is due at once
	// and the tick books that one poll; a second tick books nothing more.
	a := appNamed(t, c, waiter)
	if !c.pollDue(a) {
		t.Fatalf("%s is not due after its waiting poll ran", waiter)
	}
	if c.pollDue(a) {
		t.Fatalf("%s is due again straight after its booked poll", waiter)
	}
}

// TestRemovedAppClearsPollQueued: an app removed by a reload loses its queued
// poll mark, as it loses its poll clock.
func TestRemovedAppClearsPollQueued(t *testing.T) {
	repo := gitRepo(t, "app", reloadCompose)
	hosts := []config.Host{{Name: "mock", Runtime: "mem"}}
	cfg := &config.Config{Hosts: hosts, Apps: []config.App{reloadApp("a", repo), reloadApp("b", repo)}}
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.mu.Lock()
	c.stateLocked("b").pollQueued = true
	c.mu.Unlock()

	if _, err := c.Reload(&config.Config{Hosts: hosts, Apps: []config.App{reloadApp("a", repo)}}, false); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	c.mu.Lock()
	queued := c.peekLocked("b").pollQueued
	c.mu.Unlock()
	if queued {
		t.Fatal("removed app b keeps its queued poll mark")
	}
}

// TestQueuedReplayTakesNoPollSlot: an autoSync replay queued behind a manual
// pass runs without a poll slot, so a manual sync queued behind the replay
// runs too while four polls hold every slot.
func TestQueuedReplayTakesNoPollSlot(t *testing.T) {
	c, rt := pollLimitController(t, 6)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// p0's manual pass waits until the test lets it finish; p5 runs free.
	hold0 := make(chan struct{})
	free := make(chan struct{})
	close(free)
	rt.hold["p0"] = hold0
	rt.hold["p5"] = free

	manual := make(chan *model.AppStatus, 1)
	go func() { manual <- c.Reconcile(ctx, "p0", false) }()
	waitUntil(t, "p0's manual pass to run", func() bool { return rt.entries("p0") == 1 })

	// A poll of p0 comes due while its manual pass runs: the poll queues an
	// autoSync replay and gives its slot back.
	c.reconcile(ctx, "p0", true, true)

	// Four other polls take every poll slot and wait on the release.
	done := startPolls(ctx, c, []string{"p1", "p2", "p3", "p4"})
	waitUntil(t, "four polls to hold the slots", func() bool {
		return len(c.pollSem) == pollLimit
	})

	// A manual sync of p0 queues behind the replay: it must still run.
	if st := c.Reconcile(ctx, "p0", true); st != nil {
		t.Fatalf("manual sync queued behind a pass = %+v, want nil", st)
	}
	if st := c.Reconcile(ctx, "p5", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("manual sync of p5 behind the polls = %+v, want Synced", st)
	}

	close(hold0)
	<-manual
	waitUntil(t, "p0's replay and queued sync to run", func() bool { return rt.entries("p0") == 3 })
	if n := len(c.pollSem); n != pollLimit {
		t.Fatalf("%d poll slots held after the replay, want the %d polls still holding them", n, pollLimit)
	}

	close(rt.release)
	waitClosed(t, "the polls to finish", done)
}

// TestNoPollBookedWhileThePassRuns: while an app's pass runs (a manual sync,
// a lifecycle op or a replay), a due tick books no poll for it: the poll
// would only queue a replay, which runs without a slot, and replays could
// chain past the limit during an outage.
func TestNoPollBookedWhileThePassRuns(t *testing.T) {
	c, _ := pollLimitController(t, 1)
	name := appNames(1)[0]
	a, ok := c.appFor(name)
	if !ok {
		t.Fatalf("no app %s", name)
	}
	c.mu.Lock()
	c.stateLocked(name).pollAt = time.Now().Add(-time.Hour)
	c.stateLocked(name).slot = &slot{}
	c.mu.Unlock()
	if c.pollDue(a) {
		t.Fatal("a poll was booked while the app's pass runs")
	}
	c.mu.Lock()
	c.stateLocked(name).slot = nil
	c.mu.Unlock()
	if !c.pollDue(a) {
		t.Fatal("no poll was booked once the pass ended")
	}
}
