package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
)

// cleanExit is a runtime whose programs end with code 0 when they are told to
// stop, as many servers do. A restart is cut short after its stop.
type cleanExit struct {
	*mem.Runtime
	failList bool
}

func (r *cleanExit) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if r.failList {
		return nil, errors.New("daemon gone")
	}
	return r.Runtime.ListContainers(ctx, project)
}

func (r *cleanExit) Stop(_ context.Context, app model.App, proj *model.ComposeProject, _ string, services []string) error {
	for _, s := range services {
		if err := r.EndContainer(model.ProjectOf(app, proj), s, 0); err != nil {
			return err
		}
	}
	return nil
}

func (r *cleanExit) Restart(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	return errors.Join(r.Stop(ctx, app, proj, path, services), errors.New("compose restart: timed out"))
}

// An app stopped through seagull whose program ends with code 0 is not
// finished: it shows as stopped, also after seagull restarts, and runs again
// once resumed.
func TestStoppedAppThatExitsCleanlyRunsAgain(t *testing.T) {
	c, cfg, _, restart := pausedSetup(t)
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &cleanExit{Runtime: rt}
	st := c.Lifecycle(ctx, "a", "stop")
	if st == nil || st.Error != "" || len(st.Warnings) != 0 || st.Sync != model.SyncOutOfSync || st.Health != model.HealthDegraded || st.Live[0].Finished {
		t.Fatalf("stop = %+v, want OutOfSync and Degraded", st)
	}

	c = restart(cfg)
	c.runtimes["mock"] = rt
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncOutOfSync || st.Health != model.HealthDegraded {
		t.Fatalf("look at the paused app = %+v, want OutOfSync and Degraded", st)
	}
	if err := c.SetReconcilePaused("a", false); err != nil {
		t.Fatal(err)
	}
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("poll after resume = %+v, want Synced", st)
	}
	if got := stateOf(t, rt); got != "running" {
		t.Errorf("container is %s after the resume, want running", got)
	}
}

// A restart that stopped the app and got no further leaves it to the next poll.
func TestRestartCutShortRunsAgain(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &cleanExit{Runtime: rt}
	if st := c.Lifecycle(ctx, "a", "restart"); st == nil || st.Error == "" {
		t.Fatalf("restart = %+v, want its error", st)
	}
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("next poll = %+v, want Synced", st)
	}
	if got := stateOf(t, rt); got != "running" {
		t.Errorf("container is %s, want running", got)
	}
}

// With docker unreadable, what the last pass saw running counts as stopped.
func TestStopMarksWhatTheLastPassSaw(t *testing.T) {
	c, _, _, _ := pausedSetup(t)
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = &cleanExit{Runtime: rt, failList: true}
	if st := c.Lifecycle(ctx, "a", "stop"); st == nil || st.Error != "observe after stop: daemon gone" {
		t.Fatalf("stop = %+v, want a failed observe", st)
	}
	c.runtimes["mock"] = rt
	if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncOutOfSync || st.Health != model.HealthDegraded {
		t.Errorf("look at the paused app = %+v, want OutOfSync and Degraded", st)
	}
}

// A stop that could not be recorded still stops, and says what may follow.
func TestStopNotRecordedIsTold(t *testing.T) {
	c, _, state, _ := pausedSetup(t)
	if err := os.WriteFile(filepath.Join(state, "state", "a.applied.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := c.Lifecycle(context.Background(), "a", "stop")
	if st == nil || st.Error != "" || st.Live[0].State != "exited" ||
		!strings.Contains(strings.Join(st.Warnings, "\n"), "a sync may not start a container again that ends with code 0") {
		t.Errorf("stop = %+v, want it stopped with a warning", st)
	}
}

// stopsOnlyWeb is a runtime whose stop ends only web before it is cut.
type stopsOnlyWeb struct{ *mem.Runtime }

func (r stopsOnlyWeb) Stop(_ context.Context, app model.App, proj *model.ComposeProject, _ string, _ []string) error {
	return errors.Join(r.EndContainer(model.ProjectOf(app, proj), "web", 0), errors.New("compose stop: timed out"))
}

// A stop that is cut while docker still works on a service, and a sync before
// docker is done: what docker then stops is not finished, and runs again.
func TestStopThatEndsAfterASyncRunsAgain(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: nginx:1\n  db:\n    image: postgres:16\n")
	cfg := secretSyncConfig("a", repo)
	cfg.Apps[0].AutoSync = true
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rt := c.runtimes["mock"].(*mem.Runtime)
	poll := func() {
		t.Helper()
		if st := c.reconcile(ctx, "a", true, true); st == nil || st.Sync != model.SyncSynced || st.Health != model.HealthHealthy {
			t.Fatalf("poll = %+v, want Synced and Healthy", st)
		}
	}
	poll()
	c.runtimes["mock"] = stopsOnlyWeb{rt}
	if st := c.Lifecycle(ctx, "a", "stop"); st == nil || st.Error == "" {
		t.Fatalf("stop = %+v, want its error", st)
	}
	c.runtimes["mock"] = rt
	if err := c.SetReconcilePaused("a", false); err != nil {
		t.Fatal(err)
	}
	poll() // starts web; db still runs
	if err := rt.EndContainer("a", "db", 0); err != nil {
		t.Fatal(err)
	}
	poll()
	live, err := rt.ListContainers(ctx, "a")
	if err != nil || len(live) != 2 || live[0].State != "running" || live[1].State != "running" {
		t.Errorf("containers = %+v, %v; want both running", live, err)
	}
}

// After an action on the app, its finished job reads as finished at once.
func TestLifecycleKeepsFinishedJob(t *testing.T) {
	repo := gitRepo(t, "app", "services:\n  web:\n    image: nginx:1\n  job:\n    image: busybox:1.37\n")
	c, err := New(secretSyncConfig("a", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if st := c.Reconcile(ctx, "a", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("sync = %+v", st)
	}
	rt := c.runtimes["mock"].(*mem.Runtime)
	c.runtimes["mock"] = quietRestart{rt}
	if err := rt.EndContainer("a", "job", 0); err != nil {
		t.Fatal(err)
	}
	if st := c.Lifecycle(ctx, "a", "restart"); st == nil || st.Sync != model.SyncSynced || st.Health != model.HealthHealthy {
		t.Errorf("restart = %+v, want Synced and Healthy", st)
	}
}

// quietRestart is a runtime whose restart leaves an ended job ended.
type quietRestart struct{ *mem.Runtime }

func (quietRestart) Restart(context.Context, model.App, *model.ComposeProject, string, []string) error {
	return nil
}

// A snapshot says that a container finished.
func TestSnapshotLiveKeepsFinished(t *testing.T) {
	if got := snapshotLive([]model.Container{{Name: "a-job-1", State: "exited", Finished: true}}, nil); !got[0].Finished {
		t.Errorf("snapshot = %+v, want Finished", got)
	}
}
