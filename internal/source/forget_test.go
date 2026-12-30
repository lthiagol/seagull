package source

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

const forgetKey = "0123456789abcdef01234567"

// checkoutAt makes the checkout dir called forgetKey under g's cache dir.
func checkoutAt(t *testing.T, g *Git) string {
	t.Helper()
	dir := filepath.Join(g.CacheDir, forgetKey)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestForgetIfKeepsWhenNotOK: ok false leaves the checkout in place.
func TestForgetIfKeepsWhenNotOK(t *testing.T) {
	g := NewGit(t.TempDir())
	dir := checkoutAt(t, g)

	removed, err := g.ForgetIf(forgetKey, func() bool { return false })
	if err != nil || removed {
		t.Fatalf("ForgetIf = %v, %v; want false, nil", removed, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("a checkout ok refused was removed")
	}
}

// TestForgetIfRemovesWhenOK: ok true removes the checkout.
func TestForgetIfRemovesWhenOK(t *testing.T) {
	g := NewGit(t.TempDir())
	dir := checkoutAt(t, g)

	removed, err := g.ForgetIf(forgetKey, func() bool { return true })
	if err != nil || !removed {
		t.Fatalf("ForgetIf = %v, %v; want true, nil", removed, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("a checkout ok allowed was not removed")
	}
}

// TestForgetIfRecheckSeesClaim: the owner check runs after the caller's
// decision, so a checkout claimed in between is kept.
func TestForgetIfRecheckSeesClaim(t *testing.T) {
	g := NewGit(t.TempDir())
	dir := checkoutAt(t, g)
	claimed := true

	removed, err := g.ForgetIf(forgetKey, func() bool { return !claimed })
	if err != nil || removed {
		t.Fatalf("ForgetIf = %v, %v; want false, nil", removed, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("a checkout claimed before the removal was removed")
	}
}

// TestForgetIfWaitsForKeyLock: the check and the removal run under the key's
// lock, so a clone or fetch holding it finishes first.
func TestForgetIfWaitsForKeyLock(t *testing.T) {
	g := NewGit(t.TempDir())
	dir := checkoutAt(t, g)
	lk := g.lockFor(dir)
	lk.Lock()

	type result struct {
		removed bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		removed, err := g.ForgetIf(forgetKey, func() bool {
			// The key's lock is held by ForgetIf itself, so TryLock fails.
			if lk.TryLock() {
				lk.Unlock()
				t.Error("ok ran without the key's lock")
			}
			return true
		})
		done <- result{removed, err}
	}()
	select {
	case <-done:
		lk.Unlock()
		t.Fatal("ForgetIf ran while the key's lock was held")
	case <-time.After(100 * time.Millisecond):
	}
	lk.Unlock()
	select {
	case r := <-done:
		if r.err != nil || !r.removed {
			t.Fatalf("ForgetIf = %v, %v; want true, nil", r.removed, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ForgetIf did not return after the key's lock was released")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the checkout was not removed once the lock was free")
	}
}

// TestForgetIfRunsOkUnderKeyLock: with the lock free, ok still runs while
// ForgetIf holds it, so a clone cannot start between the check and the removal.
func TestForgetIfRunsOkUnderKeyLock(t *testing.T) {
	g := NewGit(t.TempDir())
	dir := checkoutAt(t, g)
	lk := g.lockFor(dir)
	held := false
	if _, err := g.ForgetIf(forgetKey, func() bool {
		if lk.TryLock() {
			lk.Unlock()
		} else {
			held = true
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatal("ok ran without the key's lock held")
	}
}
