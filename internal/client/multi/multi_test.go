package multi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/model"
)

// rec is a daemon client that answers fixed data and records the calls it
// gets. Methods it does not override panic (the embedded nil Backend).
type rec struct {
	client.Backend
	mu     sync.Mutex
	snap   client.Snapshot
	err    error // answers every read and command while set
	events []model.Event
	orphan []model.Orphan
	calls  []string
	watch  chan struct{}
	// oldAPI makes the snapshot read as a server from before the API number.
	oldAPI bool
	// stall, when set, makes a snapshot read wait until it is closed or ctx
	// is done.
	stall chan struct{}
	user  string // of its one credential
	// updErr is what an update check answers with.
	updErr error
}

func (r *rec) setUpdErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updErr = err
}

func (r *rec) setStall(ch chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stall = ch
}

func (r *rec) note(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

func (r *rec) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *rec) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *rec) Snapshot(ctx context.Context) (client.Snapshot, error) {
	r.mu.Lock()
	stall := r.stall
	r.mu.Unlock()
	if stall != nil {
		select {
		case <-stall:
		case <-ctx.Done():
			return client.Snapshot{}, ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return client.Snapshot{}, r.err
	}
	s := r.snap
	// A copy, as a read over the wire would be: a command changes r.snap.
	s.Apps = append([]model.AppStatus(nil), r.snap.Apps...)
	s.API = client.APIVersion
	if r.oldAPI {
		s.API = 0
	}
	return s, nil
}

func (r *rec) Events(_ context.Context, q client.EventQuery) ([]model.Event, int, error) {
	r.note("events app=%q host=%q", q.App, q.Host)
	if r.err != nil {
		return nil, 0, r.err
	}
	return r.events, len(r.events), nil
}

func (r *rec) Orphans(context.Context) ([]model.Orphan, bool, error) {
	if r.err != nil {
		return nil, false, r.err
	}
	return r.orphan, false, nil
}

func (r *rec) Watch(context.Context) (<-chan struct{}, error) { return r.watch, nil }

func (r *rec) CheckUpdates(context.Context) error {
	r.note("updates")
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updErr
}

func (r *rec) Sync(_ context.Context, app string) error {
	r.note("sync %s", app)
	return r.err
}

// SetPaused changes the app's paused flag in the snapshot the fake answers.
func (r *rec) SetPaused(_ context.Context, app string, paused bool) error {
	r.note("paused %s %v", app, paused)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	for i := range r.snap.Apps {
		if r.snap.Apps[i].App == app {
			r.snap.Apps[i].Paused = paused
		}
	}
	return nil
}

func (r *rec) Lifecycle(_ context.Context, app, action string) error {
	r.note("lifecycle %s %s", app, action)
	return r.err
}

func (r *rec) DiscardDraft(_ context.Context, draft, confirm string) error {
	r.note("discard %s confirm=%s", draft, confirm)
	return r.err
}

func (r *rec) Inventory(_ context.Context, host string) (model.HostInventory, error) {
	r.note("inventory %s", host)
	return model.HostInventory{Host: host}, r.err
}

func (r *rec) HostContainerLogs(_ context.Context, host, id string, tail int) ([]model.LogLine, error) {
	r.note("logs %s %s tail=%d", host, id, tail)
	return nil, r.err
}

func (r *rec) HostContainerStats(_ context.Context, host, id string) (model.ContainerStats, error) {
	r.note("stats %s %s", host, id)
	return model.ContainerStats{}, r.err
}

func (r *rec) CreateDraft(_ context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	r.note("create %+v", spec)
	if r.err != nil {
		return model.DraftInfo{}, r.err
	}
	return model.DraftInfo{Name: spec.Name, Host: spec.Host}, nil
}

func (r *rec) CreatePreview(_ context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	r.note("preview %+v", spec)
	if r.err != nil {
		return model.PreviewInfo{}, r.err
	}
	return model.PreviewInfo{Name: spec.Name, App: spec.App, Host: spec.Host}, nil
}

func snapOf(host string, apps ...string) client.Snapshot {
	s := client.Snapshot{Hosts: []model.HostPill{{Name: host, Transport: "socket"}}}
	for _, a := range apps {
		s.Apps = append(s.Apps, model.AppStatus{App: a, Host: host})
	}
	return s
}

// settle waits until no daemon has a snapshot read in flight.
func settle(t *testing.T, be *Backend) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		be.mu.Lock()
		busy := false
		for _, m := range be.members {
			busy = busy || m.reading
		}
		be.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("snapshot reads still in flight after 10s")
		}
		time.Sleep(time.Millisecond)
	}
}

// fresh is the snapshot as a refresh sees it after the daemons' state
// changed: each daemon is read, then the merge shows those reads.
func fresh(t *testing.T, be *Backend) client.Snapshot {
	t.Helper()
	settle(t, be)
	if _, err := be.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	settle(t, be)
	be.mu.Lock()
	defer be.mu.Unlock()
	return be.merge(time.Now())
}

