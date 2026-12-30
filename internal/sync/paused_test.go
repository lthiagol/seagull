package sync_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// unpauseLog is the mem runtime that records its unpause, up and recreate
// calls in order. Its unpause fails with fail when that is set.
type unpauseLog struct {
	*mem.Runtime
	fail  error
	calls []string
}

func (r *unpauseLog) Unpause(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	r.calls = append(r.calls, "unpause "+strings.Join(services, ","))
	if r.fail != nil {
		return r.fail
	}
	return r.Runtime.Unpause(ctx, app, proj, path, services)
}

func (r *unpauseLog) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	r.calls = append(r.calls, "up")
	return r.Runtime.Up(ctx, app, proj, path)
}

func (r *unpauseLog) Recreate(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	r.calls = append(r.calls, "recreate "+strings.Join(services, ","))
	return r.Runtime.Recreate(ctx, app, proj, path, services)
}

// newPausedRig is a synced app whose given services were then paused.
func newPausedRig(t *testing.T, content string, services ...string) (*specRig, *unpauseLog) {
	t.Helper()
	s := newSpecRig(t, content)
	rt := &unpauseLog{Runtime: s.rt}
	s.rec.Runtime = rt
	s.settle(t)
	proj, path, err := s.src.Load(context.Background(), s.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Pause(context.Background(), s.app, proj, path, services); err != nil {
		t.Fatal(err)
	}
	rt.calls = nil
	return s, rt
}

// liveStates is each service and its container's state, by container name.
func liveStates(st *model.AppStatus) string {
	var out []string
	for _, c := range st.Live {
		out = append(out, c.Service+" "+c.State)
	}
	return strings.Join(out, ", ")
}

func wantCalls(t *testing.T, rt *unpauseLog, want ...string) {
	t.Helper()
	if !slices.Equal(rt.calls, want) {
		t.Fatalf("calls %q, want %q", rt.calls, want)
	}
}

// A check reports a paused container and leaves it paused.
func TestPausedCheckUnpausesNothing(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "web")
	st := s.pass(t, false)
	if st.Sync != model.SyncOutOfSync || st.Error != "" || liveStates(st) != "db running, web paused" {
		t.Fatalf("check: %+v", st)
	}
	wantCalls(t, rt)
}

// A sync unpauses the paused services before its up and keeps their containers.
func TestPausedSyncUnpausesThenUps(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "web", "db")
	id := s.containerID(t, "web")
	st := s.pass(t, true)
	if st.Sync != model.SyncSynced || st.Error != "" || liveStates(st) != "db running, web running" {
		t.Fatalf("sync: %+v", st)
	}
	wantCalls(t, rt, "unpause db,web", "up")
	if got := s.containerID(t, "web"); got != id {
		t.Fatalf("web was recreated: %s -> %s", id, got)
	}
}

// A paused container whose config changed is unpaused too: the up may keep it, as
// compose does not compare every field.
func TestPausedChangedServiceIsUnpaused(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "web", "db")
	id := s.containerID(t, "web")
	s.src.content = strings.Replace(specBase, "64m", "128m", 1)
	st := s.pass(t, true)
	if st.Sync != model.SyncSynced || st.Error != "" || liveStates(st) != "db running, web running" {
		t.Fatalf("sync: %+v", st)
	}
	wantCalls(t, rt, "unpause db,web", "up")
	if s.containerID(t, "web") == id {
		t.Fatal("web kept its container")
	}
}

// The up keeps a container when only a top-level config changed, so a paused
// one is unpaused first; the recreate then applies the config.
func TestPausedServiceWithChangedConfigIsUnpaused(t *testing.T) {
	const content = `services:
  web:
    image: busybox:1.37
    configs: [app]
configs:
  app:
    content: one
`
	s, rt := newPausedRig(t, content, "web")
	s.src.content = strings.Replace(content, "one", "two", 1)
	st := s.pass(t, true)
	if st.Sync != model.SyncSynced || st.Error != "" || liveStates(st) != "web running" {
		t.Fatalf("sync: %+v", st)
	}
	wantCalls(t, rt, "unpause web", "up", "recreate web")
}

// A failed unpause ends the apply with its error: no up, nothing applied, and
// the next sync tries again.
func TestPausedUnpauseFailureEndsApply(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "web")
	rt.fail = errors.New("daemon is busy")
	st := s.pass(t, true)
	if st.Sync != model.SyncError || st.Error != "apply: unpause web: daemon is busy" {
		t.Fatalf("sync: %s %q", st.Sync, st.Error)
	}
	if len(st.Applied) != 0 || s.rec.NotConverged != "" || liveStates(st) != "db running, web paused" {
		t.Fatalf("sync: %+v (NotConverged %q)", st, s.rec.NotConverged)
	}
	wantCalls(t, rt, "unpause web")

	rt.fail = nil
	s.settle(t)
	wantCalls(t, rt, "unpause web", "unpause web", "up")
}

// A runtime without lifecycle actions goes straight to its up.
func TestPausedWithoutLifecycleStillUps(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "web")
	rec := &sync.Reconciler{Source: s.src, Runtime: struct{ runtime.Runtime }{rt}}
	st, err := rec.Reconcile(context.Background(), s.app, true)
	if err != nil || st.Error != `apply: mem: up: service "web" is paused, unpause it instead` {
		t.Fatalf("sync: %+v, %v", st, err)
	}
	wantCalls(t, rt, "up")
}

// A sync that must not apply leaves the container paused.
func TestPausedStaysWhenTheSyncDoesNotApply(t *testing.T) {
	t.Run("held", func(t *testing.T) {
		s, rt := newPausedRig(t, specBase, "web")
		s.pass(t, false)
		s.rec.Hold = s.rec.Key
		if st := s.pass(t, true); liveStates(st) != "db running, web paused" {
			t.Fatalf("sync: %+v", st)
		}
		wantCalls(t, rt)
	})
	t.Run("no external network", func(t *testing.T) {
		s, rt := newPausedRig(t, specBase, "web")
		s.src.content += "networks:\n  proxy:\n    external: true\n"
		s.src.content = strings.Replace(s.src.content, "  web:\n", "  web:\n    networks: [proxy]\n", 1)
		rt.MissingExternal = map[string]bool{"proxy": true}
		if st := s.pass(t, true); st.Error == "" {
			t.Fatalf("sync: %+v, want an error", st)
		}
		wantCalls(t, rt)
	})
}

// Only paused containers are unpaused, and not one that goes.
func TestStoppedOrRemovedIsNotUnpaused(t *testing.T) {
	s, rt := newPausedRig(t, specBase, "db")
	proj, path, err := s.src.Load(context.Background(), s.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Stop(context.Background(), s.app, proj, path, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	s.src.content = "services:\n  web:\n    image: busybox:1.37\n"
	if st := s.pass(t, true); st.Error != "" || liveStates(st) != "web running" {
		t.Fatalf("sync: %+v", st)
	}
	wantCalls(t, rt, "up")
}
