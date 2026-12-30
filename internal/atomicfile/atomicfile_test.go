package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// onlyFile checks that dir has one file, name, with the given text and mode.
func onlyFile(t *testing.T, dir, name, text string, mode fs.FileMode) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 || ents[0].Name() != name {
		t.Fatalf("files = %v, %v; want only %s", ents, err, name)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(raw) != text {
		t.Errorf("%s = %q, %v; want %q", name, raw, err, text)
	}
	if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.Mode() != mode {
		t.Errorf("%s: %v, %v; want mode %v", name, fi, err, mode)
	}
}

// hookSync replaces the sync for this test.
func hookSync(t *testing.T, f func(*os.File) error) {
	t.Helper()
	orig := syncFile
	t.Cleanup(func() { syncFile = orig })
	syncFile = f
}

// The new text is on disk before it takes the file's place, and the folder is
// synced after that.
func TestWriteSyncsTheFileThenTheFolder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var steps []string
	hookSync(t, func(f *os.File) error {
		now, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
		}
		what := "folder"
		if f.Name() != dir {
			raw, err := os.ReadFile(f.Name())
			if err != nil || filepath.Dir(f.Name()) != dir {
				t.Errorf("temp file %s: %v", f.Name(), err)
			}
			what = "file with " + string(raw)
		}
		steps = append(steps, what+", in place: "+string(now))
		return f.Sync()
	})
	if err := Write(path, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if want := []string{"file with new, in place: old", "folder, in place: new"}; !slices.Equal(steps, want) {
		t.Errorf("syncs = %q, want %q", steps, want)
	}
	onlyFile(t, dir, "state.json", "new", 0o600)
}

// A write that fails leaves the old file and no temp file.
func TestFailedWriteLeavesTheOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	full := errors.New("disk full")
	hookSync(t, func(*os.File) error { return full })
	if err := Write(path, []byte("new"), 0o644); !errors.Is(err, full) {
		t.Errorf("err = %v, want %v", err, full)
	}
	onlyFile(t, dir, "state.json", "old", 0o600)

	// The rename fails: a folder with something in it is in the file's place.
	hookSync(t, (*os.File).Sync)
	busy := filepath.Join(t.TempDir(), "busy")
	if err := os.MkdirAll(filepath.Join(busy, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(busy, []byte("new"), 0o600); err == nil {
		t.Error("want an error")
	}
	if ents, err := os.ReadDir(filepath.Dir(busy)); err != nil || len(ents) != 1 {
		t.Errorf("files = %v, %v; want only the folder", ents, err)
	}
}

// Some filesystems refuse to sync a folder. The file is replaced by then.
func TestRefusedFolderSyncIsNoError(t *testing.T) {
	dir := t.TempDir()
	hookSync(t, func(f *os.File) error {
		if f.Name() == dir {
			return syscall.EINVAL
		}
		return f.Sync()
	})
	if err := Write(filepath.Join(dir, "state.json"), []byte("new"), 0o644); err != nil {
		t.Errorf("err = %v, want none", err)
	}
	onlyFile(t, dir, "state.json", "new", 0o644)
}

// TestOnlyWriter: seagull's files go through this package, or a write is again
// one that a power cut can lose. The files below have the plain calls that are
// right as they are.
func TestOnlyWriter(t *testing.T) {
	allowed := map[string]int{
		"cmd/seagull/container.go":                          1, // a marker inside the container
		"internal/app/appedit.go":                           1, // a throwaway file to check an entry
		"internal/config/migrate.go":                        1, // moves a whole folder
		"internal/config/starter.go":                        1, // keeps the old config as .bak
		"internal/procgroup/procgrouptest/procgrouptest.go": 1, // tests only
		"internal/server/socket.go":                         1, // puts the socket in place
		"internal/source/source.go":                         5, // checkouts, which can be cloned again
		"internal/sync/bindstate.go":                        1, // takes over an older version's file
		"internal/updates/checker.go":                       1, // moves a corrupt file aside
		"internal/atomicfile/atomicfile.go":                 1,
	}
	root := filepath.Join("..", "..")
	files := 0
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files++
			rel, err := filepath.Rel(root, path)
			n := strings.Count(string(raw), "os.WriteFile(") + strings.Count(string(raw), "os.Rename(")
			if n > allowed[filepath.ToSlash(rel)] {
				t.Errorf("%s has %d calls of os.WriteFile and os.Rename, want at most %d: write seagull's files with atomicfile",
					rel, n, allowed[filepath.ToSlash(rel)])
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 50 {
		t.Errorf("only %d files read", files)
	}
}
