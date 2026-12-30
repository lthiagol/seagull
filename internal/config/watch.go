package config

import (
	"crypto/sha256"
	"io"
	"os"
	"time"
)

// Stamp is a config file's state on disk: mtime, size and a sha256 of its
// bytes. A file replaced by rename gets a new stamp like an edited one.
type Stamp struct {
	ModTime time.Time
	Size    int64
	Sum     [sha256.Size]byte
}

// StampOf reads path and returns its stamp.
func StampOf(path string) (Stamp, error) {
	f, err := os.Open(path)
	if err != nil {
		return Stamp{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Stamp{}, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return Stamp{}, err
	}
	var s Stamp
	s.ModTime = fi.ModTime()
	s.Size = fi.Size()
	copy(s.Sum[:], h.Sum(nil))
	return s, nil
}

// Watcher reports changes to a config file, one poll at a time. A change is
// reported once its stamp has held for two polls in a row, so one save that
// writes in several steps is one change. A file that cannot be read (say,
// mid-rename) is no change yet.
type Watcher struct {
	path    string
	seen    Stamp // the stamp last reported, or the one at NewWatcher
	cand    Stamp // a stamp seen on the last poll, not yet stable
	hasCand bool
}

// NewWatcher watches path from its current content. A file that cannot be
// read yet starts from the zero stamp: its first readable state is a change.
func NewWatcher(path string) *Watcher {
	s, _ := StampOf(path)
	return &Watcher{path: path, seen: s}
}

// Mark makes the file's current content the one seen: a reload that has just
// read the file calls it, so that read is not reported again as a change.
func (w *Watcher) Mark() {
	s, _ := StampOf(w.path)
	w.seen, w.hasCand = s, false
}

// Poll reads the file and reports whether it changed and settled since the
// last report.
func (w *Watcher) Poll() bool {
	s, err := StampOf(w.path)
	if err != nil {
		return false
	}
	if s == w.seen {
		w.hasCand = false
		return false
	}
	if !w.hasCand || s != w.cand {
		w.cand, w.hasCand = s, true
		return false
	}
	w.seen, w.hasCand = s, false
	return true
}
