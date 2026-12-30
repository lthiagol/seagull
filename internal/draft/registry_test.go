package draft

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A file of v0.17.0 loads, and a save writes the same bytes: v0.17.0 can load it.
func TestRegistryKeepsTheFileOfV0170(t *testing.T) {
	const old = `{
  "drafts": [
    {
      "name": "web",
      "host": "local",
      "project": "web",
      "path": "compose.yaml",
      "secretEnv": "",
      "created": "2026-12-20T10:00:00Z",
      "seals": 2,
      "autoSync": true,
      "lastSeal": "2026-12-20T11:00:00Z",
      "lastMessage": "two",
      "published": {
        "url": "https://git.example/web.git",
        "branch": "main",
        "path": "web",
        "commit": "abc",
        "at": "2026-12-20T12:00:00Z"
      },
      "from": {
        "app": "blog",
        "revision": "def"
      },
      "handedOver": {
        "app": "web",
        "at": "2026-12-20T13:00:00Z"
      }
    },
    {
      "name": "api",
      "host": "local",
      "project": "api",
      "path": "compose.yaml",
      "secretEnv": "",
      "created": "2026-12-20T10:00:00Z",
      "seals": 0,
      "autoSync": false,
      "lastSeal": "0001-01-01T00:00:00Z"
    }
  ]
}
`
	path := filepath.Join(t.TempDir(), "drafts.json")
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := r.Get("web")
	if !ok || e.Published == nil || e.From == nil || e.HandedOver == nil {
		t.Fatalf("web = %+v, %v", e, ok)
	}
	if err := r.Put(e); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != old {
		t.Errorf("saved %s, %v; want the bytes it had", raw, err)
	}
}

// Readers do not wait for a write: some of them hold the controller's lock. They
// see the old entries until the new ones are on disk, and still when the write
// fails.
func TestRegistryReadsDuringAWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.json")
	r, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Put(Entry{Name: "web", Seals: 1}); err != nil {
		t.Fatal(err)
	}
	seals := func() int {
		if !r.mu.TryLock() {
			t.Fatal("the entries are locked")
		}
		r.mu.Unlock()
		e, _ := r.Get("web")
		return e.Seals
	}
	full := errors.New("disk full")
	real, during := r.write, 0
	r.write = func(path string, data []byte, mode fs.FileMode) error {
		during = seals()
		if r.saveMu.TryLock() {
			r.saveMu.Unlock()
			t.Error("another change may run at the same time")
		}
		return full
	}
	if err := r.Put(Entry{Name: "web", Seals: 2}); !errors.Is(err, full) || during != 1 || seals() != 1 {
		t.Errorf("failed put: %v, seals %d during it and %d after; want %v, 1 and 1", err, during, seals(), full)
	}
	if err := r.Delete("web"); !errors.Is(err, full) || seals() != 1 {
		t.Errorf("failed delete: %v, seals %d; want %v and 1", err, seals(), full)
	}
	r.write = real
	if err := r.Put(Entry{Name: "web", Seals: 2}); err != nil || seals() != 2 {
		t.Errorf("put: %v, seals %d; want 2", err, seals())
	}
}
