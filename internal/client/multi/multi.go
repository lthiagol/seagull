// Package multi is the client.Backend of a TUI attached to several daemons at
// once (`seagull --attach` repeated, or the attach: list of the config). Each
// daemon runs its own `seagull serve` and keeps its own state. This client
// merges their snapshots and sends every action to the one daemon that owns
// the thing it acts on; only reads fan out.
//
// Names in the merged view are client.Key(daemon, name), so two daemons may
// each have an app "web". A daemon that cannot be reached keeps its last
// snapshot (its state and age say so) and refuses actions; the others keep
// working. A daemon on another API generation is shown with a warning and
// refuses actions too.
package multi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/remote"
	"github.com/lthiagol/seagull/internal/model"
)

// UnreachableAfter is how long a daemon whose last read failed stays
// "reconnecting" after its last good read, before it shows as unreachable.
var UnreachableAfter = 15 * time.Second

// FirstWait is how long a read waits for a daemon that has never answered
// (at startup) before it merges what it has: as long as a remote read may
// take. Later reads never wait for a daemon with no command since its last
// read.
var FirstWait = remote.ReadTimeout

// CommandWait is how long a read waits for a daemon that answered a command
// after its last read, so the snapshot shows what the command left: the same
// bound as a remote read.
var CommandWait = remote.ReadTimeout

// Member is one attached daemon: its name (what the TUI shows and keys by),
// its transport ("socket" or "ssh") and its client.
type Member struct {
	Name      string
	Transport string
	B         client.Backend
}

// member is a Member and what its reads said. The fields after B are guarded
// by Backend.mu.
type member struct {
	Member
	state   string
	err     string
	warning string
	version string
	api     int
	last    time.Time // last good read (zero: never)
	snap    client.Snapshot
	hasSnap bool
	evs     []model.Event // events of the last good unfiltered read
	evTotal int
	tried   bool          // a read has finished, good or not
	reading bool          // a snapshot read is in flight
	done    chan struct{} // closed when the read in flight finishes
	cmds    uint64        // commands answered, as of now
	covered uint64        // commands answered before the last finished read started
}

// Backend is the multi-daemon client. Build it with New.
type Backend struct {
	members []*member
	byName  map[string]*member
	mu      sync.Mutex
	// ctx runs the snapshot reads. Close cancels it, so a read in flight ends
	// then; a caller's ctx only bounds how long a Snapshot waits.
	ctx    context.Context
	cancel context.CancelFunc
	closed bool
	// watchers are the open Watch channels, which a read wakes when it changed
	// what Snapshot shows (see read).
	watchers map[chan struct{}]bool
}

// New returns the client over members, in the order given. Names must be
// unique and non-empty, and must not contain client.KeySep.
func New(members ...Member) (*Backend, error) {
	b := &Backend{byName: map[string]*member{}, watchers: map[chan struct{}]bool{}}
	for _, mb := range members {
		switch {
		case mb.Name == "" || strings.Contains(mb.Name, client.KeySep):
			return nil, fmt.Errorf("daemon name %q: want a non-empty name without %q", mb.Name, client.KeySep)
		case b.byName[mb.Name] != nil:
			return nil, fmt.Errorf("daemon name %q is attached twice", mb.Name)
		case mb.B == nil:
			return nil, fmt.Errorf("daemon %q: no client", mb.Name)
		}
		m := &member{Member: mb, state: client.DaemonUnreachable}
		b.members = append(b.members, m)
		b.byName[mb.Name] = m
	}
	if len(b.members) == 0 {
		return nil, errors.New("no daemon to attach to")
	}
	b.ctx, b.cancel = context.WithCancel(context.Background())
	return b, nil
}

// Close cancels the reads in flight and closes every member that can be
// closed.
func (b *Backend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.cancel()
	for _, m := range b.members {
		if c, ok := m.B.(io.Closer); ok {
			_ = c.Close()
		}
	}
	return nil
}

