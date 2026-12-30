package draft

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func newStore(t *testing.T) (*Store, Folder) {
	t.Helper()
	dir := t.TempDir()
	s, err := Init(filepath.Join(dir, "web.git"))
	if err != nil {
		t.Fatal(err)
	}
	f := Folder{Root: filepath.Join(dir, "web"), Perm: DefaultPerm()}
	if err := f.Init(); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func snap(t *testing.T, f Folder) []FileState {
	t.Helper()
	files, err := f.Snapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	return files
}

func TestSealHistoryAndPending(t *testing.T) {
	s, f := newStore(t)
	if s.HasSeal() {
		t.Fatal("new store has a seal")
	}
	if ch, err := s.Pending(snap(t, f)); err != nil || len(ch) != 0 {
		t.Fatalf("empty folder, no seal: pending = %v, %v", ch, err)
	}
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("note.txt", []byte("one\n"), ""); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Pending(snap(t, f))
	if err != nil || len(ch) != 2 || ch[0].Kind != "added" {
		t.Fatalf("pending before first seal = %v, %v", ch, err)
	}
	first, err := s.Seal(snap(t, f), "first")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if ch, _ := s.Pending(snap(t, f)); len(ch) != 0 {
		t.Errorf("after seal pending = %v", ch)
	}
	cur, _, _ := f.Read("note.txt")
	if _, err := f.Write("note.txt", append(cur, []byte("two\n")...), mustVersion(t, f, "note.txt")); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("compose.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("new.yml", []byte("x\n"), ""); err != nil {
		t.Fatal(err)
	}
	want := []Change{{"compose.yaml", "removed"}, {"new.yml", "added"}, {"note.txt", "changed"}}
	if ch, _ := s.Pending(snap(t, f)); !reflect.DeepEqual(ch, want) {
		t.Errorf("pending = %v, want %v", ch, want)
	}
	second, err := s.Seal(snap(t, f), "second")
	if err != nil {
		t.Fatal(err)
	}
	seals, err := s.Seals()
	if err != nil || len(seals) != 2 || seals[0].Hash != second.Hash || seals[1].Hash != first.Hash {
		t.Fatalf("seals = %+v, %v", seals, err)
	}
	if seals[0].Message != "second" {
		t.Errorf("message = %q", seals[0].Message)
	}
	if ok, _ := s.HasSealHash(first.Hash); !ok {
		t.Error("first seal not recognised")
	}
	if ok, _ := s.HasSealHash("0000000000000000000000000000000000000000"); ok {
		t.Error("unknown hash recognised as a seal")
	}
	if _, err := s.Seal(snap(t, f), "two\nlines"); err == nil {
		t.Error("multi-line message: want error")
	}
	if _, err := s.Seal(snap(t, f), "  "); err == nil {
		t.Error("blank message: want error")
	}
}

func mustVersion(t *testing.T, f Folder, rel string) string {
	t.Helper()
	_, v, err := f.Read(rel)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRestoreRollsFilesBack(t *testing.T) {
	s, f := newStore(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir("conf"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("conf/app.yml", []byte("a: 1\n"), ""); err != nil {
		t.Fatal(err)
	}
	old, err := s.Seal(snap(t, f), "old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("conf/app.yml", []byte("a: 2\n"), mustVersion(t, f, "conf/app.yml")); err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("compose.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("extra.yml", []byte("x\n"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(f, old.Hash); err != nil {
		t.Fatalf("restore: %v", err)
	}
	data, _, err := f.Read("conf/app.yml")
	if err != nil || string(data) != "a: 1\n" {
		t.Errorf("conf/app.yml = %q, %v", data, err)
	}
	if _, _, err := f.Read("compose.yaml"); err != nil {
		t.Errorf("compose.yaml not restored: %v", err)
	}
	if _, _, err := f.Read("extra.yml"); err == nil {
		t.Error("extra.yml should be removed by the restore")
	}
	if ch, _ := s.Pending(snap(t, f)); len(ch) != 0 {
		t.Errorf("after restore pending = %v (want none: the folder equals the seal)", ch)
	}
}

func TestRestoreRecreatesFolders(t *testing.T) {
	s, f := newStore(t)
	if err := f.Mkdir("conf"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("conf/a.yml", []byte("a\n"), ""); err != nil {
		t.Fatal(err)
	}
	seal, err := s.Seal(snap(t, f), "s")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.Root, "conf")); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(f, seal.Hash); err != nil {
		t.Fatalf("restore with a missing folder: %v", err)
	}
	if _, _, err := f.Read("conf/a.yml"); err != nil {
		t.Errorf("conf/a.yml not back: %v", err)
	}
}

// onDisk is every entry of the folder: a file's content by path, a folder with a
// slash at its end.
func onDisk(t *testing.T, f Folder) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(f.Root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == f.Root {
			return err
		}
		rel, _ := filepath.Rel(f.Root, p)
		if d.IsDir() {
			out[rel+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(p)
		out[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRestoreFileAndFolderSwap: a path that is a file in one seal and a folder in the
// next goes back both ways.
func TestRestoreFileAndFolderSwap(t *testing.T) {
	s, f := newStore(t)
	writeFileRaw(t, filepath.Join(f.Root, "compose.yaml"), "v1\n")
	writeFileRaw(t, filepath.Join(f.Root, "conf"), "file\n")
	one, err := s.Seal(snap(t, f), "one")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.Root, "conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.Root, "conf", "deep"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFileRaw(t, filepath.Join(f.Root, "compose.yaml"), "v2\n")
	writeFileRaw(t, filepath.Join(f.Root, "conf", "a"), "a\n")
	writeFileRaw(t, filepath.Join(f.Root, "conf", "deep", "b"), "b\n")
	two, err := s.Seal(snap(t, f), "two")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		seal Seal
		want map[string]string
	}{
		{one, map[string]string{"compose.yaml": "v1\n", "conf": "file\n"}},
		{two, map[string]string{"compose.yaml": "v2\n", "conf/": "", "conf/a": "a\n", "conf/deep/": "", "conf/deep/b": "b\n"}},
	} {
		if err := s.Restore(f, c.seal.Hash); err != nil {
			t.Fatalf("restore %s: %v", c.seal.Message, err)
		}
		if got := onDisk(t, f); !reflect.DeepEqual(got, c.want) {
			t.Errorf("restore %s: folder = %q, want %q", c.seal.Message, got, c.want)
		}
	}
}

// TestRestoreRefusalChangesNothing: what rollback cannot remove or replace stops it
// before a file is touched.
func TestRestoreRefusalChangesNothing(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, root string){
		"env file":         func(t *testing.T, root string) { writeFileRaw(t, filepath.Join(root, ".env"), "A=1\n") },
		"name not allowed": func(t *testing.T, root string) { writeFileRaw(t, filepath.Join(root, `a\b`), "x\n") },
		"symlink": func(t *testing.T, root string) {
			if err := os.Symlink("compose.yaml", filepath.Join(root, "zlink")); err != nil {
				t.Fatal(err)
			}
		},
		"folder of another user": func(t *testing.T, root string) {
			if os.Geteuid() == 0 {
				t.Skip("root writes to any folder")
			}
			dir := filepath.Join(root, "locked")
			if err := os.Mkdir(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			writeFileRaw(t, filepath.Join(dir, "x"), "x\n")
			if err := os.Chmod(dir, 0o550); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0o750) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newStore(t)
			compose := filepath.Join(f.Root, "compose.yaml")
			writeFileRaw(t, compose, "v1\n")
			seal, err := s.Seal(snap(t, f), "one")
			if err != nil {
				t.Fatal(err)
			}
			writeFileRaw(t, compose, "not sealed\n")
			writeFileRaw(t, filepath.Join(f.Root, "zextra.yml"), "x\n") // removed first
			block(t, f.Root)
			before := onDisk(t, f)
			if err := s.Restore(f, seal.Hash); err == nil {
				t.Fatal("the rollback did not refuse")
			}
			if got := onDisk(t, f); !reflect.DeepEqual(got, before) {
				t.Errorf("after the refusal: %q, want %q", got, before)
			}
		})
	}
}

// TestSealKeepsQuotedNames: a name that git would read as quoted is sealed and published
// as it is on disk.
func TestSealKeepsQuotedNames(t *testing.T) {
	s, f := newStore(t)
	name := `"note" old.txt`
	writeFileRaw(t, filepath.Join(f.Root, name), "x\n")
	seal, err := s.Seal(snap(t, f), "one")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{name: BlobSha([]byte("x\n"))}
	if got, err := s.tree(seal.Hash); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("sealed tree = %q, %v; want %q", got, err, want)
	}
	tree, err := s.publishTree("", seal.Hash, []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.tree(tree); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("published tree = %q, %v; want %q", got, err, want)
	}
}

// TestSnapshotRefusesBackslash: git's quoting could turn such a name into another, as
// "\056env" into .env.
func TestSnapshotRefusesBackslash(t *testing.T) {
	_, f := newStore(t)
	writeFileRaw(t, filepath.Join(f.Root, `"\056env"`), "A=1\n")
	if _, err := f.Snapshot(); err == nil || !strings.Contains(err.Error(), "backslash") {
		t.Errorf("snapshot = %v, want a refusal of the backslash", err)
	}
}

// TestSealChecksWhatGitStored: a tree that is not the snapshot is an error.
func TestSealChecksWhatGitStored(t *testing.T) {
	s, f := newStore(t)
	writeFileRaw(t, filepath.Join(f.Root, "a"), "a\n")
	writeFileRaw(t, filepath.Join(f.Root, "b"), "b\n")
	files := snap(t, f)
	seal, err := s.Seal(files, "one")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.checkSealed(seal.Hash, files); err != nil {
		t.Errorf("the same files: %v", err)
	}
	if err := s.checkSealed(seal.Hash, files[:1]); err == nil {
		t.Error("a file more in the seal passed")
	}
	renamed := []FileState{files[0], {Path: "c", Sha: files[1].Sha}}
	if err := s.checkSealed(seal.Hash, renamed); err == nil {
		t.Error("a file sealed under another name passed")
	}
}

// TestSealRefusesWhatGitSkips: git leaves a .git path out without an error. The
// preview refuses it, and a seal that gets one anyway seals nothing.
func TestSealRefusesWhatGitSkips(t *testing.T) {
	s, f := newStore(t)
	writeFileRaw(t, filepath.Join(f.Root, "compose.yaml"), "v1\n")
	files := snap(t, f)
	if _, err := s.Seal(files, "one"); err != nil {
		t.Fatal(err)
	}
	head, err := s.Head()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".git", ".GIT", "sub/.git", "git~1"} {
		dir := filepath.Join(f.Root, filepath.FromSlash(name))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		writeFileRaw(t, filepath.Join(dir, "HEAD"), "x\n")
		if _, err := f.Snapshot(); err == nil || !strings.Contains(err.Error(), "move it out") {
			t.Errorf("snapshot with %s = %v, want a refusal that says what to do", name, err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	skipped := FileState{Path: ".git/x", data: files[0].data, Sha: files[0].Sha}
	if _, err := s.Seal(append([]FileState{skipped}, files...), "two"); err == nil {
		t.Error("a file that git skipped was sealed without an error")
	}
	if now, err := s.Head(); err != nil || now != head {
		t.Errorf("head = %q, %v; want it unmoved at %q", now, err, head)
	}
}

// TestRestoreBackslashName: a seal of an older version can hold such a name.
func TestRestoreBackslashName(t *testing.T) {
	_, f := newStore(t)
	name := `dev\x2ddisk.mount`
	if err := f.restore(map[string][]byte{name: []byte("x\n")}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(f.Root, name)); err != nil || string(b) != "x\n" {
		t.Errorf("%s = %q, %v", name, b, err)
	}
	if err := f.restore(map[string][]byte{`..\x/../../y`: nil}); err == nil {
		t.Error("a name outside the draft was restored")
	}
}

// TestRestoreRefusesWhenTheFolderChanges: a file written while the rollback
// prepares stops it before anything is gone.
func TestRestoreRefusesWhenTheFolderChanges(t *testing.T) {
	_, f := newStore(t)
	conf := filepath.Join(f.Root, "conf")
	if err := os.Mkdir(conf, 0o750); err != nil {
		t.Fatal(err)
	}
	writeFileRaw(t, filepath.Join(conf, "a"), "a\n")
	restoreStaged = func() { writeFileRaw(t, filepath.Join(conf, "z"), "z\n") }
	t.Cleanup(func() { restoreStaged = func() {} })
	err := f.restore(map[string][]byte{"conf": []byte("x\n"), "f": []byte("x\n")})
	if err == nil || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("restore = %v, want a refusal", err)
	}
	if b, err := os.ReadFile(filepath.Join(conf, "a")); err != nil || string(b) != "a\n" {
		t.Errorf("conf/a = %q, %v; want it kept", b, err)
	}
	if _, err := os.Lstat(filepath.Join(f.Root, "f")); !os.IsNotExist(err) {
		t.Errorf("a file of the seal was written: %v", err)
	}
}
