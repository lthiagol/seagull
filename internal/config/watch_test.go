package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// One save is one change: a save that lands in two steps is reported once,
// after its last step has held for two polls.
func TestWatcherDebouncesOneSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, "theme: macchiato\n")
	w := NewWatcher(path)
	if w.Poll() {
		t.Fatal("unchanged file reported as changed")
	}

	writeFile(t, path, "theme: mo")
	if w.Poll() {
		t.Fatal("first sight of a change must wait one poll")
	}
	writeFile(t, path, "theme: mocha\n")
	if w.Poll() {
		t.Fatal("a second write restarts the wait")
	}
	if !w.Poll() {
		t.Fatal("settled change not reported")
	}
	if w.Poll() || w.Poll() {
		t.Fatal("one save reported more than once")
	}
}

// Editors that save by rename replace the file: the new inode is a change.
func TestWatcherSeesRenameReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeFile(t, path, "theme: macchiato\n")
	w := NewWatcher(path)

	tmp := filepath.Join(dir, ".config.yaml.swp")
	writeFile(t, tmp, "theme: latte\n")
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if w.Poll() {
		t.Fatal("rename-replace reported before it settled")
	}
	if !w.Poll() {
		t.Fatal("rename-replace not reported")
	}
}

// A file that is missing for a poll (mid-rename) is no change, and its return
// with new content is one.
func TestWatcherMissingFileIsNoChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, "theme: macchiato\n")
	w := NewWatcher(path)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if w.Poll() {
		t.Fatal("a missing file reported as a change")
	}
	writeFile(t, path, "theme: latte\n")
	if w.Poll() {
		t.Fatal("reappearing file reported before it settled")
	}
	if !w.Poll() {
		t.Fatal("reappearing file with new content not reported")
	}
}

func TestStampOfCoversContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, "theme: macchiato\n")
	a, err := StampOf(path)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "theme: latte\n")
	b, err := StampOf(path)
	if err != nil {
		t.Fatal(err)
	}
	if a == b || a.Sum == b.Sum {
		t.Fatalf("stamps of different content are equal: %+v %+v", a, b)
	}
	if _, err := StampOf(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("StampOf of a missing file returned no error")
	}
}

// Mark takes the content on disk as seen, so a reload that read it does not
// see its own change; an edit after Mark is still reported.
func TestWatcherMarkSkipsReadContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, "theme: macchiato\n")
	w := NewWatcher(path)

	writeFile(t, path, "theme: latte\n")
	w.Mark()
	if w.Poll() || w.Poll() {
		t.Fatal("content marked as seen was reported as a change")
	}

	writeFile(t, path, "theme: mocha\n")
	if w.Poll() {
		t.Fatal("an edit after Mark reported before it settled")
	}
	if !w.Poll() {
		t.Fatal("an edit after Mark not reported")
	}
}
