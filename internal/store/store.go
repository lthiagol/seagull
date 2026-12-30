// Package store keeps in-memory app status and reconcile history for the
// controller.
package store

import (
	"container/heap"
	"sort"
	"sync"

	"github.com/lthiagol/seagull/internal/model"
)

// eventCap bounds the in-memory history per app.
const eventCap = 200

type Store struct {
	mu     sync.RWMutex
	status map[string]*model.AppStatus
	events map[string][]model.Event // app -> oldest first, capped

	// Persistence queue: events are handed to hist in order per app, with
	// disk I/O done off mu by whichever caller drains the app's queue.
	hist    *History
	qMu     sync.Mutex
	pending map[string][]model.Event
	writing map[string]bool

	subMu  sync.Mutex
	subs   map[int]chan struct{}
	nextID int
}

func New() *Store {
	return &Store{
		status: map[string]*model.AppStatus{},
		events: map[string][]model.Event{},
		subs:   map[int]chan struct{}{},
	}
}

// SetHistory makes every later AppendEvent persist to h. Call before use.
func (s *Store) SetHistory(h *History) {
	s.hist = h
	s.pending = map[string][]model.Event{}
	s.writing = map[string]bool{}
}

// LoadEvents replaces an app's history (oldest first, capped) — used once
// at start to restore persisted history. Nothing is written back.
func (s *Store) LoadEvents(app string, evs []model.Event) {
	if len(evs) > eventCap {
		evs = evs[len(evs)-eventCap:]
	}
	s.mu.Lock()
	s.events[app] = append([]model.Event(nil), evs...)
	s.mu.Unlock()
	s.Notify()
}

// Subscribe returns a channel that receives a value after every change (a
// status write, an event, or a Notify). Sends never block and the buffer is
// one, so a burst of changes coalesces into one value. The returned func
// unsubscribes and closes the channel; it is safe to call more than once.
func (s *Store) Subscribe() (<-chan struct{}, func()) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	id := s.nextID
	s.nextID++
	ch := make(chan struct{}, 1)
	s.subs[id] = ch
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.subMu.Lock()
			defer s.subMu.Unlock()
			delete(s.subs, id)
			close(ch)
		})
	}
}

// Notify wakes every subscriber. Writes call it themselves; the controller
// calls it for changes the store does not hold (in-flight passes).
func (s *Store) Notify() {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for _, ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Store) Set(st *model.AppStatus) {
	s.mu.Lock()
	s.status[st.App] = st
	s.mu.Unlock()
	s.Notify()
}

// Remove drops an app's status. Its event history stays.
func (s *Store) Remove(name string) {
	s.mu.Lock()
	delete(s.status, name)
	s.mu.Unlock()
	s.Notify()
}

func (s *Store) Get(name string) (*model.AppStatus, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	st, ok := s.status[name]
	if !ok {
		return nil, false
	}
	// Shallow copy: readers (TUI goroutine) must never share the struct the
	// controller mutates in place (Paused/Error scalars). Nested pointers
	// (Diff, Desired, Live) are treated as immutable everywhere.
	cp := *st
	return &cp, true
}

func (s *Store) List() []*model.AppStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*model.AppStatus, 0, len(s.status))
	for _, st := range s.status {
		cp := *st
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].App < out[j].App })
	return out
}

