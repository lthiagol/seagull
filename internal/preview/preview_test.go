package preview

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSlugAndDefaultName(t *testing.T) {
	for in, want := range map[string]string{"feature/x": "feature-x", "Fix  Bug!": "fix-bug", "main": "main", "-x-": "x", "v1.2": "v1-2"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := DefaultName("shop", "feature/cart"); got != "shop-feature-cart" {
		t.Errorf("DefaultName = %q", got)
	}
}

func TestParseExpire(t *testing.T) {
	ok := map[string]time.Duration{"": 0, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "90m": 90 * time.Minute, "3650d": 3650 * 24 * time.Hour}
	for in, want := range ok {
		got, err := ParseExpire(in)
		if err != nil || got != want {
			t.Errorf("ParseExpire(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "0d", "-1h", "0", "07d", "1.5d", "d", "3651d", "106752d", "300000d"} {
		if _, err := ParseExpire(in); err == nil {
			t.Errorf("ParseExpire(%q): want an error", in)
		}
	}
}

// TestRegistrySurvivesReload: entries saved by Put come back from a fresh
// load, the file is private, and Delete removes one.
func TestRegistrySurvivesReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previews.json")
	r, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	e := Entry{Name: "shop-cart", App: "shop", Branch: "cart", Host: "h1", Project: "shop-cart",
		Checkout: "abc", ExpiresAt: exp, CreatedAt: exp.Add(-time.Hour), Synced: "deadbeef"}
	if err := r.Put(e); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("registry file: %v, %v (want 0600)", info, err)
	}
	r2, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := r2.Get("shop-cart")
	if !ok || !got.ExpiresAt.Equal(exp) || got.Synced != "deadbeef" || got.Checkout != "abc" {
		t.Fatalf("reloaded entry = %+v, %v", got, ok)
	}
	if err := r2.Delete("shop-cart"); err != nil {
		t.Fatal(err)
	}
	if len(r2.List()) != 0 {
		t.Fatal("delete kept the entry")
	}
}

// TestRegistryCorruptIsAnError: an unreadable registry is an error, never an
// empty one (it would hide every preview).
func TestRegistryCorruptIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "previews.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(path); err == nil {
		t.Fatal("corrupt registry: want an error")
	}
}

// A file of v0.17.0 loads, and a save writes the same bytes: v0.17.0 can load it.
func TestRegistryKeepsTheFileOfV0170(t *testing.T) {
	const old = `{
  "previews": [
    {
      "name": "shop-cart",
      "app": "shop",
      "branch": "cart",
      "host": "h1",
      "project": "shop-cart",
      "checkout": "abc",
      "expiresAt": "2026-12-21T12:00:00Z",
      "appSecret": true,
      "createdAt": "2026-12-20T12:00:00Z",
      "synced": "deadbeef"
    }
  ]
}
`
	path := filepath.Join(t.TempDir(), "previews.json")
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := r.Get("shop-cart")
	if !ok || !e.AppSecret {
		t.Fatalf("entry = %+v, %v", e, ok)
	}
	if err := r.Put(e); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != old {
		t.Errorf("saved %s, %v; want the bytes it had", raw, err)
	}
}
