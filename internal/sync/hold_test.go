package sync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// fixedSource is a desired project of fixed services. A test swaps services
// (a new map) to move the desired state.
type fixedSource struct{ services map[string]model.Service }

func (s *fixedSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	return &model.ComposeProject{Services: s.services}, "compose.yaml", nil
}

// web is a desired project of one service web.
func web(image string, env map[string]string) map[string]model.Service {
	return map[string]model.Service{"web": {Image: image, Env: env}}
}

// stuckUp is the mem runtime whose Up does nothing while stuck is set. ups
// counts the Up calls.
type stuckUp struct {
	*mem.Runtime
	stuck bool
	ups   int
}

func (r *stuckUp) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	r.ups++
	if r.stuck {
		return nil
	}
	return r.Runtime.Up(ctx, app, proj, path)
}

// onlyAUp applies service a and leaves b at its live image: an apply that
// converges part of the pending set.
type onlyAUp struct {
	*mem.Runtime
	ups int
}

func (r *onlyAUp) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	r.ups++
	part := *proj
	part.Services = map[string]model.Service{}
	for name, svc := range proj.Services {
		if name == "b" {
			svc.Image = "busybox:1.37"
		}
		part.Services[name] = svc
	}
	return r.Runtime.Up(ctx, app, &part, path)
}

// saveFailing is a bind state whose saves fail while fail is set.
type saveFailing struct {
	*mapBindState
	fail bool
}

func (s *saveFailing) SaveBindHashes(app string, hashes map[string]string) error {
	if s.fail {
		return errors.New("state dir full")
	}
	return s.mapBindState.SaveBindHashes(app, hashes)
}

// TestPendingKeyIsOrderFree: the key of a pending set does not depend on the
// order of its items, and an empty set has the empty key.
func TestPendingKeyIsOrderFree(t *testing.T) {
	a := model.DiffItem{Service: "a", Type: model.DiffUpdate, Reason: "image"}
	b := model.DiffItem{Service: "b", Type: model.DiffStart, Reason: "stopped"}
	if sync.PendingKey(&model.Diff{Items: []model.DiffItem{a, b}}) != sync.PendingKey(&model.Diff{Items: []model.DiffItem{b, a}}) {
		t.Fatalf("key depends on item order")
	}
	if sync.PendingKey(nil) != "" || sync.PendingKey(&model.Diff{}) != "" {
		t.Fatalf("empty set has a non-empty key")
	}
}

// TestHoldSkipsAndNotConverged: a sync pass whose apply leaves the pending set
// unchanged reports NotConverged; a pass holding that key does not call Up;
// a hold on another key does not stop the apply.
func TestHoldSkipsAndNotConverged(t *testing.T) {
	ctx := context.Background()
	rt := &stuckUp{Runtime: mem.New()}
	src := &fixedSource{services: web("busybox:1.37", nil)}
	app := model.App{Name: "hold", Host: "test"}

	if st, err := (&sync.Reconciler{Source: src, Runtime: rt}).Reconcile(ctx, app, true); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v, %v", st, err)
	}
	rt.stuck = true
	src.services = web("busybox:1.38", nil)

	// The apply does not converge: NotConverged is the key it started with.
	first := &sync.Reconciler{Source: src, Runtime: rt}
	st, err := first.Reconcile(ctx, app, true)
	if err != nil || st.Sync != model.SyncOutOfSync || rt.ups != 2 {
		t.Fatalf("stuck apply: %+v, %v (ups %d)", st, err, rt.ups)
	}
	if first.NotConverged == "" || first.NotConverged != first.Key {
		t.Fatalf("NotConverged = %q, want this pass's key %q", first.NotConverged, first.Key)
	}
	if !hasWarning(st, "compose did not apply") {
		t.Fatalf("warnings = %q, want the not-applied warning", st.Warnings)
	}

	// Holding that key: no Up, the same warning, nothing applied.
	held := &sync.Reconciler{Source: src, Runtime: rt, Hold: first.NotConverged}
	st, err = held.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 2 || len(st.Applied) != 0 || held.NotConverged != "" {
		t.Fatalf("held pass: %+v, %v (ups %d, NotConverged %q)", st, err, rt.ups, held.NotConverged)
	}
	if !hasWarning(st, "compose did not apply") {
		t.Fatalf("held warnings = %q, want the not-applied warning", st.Warnings)
	}

	// A check pass with the hold reports the warning and sets nothing.
	chk := &sync.Reconciler{Source: src, Runtime: rt, Hold: first.NotConverged}
	if st, err := chk.Reconcile(ctx, app, false); err != nil || !hasWarning(st, "compose did not apply") || chk.NotConverged != "" {
		t.Fatalf("held check: %+v, %v (NotConverged %q)", st, err, chk.NotConverged)
	}

	// A hold on some other key does not stop the apply.
	other := &sync.Reconciler{Source: src, Runtime: rt, Hold: "some other set"}
	if _, err := other.Reconcile(ctx, app, true); err != nil || rt.ups != 3 {
		t.Fatalf("other hold: %v (ups %d), want applied", err, rt.ups)
	}

	// An apply that converges leaves nothing to hold.
	rt.stuck = false
	conv := &sync.Reconciler{Source: src, Runtime: rt, Hold: ""}
	st, err = conv.Reconcile(ctx, app, true)
	if err != nil || st.Sync != model.SyncSynced || conv.NotConverged != "" || hasWarning(st, "compose did not apply") {
		t.Fatalf("converging apply: %+v, %v (NotConverged %q)", st, err, conv.NotConverged)
	}
}