// EventsQuery merges the histories of the apps that apps selects (nil = all)
// and returns the first limit of them (limit <= 0 = all), plus the total
// selected. The order is time descending, then app name ascending; events of
// one app with equal times keep their recorded order. Equal timestamps must
// not reorder between renders (the tail would flicker).
//
// It k-way merges the per-app slices from their newest end, so a read costs
// the output, not the whole history.
func (s *Store) EventsQuery(apps func(app string) bool, limit int) ([]model.Event, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	total := 0
	var h cursorHeap
	for app, evs := range s.events {
		if apps != nil && !apps(app) {
			continue
		}
		total += len(evs)
		if len(evs) > 0 {
			h = append(h, &appCursor{app: app, evs: inTimeOrder(evs), i: len(evs) - 1})
		}
	}
	outCap := total
	if limit > 0 && limit < outCap {
		outCap = limit
	}
	// nil when empty, as the old merge returned: the JSON says null, not [].
	var out []model.Event
	if outCap > 0 {
		out = make([]model.Event, 0, outCap)
	}
	heap.Init(&h)
	for len(h) > 0 && (limit <= 0 || len(out) < limit) {
		c := h[0]
		// The app's events at this time are contiguous and are emitted
		// together, oldest recorded first, as the stable sort did.
		end := c.i
		start := end
		for start > 0 && c.evs[start-1].Time.Equal(c.evs[end].Time) {
			start--
		}
		for k := start; k <= end && (limit <= 0 || len(out) < limit); k++ {
			out = append(out, c.evs[k])
		}
		if start == 0 {
			heap.Pop(&h)
		} else {
			c.i = start - 1
			heap.Fix(&h, 0)
		}
	}
	return out, total
}

// appCursor walks one app's history from its newest end.
type appCursor struct {
	app string
	evs []model.Event // time order, oldest first
	i   int           // the next event to emit, counting down
}

// cursorHeap is a min-heap by the merge order: the first cursor holds the
// next event to emit.
type cursorHeap []*appCursor

func (h cursorHeap) Len() int { return len(h) }
func (h cursorHeap) Less(i, j int) bool {
	a, b := h[i], h[j]
	ta, tb := a.evs[a.i].Time, b.evs[b.i].Time
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return a.app < b.app
}
func (h cursorHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *cursorHeap) Push(x any)   { *h = append(*h, x.(*appCursor)) }
func (h *cursorHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// inTimeOrder returns evs itself when its times never go back, else a copy
// stable-sorted by time (the clock can step back; the merge needs order).
func inTimeOrder(evs []model.Event) []model.Event {
	for i := 1; i < len(evs); i++ {
		if evs[i].Time.Before(evs[i-1].Time) {
			c := append([]model.Event(nil), evs...)
			sort.SliceStable(c, func(i, j int) bool { return c[i].Time.Before(c[j].Time) })
			return c
		}
	}
	return evs
}

// EventCount returns the total number of recorded events (all apps).
func (s *Store) EventCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, evs := range s.events {
		n += len(evs)
	}
	return n
}

// AppendEvent records one history entry for an app (oldest first, capped).
func (s *Store) AppendEvent(ev model.Event) {
	s.mu.Lock()
	s.events[ev.App] = append(s.events[ev.App], ev)
	if len(s.events[ev.App]) > eventCap {
		s.events[ev.App] = s.events[ev.App][len(s.events[ev.App])-eventCap:]
	}
	if s.hist != nil {
		// Queued under mu so the file order matches the in-memory order.
		s.qMu.Lock()
		s.pending[ev.App] = append(s.pending[ev.App], ev)
		s.qMu.Unlock()
	}
	s.mu.Unlock()
	s.Notify()
	if s.hist != nil {
		s.drain(ev.App)
	}
}

// drain writes the app's queued events unless another caller already is;
// that caller picks ours up before it stops.
func (s *Store) drain(app string) {
	s.qMu.Lock()
	if s.writing[app] {
		s.qMu.Unlock()
		return
	}
	s.writing[app] = true
	for len(s.pending[app]) > 0 {
		batch := s.pending[app]
		delete(s.pending, app)
		s.qMu.Unlock()
		s.hist.Append(app, batch)
		s.qMu.Lock()
	}
	delete(s.writing, app)
	s.qMu.Unlock()
}

// Events returns the app's history, newest first, at most limit entries.
func (s *Store) Events(app string, limit int) []model.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	evs := s.events[app]
	if limit <= 0 || limit > len(evs) {
		limit = len(evs)
	}
	out := make([]model.Event, 0, limit)
	for i := len(evs) - 1; i >= len(evs)-limit; i-- {
		out = append(out, evs[i])
	}
	return out
}
