package draft

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCheckName(t *testing.T) {
	for _, ok := range []string{"a", "web-2", "x0123456789012345678901234567890123456789"[:41]} {
		if err := CheckName(ok); err != nil {
			t.Errorf("CheckName(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-web", "Web", "a_b", "a b", "../x", strings.Repeat("a", 42)} {
		if err := CheckName(bad); err == nil {
			t.Errorf("CheckName(%q): want error", bad)
		}
	}
}

func TestCleanPath(t *testing.T) {
	for _, bad := range []string{"", "/etc/passwd", "../x", "a/../../x", "a/..", "./", ".", "a\nb", "a\\b", ".env", "conf/.env.local", ".envrc"} {
		if _, err := CleanPath(bad); err == nil {
			t.Errorf("CleanPath(%q): want error", bad)
		}
	}
	got, err := CleanPath("conf//app.yml")
	if err != nil || got != "conf/app.yml" {
		t.Errorf("CleanPath(conf//app.yml) = %q, %v", got, err)
	}
}

func newFolder(t *testing.T) Folder {
	t.Helper()
	f := Folder{Root: filepath.Join(t.TempDir(), "d"), Perm: DefaultPerm()}
	if err := f.Init(); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestFolderWriteReadVersion(t *testing.T) {
	f := newFolder(t)
	v, err := f.Write("compose.yaml", []byte("services: {}\n"), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Creating again with no version is a conflict.
	if _, err := f.Write("compose.yaml", []byte("x"), ""); !errors.Is(err, ErrConflict) {
		t.Errorf("create over existing: want ErrConflict, got %v", err)
	}
	data, cur, err := f.Read("compose.yaml")
	if err != nil || string(data) != "services: {}\n" || cur != v {
		t.Fatalf("read = %q, %q, %v; want version %q", data, cur, err, v)
	}
	if _, err := f.Write("compose.yaml", []byte("y"), "stale"); !errors.Is(err, ErrConflict) {
		t.Errorf("stale version: want ErrConflict, got %v", err)
	}
	if _, err := f.Write("compose.yaml", []byte("y: 1\n"), v); err != nil {
		t.Fatalf("write with current version: %v", err)
	}
	if _, _, err := f.Read("missing.yml"); !errors.Is(err, ErrNotFound) {
		t.Errorf("read missing: want ErrNotFound, got %v", err)
	}
}

func TestFolderRefusesBadContent(t *testing.T) {
	f := newFolder(t)
	if _, err := f.Write("big.txt", make([]byte, MaxFileSize+1), ""); err == nil {
		t.Error("oversize write: want error")
	}
	if _, err := f.Write("bin.dat", []byte("a\x00b"), ""); err == nil {
		t.Error("NUL write: want error")
	}
	if _, err := f.Write(".env", []byte("A=1"), ""); err == nil {
		t.Error(".env write: want error")
	}
	if _, err := f.Write("../escape", []byte("x"), ""); err == nil {
		t.Error("traversal write: want error")
	}
	if _, err := f.Write("nodir/x.yml", []byte("x"), ""); err == nil {
		t.Error("write into missing folder: want error")
	}
}

func TestFolderRefusesSymlinks(t *testing.T) {
	f := newFolder(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("hush"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.Root, "link.yml")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Read("link.yml"); err == nil {
		t.Error("read through symlink: want error")
	}
	if _, err := f.Write("link.yml", []byte("x"), ""); err == nil {
		t.Error("write through symlink: want error")
	}
	if _, err := f.Snapshot(); err == nil {
		t.Error("snapshot with symlink: want error")
	}
	if _, err := f.List(); err == nil {
		t.Error("list with symlink: want error")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(f.Root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Read("dirlink/x"); err == nil {
		t.Error("read under symlinked folder: want error")
	}
}

func TestFolderRemoveAndMkdir(t *testing.T) {
	f := newFolder(t)
	if err := f.Mkdir("conf"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("conf/a.yml", []byte("a"), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("conf"); err == nil {
		t.Error("remove non-empty folder: want error")
	}
	if err := f.Remove("conf/a.yml"); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("conf"); err != nil {
		t.Fatalf("remove empty folder: %v", err)
	}
	if err := f.Remove("conf"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove missing: want ErrNotFound, got %v", err)
	}
}

func TestSnapshotRefusesEnvFiles(t *testing.T) {
	f := newFolder(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Root, ".env"), []byte("TOKEN=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Snapshot(); err == nil || !strings.Contains(err.Error(), ".env") {
		t.Errorf("snapshot with .env: want error naming .env, got %v", err)
	}
}

func TestBlobShaMatchesGit(t *testing.T) {
	// git hash-object of "hello\n" is ce013625030ba8dba906f756967f9e9ca394464a.
	if got := BlobSha([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Errorf("BlobSha = %s", got)
	}
}

func TestRegistryRoundTripAndCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.json")
	r, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Put(Entry{Name: "web", Host: "local", Project: "web", Path: "compose.yaml"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Put(Entry{Name: "api", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	r2, err := LoadRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := r2.List(); len(got) != 2 || got[0].Name != "api" {
		t.Errorf("reloaded list = %+v", got)
	}
	if err := r2.Delete("api"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r2.Get("api"); ok {
		t.Error("deleted entry still there")
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(path); err == nil {
		t.Error("corrupt registry: want error, not an empty registry")
	}
}

// TestLines: the lines of each text file, a last one with no line break too.
// What cannot be read as a draft's file has no count, and one bad file does not
// keep the others from theirs.
func TestLines(t *testing.T) {
	f := newFolder(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.Root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"two": "a\nb\n", "sub/open": "a\nb\nc", "empty": "", ".env": "T=1\n", "binary": "a\x00\n",
		"max": strings.Repeat("\n", MaxFileSize), "large": strings.Repeat("\n", MaxFileSize+1),
	} {
		if err := os.WriteFile(filepath.Join(f.Root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := f.List()
	if err != nil {
		t.Fatal(err)
	}
	// Links that came after the listing are not followed.
	if err := os.Symlink(outside, filepath.Join(f.Root, "soft")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(f.Root, "hard")); err != nil {
		t.Fatal(err)
	}
	infos = append(infos, Info{Path: "soft"}, Info{Path: "hard"}, Info{Path: "gone"})
	want := map[string]int{"two": 2, "sub/open": 3, "empty": 0, ".env": 1, "max": MaxFileSize}
	if got := f.Lines(infos); !maps.Equal(got, want) {
		t.Errorf("lines = %v, want %v", got, want)
	}
}

// TestLinesOpensUpToItsCap: a folder of many small files is not opened whole on each read.
func TestLinesOpensUpToItsCap(t *testing.T) {
	f := newFolder(t)
	var infos []Info
	for i := range linesFilesCap + 3 {
		name := fmt.Sprint("f", i)
		if err := os.WriteFile(filepath.Join(f.Root, name), []byte("a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		infos = append(infos, Info{Path: name, Size: 2})
	}
	if got := f.Lines(infos); len(got) != linesFilesCap {
		t.Errorf("%d files counted, want %d", len(got), linesFilesCap)
	}
}

// TestReadFileOfAFifo: a fifo is refused at once; opening one as a file waits for a writer.
func TestReadFileOfAFifo(t *testing.T) {
	f := newFolder(t)
	if err := syscall.Mkfifo(filepath.Join(f.Root, "pipe"), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan int, 1)
	go func() { done <- len(f.Lines([]Info{{Path: "pipe", Size: 1}})) }()
	select {
	case n := <-done:
		if n != 0 {
			t.Error("a fifo was counted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a fifo blocks")
	}
}

// TestLinesReadsUpToItsCap: files past the cap of one call have no count, a
// smaller one that still fits has.
func TestLinesReadsUpToItsCap(t *testing.T) {
	f := newFolder(t)
	var infos []Info
	add := func(name string, size int) {
		if err := os.WriteFile(filepath.Join(f.Root, name), bytes.Repeat([]byte("\n"), size), 0o600); err != nil {
			t.Fatal(err)
		}
		infos = append(infos, Info{Path: name, Size: int64(size)})
	}
	add("small", 10)
	for i := range linesReadCap / MaxFileSize {
		add(fmt.Sprint("big", i), MaxFileSize)
	}
	add("tail", 5)
	got := f.Lines(infos)
	last := fmt.Sprint("big", linesReadCap/MaxFileSize-1)
	if _, ok := got[last]; ok || len(got) != len(infos)-1 || got["tail"] != 5 {
		t.Errorf("%d of %d files counted, %s %v, tail %d", len(got), len(infos), last, ok, got["tail"])
	}
}