// TestHoldReleasedByChangedValue: the pending items of an env change do not
// name the value, so the hold must also cover the desired project. A new value
// under the same pending items applies at once.
func TestHoldReleasedByChangedValue(t *testing.T) {
	ctx := context.Background()
	rt := &stuckUp{Runtime: mem.New()}
	src := &fixedSource{services: web("busybox:1.37", map[string]string{"FOO": "0"})}
	app := model.App{Name: "envhold", Host: "test"}
	if st, err := (&sync.Reconciler{Source: src, Runtime: rt}).Reconcile(ctx, app, true); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v, %v", st, err)
	}
	rt.stuck = true

	src.services = web("busybox:1.37", map[string]string{"FOO": "1"})
	stuck := &sync.Reconciler{Source: src, Runtime: rt}
	stuckSt, err := stuck.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 2 || stuck.NotConverged == "" {
		t.Fatalf("stuck apply: %v (ups %d, NotConverged %q)", err, rt.ups, stuck.NotConverged)
	}

	held := &sync.Reconciler{Source: src, Runtime: rt, Hold: stuck.NotConverged}
	if st, err := held.Reconcile(ctx, app, true); err != nil || rt.ups != 2 || len(st.Applied) != 0 {
		t.Fatalf("same value held: %v (ups %d, applied %v)", err, rt.ups, st.Applied)
	}

	src.services = web("busybox:1.37", map[string]string{"FOO": "2"})
	next := &sync.Reconciler{Source: src, Runtime: rt, Hold: stuck.NotConverged}
	st, err := next.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 3 {
		t.Fatalf("changed value: %v (ups %d), want applied again", err, rt.ups)
	}
	// The pending items are the same in both passes: only the value moved.
	if sync.PendingKey(st.Diff) != sync.PendingKey(stuckSt.Diff) {
		t.Fatalf("pending items differ between the two values; the test does not isolate the desired state")
	}
}

