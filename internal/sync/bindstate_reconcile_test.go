package sync_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// mapBindState is an in-memory BindStateStore. loadErr, when set, fails every
// load the way an unreadable state file does; saves counts the writes.
type mapBindState struct {
	hashes  map[string]string
	loadErr error
	saves   int
}

func (s *mapBindState) LoadBindHashes(string) (map[string]string, error) {
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	return s.hashes, nil
}

func (s *mapBindState) SaveBindHashes(_ string, hashes map[string]string) error {
	s.saves++
	s.hashes = map[string]string{}
	for k, v := range hashes {
		s.hashes[k] = v
	}
	return nil
}

// bindRig is one app whose checkout holds files and whose compose project
// binds them into web (the same shape as setupEdited, with a map store).
type bindRig struct {
	dir   string
	src   *editSource
	rt    *recreateRecorder
	store *mapBindState
	rec   *sync.Reconciler
	app   model.App
}

func newBindRig(t *testing.T, vols []string, files map[string]string) *bindRig {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := &editSource{dir: dir, vols: vols}
	rt := &recreateRecorder{Runtime: mem.New()}
	store := &mapBindState{}
	rec := &sync.Reconciler{Source: src, Runtime: rt, BindState: store}
	return &bindRig{dir: dir, src: src, rt: rt, store: store, rec: rec, app: model.App{Name: "bound", Host: "test"}}
}

// settle syncs once, which creates the containers and records the baseline.
func (b *bindRig) settle(t *testing.T) {
	t.Helper()
	if st, err := b.rec.Reconcile(context.Background(), b.app, true); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v, %v", st, err)
	}
	b.rt.recreated = nil
}

// A bind state that cannot be read must stop the pass: re-baselining from
// the current files would swallow a real edit (AGENTS rule 5).
func TestBindStateLoadErrorStopsPass(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./hello.txt:/srv/hello.txt"}, map[string]string{"hello.txt": "hello\n"})
	b.store.loadErr = errors.New("state file unreadable")

	st, err := b.rec.Reconcile(ctx, b.app, true)
	if err != nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "read bind-file state") {
		t.Fatalf("load error: %+v, %v; want SyncError naming the bind state", st, err)
	}
	live, err := b.rt.ListContainers(ctx, b.app.Name)
	if err != nil || len(live) != 0 {
		t.Fatalf("containers created despite the load error: %+v, %v", live, err)
	}
	if b.store.saves != 0 {
		t.Fatalf("bind state saved %d times after a load error; want none", b.store.saves)
	}
}

// A file whose hash cannot be read is unknown for that pass: it is not drift,
// and it is not recorded as a baseline either.
func TestUnreadableBindFileIsNotDriftNorBaseline(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./hello.txt:/srv/hello.txt"}, map[string]string{"hello.txt": "hello\n"})
	file := filepath.Join(b.dir, "hello.txt")
	b.settle(t)
	recorded := b.store.hashes["./hello.txt"]
	if recorded == "" {
		t.Fatalf("baseline not recorded: %v", b.store.hashes)
	}

	if err := os.Chmod(file, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(file, 0o644) })
	// Root reads a mode 000 file anyway, so the unreadable case cannot occur.
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("file still readable after chmod 000 (root)")
	}
	st, err := b.rec.Reconcile(ctx, b.app, false)
	if err != nil || st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("unreadable file: %+v, %v; want Synced with no drift", st, err)
	}
	if got := b.store.hashes["./hello.txt"]; got != recorded {
		t.Fatalf("unreadable pass changed the baseline %q -> %q", recorded, got)
	}

	// No record yet: the unreadable pass must leave the file unbaselined, and
	// the next readable pass records it.
	b.store.hashes = map[string]string{}
	if st, err := b.rec.Reconcile(ctx, b.app, false); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("unbaselined unreadable file: %+v, %v; want Synced", st, err)
	}
	if _, ok := b.store.hashes["./hello.txt"]; ok {
		t.Fatalf("unreadable file was baselined: %v", b.store.hashes)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err := b.rec.Reconcile(ctx, b.app, false); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("readable again: %+v, %v; want Synced", st, err)
	}
	if _, ok := b.store.hashes["./hello.txt"]; !ok {
		t.Fatalf("readable pass did not baseline the file: %v", b.store.hashes)
	}
}

// A directory bind is hashed as a tree: an edit to one file in it is drift,
// and a sync recreates the service that mounts it.
func TestDirectoryBindEditIsDriftAndRecreates(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./public:/usr/share/nginx/html:ro"}, map[string]string{
		"public/index.html": "<p>hi</p>",
		"public/style.css":  "p { color: red; }",
	})
	b.settle(t)

	if err := os.WriteFile(filepath.Join(b.dir, "public", "index.html"), []byte("<p>bye</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := b.rec.Reconcile(ctx, b.app, false)
	if err != nil || st.Sync != model.SyncOutOfSync {
		t.Fatalf("edit under ./public: %+v, %v; want OutOfSync", st, err)
	}
	if n := len(st.Diff.Items); n != 1 || st.Diff.Items[0].Service != "web" || st.Diff.Items[0].Type != model.DiffUpdate {
		t.Fatalf("diff %+v, want one update of web", st.Diff.Items)
	}
	if len(b.rt.recreated) != 0 {
		t.Fatalf("a check recreated %v", b.rt.recreated)
	}

	st, err = b.rec.Reconcile(ctx, b.app, true)
	if err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v, %v; want Synced", st, err)
	}
	if len(b.rt.recreated) != 1 || len(b.rt.recreated[0]) != 1 || b.rt.recreated[0][0] != "web" {
		t.Fatalf("recreated %v, want [[web]]", b.rt.recreated)
	}
}