// two attaches daemons lakeside and seashore, each with an app "web" on a
// host "local", and takes a first snapshot.
func two(t *testing.T) (*Backend, *rec, *rec) {
	t.Helper()
	a := &rec{snap: snapOf("local", "web")}
	b := &rec{snap: snapOf("local", "web")}
	be, err := New(
		Member{Name: "lakeside", Transport: "ssh", B: a},
		Member{Name: "seashore", Transport: "socket", B: b},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	return be, a, b
}

func TestNewRefusesBadMembers(t *testing.T) {
	ok := &rec{}
	for name, ms := range map[string][]Member{
		"empty":     {},
		"no name":   {{Name: "", B: ok}},
		"slash":     {{Name: "a/b", B: ok}},
		"twice":     {{Name: "a", B: ok}, {Name: "a", B: ok}},
		"no client": {{Name: "a"}},
	} {
		if _, err := New(ms...); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestSnapshotQualifiesNamesOfEachDaemon(t *testing.T) {
	be, _, _ := two(t)
	s, err := be.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var apps, hosts []string
	for _, a := range s.Apps {
		apps = append(apps, a.App)
		if want := client.Key(strings.Split(a.App, "/")[0], "local"); a.Host != want {
			t.Errorf("app %s host = %s, want %s", a.App, a.Host, want)
		}
	}
	for _, h := range s.Hosts {
		hosts = append(hosts, h.Name)
	}
	if want := []string{"lakeside/web", "seashore/web"}; !reflect.DeepEqual(apps, want) {
		t.Errorf("apps = %v, want %v", apps, want)
	}
	if want := []string{"lakeside/local", "seashore/local"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("hosts = %v, want %v", hosts, want)
	}
	if len(s.Daemons) != 2 || s.Daemons[0].State != client.DaemonConnected || s.Daemons[0].Transport != "ssh" {
		t.Errorf("daemons = %+v", s.Daemons)
	}
}

func TestActionReachesOnlyItsDaemon(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	if err := be.Sync(ctx, "seashore/web"); err != nil {
		t.Fatal(err)
	}
	if err := be.Lifecycle(ctx, "lakeside/web", "restart"); err != nil {
		t.Fatal(err)
	}
	if got, want := b.Calls(), []string{"sync web"}; !reflect.DeepEqual(got, want) {
		t.Errorf("seashore calls = %v, want %v", got, want)
	}
	if got, want := a.Calls(), []string{"lifecycle web restart"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lakeside calls = %v, want %v", got, want)
	}
}

func TestConfirmNameIsUnkeyed(t *testing.T) {
	be, _, b := two(t)
	if err := be.DiscardDraft(context.Background(), "seashore/web", "seashore/web"); err != nil {
		t.Fatal(err)
	}
	if got, want := b.Calls(), []string{"discard web confirm=web"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
}

func TestCreateDraftGoesToTheHostsDaemon(t *testing.T) {
	be, a, b := two(t)
	info, err := be.CreateDraft(context.Background(), model.DraftSpec{Name: "new", Host: "seashore/local"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "seashore/new" || info.Host != "seashore/local" {
		t.Errorf("info = %+v: want its names qualified", info)
	}
	if len(a.Calls()) != 0 || !reflect.DeepEqual(b.Calls(), []string{"create {Name:new Host:local Starter: SecretEnv: From: UseAppSecret:false}"}) {
		t.Errorf("lakeside %v, seashore %v", a.Calls(), b.Calls())
	}
}

func TestCrossDaemonSpecIsRefused(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	if _, err := be.CreateDraft(ctx, model.DraftSpec{Name: "new", Host: "seashore/local", From: "lakeside/web"}); err == nil {
		t.Error("copy from another daemon's app: want an error")
	}
	if _, err := be.CreatePreview(ctx, model.PreviewSpec{App: "lakeside/web", Host: "seashore/local", Branch: "x"}); err == nil {
		t.Error("preview on another daemon's host: want an error")
	}
	if len(a.Calls()) != 0 || len(b.Calls()) != 0 {
		t.Errorf("a refused spec reached a daemon: %v %v", a.Calls(), b.Calls())
	}
}

func TestPreviewRoutedByItsApp(t *testing.T) {
	be, a, b := two(t)
	info, err := be.CreatePreview(context.Background(), model.PreviewSpec{App: "lakeside/web", Branch: "x", Name: "web-x"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "lakeside/web-x" || info.App != "lakeside/web" {
		t.Errorf("info = %+v", info)
	}
	if len(b.Calls()) != 0 || !reflect.DeepEqual(a.Calls(), []string{"preview {App:web Branch:x Name:web-x Host: Expire: AppSecret:false}"}) {
		t.Errorf("lakeside %v, seashore %v", a.Calls(), b.Calls())
	}
}

func TestDaemonDownGreysItsCardsAndRefusesItsActions(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = time.Hour
	defer func() { UnreachableAfter = old }()
	be, _, b := two(t)
	ctx := context.Background()
	b.setErr(errors.New("dial unix: no such file"))

	s := fresh(t, be)
	if len(s.Apps) != 2 {
		t.Errorf("apps = %d, want both daemons' last known apps kept", len(s.Apps))
	}
	st := s.Daemons[1]
	if st.State != client.DaemonReconnecting || st.Since.IsZero() || st.Err == "" {
		t.Errorf("seashore = %+v, want reconnecting with its last good read", st)
	}
	if err := be.Sync(ctx, "seashore/web"); err == nil || err.Error() != "daemon seashore is unreachable" {
		t.Errorf("action on the down daemon: err = %v", err)
	}
	if err := be.Sync(ctx, "lakeside/web"); err != nil {
		t.Errorf("action on the other daemon: %v", err)
	}
}

func TestDaemonBecomesUnreachableThenReconnects(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = 0
	defer func() { UnreachableAfter = old }()
	be, _, b := two(t)
	ctx := context.Background()
	b.setErr(errors.New("refused"))
	s := fresh(t, be)
	if s.Daemons[1].State != client.DaemonUnreachable {
		t.Fatalf("state = %s, want unreachable", s.Daemons[1].State)
	}
	b.setErr(nil)
	s = fresh(t, be)
	if s.Daemons[1].State != client.DaemonConnected {
		t.Fatalf("state after the daemon is back = %s", s.Daemons[1].State)
	}
	if err := be.Sync(ctx, "seashore/web"); err != nil {
		t.Errorf("action after reconnect: %v", err)
	}
}

func TestDaemonNeverReachedIsUnreachable(t *testing.T) {
	down := &rec{}
	down.setErr(errors.New("no socket"))
	up := &rec{snap: snapOf("local", "web")}
	be, err := New(Member{Name: "down", B: down}, Member{Name: "up", B: up})
	if err != nil {
		t.Fatal(err)
	}
	s, err := be.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Daemons[0].State != client.DaemonUnreachable || len(s.Apps) != 1 {
		t.Errorf("snapshot = %+v", s)
	}
}

// With every daemon down the snapshot still comes back, with each daemon's
// state, so the TUI can show them; its apps and events are the last known.
func TestAllDaemonsDownStillUpdatesTheirStates(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = time.Hour
	defer func() { UnreachableAfter = old }()
	a := &rec{snap: snapOf("local", "web"), events: []model.Event{{App: "web", Time: time.Now()}}}
	b := &rec{snap: snapOf("local", "web")}
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := be.Events(ctx, client.EventQuery{Limit: 10}); err != nil {
		t.Fatal(err)
	}
	a.setErr(errors.New("refused"))
	b.setErr(errors.New("refused"))
	s := fresh(t, be)
	if s.Daemons[0].State != client.DaemonReconnecting || s.Daemons[1].State != client.DaemonReconnecting {
		t.Errorf("states = %s, %s, want both reconnecting", s.Daemons[0].State, s.Daemons[1].State)
	}
	if len(s.Apps) != 2 {
		t.Errorf("apps = %d, want the last known ones", len(s.Apps))
	}
	evs, _, err := be.Events(ctx, client.EventQuery{Limit: 10})
	if err != nil || len(evs) != 1 {
		t.Errorf("events with every daemon down = %v, %v, want the last known event", evs, err)
	}
}

func TestNeverAnsweringDaemonIsUnreachable(t *testing.T) {
	down := &rec{}
	down.setErr(errors.New("no socket"))
	be, err := New(Member{Name: "down", B: down})
	if err != nil {
		t.Fatal(err)
	}
	s, err := be.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(s.Daemons) != 1 || s.Daemons[0].State != client.DaemonUnreachable {
		t.Errorf("daemons = %+v, want one unreachable", s.Daemons)
	}
}

func TestVersionSkewIsWarnedAndRefused(t *testing.T) {
	old := &rec{snap: snapOf("local", "web"), oldAPI: true}
	be, err := New(Member{Name: "old", Transport: "socket", B: old}, Member{Name: "new", B: &rec{snap: snapOf("local", "web")}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := be.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Daemons[0].Warning == "" || len(s.Apps) != 2 {
		t.Errorf("old daemon: %+v (want a warning, its apps still shown)", s.Daemons[0])
	}
	if err := be.Sync(ctx, "old/web"); err == nil || !strings.Contains(err.Error(), "action refused") {
		t.Errorf("action on the old daemon: err = %v", err)
	}
	if err := be.Sync(ctx, "new/web"); err != nil {
		t.Errorf("action on the matching daemon: %v", err)
	}
}

func TestEventsMergeNewestFirstAndRouteByApp(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	ev := func(min int) model.Event {
		return model.Event{Time: t0.Add(time.Duration(min) * time.Minute), App: "web"}
	}
	a := &rec{events: []model.Event{ev(3), ev(1)}}
	b := &rec{events: []model.Event{ev(4), ev(2)}}
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	evs, total, err := be.Events(ctx, client.EventQuery{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		got = append(got, fmt.Sprintf("%s@%s", e.App, e.Time.Sub(t0)))
	}
	if want := []string{"b/web@4m0s", "a/web@3m0s", "b/web@2m0s"}; !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}
	if total != 4 {
		t.Errorf("total = %d, want 4", total)
	}
	if _, _, err := be.Events(ctx, client.EventQuery{App: "b/web"}); err != nil {
		t.Fatal(err)
	}
	if len(a.Calls()) != 1 || len(b.Calls()) != 2 {
		t.Errorf("per-app query fanned out: a %v, b %v", a.Calls(), b.Calls())
	}
}

func TestOrphansMarkAbsentDaemonIncomplete(t *testing.T) {
	a := &rec{orphan: []model.Orphan{{Host: "local", Name: "x"}}}
	b := &rec{}
	b.setErr(errors.New("down"))
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	items, incomplete, err := be.Orphans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Host != "a/local" || !incomplete {
		t.Errorf("orphans = %+v incomplete=%v", items, incomplete)
	}
}

// scanning is a daemon whose orphan scan ends once every scan has begun.
type scanning struct {
	*rec
	begun *sync.WaitGroup
}

func (s scanning) Orphans(ctx context.Context) ([]model.Orphan, bool, error) {
	s.begun.Done()
	all := make(chan struct{})
	go func() {
		s.begun.Wait()
		close(all)
	}()
	select {
	case <-all:
		return s.rec.Orphans(ctx)
	case <-time.After(2 * time.Second):
		return nil, false, errors.New("the other scans did not begin")
	}
}

// The daemons scan side by side, and their orphans keep the daemons' order.
func TestOrphansAreReadSideBySide(t *testing.T) {
	var begun sync.WaitGroup
	var members []Member
	for _, name := range []string{"a", "b", "c"} {
		begun.Add(1)
		members = append(members, Member{Name: name, B: scanning{&rec{orphan: []model.Orphan{{Host: "local", Name: "x"}}}, &begun}})
	}
	be, err := New(members...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, incomplete, err := be.Orphans(context.Background())
	if err != nil || incomplete {
		t.Fatalf("incomplete = %v, err = %v", incomplete, err)
	}
	var hosts []string
	for _, o := range items {
		hosts = append(hosts, o.Host)
	}
	if want := []string{"a/local", "b/local", "c/local"}; !slices.Equal(hosts, want) {
		t.Errorf("hosts = %q, want %q", hosts, want)
	}
}

func TestWatchMergesAndClosesWhenMembersStop(t *testing.T) {
	a := &rec{watch: make(chan struct{}, 1)}
	b := &rec{watch: make(chan struct{}, 1)}
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	out, err := be.Watch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b.watch <- struct{}{}
	select {
	case <-out:
	case <-time.After(2 * time.Second):
		t.Fatal("change of one daemon not forwarded")
	}
	// Members close their channels when their own contexts end; the merged
	// channel closes once they all have.
	close(a.watch)
	close(b.watch)
	select {
	case _, ok := <-out:
		if ok {
			t.Fatal("value after the members stopped")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("merged watch not closed")
	}
}

// woken reports whether a change waits on ch, once no read is in flight: a read
// wakes the watchers before it counts as finished.
func woken(t *testing.T, be *Backend, ch <-chan struct{}) bool {
	t.Helper()
	settle(t, be)
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// TestReadAfterTheWatchEnded: a read that lands with a new state after a watch
// closed does not send on it.
func TestReadAfterTheWatchEnded(t *testing.T) {
	a := &rec{snap: snapOf("local", "web"), watch: make(chan struct{})}
	a.snap.Tag = "a1"
	be, err := New(Member{Name: "a", B: a})
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := be.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fresh(t, be)
	cancel()
	for range ch { // until it is closed
	}
	a.mu.Lock()
	a.snap.Tag = "a2"
	a.mu.Unlock()
	fresh(t, be) // panics when the closed watch is still woken
}

// TestReadThatChangedTheStateWakesTheWatch: Snapshot returns the state from
// before the read it starts, so the watch says when that read brought another
// tag or daemon state, and only then: a wake makes the TUI read again.
func TestReadThatChangedTheStateWakesTheWatch(t *testing.T) {
	a := &rec{snap: snapOf("local", "web"), watch: make(chan struct{})}
	b := &rec{snap: snapOf("local", "web"), watch: make(chan struct{})}
	a.snap.Tag, b.snap.Tag = "a1", "b1"
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	ctx := context.Background()
	ch, err := be.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := func() client.Snapshot {
		s, err := be.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	quiet := func(when string) {
		t.Helper()
		for range 3 {
			read()
			if woken(t, be, ch) {
				t.Fatalf("%s: a read that changed nothing woke the watch", when)
			}
		}
	}
	read()
	woken(t, be, ch) // the first state of each daemon
	quiet("unchanged daemons")

	a.mu.Lock()
	a.snap.Apps[0].Sync, a.snap.Tag = model.SyncError, "a2"
	a.mu.Unlock()
	read()
	if !woken(t, be, ch) {
		t.Fatal("a new state landed and the watch says nothing")
	}
	if s := read(); s.Apps[0].Sync != model.SyncError {
		t.Errorf("read after the wake = %q, want %q", s.Apps[0].Sync, model.SyncError)
	}
	quiet("after the change")

	b.setErr(errors.New("gone"))
	read()
	if !woken(t, be, ch) {
		t.Fatal("a daemon went down and the watch says nothing")
	}
	quiet("while it stays down")
	b.setErr(nil)
	read()
	if !woken(t, be, ch) {
		t.Fatal("a daemon came back and the watch says nothing")
	}
	quiet("after it came back")
}

func TestCheckUpdatesRunsOnEachConnectedDaemon(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	if err := be.CheckUpdates(ctx); err != nil {
		t.Fatalf("all daemons up: %v", err)
	}
	if len(a.Calls()) != 1 || len(b.Calls()) != 1 {
		t.Errorf("calls: lakeside %v, seashore %v, want one update check each", a.Calls(), b.Calls())
	}
}

func TestCheckUpdatesSkipsDownDaemonAndJoinsErrors(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = time.Hour
	defer func() { UnreachableAfter = old }()
	be, a, b := two(t)
	ctx := context.Background()
	b.setErr(errors.New("dial unix: no such file"))
	fresh(t, be)
	err := be.CheckUpdates(ctx)
	if err == nil || !strings.Contains(err.Error(), "daemon seashore is unreachable") {
		t.Errorf("err = %v, want seashore named as skipped", err)
	}
	if len(b.Calls()) != 0 {
		t.Errorf("down daemon was asked for an update check: %v", b.Calls())
	}
	if len(a.Calls()) != 1 {
		t.Errorf("connected daemon calls = %v, want one update check", a.Calls())
	}

	b.setErr(nil)
	fresh(t, be)
	a.setUpdErr(errors.New("registry timeout"))
	err = be.CheckUpdates(ctx)
	if err == nil || !strings.Contains(err.Error(), "lakeside: registry timeout") {
		t.Errorf("err = %v, want lakeside's failure named", err)
	}
	if strings.Contains(err.Error(), "seashore") {
		t.Errorf("err = %v, want seashore's check to pass", err)
	}
}

// A daemon whose read is slow or hangs does not hold up the merge: the
// others and its own last snapshot are shown at once.
func TestSlowDaemonDoesNotHoldTheSnapshot(t *testing.T) {
	be, _, b := two(t)
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	b.setStall(stall)
	ctx := context.Background()

	done := make(chan client.Snapshot, 1)
	go func() {
		s, _ := be.Snapshot(ctx)
		done <- s
	}()
	select {
	case s := <-done:
		if len(s.Apps) != 2 {
			t.Errorf("apps = %d, want the stalled daemon's last snapshot kept", len(s.Apps))
		}
		if s.Daemons[1].State != client.DaemonConnected {
			t.Errorf("stalled daemon = %s, want its last state until its read fails", s.Daemons[1].State)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot waited for a stalled daemon")
	}
}

// A daemon that has never answered is waited for at most FirstWait, so the
// first snapshot does not hang on it either.
func TestNeverAnsweredDaemonDoesNotHoldStartup(t *testing.T) {
	old := FirstWait
	FirstWait = 20 * time.Millisecond
	defer func() { FirstWait = old }()
	stuck := &rec{snap: snapOf("local", "web"), stall: make(chan struct{})}
	t.Cleanup(func() { close(stuck.stall) })
	up := &rec{snap: snapOf("local", "web")}
	be, err := New(Member{Name: "stuck", B: stuck}, Member{Name: "up", B: up})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan client.Snapshot, 1)
	go func() {
		s, _ := be.Snapshot(context.Background())
		done <- s
	}()
	select {
	case s := <-done:
		if len(s.Apps) != 1 || s.Daemons[0].State != client.DaemonUnreachable {
			t.Errorf("snapshot = %+v, want the answering daemon's app and the stuck one unreachable", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first snapshot waited for a daemon that never answers")
	}
}

// The events of a daemon that is down are its last good read, not lost.
func TestDownDaemonKeepsItsLastEvents(t *testing.T) {
	old := UnreachableAfter
	UnreachableAfter = time.Hour
	defer func() { UnreachableAfter = old }()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	a := &rec{events: []model.Event{{App: "web", Time: t0.Add(2 * time.Minute)}}}
	b := &rec{snap: snapOf("local", "web"), events: []model.Event{{App: "web", Time: t0.Add(time.Minute)}}}
	be, err := New(Member{Name: "a", B: a}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := be.Events(ctx, client.EventQuery{Limit: 10}); err != nil {
		t.Fatal(err)
	}
	b.setErr(errors.New("refused"))
	fresh(t, be)
	evs, _, err := be.Events(ctx, client.EventQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[1].App != "b/web" {
		t.Errorf("events = %+v, want b's last good event kept behind a's", evs)
	}
}

// A read after a command shows the state the command left.
func TestSnapshotAfterCommandShowsItsState(t *testing.T) {
	be, _, _ := two(t)
	ctx := context.Background()
	if err := be.SetPaused(ctx, "lakeside/web", true); err != nil {
		t.Fatal(err)
	}
	s, _ := be.Snapshot(ctx)
	paused := map[string]bool{}
	for _, a := range s.Apps {
		paused[a.App] = a.Paused
	}
	if !paused["lakeside/web"] || paused["seashore/web"] {
		t.Errorf("paused = %v, want lakeside/web paused and seashore/web not", paused)
	}
}

// A daemon that hangs with no command pending does not hold up a command's
// read on another daemon.
func TestHangingDaemonDoesNotDelayAnotherCommandsRead(t *testing.T) {
	a := &rec{snap: snapOf("local", "web")}
	h := &rec{snap: snapOf("local", "api")}
	be, err := New(Member{Name: "a", B: a}, Member{Name: "h", B: h})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = be.Close() })
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	h.setStall(stall)
	if err := be.SetPaused(ctx, "a/web", true); err != nil {
		t.Fatal(err)
	}
	done := make(chan client.Snapshot, 1)
	go func() {
		s, _ := be.Snapshot(ctx)
		done <- s
	}()
	select {
	case s := <-done:
		for _, a := range s.Apps {
			if a.App == "a/web" && !a.Paused {
				t.Error("a/web not paused in the read after its command")
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the read after a command waited for a daemon with no command")
	}
}

// The wait for a command's read is bounded: a daemon whose read hangs
// answers with its last snapshot after CommandWait.
func TestCommandWaitIsBounded(t *testing.T) {
	old := CommandWait
	CommandWait = 50 * time.Millisecond
	defer func() { CommandWait = old }()
	h := &rec{snap: snapOf("local", "web")}
	be, err := New(Member{Name: "h", B: h})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = be.Close() })
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	h.setStall(stall)
	if err := be.SetPaused(ctx, "h/web", true); err != nil {
		t.Fatal(err)
	}
	done := make(chan client.Snapshot, 1)
	go func() {
		s, _ := be.Snapshot(ctx)
		done <- s
	}()
	select {
	case s := <-done:
		if len(s.Apps) != 1 {
			t.Errorf("apps = %d, want the last snapshot", len(s.Apps))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wait for a command's read was not bounded")
	}
}

// slowRead records when its snapshot read returns.
type slowRead struct {
	*rec
	returned chan struct{}
}

func (s *slowRead) Snapshot(ctx context.Context) (client.Snapshot, error) {
	defer close(s.returned)
	return s.rec.Snapshot(ctx)
}

// Close cancels a read in flight: it does not wait for the read to time out.
func TestCloseCancelsAnInFlightRead(t *testing.T) {
	old := FirstWait
	FirstWait = time.Millisecond
	defer func() { FirstWait = old }()
	stuck := &slowRead{rec: &rec{snap: snapOf("local", "web"), stall: make(chan struct{})}, returned: make(chan struct{})}
	be, err := New(Member{Name: "stuck", B: stuck})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := be.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stuck.returned:
	case <-time.After(time.Second):
		t.Fatal("Close did not cancel the read in flight")
	}
}

// A socket that accepts and never answers, attached and closed over and over:
// the reads end with each Close, so the goroutines return to where they began.
func TestHungSocketCyclesReturnGoroutinesToBaseline(t *testing.T) {
	old := FirstWait
	FirstWait = time.Millisecond
	defer func() { FirstWait = old }()
	dir, err := os.MkdirTemp("", "mu")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})

	base := runtime.NumGoroutine()
	start := time.Now()
	for i := 0; i < 100; i++ {
		be, err := New(
			Member{Name: "hung", Transport: "socket", B: remote.New(sock)},
			Member{Name: "up", B: &rec{snap: snapOf("local", "web")}},
		)
		if err != nil {
			t.Fatal(err)
		}
		// The caller's ctx never ends: only Close may end the read.
		_, _ = be.Snapshot(context.Background())
		_ = be.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > base {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d after 100 cycles, want the %d from before (%v in)", runtime.NumGoroutine(), base, time.Since(start))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSnapshotUnionsNotifyAndSumsConfigApps: the merged snapshot names every
// daemon's notify channels once each, and counts the config apps of all of
// them; one daemon that cannot count leaves the count unknown.
func TestSnapshotUnionsNotifyAndSumsConfigApps(t *testing.T) {
	be, a, b := two(t)
	one, two := 1, 2
	a.mu.Lock()
	a.snap.Notify, a.snap.ConfigApps = []string{"ntfy"}, &one
	a.mu.Unlock()
	b.mu.Lock()
	b.snap.Notify, b.snap.ConfigApps = []string{"ntfy", "email"}, &two
	b.mu.Unlock()
	s := fresh(t, be)
	if want := []string{"email", "ntfy"}; !reflect.DeepEqual(s.Notify, want) {
		t.Errorf("notify = %v, want %v", s.Notify, want)
	}
	if s.ConfigApps == nil || *s.ConfigApps != 3 {
		t.Fatalf("configApps = %v, want 3", s.ConfigApps)
	}

	b.mu.Lock()
	b.snap.ConfigApps = nil
	b.mu.Unlock()
	s = fresh(t, be)
	if s.ConfigApps != nil {
		t.Errorf("configApps = %d with one daemon unable to count, want nil", *s.ConfigApps)
	}
}

// TestDaemonsCarryTheirNotify: each daemon's status names its own channels, and
// tells "none" from an older daemon that cannot say, over JSON too.
func TestDaemonsCarryTheirNotify(t *testing.T) {
	be, a, b := two(t)
	n := 1
	a.mu.Lock()
	a.snap.Notify, a.snap.ConfigApps = []string{"ntfy"}, &n
	a.mu.Unlock()
	b.mu.Lock()
	b.snap.Notify, b.snap.ConfigApps = nil, &n
	b.mu.Unlock()
	s := fresh(t, be)
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back client.Snapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	for _, ds := range [][]client.DaemonStatus{s.Daemons, back.Daemons} {
		if !reflect.DeepEqual(ds[0].Notify, []string{"ntfy"}) || ds[1].Notify == nil || len(ds[1].Notify) != 0 {
			t.Errorf("notify = %#v and %#v, want ntfy and an empty list", ds[0].Notify, ds[1].Notify)
		}
	}
	b.mu.Lock()
	b.snap.ConfigApps = nil
	b.mu.Unlock()
	if got := fresh(t, be).Daemons[1].Notify; got != nil {
		t.Errorf("an older daemon's notify = %#v, want nil", got)
	}
}

// TestInventoryReachesItsDaemon: a host's inventory is read from the daemon
// the qualified host names, and comes back qualified as the snapshot names it.
func TestInventoryReachesItsDaemon(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	inv, err := be.Inventory(ctx, "seashore/web")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Host != "seashore/web" {
		t.Errorf("host = %q, want seashore/web", inv.Host)
	}
	if got, want := b.Calls(), []string{"inventory web"}; !reflect.DeepEqual(got, want) {
		t.Errorf("seashore calls = %v, want %v", got, want)
	}
	if got := a.Calls(); len(got) != 0 {
		t.Errorf("lakeside calls = %v, want none", got)
	}
	if _, err := be.Inventory(ctx, "web"); err == nil {
		t.Error("an unqualified host was routed to a daemon")
	}
}

// TestHostContainersReachTheirDaemon: a container read goes to the daemon the
// qualified host names, with the host name as that daemon knows it; an
// unqualified host reaches no daemon.
func TestHostContainersReachTheirDaemon(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	if _, err := be.HostContainerLogs(ctx, "seashore/web", "abc123", 5); err != nil {
		t.Fatal(err)
	}
	if _, err := be.HostContainerStats(ctx, "seashore/web", "abc123"); err != nil {
		t.Fatal(err)
	}
	if got, want := b.Calls(), []string{"logs web abc123 tail=5", "stats web abc123"}; !reflect.DeepEqual(got, want) {
		t.Errorf("seashore calls = %v, want %v", got, want)
	}
	if got := a.Calls(); len(got) != 0 {
		t.Errorf("lakeside calls = %v, want none", got)
	}
	if _, err := be.HostContainerLogs(ctx, "web", "abc123", 0); err == nil {
		t.Error("an unqualified host was routed to a daemon")
	}
	if _, err := be.HostContainerStats(ctx, "web", "abc123"); err == nil {
		t.Error("an unqualified host was routed to a daemon (stats)")
	}
}

// TestRoutedEventsLeaveTheMembersSliceAlone: a member may hand back the same
// slice on every read (remote returns its cached answer on a 304), so a
// routed query qualifies a copy: repeat reads name the app once.
func TestRoutedEventsLeaveTheMembersSliceAlone(t *testing.T) {
	b := &rec{events: []model.Event{{App: "web"}}}
	be, err := New(Member{Name: "a", B: &rec{}}, Member{Name: "b", B: b})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := be.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		evs, _, err := be.Events(ctx, client.EventQuery{App: "b/web"})
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].App != "b/web" {
			t.Fatalf("read %d: events = %+v, want one b/web", i+1, evs)
		}
	}
	if b.events[0].App != "web" {
		t.Errorf("the member's slice was rewritten: %q", b.events[0].App)
	}
}

func (r *rec) SetSettings(_ context.Context, app string, s model.Settings) error {
	r.note("settings %q %s", app, *s.Interval)
	return nil
}

// TestSetSettingsGoesToOneDaemon: an app picks the daemon; without one several
// daemons are refused and a single daemon is the one. Each daemon's global
// interval is in its status, never in the merged snapshot's own field.
func TestSetSettingsGoesToOneDaemon(t *testing.T) {
	be, a, b := two(t)
	ctx := context.Background()
	every := "15m"
	s := model.Settings{Interval: &every}
	if err := be.SetSettings(ctx, "seashore/web", s); err != nil {
		t.Fatal(err)
	}
	if got := b.Calls(); len(got) != 1 || got[0] != `settings "web" 15m` || len(a.Calls()) != 0 {
		t.Errorf("calls: lakeside %q, seashore %q", a.Calls(), got)
	}
	if err := be.SetSettings(ctx, "", s); err == nil || !strings.Contains(err.Error(), "several daemons") || len(a.Calls()) != 0 {
		t.Errorf("no app with two daemons: %v, calls %q", err, a.Calls())
	}
	if err := be.SetSettings(ctx, "attic/web", s); err == nil {
		t.Error("an app of no daemon accepted")
	}

	one := &rec{snap: snapOf("local", "web")}
	one.snap.GitInterval = "1h"
	solo, err := New(Member{Name: "lakeside", B: one})
	if err != nil {
		t.Fatal(err)
	}
	defer solo.Close()
	if err := solo.SetSettings(ctx, "", s); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("before the daemon answered: %v", err)
	}
	snap, err := solo.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.GitInterval != "" || len(snap.Daemons) != 1 || snap.Daemons[0].GitInterval != "1h" {
		t.Errorf("merged %q, daemons %+v", snap.GitInterval, snap.Daemons)
	}
	if err := solo.SetSettings(ctx, "", s); err != nil {
		t.Fatal(err)
	}
	if got := one.Calls(); len(got) != 1 || got[0] != `settings "" 15m` {
		t.Errorf("calls = %q", got)
	}
}

// TestTimesOfEveryDaemon: the merged snapshot and events keep each daemon's times of
// passes and who asked for them.
func TestTimesOfEveryDaemon(t *testing.T) {
	be, a, _ := two(t)
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	a.mu.Lock()
	st := &a.snap.Apps[0]
	st.InFlight, st.InFlightSince, st.InFlightAction, st.LastDeploy = true, at, "sync", at.Add(-time.Hour)
	a.events = []model.Event{{Time: at, App: "web", Action: "sync", TookMs: 14200, By: model.ByRequest}}
	a.mu.Unlock()
	for _, got := range fresh(t, be).Apps {
		want := model.AppStatus{App: got.App, Host: got.Host}
		if got.App == "lakeside/web" {
			want.InFlight, want.InFlightSince, want.InFlightAction, want.LastDeploy = true, at, "sync", at.Add(-time.Hour)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", got.App, got, want)
		}
	}
	want := []model.Event{{Time: at, App: "lakeside/web", Action: "sync", TookMs: 14200, By: model.ByRequest}}
	for _, q := range []client.EventQuery{{Limit: 5}, {App: "lakeside/web", Limit: 5}} {
		if evs, _, err := be.Events(context.Background(), q); err != nil || !reflect.DeepEqual(evs, want) {
			t.Errorf("events of %+v: %+v, %v", q, evs, err)
		}
	}
}

// TestFieldsOfEachDaemon: a clash's parts, the added keys, a create's image and a draft's
// secret env file pass unchanged: they are the daemon's own names.
func TestFieldsOfEachDaemon(t *testing.T) {
	be, a, _ := two(t)
	clash := model.DraftClash{Message: "m", Subject: "port 1/tcp", UsedBy: "web", Fix: "move"}
	diff := &model.Diff{Items: []model.DiffItem{{Image: "a:1", Changes: []model.FieldChange{{Keys: []string{"A", "B"}, Added: []string{"B"}}}}}}
	a.mu.Lock()
	a.snap.Apps[0].Diff = diff
	a.snap.Drafts = []model.DraftInfo{{Name: "d", Host: "local", SecretEnv: "/x/d.env", Clashes: []model.DraftClash{clash}}}
	a.snap.Previews = []model.PreviewInfo{{Name: "p", App: "web", Host: "local", Clashes: []model.DraftClash{clash}}}
	a.mu.Unlock()
	s := fresh(t, be)
	if len(s.Drafts) != 1 || s.Drafts[0].SecretEnv != "/x/d.env" || s.Drafts[0].Clashes[0] != clash ||
		len(s.Previews) != 1 || s.Previews[0].Clashes[0] != clash {
		t.Errorf("drafts %+v, previews %+v", s.Drafts, s.Previews)
	}
	if !slices.ContainsFunc(s.Apps, func(st model.AppStatus) bool { return reflect.DeepEqual(st.Diff, diff) }) {
		t.Errorf("no app has the diff: %+v", s.Apps)
	}
}