// Snapshot merges the last snapshot of every daemon. Each daemon is read on
// its own, in the background, one read at a time. A daemon that has never
// answered is waited for, up to FirstWait. A daemon that answered a command
// since its last read is waited for, up to CommandWait, so the snapshot shows
// the state the command left. Every other daemon is not waited for: a slow or
// unreachable one keeps its last snapshot and never holds up the others. It
// does not fail: a daemon that is down shows as such in the snapshot.
func (b *Backend) Snapshot(ctx context.Context) (client.Snapshot, error) {
	var first []chan struct{}
	var fresh []waitFor
	b.mu.Lock()
	for _, m := range b.members {
		if !m.reading {
			b.launch(m)
		}
		if !m.tried {
			first = append(first, m.done)
		}
		if m.cmds > m.covered {
			fresh = append(fresh, waitFor{m, m.cmds})
		}
	}
	b.mu.Unlock()

	waitFirst(ctx, first)
	b.waitCommands(ctx, fresh)

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.merge(time.Now()), nil
}

// waitFor is a daemon whose reads must cover the commands it had answered up
// to gen.
type waitFor struct {
	m   *member
	gen uint64
}

// waitFirst waits for the first reads of daemons that have never answered, up
// to FirstWait.
func waitFirst(ctx context.Context, done []chan struct{}) {
	timer := time.NewTimer(FirstWait)
	defer timer.Stop()
	for _, d := range done {
		select {
		case <-d:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// waitCommands waits, up to CommandWait, until each daemon has a finished read
// that started after its commands. Reads that finish without covering them
// start the next one (see read), so waiting on the read in flight is enough.
func (b *Backend) waitCommands(ctx context.Context, fresh []waitFor) {
	if len(fresh) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, CommandWait)
	defer cancel()
	for _, w := range fresh {
		for {
			b.mu.Lock()
			covered, done := w.m.covered >= w.gen || b.closed, w.m.done
			b.mu.Unlock()
			if covered {
				break
			}
			select {
			case <-done:
			case <-ctx.Done():
				return
			}
		}
	}
}

// launch starts a snapshot read of m on the backend's context. The read covers
// the commands m has answered so far. b.mu is held.
func (b *Backend) launch(m *member) {
	m.reading = true
	m.done = make(chan struct{})
	go b.read(m, m.done, m.cmds)
}

// read is one snapshot read of m, recorded when it finishes; done is closed
// then. A command answered meanwhile starts another read at once. The Snapshot
// that started the read may have returned the state before it, so a read that
// changed the state wakes the watchers. One that did not must not: a woken TUI
// takes a Snapshot, which starts the next read, and that would never end.
func (b *Backend) read(m *member, done chan struct{}, gen uint64) {
	s, err := m.B.Snapshot(b.ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	state, tag := m.state, m.snap.Tag
	if err != nil {
		m.fail(err, now)
	} else {
		m.ok(s, now)
	}
	if m.state != state || m.snap.Tag != tag {
		for ch := range b.watchers {
			wake(ch)
		}
	}
	m.tried = true
	m.reading = false
	if gen > m.covered {
		m.covered = gen
	}
	close(done)
	if m.cmds > m.covered && !b.closed {
		b.launch(m)
	}
}

// wake sends a change on ch, unless one is already waiting there.
func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// commanded records that a command on m has answered: the next snapshot waits
// for a read of m that started after it.
func (b *Backend) commanded(m *member) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m.cmds++
}

// ok records a good read.
func (m *member) ok(s client.Snapshot, now time.Time) {
	m.state = client.DaemonConnected
	m.err = ""
	m.last = now
	m.snap = s
	m.hasSnap = true
	m.version = s.Version
	m.api = s.API
	m.warning = ""
	if s.API != client.APIVersion {
		m.warning = fmt.Sprintf("seagull %s runs API %d, this client API %d: actions refused",
			orUnknown(s.Version), s.API, client.APIVersion)
	}
}

// fail records a failed read: reconnecting for a while after the last good
// one, unreachable after that (and always, before the first good one).
func (m *member) fail(err error, now time.Time) {
	m.err = err.Error()
	if m.last.IsZero() || now.Sub(m.last) >= UnreachableAfter {
		m.state = client.DaemonUnreachable
	} else {
		m.state = client.DaemonReconnecting
	}
}

func orUnknown(v string) string {
	if v == "" {
		return "(unknown version)"
	}
	return v
}

// merge builds the snapshot of every daemon that has one. Every daemon gets a
// status entry, so the TUI can show the ones without a snapshot too.
func (b *Backend) merge(now time.Time) client.Snapshot {
	out := client.Snapshot{At: now, API: client.APIVersion}
	notify := map[string]bool{}
	configApps, counted, merged := 0, true, false
	for _, m := range b.members {
		out.Daemons = append(out.Daemons, client.DaemonStatus{
			Name: m.Name, Transport: m.Transport, State: m.state, Version: m.version,
			API: m.api, Warning: m.warning, Err: m.err, Since: m.last, GitInterval: m.snap.GitInterval,
			Notify: m.snap.KnownNotify(),
		})
		if !m.hasSnap {
			continue
		}
		s := m.snap
		merged = true
		if s.ConfigApps == nil {
			counted = false
		} else {
			configApps += *s.ConfigApps
		}
		for _, n := range s.Notify {
			notify[n] = true
		}
		for _, h := range s.Hosts {
			out.Hosts = append(out.Hosts, qHost(m.Name, h))
		}
		for _, a := range s.Apps {
			out.Apps = append(out.Apps, qApp(m.Name, a))
		}
		for _, d := range s.Drafts {
			out.Drafts = append(out.Drafts, qDraft(m.Name, d))
		}
		for _, p := range s.Previews {
			out.Previews = append(out.Previews, qPreview(m.Name, p))
		}
		out.EventTotal += s.EventTotal
		out.Unreconciled += s.Unreconciled
		out.OrphansIncomplete = out.OrphansIncomplete || s.OrphansIncomplete
	}
	for n := range notify {
		out.Notify = append(out.Notify, n)
	}
	sort.Strings(out.Notify)
	if counted && merged {
		out.ConfigApps = &configApps
	}
	return out
}

// qHost, qApp, qDraft, qPreview, qEvent and qOrphan qualify the names of one
// daemon's record. They copy what they change: the stored snapshots are
// reused for stale merges.

func qHost(d string, h model.HostPill) model.HostPill {
	h.Name = client.Key(d, h.Name)
	return h
}

func qApp(d string, a model.AppStatus) model.AppStatus {
	a.App = client.Key(d, a.App)
	a.Host = client.Key(d, a.Host)
	return a
}

func qDraft(d string, di model.DraftInfo) model.DraftInfo {
	di.Name = client.Key(d, di.Name)
	di.Host = client.Key(d, di.Host)
	if di.From != nil {
		from := *di.From
		from.App = client.Key(d, from.App)
		di.From = &from
	}
	return di
}

func qPreview(d string, p model.PreviewInfo) model.PreviewInfo {
	p.Name = client.Key(d, p.Name)
	p.App = client.Key(d, p.App)
	p.Host = client.Key(d, p.Host)
	return p
}

func qEvent(d string, e model.Event) model.Event {
	e.App = client.Key(d, e.App)
	return e
}

func qOrphan(d string, o model.Orphan) model.Orphan {
	o.Host = client.Key(d, o.Host)
	return o
}

// target finds the daemon a key names and the name that daemon knows.
func (b *Backend) target(key string) (*member, string, error) {
	d, name := client.Split(key)
	m := b.byName[d]
	if d == "" || m == nil {
		return nil, "", fmt.Errorf("%q names no attached daemon", key)
	}
	return m, name, nil
}

// live is target for a command or a read of one daemon: refused unless that
// daemon answered its last read and speaks this client's API.
func (b *Backend) live(key string) (*member, string, error) {
	m, name, err := b.target(key)
	if err != nil {
		return nil, "", err
	}
	if err := b.refusal(m); err != nil {
		return nil, "", err
	}
	return m, name, nil
}

// refusal is why a daemon takes no command or read of one daemon now, or nil
// when it answered its last read and speaks this client's API.
func (b *Backend) refusal(m *member) error {
	b.mu.Lock()
	state, api := m.state, m.api
	b.mu.Unlock()
	switch {
	case state != client.DaemonConnected:
		return fmt.Errorf("daemon %s is unreachable", m.Name)
	case api != client.APIVersion:
		return fmt.Errorf("daemon %s runs API %d, this client API %d: action refused", m.Name, api, client.APIVersion)
	}
	return nil
}

// up is whether a daemon answered its last read and speaks this client's API.
func (b *Backend) up(m *member) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return m.state == client.DaemonConnected && m.api == client.APIVersion
}

// sameDaemon checks that a name a request also carries (a host, an app) is
// on the daemon the request goes to.
func sameDaemon(key, daemon string) (string, error) {
	d, name := client.Split(key)
	if d != daemon {
		return "", fmt.Errorf("%q is on daemon %s, not %s", key, d, daemon)
	}
	return name, nil
}

// unkey turns the key of a name back into the daemon's name: a confirm
// field repeats the name the TUI addressed.
func unkey(key, raw, s string) string {
	if s == key {
		return raw
	}
	return s
}

// eventRead is the events one daemon answered an unfiltered query with.
type eventRead struct {
	evs   []model.Event
	total int
}

// Events reads the matching events. A query for one app or host goes to its
// daemon; any other merges the events of every daemon, reading the connected
// ones. The merge is newest first and holds Limit events. It does not fail
// when daemons are down: they contribute their last good events.
func (b *Backend) Events(ctx context.Context, q client.EventQuery) ([]model.Event, int, error) {
	if q.App != "" || q.Host != "" {
		key := q.App
		if key == "" {
			key = q.Host
		}
		m, _, err := b.live(key)
		if err != nil {
			return nil, 0, err
		}
		if q.App != "" {
			if q.App, err = sameDaemon(q.App, m.Name); err != nil {
				return nil, 0, err
			}
		}
		if q.Host != "" {
			if q.Host, err = sameDaemon(q.Host, m.Name); err != nil {
				return nil, 0, err
			}
		}
		evs, total, err := m.B.Events(ctx, q)
		if err != nil {
			return nil, 0, err
		}
		// A fresh slice: the member may hand back its cached answer (a 304
		// on remote), which must not be qualified in place.
		out := make([]model.Event, len(evs))
		for i := range evs {
			out[i] = qEvent(m.Name, evs[i])
		}
		return out, total, nil
	}
	// The connected daemons are read in parallel; a daemon that is down, or
	// whose read fails, keeps the events of its last good read.
	fresh := make([]*eventRead, len(b.members))
	var wg sync.WaitGroup
	for i, m := range b.members {
		if !b.up(m) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if evs, n, err := m.B.Events(ctx, q); err == nil {
				fresh[i] = &eventRead{evs: evs, total: n}
			}
		}()
	}
	wg.Wait()

	var all []model.Event
	total := 0
	b.mu.Lock()
	for i, m := range b.members {
		if fresh[i] != nil {
			m.evs, m.evTotal = fresh[i].evs, fresh[i].total
		}
		total += m.evTotal
		for _, e := range m.evs {
			all = append(all, qEvent(m.Name, e))
		}
	}
	b.mu.Unlock()
	sort.SliceStable(all, func(i, j int) bool { return all[i].Time.After(all[j].Time) })
	if q.Limit > 0 && len(all) > q.Limit {
		all = all[:q.Limit]
	}
	return all, total, nil
}

