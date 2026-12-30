package sync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// editSource serves a fixed project whose LocalEdits the test sets per pass,
// as the git source does after resetting an edited checkout.
type editSource struct {
	dir   string
	vols  []string
	edits []string
}

func (s *editSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	proj := &model.ComposeProject{
		Services: map[string]model.Service{
			"web": {Image: "busybox:latest", Volumes: s.vols},
			"db":  {Image: "busybox:latest"},
		},
		LocalEdits: s.edits,
	}
	return proj, filepath.Join(s.dir, "compose.yaml"), nil
}

type recreateRecorder struct {
	*mem.Runtime
	recreated [][]string
	failList  bool
}

func (r *recreateRecorder) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if r.failList {
		return nil, errors.New("daemon gone")
	}
	return r.Runtime.ListContainers(ctx, project)
}

func (r *recreateRecorder) Recreate(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	r.recreated = append(r.recreated, services)
	return r.Runtime.Recreate(ctx, app, proj, path, services)
}

func setupEdited(t *testing.T, vols []string) (*editSource, *recreateRecorder, *sync.Reconciler, model.App) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "public"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "public", "index.html"), []byte("<p>hi</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := &editSource{dir: dir, vols: vols}
	rt := &recreateRecorder{Runtime: mem.New()}
	rec := &sync.Reconciler{Source: src, Runtime: rt, BindState: sync.FileBindState{Dir: t.TempDir()}}
	app := model.App{Name: "edited", Host: "test"}
	if st, err := rec.Reconcile(context.Background(), app, true); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v, %v", st, err)
	}
	rt.recreated = nil
	return src, rt, rec, app
}

func TestBindEditedOnDiskIsDrift(t *testing.T) {
	ctx := context.Background()
	src, rt, rec, app := setupEdited(t, []string{"./hello.txt:/srv/hello.txt"})
	const why = "file ./hello.txt was edited on disk; the container may still have the edited copy"
	check := func(pass string) {
		t.Helper()
		st, err := rec.Reconcile(ctx, app, false)
		if err != nil || st.Sync != model.SyncOutOfSync {
			t.Fatalf("%s: %+v, %v; want OutOfSync", pass, st, err)
		}
		if n := len(st.Diff.Items); n != 1 || st.Diff.Items[0].Service != "web" ||
			st.Diff.Items[0].Type != model.DiffUpdate || st.Diff.Items[0].Reason != why {
			t.Fatalf("%s: diff %+v, want one update of web: %q", pass, st.Diff.Items, why)
		}
		if ch := st.Diff.Items[0].Changes; len(ch) != 1 || ch[0].Field != model.FieldBindEdited {
			t.Fatalf("%s: changes %+v, want field %q", pass, ch, model.FieldBindEdited)
		}
	}

	// Pass 1: the source reset an edit to hello.txt; content equals git.
	src.edits = []string{filepath.Join(src.dir, "hello.txt")}
	check("pass 1")
	// Pass 2: checkout clean, no LocalEdits, hash matches the record.
	src.edits = nil
	check("pass 2")
	if len(rt.recreated) != 0 {
		t.Fatalf("a check recreated %v", rt.recreated)
	}
	// Pass 3: sync recreates the owning service.
	st, err := rec.Reconcile(ctx, app, true)
	if err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v, %v", st, err)
	}
	if len(rt.recreated) != 1 || len(rt.recreated[0]) != 1 || rt.recreated[0][0] != "web" {
		t.Fatalf("recreated %v, want [[web]]", rt.recreated)
	}
	// Pass 4: back to Synced.
	if st, err := rec.Reconcile(ctx, app, false); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("pass 4: %+v, %v", st, err)
	}
}

func TestEditUnderBoundDirIsNoDrift(t *testing.T) {
	src, _, rec, app := setupEdited(t, []string{"./public:/usr/share/nginx/html:ro"})
	src.edits = []string{filepath.Join(src.dir, "public", "index.html")}
	// The reset replaced the file inside the bound directory: the container
	// sees the git content through the directory mount, nothing is stale.
	st, err := rec.Reconcile(context.Background(), app, false)
	if err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("edit under ./public: %+v, %v; want Synced", st, err)
	}
}

func TestLocalEditNotBoundIsNoDrift(t *testing.T) {
	src, _, rec, app := setupEdited(t, []string{"./hello.txt:/srv/hello.txt"})
	src.edits = []string{filepath.Join(src.dir, "README.md"), filepath.Join(src.dir, "hello.txt.bak")}
	st, err := rec.Reconcile(context.Background(), app, false)
	if err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("unbound edit: %+v, %v; want Synced", st, err)
	}
}

// TestBindEditedMarkSurvivesFailedPass: the pass that sees LocalEdits fails
// after marking (observe error), so only the immediate save keeps the edit;
// the next pass has a clean checkout and must still report it.
func TestBindEditedMarkSurvivesFailedPass(t *testing.T) {
	ctx := context.Background()
	src, rt, rec, app := setupEdited(t, []string{"./hello.txt:/srv/hello.txt"})
	src.edits = []string{filepath.Join(src.dir, "hello.txt")}
	rt.failList = true
	if st, err := rec.Reconcile(ctx, app, false); err != nil || st.Sync != model.SyncError {
		t.Fatalf("failing pass: %+v, %v; want SyncError", st, err)
	}
	rt.failList = false
	src.edits = nil
	st, err := rec.Reconcile(ctx, app, false)
	const why = "file ./hello.txt was edited on disk; the container may still have the edited copy"
	if err != nil || st.Sync != model.SyncOutOfSync || len(st.Diff.Items) != 1 || st.Diff.Items[0].Reason != why {
		t.Fatalf("after failed pass: %+v, %v; want OutOfSync: %q", st, err, why)
	}
}

// TestFileAndServiceChangeRecreateOnce: an up that replaces a service also
// gives it the changed file, so it is not recreated a second time.
func TestFileAndServiceChangeRecreateOnce(t *testing.T) {
	ctx := context.Background()
	src, rt, rec, app := setupEdited(t, []string{"./hello.txt:/srv/hello.txt"})
	if err := os.WriteFile(filepath.Join(src.dir, "hello.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	src.vols = append(src.vols, "./public:/srv/public")
	st, err := rec.Reconcile(ctx, app, true)
	if err != nil || st.Sync != model.SyncSynced || len(rt.recreated) != 0 {
		t.Fatalf("sync: %+v, %v, recreated %v; want Synced by the up alone", st, err, rt.recreated)
	}
	if st, err = rec.Reconcile(ctx, app, false); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("check after: %+v, %v; want Synced", st, err)
	}
}
