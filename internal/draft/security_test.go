package draft

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// outsideFile is a file beside the folder that a draft must never reach.
func outsideFile(t *testing.T, f Folder, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(filepath.Dir(f.Root), name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFolderRefusesSymlinkedParentOnWrite(t *testing.T) {
	f := newFolder(t)
	outside := filepath.Join(filepath.Dir(f.Root), "elsewhere")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.Root, "web")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("web/x", []byte("hi\n"), ""); err == nil {
		t.Fatal("write through a symlinked folder succeeded")
	}
	if err := f.Mkdir("web/sub"); err == nil {
		t.Fatal("mkdir through a symlinked folder succeeded")
	}
	if err := f.restore(map[string][]byte{"web/x": []byte("hi\n")}); err == nil {
		t.Fatal("restore through a symlinked folder succeeded")
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("a write reached the folder outside the draft: %v", entries)
	}
}

func TestFolderRefusesSymlinkedFile(t *testing.T) {
	f := newFolder(t)
	secret := outsideFile(t, f, "secret.yaml", "services: {}\n", 0o644)
	if err := os.Symlink(secret, filepath.Join(f.Root, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Read("compose.yaml"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("read of a symlinked file: want a symlink refusal, got %v", err)
	}
	if _, err := f.Snapshot(); err == nil {
		t.Error("snapshot with a symlinked file succeeded")
	}
	if _, err := f.Write("compose.yaml", []byte("x: 1\n"), ""); err == nil {
		t.Error("write over a symlinked file succeeded")
	}
	if data, _ := os.ReadFile(secret); string(data) != "services: {}\n" {
		t.Errorf("the file outside the draft changed: %q", data)
	}
}

func TestFolderRefusesHardLink(t *testing.T) {
	f := newFolder(t)
	outside := outsideFile(t, f, "shared.txt", "outside\n", 0o644)
	if err := os.Link(outside, filepath.Join(f.Root, "shared.txt")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if _, _, err := f.Read("shared.txt"); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("read of a hard link: want a hard link refusal, got %v", err)
	}
	if _, err := f.Snapshot(); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Errorf("snapshot with a hard link: want a refusal, got %v", err)
	}
}

// Modes are set on the open descriptor: a symlink pointing outside never
// gets its target's mode changed, even when a write is refused.
func TestFolderChmodNeverTouchesOutside(t *testing.T) {
	f := newFolder(t)
	outside := outsideFile(t, f, "state.json", "{}", 0o600)
	dir := filepath.Join(filepath.Dir(f.Root), "statedir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(f.Root, "web")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.Root, "link.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write("web/x", []byte("x\n"), ""); err == nil {
		t.Fatal("write into a symlinked folder succeeded")
	}
	if err := f.Mkdir("web/sub"); err == nil {
		t.Fatal("mkdir into a symlinked folder succeeded")
	}
	if _, err := f.Write("link.json", []byte("{}\n"), ""); err == nil {
		t.Fatal("write over a symlink to a state file succeeded")
	}
	for _, p := range []string{outside, dir} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o600)
		if p == dir {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v: chmod reached outside the draft", p, info.Mode().Perm(), want)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a file reached the folder outside the draft: %v", entries)
	}
}

func TestFolderWritesGetTheFolderMode(t *testing.T) {
	f := newFolder(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir("web"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(f.Root, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != f.Perm.File {
		t.Errorf("file mode = %v, want %v", info.Mode().Perm(), f.Perm.File)
	}
	if info, _ := os.Stat(filepath.Join(f.Root, "web")); info.Mode().Perm() != f.Perm.Dir.Perm() {
		t.Errorf("folder mode = %v, want %v", info.Mode().Perm(), f.Perm.Dir.Perm())
	}
}

func TestEnvRefusalIsCaseInsensitiveAnySegment(t *testing.T) {
	for _, rel := range []string{".ENV", ".Env.prod", "sub/.ENV", "sub/.env.local/x.yaml", "x/.Env"} {
		if _, err := CleanPath(rel); err == nil || !errors.Is(err, ErrInvalid) {
			t.Errorf("CleanPath(%q): want an env refusal, got %v", rel, err)
		}
	}
	f := newFolder(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Root, ".ENV"), []byte("TOKEN=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Snapshot(); err == nil || !strings.Contains(err.Error(), ".ENV") {
		t.Errorf("snapshot with .ENV: want a refusal naming it, got %v", err)
	}
}

// The seal commits the bytes the snapshot read: a file changed after the
// snapshot does not change what the seal stores.
func TestSealCommitsSnapshotBytes(t *testing.T) {
	s, f := newStore(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	files := snap(t, f)
	if _, err := f.Write("compose.yaml", []byte("services: {privileged: true}\n"), mustVersion(t, f, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seal(files, "as previewed"); err != nil {
		t.Fatal(err)
	}
	blob, err := s.Blob(files[0].Sha)
	if err != nil || string(blob) != "services: {}\n" {
		t.Fatalf("sealed blob = %q, %v; want the previewed bytes", blob, err)
	}
}

func TestSealRefusesBytesThatDoNotMatchTheirID(t *testing.T) {
	s, _ := newStore(t)
	bad := []FileState{{Path: "compose.yaml", Sha: BlobSha([]byte("a\n")), data: []byte("b\n")}}
	if _, err := s.Seal(bad, "mismatch"); err == nil || !errors.Is(err, ErrInvalid) {
		t.Errorf("seal of bytes that do not hash to their id: want a refusal, got %v", err)
	}
	none := []FileState{{Path: "compose.yaml", Sha: BlobSha([]byte("a\n"))}}
	if _, err := s.Seal(none, "no bytes"); err == nil {
		t.Error("seal of a file state without its bytes succeeded")
	}
	if s.HasSeal() {
		t.Error("a refused seal moved the branch")
	}
}

// Two seals from one head cannot both land: the branch moves only from the
// head it was read at, so the history stays linear.
func TestConcurrentSealsKeepHistoryLinear(t *testing.T) {
	s, f := newStore(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Seal(snap(t, f), "first"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func(i int) {
			files := []FileState{{Path: "compose.yaml", Sha: BlobSha([]byte("v" + string(rune('a'+i)) + "\n")),
				data: []byte("v" + string(rune('a'+i)) + "\n")}}
			_, err := s.Seal(files, "race")
			done <- err
		}(i)
	}
	ok := 0
	for i := 0; i < 4; i++ {
		if err := <-done; err == nil {
			ok++
		}
	}
	seals, err := s.Seals()
	if err != nil {
		t.Fatal(err)
	}
	if len(seals) != ok+1 {
		t.Fatalf("%d seals for %d successful seals (+ the first)", len(seals), ok)
	}
}

func TestTokenPinsTheHead(t *testing.T) {
	f := newFolder(t)
	if _, err := f.Write("compose.yaml", []byte("services: {}\n"), ""); err != nil {
		t.Fatal(err)
	}
	files := snap(t, f)
	if Token(files, "") == Token(files, "abc") {
		t.Error("the token does not change with the branch head")
	}
}

func TestRegistryKeepsAutoSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "drafts.json")
	reg, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Put(Entry{Name: "web", Host: "h", Project: "web", Path: "compose.yaml", AutoSync: true}); err != nil {
		t.Fatal(err)
	}
	again, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := again.Get("web"); !ok || !e.AutoSync {
		t.Fatalf("after reload entry = %+v, %v; want autoSync on", e, ok)
	}
}
