package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lthiagol/seagull/internal/atomicfile"
	"github.com/lthiagol/seagull/internal/model"
)

// History persists event history as one JSON line per event in
// <Dir>/<app>-<hash>.jsonl (dir 0700, files 0600). Each file is compacted to the
// newest eventCap lines once it exceeds 2×eventCap (temp file + rename).
// History is informational: errors are logged, never fatal.
type History struct {
	Dir string
	Log *slog.Logger // nil = discard

	mu    sync.Mutex
	lines map[string]int // app -> lines in its file, once known
}

// NewHistory returns a History rooted at dir.
func NewHistory(dir string, log *slog.Logger) *History {
	return &History{Dir: dir, Log: log, lines: map[string]int{}}
}

var unsafeFileRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[^a-zA-Z0-9_.-]`) })

// file is the sanitized name plus a short hash of the raw name, so
// distinct apps never share a file.
func (h *History) file(app string) string {
	sum := sha256.Sum256([]byte(app))
	return filepath.Join(h.Dir, unsafeFileRe().ReplaceAllString(app, "_")+"-"+hex.EncodeToString(sum[:])[:8]+".jsonl")
}

func (h *History) logger() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// Load reads an app's history, oldest first, at most eventCap entries. A
// missing file is empty history; a corrupt line is skipped with a warning.
func (h *History) Load(app string) ([]model.Event, error) {
	raw, err := os.ReadFile(h.file(app))
	if os.IsNotExist(err) {
		h.setLines(app, 0)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out, n := h.parse(app, raw)
	h.setLines(app, n)
	if len(out) > eventCap {
		out = out[len(out)-eventCap:]
	}
	return out, nil
}

// maxLoadBytes bounds a line that is read back: older versions wrote lines of
// any length.
const maxLoadBytes = 4 * 1024 * 1024

// parse reads the events of a history file's text, and counts its lines. A line
// that is corrupt or too long is skipped with a warning.
func (h *History) parse(app string, raw []byte) (out []model.Event, n int) {
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		n++
		if len(line) > maxLoadBytes {
			h.logger().Warn("skipping history line that is too long", "app", app, "line", n, "bytes", len(line))
			continue
		}
		var ev model.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			h.logger().Warn("skipping corrupt history line", "app", app, "line", n, "err", err)
			continue
		}
		out = append(out, ev)
	}
	return out, n
}

// goneFile, in Dir, has the apps with a history that no longer exist, and when a
// start first found each one gone.
const goneFile = "gone.json"

// Prune deletes the history files of apps that keep does not have, once the first
// Prune that found the app gone is more than after ago. A file is matched by its
// name and by the app its events name: any other file, and one with no readable
// event, stays.
//
// An app that is back is forgotten, so its time starts again when it goes later.
// It also starts again when the noted date cannot be right: it is in the future
// (the clock ran ahead), or before the app's newest event (the clock was behind,
// or the app came back in between).
func (h *History) Prune(keep map[string]bool, now time.Time, after time.Duration) {
	entries, err := os.ReadDir(h.Dir)
	if err != nil {
		if !os.IsNotExist(err) {
			h.logger().Error("read event history dir", "err", err)
		}
		return
	}
	kept := map[string]bool{}
	for app, ok := range keep {
		kept[h.file(app)] = ok
	}
	was, readErr := h.loadGone()
	if readErr != nil {
		h.logger().Warn("read the dates of old event histories, they start anew", "err", readErr)
	}
	gone := map[string]time.Time{}
	for _, e := range entries {
		path := filepath.Join(h.Dir, e.Name())
		if kept[path] || !e.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			h.logger().Error("read event history", "file", e.Name(), "err", err)
			continue
		}
		evs, _ := h.parse(e.Name(), raw)
		if len(evs) == 0 || slices.ContainsFunc(evs, func(ev model.Event) bool { return h.file(ev.App) != path }) {
			continue
		}
		app := evs[0].App
		since, ok := was[app]
		if !ok || since.After(now) || slices.ContainsFunc(evs, func(ev model.Event) bool { return ev.Time.After(since) }) {
			since = now
		}
		if now.Sub(since) > after {
			err := os.Remove(path)
			if err == nil {
				h.logger().Info("deleted old event history", "app", app)
				continue
			}
			h.logger().Error("delete old event history", "file", e.Name(), "err", err)
		}
		gone[app] = since
	}
	if readErr == nil && maps.EqualFunc(was, gone, time.Time.Equal) {
		return
	}
	data, err := json.Marshal(gone)
	if err == nil {
		err = atomicfile.Write(filepath.Join(h.Dir, goneFile), append(data, '\n'), 0o600)
	}
	if err != nil {
		h.logger().Error("save the dates of old event histories", "err", err)
	}
}

// loadGone reads goneFile. A missing one is empty.
func (h *History) loadGone() (map[string]time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(h.Dir, goneFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var gone map[string]time.Time
	if err := json.Unmarshal(raw, &gone); err != nil {
		return nil, err // json fills the map up to the error: none of it counts
	}
	return gone, nil
}

func (h *History) setLines(app string, n int) {
	h.mu.Lock()
	h.lines[app] = n
	h.mu.Unlock()
}

// Append writes events for one app, in order. Callers serialize per app.
func (h *History) Append(app string, evs []model.Event) {
	if err := h.append(app, evs); err != nil {
		h.logger().Error("persist event history", "app", app, "err", err)
	}
}

func (h *History) append(app string, evs []model.Event) error {
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, ev := range evs {
		b, err := historyLine(ev)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	path := h.file(app)
	h.mu.Lock()
	n, known := h.lines[app]
	h.mu.Unlock()
	if !known {
		c, err := countLines(path)
		if err != nil {
			return err
		}
		n = c
	}
	torn, err := endsTorn(path)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	data := buf.Bytes()
	if torn {
		// Terminate the partial line so it is skipped as corrupt on load
		// instead of swallowing the first new event.
		data = append([]byte{'\n'}, data...)
		if !known { // Load already counted the partial line
			n++
		}
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		h.mu.Lock()
		delete(h.lines, app) // recount next time
		h.mu.Unlock()
		return werr
	}
	n += len(evs)
	if n > 2*eventCap {
		kept, err := compact(path, eventCap)
		if err != nil {
			h.mu.Lock()
			delete(h.lines, app)
			h.mu.Unlock()
			return fmt.Errorf("compact: %w", err)
		}
		n = kept
	}
	h.setLines(app, n)
	return nil
}

// maxLineBytes bounds one persisted event line (without its newline).
const maxLineBytes = 64 * 1024

// maxSummaryBytes is what a line over maxLineBytes keeps of its summary. JSON
// writes a byte as six at most, so it fits.
const maxSummaryBytes = 8 * 1024

// historyLine is ev as JSON. While the line is over maxLineBytes, a long summary
// is cut to its end, where the cause of an error is; then the changes are dropped
// from the end, half at a time. ChangesMore counts them.
func historyLine(ev model.Event) ([]byte, error) {
	for {
		b, err := json.Marshal(ev)
		if err != nil || len(b) <= maxLineBytes {
			return b, err
		}
		if cut := len(ev.Summary) - maxSummaryBytes; cut > 0 {
			for cut < len(ev.Summary) && !utf8.RuneStart(ev.Summary[cut]) {
				cut++
			}
			ev.Summary = ev.Summary[cut:]
			continue
		}
		if len(ev.Changes) == 0 {
			return b, nil
		}
		keep := len(ev.Changes) / 2
		ev.ChangesMore += len(ev.Changes) - keep
		ev.Changes = ev.Changes[:keep]
	}
}

// endsTorn reports whether path is non-empty and lacks a final newline.
func endsTorn(path string) (bool, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return false, err
	}
	b := make([]byte, 1)
	if _, err := f.ReadAt(b, st.Size()-1); err != nil {
		return false, err
	}
	return b[0] != '\n', nil
}

func countLines(path string) (int, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n := 0
	buf := make([]byte, 32*1024)
	for {
		c, err := f.Read(buf)
		n += bytes.Count(buf[:c], []byte{'\n'})
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// compact atomically rewrites path with its newest keep lines.
func compact(path string, keep int) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	lines := bytes.SplitAfter(raw, []byte{'\n'})
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	return len(lines), atomicfile.Write(path, bytes.Join(lines, nil), 0o600)
}
