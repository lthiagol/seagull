package tui

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/model"
)

// wireTextRef is wireText without the clean-string shortcut: the reference
// the fast path must agree with.
func wireTextRef(s string) string {
	lines := strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s), "\n")
	for i, l := range lines {
		lines[i] = logText(l)
	}
	return strings.Join(lines, "\n")
}

// TestWireTextFastPathMatchesReference: wireText returns the same text as the
// full rebuild for every string, and the shortcut is taken only for strings
// the rebuild would return unchanged.
func TestWireTextFastPathMatchesReference(t *testing.T) {
	pieces := []string{"a", "Z", " ", "\n", "\r", "\t", "\x00", "\x1b", "[", "m", "\x07", "\x7f",
		"\u0080", "\u009b", "\u009f", "\u00a0", "é", "\u200b", "\u202e", "\ufeff", "😀", "\ufffd", "\xff", "\xc3"}
	rng := rand.New(rand.NewSource(1))
	check := func(s string) {
		t.Helper()
		want := wireTextRef(s)
		if got := wireText(s); got != want {
			t.Fatalf("wireText(%q) = %q, want %q", s, got, want)
		}
		if wireClean(s) && want != s {
			t.Fatalf("wireClean(%q) but the rebuild changes it to %q", s, want)
		}
	}
	for i := 0; i < 50000; i++ {
		var b strings.Builder
		for n := rng.Intn(9); n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		check(b.String())
	}
	for i := 0; i < 5000; i++ {
		raw := make([]byte, rng.Intn(8))
		rng.Read(raw)
		check(string(raw))
	}
}

// TestWireTextCleanIsNoAlloc: a clean string comes back as is, with no
// allocation, so the per-refresh scrub of the snapshot stays cheap.
func TestWireTextCleanIsNoAlloc(t *testing.T) {
	clean := "app00-web-1 up 2 minutes, line\nsecond"
	if n := testing.AllocsPerRun(100, func() { _ = wireText(clean) }); n != 0 {
		t.Errorf("wireText of a clean string allocates %v times", n)
	}
}

// evilStrings are the shapes the backend can send: escapes, C0/C1 controls,
// format characters, CR, tabs, invalid UTF-8, plus clean text and a line break.
var evilStrings = []string{
	"x\x1b[31mred\x1b]0;title\x07\u202e\r\ny",
	"\x9b31m\u009f\ttab\xff\xfe",
	"\x1b]8;;https://evil.example/\x07click\x1b]8;;\x07",
	"plain text",
	"line\nbreak",
	"",
}

// fillStrings sets every string reached from v through exported fields,
// slices and pointers to s, so a field added later gets the hostile text too.
func fillStrings(v reflect.Value, s string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillStrings(v.Field(i), s)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range 2 {
			fillStrings(v.Index(i), s)
		}
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fillStrings(p.Elem(), s)
		v.Set(p)
	case reflect.Map:
		k := reflect.New(v.Type().Key()).Elem()
		fillStrings(k, s)
		e := reflect.New(v.Type().Elem()).Elem()
		fillStrings(e, s)
		m := reflect.MakeMapWithSize(v.Type(), 1)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.Array, reflect.Interface, reflect.Chan, reflect.Func:
		// A kind it cannot fill would hide an unscrubbed field: fail loudly.
		panic("fillStrings: cannot fill a " + v.Kind().String() + " field; teach it and scrubEvents")
	}
}

// TestScrubEventsMatchesReflection: the typed scrub of model.Event equals the
// reflective scrub on events with hostile text in every string field. A new
// string field on Event or EventChange that scrubEvents does not handle fails
// here, because fillStrings reaches it.
func TestScrubEventsMatchesReflection(t *testing.T) {
	when := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	for _, evil := range evilStrings {
		var ev model.Event
		fillStrings(reflect.ValueOf(&ev).Elem(), evil)
		ev.Time = when
		ev.ChangesMore = 3

		got := scrubEvents([]model.Event{ev})
		want := scrubbed([]model.Event{ev})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("evil %q: typed scrub differs from reflection:\n got %+v\nwant %+v", evil, got[0], want[0])
		}
	}
}