// Orphans lists the orphans of the connected daemons. incomplete is set when
// a daemon was left out or could not be scanned.
func (b *Backend) Orphans(ctx context.Context) ([]model.Orphan, bool, error) {
	// In parallel, as the scan of one daemon can take ScanTimeout.
	type report struct {
		items      []model.Orphan
		incomplete bool
		err        error
	}
	reports := make([]*report, len(b.members)) // nil: not connected
	var wg sync.WaitGroup
	for i, m := range b.members {
		if !b.up(m) {
			continue
		}
		r := &report{}
		reports[i] = r
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.items, r.incomplete, r.err = m.B.Orphans(ctx)
		}()
	}
	wg.Wait()
	var all []model.Orphan
	incomplete := false
	ok := false
	var lastErr error
	for i, m := range b.members {
		r := reports[i]
		if r == nil {
			incomplete = true
			continue
		}
		if r.err != nil {
			lastErr = r.err
			incomplete = true
			continue
		}
		ok = true
		incomplete = incomplete || r.incomplete
		for _, o := range r.items {
			all = append(all, qOrphan(m.Name, o))
		}
	}
	if !ok {
		if lastErr == nil {
			lastErr = fmt.Errorf("%w: no daemon is connected", client.ErrUnreachable)
		}
		return nil, true, lastErr
	}
	return all, incomplete, nil
}

