package store

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

func TestEventsNewestFirstAndCapped(t *testing.T) {
	s := New()
	base := time.Now()
	for i := 0; i < eventCap+10; i++ {
		// Stamp explicit increasing times: zero times would make the
		// newest-first assertion vacuous.
		s.AppendEvent(model.Event{App: "a", Time: base.Add(time.Duration(i) * time.Second), Summary: "e"})
	}
	evs := s.Events("a", 0)
	if len(evs) != eventCap {
		t.Fatalf("cap: got %d events, want %d", len(evs), eventCap)
	}
	// Newest first: times must be non-increasing.
	for i := 1; i < len(evs); i++ {
		if evs[i-1].Time.Before(evs[i].Time) {
			t.Fatalf("not newest-first at %d", i)
		}
	}
}

func TestEventsPerAppAndLimit(t *testing.T) {
	s := New()
	s.AppendEvent(model.Event{App: "a", Summary: "a1"})
	s.AppendEvent(model.Event{App: "a", Summary: "a2"})
	s.AppendEvent(model.Event{App: "b", Summary: "b1"})

	a := s.Events("a", 10)
	if len(a) != 2 || a[0].Summary != "a2" || a[1].Summary != "a1" {
		t.Fatalf("app a events = %+v", a)
	}
	if got := s.Events("a", 1); len(got) != 1 || got[0].Summary != "a2" {
		t.Fatalf("limit 1 = %+v", got)
	}
	if got := s.Events("b", 10); len(got) != 1 || got[0].Summary != "b1" {
		t.Fatalf("app b events = %+v", got)
	}
	if got := s.Events("nope", 10); len(got) != 0 {
		t.Fatalf("unknown app events = %+v", got)
	}
}

func TestSubscribeCoalescesAndUnsubscribes(t *testing.T) {
	s := New()
	ch, unsub := s.Subscribe()
	for i := 0; i < 10; i++ {
		s.AppendEvent(model.Event{App: "a"})
	}
	<-ch // a burst leaves exactly one pending value
	select {
	case <-ch:
		t.Fatal("burst did not coalesce into one notification")
	default:
	}
	s.Set(&model.AppStatus{App: "a"})
	<-ch

	unsub()
	unsub() // idempotent
	if _, ok := <-ch; ok {
		t.Fatal("channel still open after unsubscribe")
	}
	// Writes after unsubscribe must neither panic nor send.
	s.Set(&model.AppStatus{App: "a"})
	s.Notify()
}

func TestRemoveDropsStatusKeepsEvents(t *testing.T) {
	s := New()
	s.Set(&model.AppStatus{App: "a", Sync: model.SyncSynced})
	s.AppendEvent(model.Event{App: "a", Summary: "e"})
	s.Remove("a")
	if _, ok := s.Get("a"); ok {
		t.Fatal("Remove kept the status")
	}
	if n := len(s.Events("a", 0)); n != 1 {
		t.Fatalf("Remove dropped the history: %d events", n)
	}
}

// eventsAllRef is the merge EventsQuery replaced: concatenate every selected
// app's history, stable-sort, cut. It is the oracle for the equivalence test
// and the baseline for the benchmark.
func eventsAllRef(s *Store, apps func(string) bool, limit int) ([]model.Event, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var all []model.Event
	for app, evs := range s.events {
		if apps != nil && !apps(app) {
			continue
		}
		all = append(all, evs...)
	}
	total := len(all)
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Time.Equal(all[j].Time) {
			return all[i].App < all[j].App
		}
		return all[i].Time.After(all[j].Time)
	})
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all, total
}

// randomHistory fills s through AppendEvent with a few apps whose times
// repeat often and sometimes step back, so equal timestamps and an unsorted
// history both occur.
func randomHistory(r *rand.Rand, s *Store) []string {
	names := []string{"a", "b", "c", "d", "e", "f"}
	apps := names[:1+r.Intn(len(names))]
	base := time.Unix(1_700_000_000, 0)
	for _, app := range apps {
		n := r.Intn(eventCap + 30)
		for k := 0; k < n; k++ {
			off := r.Intn(6)
			if r.Intn(10) == 0 {
				off = r.Intn(60)
			}
			s.AppendEvent(model.Event{App: app, Time: base.Add(time.Duration(off) * time.Second), Summary: fmt.Sprintf("%s#%d", app, k)})
		}
	}
	return apps
}

