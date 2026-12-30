package sync

import (
	"os"
	"path/filepath"
	"testing"
)

// The state files of v0.17.0 load. The applied one is saved with the same bytes,
// the bind one with the name of its app added, which v0.17.0 reads as one path more.
func TestStateFilesOfV0170(t *testing.T) {
	dir := t.TempDir()
	const (
		applied = `{"web":{"container":"c1","keys":{"image":"abc"}}}`
		binds   = `{"./a.conf":"abc123"}`
	)
	for name, text := range map[string]string{"app.applied.json": applied, "app.bindstate.json": binds} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	as, bs := FileAppliedState{Dir: dir}, FileBindState{Dir: dir}
	records, err := as.LoadApplied("app")
	if err != nil || records["web"].Container != "c1" {
		t.Fatalf("applied = %v, %v", records, err)
	}
	hashes, err := bs.LoadBindHashes("app")
	if err != nil || len(hashes) != 1 || hashes["./a.conf"] != "abc123" {
		t.Fatalf("bind hashes = %v, %v", hashes, err)
	}
	if err := as.SaveApplied("app", records); err != nil {
		t.Fatal(err)
	}
	if err := bs.SaveBindHashes("app", hashes); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"app.applied.json": applied, "app.bindstate.json": `{"\u0000app":"app","./a.conf":"abc123"}`} {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(raw) != want {
			t.Errorf("%s = %s, %v; want %s", name, raw, err, want)
		}
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 2 {
		t.Errorf("files = %v, %v; want the two state files", ents, err)
	}
}