// A directory over the tree limit is not watched: its files changing must not
// read as drift, even after a baseline was recorded while it was small.
func TestDirectoryOverLimitIsNotDrift(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./public:/usr/share/nginx/html:ro"}, map[string]string{
		"public/index.html": "<p>hi</p>",
		"public/style.css":  "p { color: red; }",
	})
	b.settle(t)

	// 200 is the file limit (maxTreeFiles); 202 files exceed it.
	for i := 0; i < 200; i++ {
		name := filepath.Join(b.dir, "public", fmt.Sprintf("extra-%03d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	st, err := b.rec.Reconcile(ctx, b.app, false)
	if err != nil || st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("oversized ./public: %+v, %v; want Synced with no drift", st, err)
	}
}

// The bind state is written only when a pass learned something: a new
// baseline, or an apply that changed one.
func TestBindStateSavedOnlyWhenChanged(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./hello.txt:/srv/hello.txt"}, map[string]string{"hello.txt": "hello\n"})
	b.settle(t)
	pass := func(what string, apply bool, wantSaves int) {
		t.Helper()
		b.store.saves = 0
		if st, err := b.rec.Reconcile(ctx, b.app, apply); err != nil || st.Error != "" {
			t.Fatalf("%s: %+v, %v", what, st, err)
		}
		if b.store.saves != wantSaves {
			t.Fatalf("%s: %d saves, want %d", what, b.store.saves, wantSaves)
		}
	}
	pass("check with nothing new", false, 0)
	pass("sync with nothing new", true, 0)

	b.store.hashes = nil
	pass("check of a file seen for the first time", false, 1)
	old := b.store.hashes["./hello.txt"]
	if old == "" {
		t.Fatalf("no baseline: %v", b.store.hashes)
	}

	if err := os.WriteFile(filepath.Join(b.dir, "hello.txt"), []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pass("check of an edited file", false, 0)
	pass("sync of an edited file", true, 1)
	if now := b.store.hashes["./hello.txt"]; now == "" || now == old {
		t.Fatalf("baseline after the apply = %q, was %q", now, old)
	}
	pass("check after the apply", false, 0)
}

// An app with no bound files gets no state file from a check.
func TestCheckWithoutBindsWritesNoState(t *testing.T) {
	b := newBindRig(t, nil, nil)
	if st, err := b.rec.Reconcile(context.Background(), b.app, false); err != nil || st.Error != "" {
		t.Fatalf("check: %+v, %v", st, err)
	}
	if b.store.saves != 0 {
		t.Fatalf("%d saves, want none", b.store.saves)
	}
}

// A folder with a program's socket in it stays unwatched: the lock file that
// the program writes at each start must not recreate it for ever.
func TestSocketFolderIsNotDrift(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./run:/run/db"}, map[string]string{"run/keep": ""})
	b.settle(t)
	before := b.store.hashes["./run"]
	if before == "" {
		t.Fatalf("no baseline: %v", b.store.hashes)
	}
	// A socket path has a short limit, so the folder of the test cannot hold it.
	short, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	l, err := net.Listen("unix", filepath.Join(short, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Symlink(filepath.Join(short, "s"), filepath.Join(b.dir, "run", "sock")); err != nil {
		t.Fatal(err)
	}
	for pid := range 3 {
		if err := os.WriteFile(filepath.Join(b.dir, "run", "sock.lock"), []byte{byte('0' + pid)}, 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := b.rec.Reconcile(ctx, b.app, true)
		if err != nil || st.Sync != model.SyncSynced || len(b.rt.recreated) != 0 {
			t.Fatalf("start %d: %+v, %v, recreated %v; want Synced and none", pid, st, err, b.rt.recreated)
		}
	}
	if now := b.store.hashes["./run"]; now != before {
		t.Errorf("baseline = %q, want it kept as %q", now, before)
	}
}

// A check whose time ran out records nothing about the files.
func TestEndedCheckSavesNoBindState(t *testing.T) {
	b := newBindRig(t, []string{"./hello.txt:/srv/hello.txt"}, map[string]string{"hello.txt": "hello\n"})
	b.settle(t)
	b.store.hashes, b.store.saves = nil, 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = b.rec.Reconcile(ctx, b.app, false)
	if b.store.saves != 0 {
		t.Fatalf("%d saves (%v), want none", b.store.saves, b.store.hashes)
	}
}