// Watch merges the change feeds of every daemon: a change on any one wakes
// the TUI, and so does a read that brought a new state (see read). The channel
// closes when ctx is done.
func (b *Backend) Watch(ctx context.Context) (<-chan struct{}, error) {
	out := make(chan struct{}, 1)
	var wg sync.WaitGroup
	var lastErr error
	n := 0
	for _, m := range b.members {
		ch, err := m.B.Watch(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		n++
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case _, open := <-ch:
					if !open {
						return
					}
					wake(out)
				}
			}
		}()
	}
	if n == 0 {
		return nil, lastErr
	}
	b.mu.Lock()
	b.watchers[out] = true
	b.mu.Unlock()
	go func() {
		wg.Wait()
		// Out of the set first: a read must not wake a closed channel.
		b.mu.Lock()
		delete(b.watchers, out)
		b.mu.Unlock()
		close(out)
	}()
	return out, nil
}

// CheckUpdates runs the image update check on every connected daemon, each
// on its own. A daemon that is down or on another API is skipped and named in
// the error, as is each daemon whose check fails; the errors are joined, and
// the result is nil when every daemon was checked.
func (b *Backend) CheckUpdates(ctx context.Context) error {
	errs := make([]error, len(b.members))
	var wg sync.WaitGroup
	for i, m := range b.members {
		if err := b.refusal(m); err != nil {
			errs[i] = err
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := m.B.CheckUpdates(ctx)
			b.commanded(m)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", m.Name, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// The commands and per-daemon reads: each goes to the daemon its key names,
// with the name that daemon knows.

func (b *Backend) Sync(ctx context.Context, app string) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.Sync(ctx, name)
}

func (b *Backend) Refresh(ctx context.Context, app string) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.Refresh(ctx, name)
}

func (b *Backend) Lifecycle(ctx context.Context, app, action string) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.Lifecycle(ctx, name, action)
}

