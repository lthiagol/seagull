//go:build linux

package main

import "testing"

// TestTHPSetSticksAndEndsTheLoop: the prctl pair works (the get reads back what
// the set wrote), and once THP is off the decision is none, so the re-exec
// does not repeat. A wrong prctl number would leave thpGet at -1 here.
func TestTHPSetSticksAndEndsTheLoop(t *testing.T) {
	if got := thpGet(); got != 0 && got != 1 {
		t.Fatalf("thpGet() = %d before the set, want 0 or 1 (a -1 means the prctl failed)", got)
	}
	if err := thpSet(); err != nil {
		t.Fatalf("thpSet() = %v", err)
	}
	if got := thpGet(); got != 1 {
		t.Fatalf("thpGet() after thpSet = %d, want 1", got)
	}
	if got := thpDecide(thpGet(), false); got != thpNone {
		t.Fatalf("thpDecide after the set = %v, want thpNone (the re-exec would loop)", got)
	}
}

// TestReexecPathSkipsDeletedBinary: the re-exec uses the real path (so the
// process keeps its name), and none after an in-place upgrade.
func TestReexecPathSkipsDeletedBinary(t *testing.T) {
	if p, ok := reexecPath("/usr/local/bin/seagull"); !ok || p != "/usr/local/bin/seagull" {
		t.Errorf("live binary: %q %v, want its path", p, ok)
	}
	if _, ok := reexecPath("/usr/local/bin/seagull (deleted)"); ok {
		t.Error("a deleted binary is re-executed: the path may hold another version")
	}
	if _, ok := reexecPath(""); ok {
		t.Error("an empty link is re-executed")
	}
}
