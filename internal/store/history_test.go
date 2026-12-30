package store

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
)

func ev(app string, i int) model.Event {
	return model.Event{Time: time.Unix(int64(i), 0).UTC(), App: app, Action: "check", Result: "Synced", Summary: fmt.Sprintf("e%d", i)}
}

func persisted(dir string) *Store {
	s := New()
	s.SetHistory(NewHistory(dir, nil))
	return s
}

func lineCount(t *testing.T, path string) int {
	t.Helper()
	n, err := countLines(path)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestHistoryRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	s := persisted(dir)
	for i := 0; i < 3; i++ {
		s.AppendEvent(ev("web", i))
	}
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode: %v %v", fi, err)
	}
	fi, err = os.Stat(NewHistory(dir, nil).file("web"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 3 || evs[0].Summary != "e0" || evs[2].Summary != "e2" {
		t.Fatalf("reload: %v %+v", err, evs)
	}
	s2 := New()
	s2.LoadEvents("web", evs)
	if got := s2.Events("web", 1); got[0].Summary != "e2" {
		t.Fatalf("newest first: %+v", got)
	}
}

func TestHistoryMissingFileIsEmpty(t *testing.T) {
	evs, err := NewHistory(t.TempDir(), nil).Load("nope")
	if err != nil || evs != nil {
		t.Fatalf("got %v %v", evs, err)
	}
}

func TestHistoryCompaction(t *testing.T) {
	dir := t.TempDir()
	s := persisted(dir)
	path := NewHistory(dir, nil).file("web")
	for i := 0; i < 2*eventCap; i++ {
		s.AppendEvent(ev("web", i))
	}
	if n := lineCount(t, path); n != 2*eventCap {
		t.Fatalf("before compaction: %d lines", n)
	}
	s.AppendEvent(ev("web", 2*eventCap))
	if n := lineCount(t, path); n != eventCap {
		t.Fatalf("after compaction: %d lines", n)
	}
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != eventCap || evs[0].Summary != fmt.Sprintf("e%d", eventCap+1) || evs[eventCap-1].Summary != fmt.Sprintf("e%d", 2*eventCap) {
		t.Fatalf("kept wrong lines: %v first=%+v", err, evs[0])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode after compaction: %v", fi.Mode())
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".history-*"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestHistoryCompactionCountsExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := NewHistory(dir, nil).file("web")
	s := persisted(dir)
	for i := 0; i < 2*eventCap; i++ {
		s.AppendEvent(ev("web", i))
	}
	// A fresh process (no Load) still knows the file's length.
	persisted(dir).AppendEvent(ev("web", 999))
	if n := lineCount(t, path); n != eventCap {
		t.Fatalf("got %d lines", n)
	}
}

func TestHistoryCorruptLineSkipped(t *testing.T) {
	dir := t.TempDir()
	content := `{"app":"web","summary":"a"}` + "\n" + "{not json\n" + `{"app":"web","summary":"b"}` + "\n"
	if err := os.WriteFile(NewHistory(dir, nil).file("web"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	evs, err := NewHistory(dir, slog.New(slog.NewTextHandler(&buf, nil))).Load("web")
	if err != nil || len(evs) != 2 || evs[0].Summary != "a" || evs[1].Summary != "b" {
		t.Fatalf("got %v %+v", err, evs)
	}
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "corrupt") {
		t.Fatalf("no warning logged: %q", buf.String())
	}
}

func TestHistoryConcurrentApps(t *testing.T) {
	dir := t.TempDir()
	s := persisted(dir)
	var wg sync.WaitGroup
	for _, app := range []string{"a", "b"} {
		for w := 0; w < 4; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 100; i++ {
					s.AppendEvent(ev(app, i))
				}
			}()
		}
	}
	wg.Wait()
	for _, app := range []string{"a", "b"} {
		evs, err := NewHistory(dir, nil).Load(app)
		if err != nil || len(evs) != eventCap {
			t.Fatalf("%s: %v %d", app, err, len(evs))
		}
		// File order matches the in-memory order.
		mem := s.Events(app, -1)
		for i := range evs {
			if got, want := evs[i], mem[len(mem)-1-i]; !got.Time.Equal(want.Time) || got.Summary != want.Summary {
				t.Fatalf("%s: order differs at %d", app, i)
			}
		}
	}
}

func TestHistoryFileNamesDistinct(t *testing.T) {
	h := NewHistory(t.TempDir(), nil)
	if h.file("my app") == h.file("my_app") {
		t.Fatalf("collision: %s", h.file("my app"))
	}
	h.Append("my app", []model.Event{ev("my app", 1)})
	h.Append("my_app", []model.Event{ev("my_app", 2)})
	for _, app := range []string{"my app", "my_app"} {
		evs, err := NewHistory(h.Dir, nil).Load(app)
		if err != nil || len(evs) != 1 || evs[0].App != app {
			t.Fatalf("%s: %v %+v", app, err, evs)
		}
	}
}

// TestHistoryTornLastLine: an append after a partial last line keeps the
// new event; only the fragment is skipped.
func TestHistoryTornLastLine(t *testing.T) {
	dir := t.TempDir()
	h := NewHistory(dir, nil)
	if err := os.WriteFile(h.file("web"), []byte(`{"app":"web","summary":"a"}`+"\n"+`{"app":"web","sum`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Append("web", []model.Event{ev("web", 7)})
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 2 || evs[0].Summary != "a" || evs[1].Summary != "e7" {
		t.Fatalf("got %v %+v", err, evs)
	}
}

// TestHistoryTrimsChangesToLineSize: an event whose changes would push its
// line past maxLineBytes is persisted with the changes trimmed, the dropped
// ones counted in ChangesMore, and the rest of the event intact.
func TestHistoryTrimsChangesToLineSize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "events")
	big := strings.Repeat("v", 2048)
	e := ev("web", 1)
	for i := 0; i < 50; i++ {
		e.Changes = append(e.Changes, model.EventChange{Service: "web",
			FieldChange: model.FieldChange{Field: "env", Old: big, New: big + fmt.Sprint(i)}})
	}
	h := NewHistory(dir, nil)
	h.Append("web", []model.Event{e})
	raw, err := os.ReadFile(h.file("web"))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(bytes.TrimSuffix(raw, []byte{'\n'})); n > maxLineBytes {
		t.Fatalf("line is %d bytes, want at most %d", n, maxLineBytes)
	}
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 1 {
		t.Fatalf("load: %v %d", err, len(evs))
	}
	got := evs[0]
	if got.Summary != e.Summary || len(got.Changes) == 0 || len(got.Changes) == len(e.Changes) ||
		len(got.Changes)+got.ChangesMore != len(e.Changes) {
		t.Fatalf("loaded %d changes + %d more, want a trimmed set of %d; summary %q",
			len(got.Changes), got.ChangesMore, len(e.Changes), got.Summary)
	}
}

// TestHistoryKeepsTookAndBy: how long a pass took and who asked survive a restart, also
// on a line whose changes are trimmed; an older line has neither.
func TestHistoryKeepsTookAndBy(t *testing.T) {
	dir := t.TempDir()
	h := NewHistory(dir, nil)
	line := `{"time":"2026-01-02T03:04:05Z","app":"web","action":"sync","result":"Synced","summary":"no changes"}` + "\n"
	if err := os.WriteFile(h.file("web"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	e := ev("web", 1)
	e.TookMs, e.By = 14200, model.ByRequest
	for range 40 {
		e.Changes = append(e.Changes, model.EventChange{Service: "web", FieldChange: model.FieldChange{Field: "env", New: strings.Repeat("v", 2048)}})
	}
	h.Append("web", []model.Event{e})
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 2 {
		t.Fatalf("load: %v %d", err, len(evs))
	}
	if evs[0].TookMs != 0 || evs[0].By != "" {
		t.Errorf("older line: took %d by %q", evs[0].TookMs, evs[0].By)
	}
	if evs[1].TookMs != 14200 || evs[1].By != model.ByRequest || evs[1].ChangesMore == 0 {
		t.Errorf("took %d by %q, %d more; want 14200 by request, trimmed", evs[1].TookMs, evs[1].By, evs[1].ChangesMore)
	}
}

// TestHistoryLoadsLinesWithoutChanges: lines written before events carried
// changes load with none.
func TestHistoryLoadsLinesWithoutChanges(t *testing.T) {
	dir := t.TempDir()
	h := NewHistory(dir, nil)
	line := `{"time":"2026-01-02T03:04:05Z","app":"web","action":"sync","result":"Synced","summary":"no changes"}` + "\n"
	if err := os.WriteFile(h.file("web"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	evs, err := h.Load("web")
	if err != nil || len(evs) != 1 || evs[0].Summary != "no changes" || evs[0].Changes != nil || evs[0].ChangesMore != 0 {
		t.Fatalf("load: %v %+v", err, evs)
	}
}

// TestHistoryKeepsAddedKeys: which keys were new survives a restart, also on a line whose
// changes are trimmed.
func TestHistoryKeepsAddedKeys(t *testing.T) {
	dir := t.TempDir()
	e := ev("web", 1)
	want := model.FieldChange{Field: "env", Keys: []string{"A", "B"}, Added: []string{"B"}}
	e.Changes = []model.EventChange{{Service: "web", FieldChange: want}}
	for range 40 {
		e.Changes = append(e.Changes, model.EventChange{Service: "web", FieldChange: model.FieldChange{Field: "x", New: strings.Repeat("v", 2048)}})
	}
	NewHistory(dir, nil).Append("web", []model.Event{e})
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 1 || evs[0].ChangesMore == 0 || !reflect.DeepEqual(evs[0].Changes[0].FieldChange, want) {
		t.Fatalf("load: %v, %+v; want a trimmed line that starts with %+v", err, evs, want)
	}
}

// TestHistoryCutsLongSummary: a summary that would push its line past
// maxLineBytes is persisted as its end, cut on a rune, and the changes stay.
func TestHistoryCutsLongSummary(t *testing.T) {
	dir := t.TempDir()
	e := ev("web", 1)
	e.Summary = strings.Repeat("é", 150_000) + "; cause"
	e.Changes = []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "image", New: "a"}}}
	NewHistory(dir, nil).Append("web", []model.Event{e})
	evs, err := NewHistory(dir, nil).Load("web")
	if err != nil || len(evs) != 1 {
		t.Fatalf("load: %v %d", err, len(evs))
	}
	// The ending has 7 bytes, so the cut falls inside an é, which goes whole.
	if want := strings.Repeat("é", (maxSummaryBytes-7)/2) + "; cause"; evs[0].Summary != want {
		t.Errorf("summary is %d bytes, want the last %d", len(evs[0].Summary), len(want))
	}
	if len(evs[0].Changes) != 1 || evs[0].ChangesMore != 0 {
		t.Errorf("changes = %+v and %d more, want the one", evs[0].Changes, evs[0].ChangesMore)
	}
	// The worst case for JSON: every byte is written as six.
	e.Summary = strings.Repeat("\x01", 100_000)
	if b, err := historyLine(e); err != nil || len(b) > maxLineBytes {
		t.Errorf("line is %d bytes (%v), want at most %d", len(b), err, maxLineBytes)
	}
}

// TestHistorySkipsLineTooLong: one line that is too long is skipped with a
// warning, and the others load.
func TestHistorySkipsLineTooLong(t *testing.T) {
	dir := t.TempDir()
	content := `{"app":"web","summary":"a"}` + "\n" +
		`{"app":"web","summary":"` + strings.Repeat("x", maxLoadBytes) + `"}` + "\n" +
		`{"app":"web","summary":"b"}` + "\n"
	if err := os.WriteFile(NewHistory(dir, nil).file("web"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	evs, err := NewHistory(dir, slog.New(slog.NewTextHandler(&buf, nil))).Load("web")
	if err != nil || len(evs) != 2 || evs[0].Summary != "a" || evs[1].Summary != "b" {
		t.Fatalf("got %v, %d events", err, len(evs))
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 || !strings.Contains(buf.String(), "line=2") {
		t.Errorf("log = %q, want one warning for line 2", buf.String())
	}
}

// dirNames are the names in dir.
func dirNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

// TestHistoryPrune: only the file of an app that is not kept is deleted; what is
// not the store's own stays, and is not read.
func TestHistoryPrune(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	h := NewHistory(dir, slog.New(slog.NewTextHandler(&log, nil)))
	h.Append("gone", []model.Event{ev("gone", 1), ev("gone", 99)})
	h.Append("my app", []model.Event{ev("my app", 1)})
	h.Append("kept", []model.Event{ev("kept", 1)})
	h.Append("", []model.Event{ev("", 1)})
	h.Append("other-app", []model.Event{ev("gone", 1)}) // its name is not of its events' app
	old := `{"time":"1970-01-01T00:00:01Z","app":"gone"}` + "\n"
	outside := filepath.Join(t.TempDir(), "outside")
	for path, content := range map[string]string{
		h.file("unreadable"):                      "{not json\n",
		h.file("empty"):                           "",
		filepath.Join(dir, "gone.jsonl"):          old,
		filepath.Join(dir, "gone-00000000.jsonl"): old,
		h.file("gone") + ".1":                     "{not json\n",
		outside:                                   `{"time":"1970-01-01T00:00:01Z","app":"linked"}` + "\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, h.file("linked")); err != nil {
		t.Fatal(err)
	}
	want := dirNames(t, dir)
	delete(want, filepath.Base(h.file("gone")))
	delete(want, filepath.Base(h.file("my app")))
	want[goneFile] = true
	keep := map[string]bool{"kept": true, "": true}
	h.Prune(keep, time.Unix(1000, 0), time.Minute)
	h.Prune(keep, time.Unix(1061, 0), time.Minute)
	if got := dirNames(t, dir); !reflect.DeepEqual(got, want) {
		t.Errorf("files left = %v, want %v", got, want)
	}
	if strings.Contains(log.String(), ".jsonl.1") {
		t.Errorf("read a file that is not a history: %s", log.String())
	}
	if raw, err := os.ReadFile(filepath.Join(dir, goneFile)); err != nil || string(raw) != "{}\n" {
		t.Errorf("%s = %q (%v), want {}", goneFile, raw, err)
	}
	missing := filepath.Join(dir, "missing")
	NewHistory(missing, nil).Prune(nil, time.Unix(1, 0), 0) // no dir yet: nothing to do
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("a prune made the dir: %v", err)
	}
}

// TestHistoryPruneCountsFromFirstGone: the time counts from the first prune that
// found the app gone, and starts anew when that date is lost or cannot be right.
func TestHistoryPruneCountsFromFirstGone(t *testing.T) {
	type step struct {
		at    int64
		back  bool   // the app exists again
		state string // written to goneFile first; "-" removes it
		event int64  // an event at this time is written first
		date  int64  // the date noted after it, 0: none
		gone  bool   // the history was deleted
	}
	for name, steps := range map[string][]step{
		"deleted after the time":   {{at: 1000, date: 1000}, {at: 1100, date: 1000}, {at: 1101, gone: true}},
		"back, then gone again":    {{at: 1000, date: 1000}, {at: 1050, back: true}, {at: 1200, date: 1200}, {at: 1300, date: 1200}, {at: 1301, gone: true}},
		"date file missing":        {{at: 1000, date: 1000}, {at: 1200, state: "-", date: 1200}},
		"date file unreadable":     {{at: 1000, date: 1000}, {at: 1200, state: `{"web":"1970-01-01T00:16:40Z","x":7}`, date: 1200}, {at: 1301, gone: true}},
		"date in the future":       {{at: 9000, date: 9000}, {at: 1000, date: 1000}, {at: 1100, date: 1000}, {at: 1101, gone: true}},
		"clock behind at first":    {{at: 5, date: 5}, {at: 1000, date: 1000}, {at: 1101, gone: true}},
		"ran again between starts": {{at: 1000, date: 1000}, {at: 1200, event: 1150, date: 1200}, {at: 1301, gone: true}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			h := NewHistory(dir, nil)
			h.Append("web", []model.Event{ev("web", 10)})
			state := filepath.Join(dir, goneFile)
			for i, s := range steps {
				var err error
				switch s.state {
				case "":
				case "-":
					err = os.Remove(state)
				default:
					err = os.WriteFile(state, []byte(s.state), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
				if s.event != 0 {
					h.Append("web", []model.Event{ev("web", int(s.event))})
				}
				NewHistory(dir, nil).Prune(map[string]bool{"web": s.back}, time.Unix(s.at, 0).UTC(), 100*time.Second)
				want := "{}\n"
				if s.date != 0 {
					want = `{"web":"` + time.Unix(s.date, 0).UTC().Format(time.RFC3339) + "\"}\n"
				}
				if raw, err := os.ReadFile(state); err != nil || string(raw) != want {
					t.Errorf("step %d: %s = %q (%v), want %q", i, goneFile, raw, err, want)
				}
				if _, err := os.Stat(h.file("web")); os.IsNotExist(err) != s.gone {
					t.Errorf("step %d: deleted = %v, want %v", i, !s.gone, s.gone)
				}
			}
			if fi, err := os.Stat(state); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v, want mode 0600", goneFile, fi, err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, ".history-*")); len(left) != 0 {
				t.Errorf("temp files left: %v", left)
			}
		})
	}
}
