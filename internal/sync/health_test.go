package sync_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// healthSource serves one-service desired state whose image the test changes
// per pass, or fails to load when err is set.
type healthSource struct {
	dir   string
	image string
	err   error
}

func (s *healthSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	if s.err != nil {
		return nil, "", s.err
	}
	proj := &model.ComposeProject{Services: map[string]model.Service{
		"web": {Image: s.image},
	}}
	return proj, filepath.Join(s.dir, "compose.yaml"), nil
}

// A pass that ends before live state is observed has nothing to say about the
// containers: health is Unknown, not Missing.
func TestHealthUnknownWhenDesiredStateFailsToLoad(t *testing.T) {
	src := &healthSource{dir: t.TempDir(), err: errors.New("clone failed")}
	rec := &sync.Reconciler{Source: src, Runtime: mem.New()}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || st.Health != model.HealthUnknown {
		t.Fatalf("sync=%s health=%s, want Error/Unknown", st.Sync, st.Health)
	}
}

func TestHealthUnknownWhenObserveFails(t *testing.T) {
	src := &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rt := &recreateRecorder{Runtime: mem.New(), failList: true}
	rec := &sync.Reconciler{Source: src, Runtime: rt}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || st.Health != model.HealthUnknown {
		t.Fatalf("sync=%s health=%s, want Error/Unknown", st.Sync, st.Health)
	}
}

// A failed observe is the host's signal: the pass says so in ObserveFailed.
// An apply error is not, whatever its text says.
func TestObserveFailureIsFlagged(t *testing.T) {
	src := &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rt := &recreateRecorder{Runtime: mem.New(), failList: true}
	rec := &sync.Reconciler{Source: src, Runtime: rt}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || !st.ObserveFailed || st.Error != "observe live state: daemon gone" {
		t.Fatalf("sync=%s observeFailed=%v error=%q", st.Sync, st.ObserveFailed, st.Error)
	}

	src = &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rt2 := mem.New()
	rt2.FailUp = errors.New("service observer failed")
	rec = &sync.Reconciler{Source: src, Runtime: rt2}
	st, err = rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || st.ObserveFailed || st.Error != "apply: service observer failed" {
		t.Fatalf("sync=%s observeFailed=%v error=%q", st.Sync, st.ObserveFailed, st.Error)
	}
}

// A re-observe after the apply is a runtime failure too: the host is down.
func TestReObserveFailureIsFlagged(t *testing.T) {
	src := &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rt := &listAfter{Runtime: mem.New(), allow: 1}
	rec := &sync.Reconciler{Source: src, Runtime: rt}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || !st.ObserveFailed || st.Error != "re-observe after apply: daemon gone" {
		t.Fatalf("sync=%s observeFailed=%v error=%q", st.Sync, st.ObserveFailed, st.Error)
	}
}

// listAfter lists containers allow times, then reports the daemon gone.
type listAfter struct {
	*mem.Runtime
	allow int
}

func (r *listAfter) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if r.allow == 0 {
		return nil, errors.New("daemon gone")
	}
	r.allow--
	return r.Runtime.ListContainers(ctx, project)
}

// Observed and empty is a real answer: nothing is running yet.
func TestHealthMissingWhenObservedEmpty(t *testing.T) {
	src := &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rec := &sync.Reconciler{Source: src, Runtime: mem.New()}
	st, err := rec.Reconcile(context.Background(), model.App{Name: "blog", Host: "test"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Health != model.HealthMissing {
		t.Fatalf("health=%s, want Missing", st.Health)
	}
}

// An apply that fails after live state was observed reports health from the
// containers that are still there, not Unknown.
func TestHealthFromLiveWhenApplyFails(t *testing.T) {
	ctx := context.Background()
	src := &healthSource{dir: t.TempDir(), image: "busybox:latest"}
	rt := mem.New()
	rec := &sync.Reconciler{Source: src, Runtime: rt}
	app := model.App{Name: "blog", Host: "test"}
	if st, err := rec.Reconcile(ctx, app, true); err != nil || st.Health != model.HealthHealthy {
		t.Fatalf("initial sync: %+v, err=%v", st, err)
	}

	src.image = "busybox:musl"
	rt.FailUp = errors.New("boom")
	st, err := rec.Reconcile(ctx, app, true)
	if err != nil {
		t.Fatal(err)
	}
	if st.Sync != model.SyncError || st.Live == nil {
		t.Fatalf("sync=%s live=%v, want Error with live state", st.Sync, st.Live)
	}
	if st.Health != model.HealthHealthy {
		t.Fatalf("health=%s, want Healthy from the live containers", st.Health)
	}
}
