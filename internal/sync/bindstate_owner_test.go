package sync

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// oldBindState writes the file an older version kept for every name that
// sanitizes to my_app.
func oldBindState(t *testing.T, dir string) string {
	t.Helper()
	writeFiles(t, dir, map[string]string{"my_app.bindstate.json": `{"./conf":"old"}`})
	return filepath.Join(dir, "my_app.bindstate.json")
}

func wantBinds(t *testing.T, st FileBindState, app string, want map[string]string) {
	t.Helper()
	got, err := st.LoadBindHashes(app)
	if err != nil || !maps.Equal(got, want) || (got == nil) != (want == nil) {
		t.Fatalf("%s: %v, %v; want %v", app, got, err, want)
	}
}

func saveBinds(t *testing.T, st FileBindState, app, hash string) {
	t.Helper()
	if err := st.SaveBindHashes(app, map[string]string{"./conf": hash}); err != nil {
		t.Fatal(err)
	}
}

func TestBindStateOwnFile(t *testing.T) {
	st := FileBindState{Dir: t.TempDir()}
	saveBinds(t, st, "my app", "1")
	saveBinds(t, st, "my_app", "2")
	wantBinds(t, st, "my app", map[string]string{"./conf": "1"})
	wantBinds(t, st, "my_app", map[string]string{"./conf": "2"})
}

// The baseline of an older version outlives the upgrade, and is read once.
func TestBindStateOldFileTakenOver(t *testing.T) {
	dir := t.TempDir()
	old := oldBindState(t, dir)
	st := FileBindState{Dir: dir, Apps: func() []string { return []string{"my app", "web"} }}
	wantBinds(t, st, "my app", map[string]string{"./conf": "old"})
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the old file is still there: %v", err)
	}
	wantBinds(t, st, "my app", map[string]string{"./conf": "old"})
	// An app added later with the other name starts on its own.
	st.Apps = func() []string { return []string{"my app", "my_app"} }
	wantBinds(t, st, "my_app", nil)

	dir = t.TempDir()
	oldBindState(t, dir)
	st = FileBindState{Dir: dir, Apps: func() []string { return []string{"my_app", "web"} }}
	wantBinds(t, st, "my_app", map[string]string{"./conf": "old"})
}

// Nobody knows which of the two wrote the old file: neither takes it, and each
// keeps its own from then on, whichever comes first.
func TestBindStateOldFileShared(t *testing.T) {
	for _, order := range [][]string{{"my app", "my_app"}, {"my_app", "my app"}} {
		dir := t.TempDir()
		oldBindState(t, dir)
		st := FileBindState{Dir: dir, Apps: func() []string { return order }}
		for _, app := range order {
			wantBinds(t, st, app, nil)
			saveBinds(t, st, app, "new "+app)
		}
		for _, app := range order {
			wantBinds(t, st, app, map[string]string{"./conf": "new " + app})
		}
	}
}