func (b *Backend) SetPaused(ctx context.Context, app string, paused bool) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.SetPaused(ctx, name, paused)
}

func (b *Backend) Logs(ctx context.Context, app, container string, tail int) ([]model.LogLine, error) {
	m, name, err := b.live(app)
	if err != nil {
		return nil, err
	}
	return m.B.Logs(ctx, name, container, tail)
}

func (b *Backend) Image(ctx context.Context, app, container string) (model.ImageInfo, error) {
	m, name, err := b.live(app)
	if err != nil {
		return model.ImageInfo{}, err
	}
	return m.B.Image(ctx, name, container)
}

// Inventory goes to the daemon that owns the host. The host comes back
// qualified, as the snapshot names it.
func (b *Backend) Inventory(ctx context.Context, host string) (model.HostInventory, error) {
	m, name, err := b.live(host)
	if err != nil {
		return model.HostInventory{}, err
	}
	inv, err := m.B.Inventory(ctx, name)
	if err != nil {
		return model.HostInventory{}, err
	}
	inv.Host = client.Key(m.Name, inv.Host)
	return inv, nil
}

// HostContainerLogs goes to the daemon that owns the host; the lines carry no
// host name, so nothing is qualified back.
func (b *Backend) HostContainerLogs(ctx context.Context, host, id string, tail int) ([]model.LogLine, error) {
	m, name, err := b.live(host)
	if err != nil {
		return nil, err
	}
	return m.B.HostContainerLogs(ctx, name, id, tail)
}

// HostContainerStats goes to the daemon that owns the host.
func (b *Backend) HostContainerStats(ctx context.Context, host, id string) (model.ContainerStats, error) {
	m, name, err := b.live(host)
	if err != nil {
		return model.ContainerStats{}, err
	}
	return m.B.HostContainerStats(ctx, name, id)
}

func (b *Backend) Compose(ctx context.Context, app string) (model.ComposeView, error) {
	m, name, err := b.live(app)
	if err != nil {
		return model.ComposeView{}, err
	}
	return m.B.Compose(ctx, name)
}