func sameEvents(t *testing.T, what string, got, want []model.Event) {
	t.Helper()
	if (got == nil) != (want == nil) || len(got) != len(want) {
		t.Fatalf("%s: got %d events (nil=%v), want %d (nil=%v)", what, len(got), got == nil, len(want), want == nil)
	}
	for i := range want {
		if got[i].App != want[i].App || got[i].Summary != want[i].Summary || !got[i].Time.Equal(want[i].Time) {
			t.Fatalf("%s: event %d is %s %q @%v, want %s %q @%v", what, i,
				got[i].App, got[i].Summary, got[i].Time, want[i].App, want[i].Summary, want[i].Time)
		}
	}
}

// TestEventsQueryMatchesMergeAndSort: over random histories, EventsQuery
// returns the same events in the same order, and the same total, as the
// concatenate-sort-cut merge, for no filter, an app filter and a host-like
// filter, at several limits.
func TestEventsQueryMatchesMergeAndSort(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		r := rand.New(rand.NewSource(seed))
		s := New()
		apps := randomHistory(r, s)
		onHost := map[string]bool{}
		for _, app := range apps {
			if r.Intn(2) == 0 {
				onHost[app] = true
			}
		}
		filters := map[string]func(string) bool{
			"none":    nil,
			"app":     func(app string) bool { return app == apps[len(apps)-1] },
			"host":    func(app string) bool { return onHost[app] },
			"nothing": func(string) bool { return false },
		}
		for fname, pred := range filters {
			for _, limit := range []int{0, 1, 7, 500} {
				got, total := s.EventsQuery(pred, limit)
				want, wantTotal := eventsAllRef(s, pred, limit)
				what := fmt.Sprintf("seed %d filter %s limit %d", seed, fname, limit)
				sameEvents(t, what, got, want)
				if total != wantTotal {
					t.Fatalf("%s: total %d, want %d", what, total, wantTotal)
				}
			}
		}
	}
}

// TestEventsQueryTieOrder pins the order of equal timestamps: app name
// ascending across apps; within one app, recorded order (oldest recorded
// first), as the stable sort always gave.
func TestEventsQueryTieOrder(t *testing.T) {
	s := New()
	at := time.Unix(1_700_000_000, 0)
	s.AppendEvent(model.Event{App: "b", Time: at, Summary: "b1"})
	s.AppendEvent(model.Event{App: "a", Time: at, Summary: "a1"})
	s.AppendEvent(model.Event{App: "b", Time: at, Summary: "b2"})
	s.AppendEvent(model.Event{App: "a", Time: at.Add(time.Second), Summary: "a2"})

	got, total := s.EventsQuery(nil, 0)
	var names []string
	for _, ev := range got {
		names = append(names, ev.Summary)
	}
	if total != 4 || strings.Join(names, " ") != "a2 a1 b1 b2" {
		t.Fatalf("order = %v (total %d), want [a2 a1 b1 b2] (4)", names, total)
	}
	if got, _ := s.EventsQuery(nil, 2); len(got) != 2 || got[0].Summary != "a2" || got[1].Summary != "a1" {
		t.Fatalf("limit 2 = %+v", got)
	}
}

// BenchmarkEventsAllRef100x200 is the old merge over 100 apps x 200 events,
// read at the TUI's limit, for comparison with BenchmarkEvents100x200.
func BenchmarkEventsAllRef100x200(b *testing.B) {
	s := benchHistory()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		eventsAllRef(s, nil, 500)
	}
}

func BenchmarkEvents100x200(b *testing.B) {
	s := benchHistory()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s.EventsQuery(nil, 500)
	}
}

func benchHistory() *Store {
	s := New()
	base := time.Unix(1_700_000_000, 0)
	for a := 0; a < 100; a++ {
		app := fmt.Sprintf("app-%03d", a)
		for i := 0; i < eventCap; i++ {
			s.AppendEvent(model.Event{App: app, Time: base.Add(time.Duration(i) * time.Second), Summary: "e"})
		}
	}
	return s
}
