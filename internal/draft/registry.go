package draft

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/lthiagol/seagull/internal/atomicfile"
)

// Table is a JSON file of named entries that seagull owns: E is an entry, F the
// file's content. Writes are atomic; a file that exists but does not parse is an
// error, never an empty table (the entries would otherwise look gone).
type Table[E, F any] struct {
	path string
	name func(E) string
	list func(*F) *[]E // where the file's content has the entries

	write func(path string, data []byte, mode fs.FileMode) error // atomicfile.Write, but in tests

	saveMu  sync.Mutex // one change at a time (taken before mu)
	mu      sync.Mutex // guards entries; never held over a write, so a slow disk stops no reader
	entries []E        // replaced as a whole, never changed in place
}

// LoadTable reads the table at path; what names its entries in an error. A
// missing file is an empty table.
func LoadTable[E, F any](path, what string, name func(E) string, list func(*F) *[]E) (*Table[E, F], error) {
	t := &Table[E, F]{path: path, name: name, list: list, write: atomicfile.Write}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s registry: %w", what, err)
	}
	var f F
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse %s registry %s: %w", what, path, err)
	}
	t.entries = *list(&f)
	return t, nil
}

func (t *Table[E, F]) current() []E {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entries
}

// List returns the entries in name order.
func (t *Table[E, F]) List() []E {
	out := append([]E(nil), t.current()...)
	sort.Slice(out, func(i, j int) bool { return t.name(out[i]) < t.name(out[j]) })
	return out
}

// Get returns the entry called name.
func (t *Table[E, F]) Get(name string) (E, bool) {
	for _, e := range t.current() {
		if t.name(e) == name {
			return e, true
		}
	}
	var none E
	return none, false
}

// Put adds or replaces an entry and saves the table. On a failed save the
// in-memory state is unchanged.
func (t *Table[E, F]) Put(e E) error {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	old := t.current()
	next := make([]E, 0, len(old)+1)
	replaced := false
	for _, o := range old {
		if t.name(o) == t.name(e) {
			o, replaced = e, true
		}
		next = append(next, o)
	}
	if !replaced {
		next = append(next, e)
	}
	return t.save(next)
}

// Delete removes an entry and saves the table. On a failed save the in-memory
// state is unchanged.
func (t *Table[E, F]) Delete(name string) error {
	t.saveMu.Lock()
	defer t.saveMu.Unlock()
	old := t.current()
	next := make([]E, 0, len(old))
	for _, o := range old {
		if t.name(o) != name {
			next = append(next, o)
		}
	}
	return t.save(next)
}

// save writes next to the file, then makes it the current entries. Callers hold
// saveMu.
func (t *Table[E, F]) save(next []E) error {
	var f F
	*t.list(&f) = next
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o750); err != nil {
		return err
	}
	if err := t.write(t.path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	t.mu.Lock()
	t.entries = next
	t.mu.Unlock()
	return nil
}