// CreateDraft goes to the daemon of the draft's host. A copied app must be on
// that daemon too.
func (b *Backend) CreateDraft(ctx context.Context, spec model.DraftSpec) (model.DraftInfo, error) {
	m, host, err := b.live(spec.Host)
	if err != nil {
		return model.DraftInfo{}, err
	}
	defer b.commanded(m)
	spec.Host = host
	if spec.From != "" {
		if spec.From, err = sameDaemon(spec.From, m.Name); err != nil {
			return model.DraftInfo{}, err
		}
	}
	info, err := m.B.CreateDraft(ctx, spec)
	if err != nil {
		return model.DraftInfo{}, err
	}
	return qDraft(m.Name, info), nil
}

func (b *Backend) DraftDetail(ctx context.Context, draft string) (model.DraftDetail, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return model.DraftDetail{}, err
	}
	det, err := m.B.DraftDetail(ctx, name)
	if err != nil {
		return model.DraftDetail{}, err
	}
	det.Info = qDraft(m.Name, det.Info)
	return det, nil
}

func (b *Backend) DraftRead(ctx context.Context, draft, path string) (model.DraftFile, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return model.DraftFile{}, err
	}
	return m.B.DraftRead(ctx, name, path)
}

func (b *Backend) DraftWrite(ctx context.Context, draft, path, content, version string) (string, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return "", err
	}
	defer b.commanded(m)
	return m.B.DraftWrite(ctx, name, path, content, version)
}

func (b *Backend) DraftRemove(ctx context.Context, draft, path string) error {
	m, name, err := b.live(draft)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.DraftRemove(ctx, name, path)
}

func (b *Backend) DraftMkdir(ctx context.Context, draft, path string) error {
	m, name, err := b.live(draft)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.DraftMkdir(ctx, name, path)
}

func (b *Backend) SealPreview(ctx context.Context, draft string) (model.SealPreview, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return model.SealPreview{}, err
	}
	return m.B.SealPreview(ctx, name)
}

func (b *Backend) SealDraft(ctx context.Context, draft, token, message string) (model.DraftSeal, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return model.DraftSeal{}, err
	}
	defer b.commanded(m)
	return m.B.SealDraft(ctx, name, token, message)
}

func (b *Backend) RollbackDraft(ctx context.Context, draft, seal, confirm string) error {
	m, name, err := b.live(draft)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.RollbackDraft(ctx, name, seal, unkey(draft, name, confirm))
}

func (b *Backend) SetDraftAutoSync(ctx context.Context, draft string, on bool) error {
	m, name, err := b.live(draft)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.SetDraftAutoSync(ctx, name, on)
}

func (b *Backend) DiscardDraft(ctx context.Context, draft, confirm string) error {
	m, name, err := b.live(draft)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.DiscardDraft(ctx, name, unkey(draft, name, confirm))
}

func (b *Backend) PublishDraft(ctx context.Context, draft string, spec model.PublishSpec) (model.PublishResult, error) {
	m, name, err := b.live(draft)
	if err != nil {
		return model.PublishResult{}, err
	}
	defer b.commanded(m)
	spec.Confirm = unkey(draft, name, spec.Confirm)
	return m.B.PublishDraft(ctx, name, spec)
}

// CreatePreview goes to the daemon of the copied app, whose host it must
// share.
func (b *Backend) CreatePreview(ctx context.Context, spec model.PreviewSpec) (model.PreviewInfo, error) {
	m, app, err := b.live(spec.App)
	if err != nil {
		return model.PreviewInfo{}, err
	}
	defer b.commanded(m)
	spec.App = app
	if spec.Host != "" {
		if spec.Host, err = sameDaemon(spec.Host, m.Name); err != nil {
			return model.PreviewInfo{}, err
		}
	}
	info, err := m.B.CreatePreview(ctx, spec)
	if err != nil {
		return model.PreviewInfo{}, err
	}
	return qPreview(m.Name, info), nil
}

func (b *Backend) SetPreviewExpiry(ctx context.Context, preview, expire string) error {
	m, name, err := b.live(preview)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.SetPreviewExpiry(ctx, name, expire)
}

func (b *Backend) DiscardPreview(ctx context.Context, preview, confirm string) error {
	m, name, err := b.live(preview)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.DiscardPreview(ctx, name, unkey(preview, name, confirm))
}