// TestScrubEventsShapes: nil and empty slices stay nil and empty, as the
// reflective scrub keeps them; the input is not changed.
func TestScrubEventsShapes(t *testing.T) {
	if got := scrubEvents(nil); got != nil {
		t.Errorf("nil events scrubbed to %#v", got)
	}
	empty := []model.Event{{App: "a", Changes: []model.EventChange{}}}
	if got := scrubEvents(empty); got[0].Changes == nil || len(got[0].Changes) != 0 {
		t.Errorf("empty Changes scrubbed to %#v", got[0].Changes)
	}
	in := []model.Event{{App: "a\x1b[0m", Changes: []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "image", Keys: []string{"k\x07"}}}}}}
	got := scrubEvents(in)
	if got[0].App != "a" || got[0].Changes[0].Keys[0] != "k" {
		t.Errorf("scrub missed a field: %+v", got[0])
	}
	if in[0].Changes[0].Keys[0] != "k\x07" || in[0].App != "a\x1b[0m" {
		t.Error("scrubbing changed the backend's events")
	}
}

// BenchmarkScrubEvents times the scrub of one refresh's history: 500 events,
// two of them with field changes.
func BenchmarkScrubEvents(b *testing.B) {
	events := make([]model.Event, 500)
	for i := range events {
		events[i] = model.Event{App: "app00", Action: "sync", Result: "synced", Summary: "2 change(s) applied",
			Changes: []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "image", Old: "nginx:1.26", New: "nginx:1.27"}}}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = scrubEvents(events)
	}
}

// scrubBenchSnapshot is a clean snapshot of 100 apps: each has a compose
// project of two services with 10 env vars and labels, and two live
// containers, so a refresh scrubs realistic maps, lists and pointers.
func scrubBenchSnapshot() client.Snapshot {
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	env := func() map[string]string {
		m := map[string]string{}
		for i := range 10 {
			m[fmt.Sprintf("VAR_%02d", i)] = "some value"
		}
		return m
	}
	labels := func() map[string]string {
		return map[string]string{"com.example.team": "web", "com.example.tier": "backend", "com.example.owner": "ops"}
	}
	snap := client.Snapshot{Hosts: []model.HostPill{{Name: "host0", Transport: "ssh"}}, At: at, Tag: `"v1"`}
	for i := range 100 {
		name := fmt.Sprintf("app%03d", i)
		desired := &model.ComposeProject{Name: name, Services: map[string]model.Service{
			"web": {Image: "nginx:1.27", Env: env(), Labels: labels(), Ports: []model.Port{{Host: 8080, Ctl: 80, Proto: "tcp"}}, Networks: []string{"default"}},
			"db":  {Image: "postgres:16", Env: env(), Labels: labels(), Volumes: []string{"./data:/var/lib/postgresql/data"}, Networks: []string{"default"}},
		}}
		live := []model.Container{
			{ID: "c1", Name: name + "-web-1", Project: name, Service: "web", Image: "nginx:1.27", State: "running", Env: env(), Labels: labels(), StartedAt: at},
			{ID: "c2", Name: name + "-db-1", Project: name, Service: "db", Image: "postgres:16", State: "running", Env: env(), Labels: labels(), StartedAt: at},
		}
		snap.Apps = append(snap.Apps, model.AppStatus{App: name, Host: "host0", AutoSync: true,
			Sync: model.SyncSynced, Health: model.HealthHealthy, Desired: desired, Live: live, LastSync: at})
	}
	return snap
}

// BenchmarkScrubSnapshot times the scrub of one refresh's snapshot at 100 apps.
func BenchmarkScrubSnapshot(b *testing.B) {
	snap := scrubBenchSnapshot()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = scrubSnapshot(snap)
	}
}

// filledSnapshot is a snapshot with every string, map and slice at every
// depth set to evil, filled by fillStrings: a field added later gets it too.
func filledSnapshot(evil string) client.Snapshot {
	var s client.Snapshot
	fillStrings(reflect.ValueOf(&s).Elem(), evil)
	return s
}