// TestErroredApplyIsNotHeld: a sync pass whose apply landed but whose bind
// state save failed ends in error, so it is not held: the next automatic pass
// applies again and retries the save.
func TestErroredApplyIsNotHeld(t *testing.T) {
	ctx := context.Background()
	b := newBindRig(t, []string{"./hello.txt:/srv/hello.txt"}, map[string]string{"hello.txt": "hello\n"})
	b.settle(t)
	fs := &saveFailing{mapBindState: b.store}
	b.rec.BindState = fs

	if err := os.WriteFile(filepath.Join(b.dir, "hello.txt"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs.fail = true
	first := b.rec
	st, err := first.Reconcile(ctx, b.app, true)
	if err != nil || st.Sync != model.SyncError || !strings.Contains(st.Error, "record bind-file state") {
		t.Fatalf("failed save: %+v, %v; want SyncError", st, err)
	}
	if first.NotConverged != "" || hasWarning(st, "compose did not apply") {
		t.Fatalf("errored pass set the hold (NotConverged %q, warnings %q)", first.NotConverged, st.Warnings)
	}

	fs.fail = false
	next := &sync.Reconciler{Source: b.src, Runtime: b.rt, BindState: fs, Hold: first.NotConverged}
	st, err = next.Reconcile(ctx, b.app, true)
	if err != nil || st.Sync != model.SyncSynced || len(b.rt.recreated) != 2 {
		t.Fatalf("next pass: %+v, %v (recreated %v); want applied again and Synced", st, err, b.rt.recreated)
	}
}

// TestPartialConvergenceHoldsOnlyTheRest: an apply that converges a but not b
// does not mark the set as not converged, since the set changed. The next
// pass applies again, sees b unchanged, and holds {b}.
func TestPartialConvergenceHoldsOnlyTheRest(t *testing.T) {
	ctx := context.Background()
	rt := &onlyAUp{Runtime: mem.New()}
	src := &fixedSource{services: map[string]model.Service{
		"a": {Image: "busybox:1.37"},
		"b": {Image: "busybox:1.37"},
	}}
	app := model.App{Name: "partial", Host: "test"}
	if st, err := (&sync.Reconciler{Source: src, Runtime: rt}).Reconcile(ctx, app, true); err != nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync: %+v, %v", st, err)
	}
	src.services = map[string]model.Service{
		"a": {Image: "busybox:1.38"},
		"b": {Image: "busybox:1.38"},
	}

	// Pass 1: a converges, b is still pending, but the set changed.
	first := &sync.Reconciler{Source: src, Runtime: rt}
	st, err := first.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 2 || st.Sync != model.SyncOutOfSync {
		t.Fatalf("pass 1: %+v, %v (ups %d)", st, err, rt.ups)
	}
	if first.NotConverged != "" || hasWarning(st, "compose did not apply") {
		t.Fatalf("pass 1 NotConverged %q, warnings %q; want neither", first.NotConverged, st.Warnings)
	}

	// Pass 2: the set is {b} now and the apply leaves it as it was.
	second := &sync.Reconciler{Source: src, Runtime: rt}
	st, err = second.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 3 || second.NotConverged == "" || !hasWarning(st, "compose did not apply") {
		t.Fatalf("pass 2: %v (ups %d, NotConverged %q, warnings %q)", err, rt.ups, second.NotConverged, st.Warnings)
	}
	if len(st.Diff.Items) != 1 || st.Diff.Items[0].Service != "b" {
		t.Fatalf("pass 2 pending %+v, want only b", st.Diff.Items)
	}
	// A check pass sees the same {b} set: its key is the one held.
	check := &sync.Reconciler{Source: src, Runtime: rt}
	if _, err := check.Reconcile(ctx, app, false); err != nil || check.Key != second.NotConverged {
		t.Fatalf("NotConverged %q is not the key of {b} (%q)", second.NotConverged, check.Key)
	}

	// Pass 3: held, nothing applied.
	third := &sync.Reconciler{Source: src, Runtime: rt, Hold: second.NotConverged}
	st, err = third.Reconcile(ctx, app, true)
	if err != nil || rt.ups != 3 || len(st.Applied) != 0 || !hasWarning(st, "compose did not apply") {
		t.Fatalf("pass 3: %+v, %v (ups %d)", st, err, rt.ups)
	}
}

// hasWarning reports whether a status carries a warning with the prefix.
func hasWarning(st *model.AppStatus, prefix string) bool {
	for _, w := range st.Warnings {
		if strings.HasPrefix(w, prefix) {
			return true
		}
	}
	return false
}