// appSpecOn is spec for the daemon of its host: the host unqualified, and a
// qualified name only when it names that daemon.
func (b *Backend) appSpecOn(spec model.AppSpec) (*member, model.AppSpec, error) {
	m, host, err := b.live(spec.Host)
	if err != nil {
		return nil, spec, err
	}
	spec.Host = host
	if d, n := client.Split(spec.Name); d != "" {
		if d != m.Name {
			return nil, spec, fmt.Errorf("app %q is not on daemon %s of host %s", spec.Name, m.Name, spec.Host)
		}
		spec.Name = n
	}
	return m, spec, nil
}

// CheckApp goes to the daemon of the spec's host.
func (b *Backend) CheckApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	m, spec, err := b.appSpecOn(spec)
	if err != nil {
		return model.AppCheck{}, err
	}
	return m.B.CheckApp(ctx, spec)
}

// AddApp goes to the daemon of the spec's host.
func (b *Backend) AddApp(ctx context.Context, spec model.AppSpec) (model.AppCheck, error) {
	m, spec, err := b.appSpecOn(spec)
	if err != nil {
		return model.AppCheck{}, err
	}
	defer b.commanded(m)
	return m.B.AddApp(ctx, spec)
}

func (b *Backend) RemoveApp(ctx context.Context, app, confirm string) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.RemoveApp(ctx, name, unkey(app, name, confirm))
}

// SetApp goes to the daemon the app is on.
func (b *Backend) SetApp(ctx context.Context, app string, s model.AppSettings) error {
	m, name, err := b.live(app)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.SetApp(ctx, name, s)
}

// SetSettings goes to the daemon app is on; without an app, to the only
// attached daemon.
func (b *Backend) SetSettings(ctx context.Context, app string, s model.Settings) error {
	m, name := b.members[0], ""
	var err error
	switch {
	case app != "":
		m, name, err = b.live(app)
	case len(b.members) > 1:
		err = errors.New("several daemons are attached: name an app of the one to change")
	default:
		err = b.refusal(m)
	}
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.SetSettings(ctx, name, s)
}

// Credentials merges the credentials of every connected daemon, each host
// keyed by its daemon ("lakeside/git.example"), as are the apps using it.
func (b *Backend) Credentials(ctx context.Context) ([]model.Credential, error) {
	var all []model.Credential
	ok := false
	var lastErr error
	for _, m := range b.members {
		if !b.up(m) {
			continue
		}
		items, err := m.B.Credentials(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		ok = true
		for _, c := range items {
			c.Host = client.Key(m.Name, c.Host)
			users := make([]string, 0, len(c.UsedBy))
			for _, u := range c.UsedBy {
				users = append(users, client.Key(m.Name, u))
			}
			if len(users) == 0 {
				users = nil
			}
			c.UsedBy = users
			all = append(all, c)
		}
	}
	if !ok {
		if lastErr == nil {
			lastErr = fmt.Errorf("%w: no daemon is connected", client.ErrUnreachable)
		}
		return nil, lastErr
	}
	return all, nil
}

// CheckCredential goes to the daemon the spec's host is keyed with.
func (b *Backend) CheckCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	m, host, err := b.live(spec.Host)
	if err != nil {
		return model.CredCheck{}, err
	}
	spec.Host = host
	return m.B.CheckCredential(ctx, spec)
}

// SaveCredential goes to the daemon the spec's host is keyed with.
func (b *Backend) SaveCredential(ctx context.Context, spec model.CredSpec) (model.CredCheck, error) {
	m, host, err := b.live(spec.Host)
	if err != nil {
		return model.CredCheck{}, err
	}
	spec.Host = host
	defer b.commanded(m)
	return m.B.SaveCredential(ctx, spec)
}

// RemoveCredential goes to the daemon the host is keyed with.
func (b *Backend) RemoveCredential(ctx context.Context, host, confirm string) error {
	m, name, err := b.live(host)
	if err != nil {
		return err
	}
	defer b.commanded(m)
	return m.B.RemoveCredential(ctx, name, unkey(host, name, confirm))
}

var _ client.Backend = (*Backend)(nil)