// TestScrubSnapshotMatchesReflection: the typed scrub of a snapshot equals the
// reflective scrub, on hostile text in every string field, and on nil and
// empty lists and maps (which both keep as they are). A string field the typed
// scrub does not handle keeps its hostile text and fails here.
func TestScrubSnapshotMatchesReflection(t *testing.T) {
	var zero client.Snapshot
	empty := client.Snapshot{Hosts: []model.HostPill{}, Apps: []model.AppStatus{{App: "a",
		Live: []model.Container{}, Desired: &model.ComposeProject{Services: map[string]model.Service{}}, Diff: &model.Diff{}}}}
	for _, s := range []client.Snapshot{zero, empty} {
		if got, want := scrubSnapshot(s), scrubbed(s); !reflect.DeepEqual(got, want) {
			t.Errorf("shape %+v: typed scrub differs from reflection:\n got %+v\nwant %+v", s, got, want)
		}
	}
	for _, evil := range evilStrings {
		in := filledSnapshot(evil)
		got, want := scrubSnapshot(in), scrubbed(in)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("evil %q: typed scrub differs from reflection:\n got %+v\nwant %+v", evil, got, want)
		}
		if !wireClean(evil) && reflect.DeepEqual(got, in) {
			t.Errorf("evil %q: nothing was scrubbed, so the fill does not test the scrub", evil)
		}
	}
}

// TestScrubSnapshotLeavesInputAlone: the snapshot the backend handed in (and a
// remote client caches) is not written by the scrub, shared parts included.
func TestScrubSnapshotLeavesInputAlone(t *testing.T) {
	for _, evil := range evilStrings {
		in := filledSnapshot(evil)
		_ = scrubSnapshot(in)
		if want := filledSnapshot(evil); !reflect.DeepEqual(in, want) {
			t.Errorf("evil %q: scrubbing changed the backend's snapshot", evil)
		}
	}
}

// TestScrubSnapshotSharesClean: a clean string map is the backend's own map,
// so a refresh copies only what it must; a map with a hostile key or value is
// a new map and the backend's keeps its text.
func TestScrubSnapshotSharesClean(t *testing.T) {
	in := scrubBenchSnapshot()
	out := scrubSnapshot(in)
	if !reflect.DeepEqual(out, in) {
		t.Fatal("scrubbing a clean snapshot changed it")
	}
	ptr := func(m map[string]string) uintptr { return reflect.ValueOf(m).Pointer() }
	if ptr(out.Apps[7].Desired.Services["web"].Env) != ptr(in.Apps[7].Desired.Services["web"].Env) {
		t.Error("a clean env map was copied")
	}
	if ptr(out.Apps[7].Live[0].Labels) != ptr(in.Apps[7].Live[0].Labels) {
		t.Error("clean labels were copied")
	}

	dirty := scrubBenchSnapshot()
	dirty.Apps[7].Live[0].Labels["com.example.x\x1b"] = "a\x1b[0m"
	got := scrubSnapshot(dirty)
	if ptr(got.Apps[7].Live[0].Labels) == ptr(dirty.Apps[7].Live[0].Labels) {
		t.Error("a map with hostile text was shared")
	}
	if v := got.Apps[7].Live[0].Labels["com.example.x"]; v != wireText("a\x1b[0m") {
		t.Errorf("hostile label = %q, want %q", v, wireText("a\x1b[0m"))
	}
	if v := dirty.Apps[7].Live[0].Labels["com.example.x\x1b"]; v != "a\x1b[0m" {
		t.Errorf("backend's label changed to %q", v)
	}
}

// TestWireStringsKeepsTheCleanPrefix: a list whose first dirty string is not
// the first keeps the clean ones before it, and the input is unchanged.
func TestWireStringsKeepsTheCleanPrefix(t *testing.T) {
	in := []string{"a", "b\x1b[31m", "c"}
	got := wireStrings(in)
	if want := []string{"a", wireText("b\x1b[31m"), "c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("wireStrings = %q, want %q", got, want)
	}
	if in[1] != "b\x1b[31m" {
		t.Errorf("the input was rewritten: %q", in)
	}
}
