package sync_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// Only exit code 0 under a policy that leaves it ended is finished: no item,
// and healthy. Everything else that does not run is started, as ever.
func TestFinishedContainers(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	stopped := func(id string, at time.Time) map[string]sync.AppliedService {
		return map[string]sync.AppliedService{"job": {Container: id, Stopped: at}}
	}
	for _, tc := range []struct {
		name, state string
		code        int
		restart     string
		records     map[string]sync.AppliedService
		want        bool
	}{
		{"no policy", "exited", 0, "", nil, true},
		{"policy no", "exited", 0, "no", nil, true},
		{"on-failure", "exited", 0, "on-failure", nil, true},
		{"on-failure with a count", "exited", 0, "on-failure:3", nil, true},
		{"always", "exited", 0, "always", nil, false},
		{"unless-stopped", "exited", 0, "unless-stopped", nil, false},
		{"exit 1", "exited", 1, "no", nil, false},
		{"killed", "exited", 137, "", nil, false},
		{"created", "created", 0, "", nil, false},
		{"dead", "dead", 0, "", nil, false},
		{"paused", "paused", 0, "", nil, false},
		{"stopped by seagull", "exited", 0, "", stopped("c1", start), false},
		{"an earlier run was stopped", "exited", 0, "", stopped("c1", start.Add(-time.Hour)), true},
		{"another container was stopped", "exited", 0, "", stopped("c0", start), true},
		{"recorded, not stopped", "exited", 0, "", stopped("c1", time.Time{}), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proj := &model.ComposeProject{Services: map[string]model.Service{"job": {Image: "job:1", Restart: tc.restart}}}
			live := []model.Container{{ID: "c1", Name: "a-job-1", Service: "job", Image: "job:1", State: tc.state,
				ExitCode: tc.code, RestartPolicy: tc.restart, StartedAt: start, Health: "unhealthy"}}
			sync.MarkFinished(proj, live, tc.records)
			items, health := sync.Diff("a", proj, live, "").Items, sync.HealthOf(proj, live)
			if tc.want {
				if !live[0].Finished || len(items) != 0 || health != model.HealthHealthy {
					t.Errorf("finished %v, items %+v, health %s; want finished, none, Healthy", live[0].Finished, items, health)
				}
				return
			}
			if live[0].Finished || len(items) != 1 || items[0].Type != model.DiffStart || health != model.HealthDegraded {
				t.Errorf("finished %v, items %+v, health %s; want one Start and Degraded", live[0].Finished, items, health)
			}
		})
	}
}

// A sync leaves a finished job ended, but a change to the job runs it again:
// one that the diff compares, and one that only the applied record knows.
func TestChangedFinishedJobRunsAgain(t *testing.T) {
	for _, change := range [][2]string{{"busybox:1.37", "busybox:1.38"}, {"mem_limit: 64m", "mem_limit: 128m"}} {
		t.Run(change[1], func(t *testing.T) {
			s := newSpecRig(t, "services:\n  job:\n    image: busybox:1.37\n    mem_limit: 64m\n")
			s.settle(t)
			if err := s.rt.EndContainer(s.app.Name, "job", 0); err != nil {
				t.Fatal(err)
			}
			before, ups := s.containerID(t, "job"), s.rt.UPCalls
			st := s.pass(t, true)
			if st.Sync != model.SyncSynced || st.Health != model.HealthHealthy || s.rt.UPCalls != ups || !st.Live[0].Finished {
				t.Fatalf("sync of a finished job: %+v (%d ups), want nothing to do", st, s.rt.UPCalls-ups)
			}
			s.src.content = strings.Replace(s.src.content, change[0], change[1], 1)
			st = s.pass(t, true)
			if st.Sync != model.SyncSynced || s.containerID(t, "job") == before || st.Live[0].State != "running" || st.Live[0].Finished {
				t.Fatalf("sync of a changed job: %+v, want a new, running container", st)
			}
		})
	}
}

// What ran when seagull stopped the app is started by the next sync, whatever
// code it ended with; a job that had ended before is not marked. A service with
// no applied record stays not verified.
func TestMarkStopped(t *testing.T) {
	ctx := context.Background()
	for _, recorded := range []bool{true, false} {
		s := newSpecRig(t, specBase)
		if recorded {
			s.settle(t)
		} else {
			proj, path, err := s.src.Load(ctx, s.app)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.rt.Up(ctx, s.app, proj, path); err != nil {
				t.Fatal(err)
			}
		}
		end := func(service string) {
			t.Helper()
			if err := s.rt.EndContainer(s.app.Name, service, 0); err != nil {
				t.Fatal(err)
			}
		}
		end("db")
		live, err := s.rt.ListContainers(ctx, s.app.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := sync.MarkStopped(s.rec.Applied, s.app.Name, live); err != nil {
			t.Fatal(err)
		}
		end("web")

		st := s.pass(t, false)
		if len(st.Diff.Items) != 1 || st.Diff.Items[0].Service != "web" || st.Diff.Items[0].Type != model.DiffStart || st.Health != model.HealthDegraded {
			t.Fatalf("recorded %v: after the stop: %+v, health %s; want one Start of web and Degraded", recorded, st.Diff.Items, st.Health)
		}
		if warned := strings.Contains(strings.Join(st.Warnings, "\n"), "not verified"); warned == recorded {
			t.Errorf("recorded %v: warnings %q", recorded, st.Warnings)
		}
		st = s.pass(t, true)
		if st.Sync != model.SyncSynced || len(st.Warnings) != 0 || st.Live[1].Service != "web" || st.Live[1].State != "running" {
			t.Fatalf("recorded %v: sync = %+v, want web running", recorded, st)
		}
		// The new run was not stopped: ending with 0 is finished again.
		end("web")
		if st = s.pass(t, false); st.Sync != model.SyncSynced || st.Health != model.HealthHealthy {
			t.Errorf("recorded %v: web ended by itself: %+v, want Synced and Healthy", recorded, st)
		}
	}
}

// A policy that only the container shows (deploy.restart_policy) counts too.
func TestLiveRestartPolicyIsNotFinished(t *testing.T) {
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "web:1"}}}
	live := []model.Container{{ID: "c1", Service: "web", State: "exited", RestartPolicy: "always"}}
	if sync.MarkFinished(proj, live, nil); live[0].Finished {
		t.Error("a container that docker restarts reads as finished")
	}
}

// The desired policy counts on its own: the container may still have the old one.
func TestDesiredRestartPolicyIsNotFinished(t *testing.T) {
	proj := &model.ComposeProject{Services: map[string]model.Service{"web": {Image: "web:1", Restart: "always"}}}
	live := []model.Container{{ID: "c1", Service: "web", State: "exited", RestartPolicy: "no"}}
	if sync.MarkFinished(proj, live, nil); live[0].Finished {
		t.Error("a container that git wants restarted reads as finished")
	}
}

// Everything that has not ended is marked before a stop, a paused one too.
func TestMarkStoppedStates(t *testing.T) {
	store := sync.FileAppliedState{Dir: t.TempDir()}
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	states := map[string]bool{"running": true, "paused": true, "restarting": true, "exited": false, "created": false}
	var live []model.Container
	for s := range states {
		live = append(live, model.Container{ID: s, Name: s, Service: s, State: s, StartedAt: start})
	}
	if err := sync.MarkStopped(store, "a", live); err != nil {
		t.Fatal(err)
	}
	records, err := store.LoadApplied("a")
	if err != nil {
		t.Fatal(err)
	}
	for s, want := range states {
		if got := records[s].Stopped.Equal(start); got != want {
			t.Errorf("%s: marked %v, want %v", s, got, want)
		}
	}
}

// quickJob is a runtime whose service job has ended with code 0 by the time an
// apply returns.
type quickJob struct {
	*mem.Runtime
	applies int
}

func (r *quickJob) end(app model.App, proj *model.ComposeProject, err error) error {
	r.applies++
	if err != nil {
		return err
	}
	return r.EndContainer(model.ProjectOf(app, proj), "job", 0)
}

func (r *quickJob) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	return r.end(app, proj, r.Runtime.Up(ctx, app, proj, path))
}

func (r *quickJob) UpNoPull(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	return r.end(app, proj, r.Runtime.UpNoPull(ctx, app, proj, path))
}

func (r *quickJob) Recreate(ctx context.Context, app model.App, proj *model.ComposeProject, path string, services []string) error {
	return r.end(app, proj, r.Runtime.Recreate(ctx, app, proj, path, services))
}

// A job that is done before the apply returns is finished: the apply converged,
// and nothing runs it again. That holds for an up, for the verify of a container
// without a record, and for the recreate of a changed bind file.
func TestJobDoneBeforeApplyReturns(t *testing.T) {
	s := newSpecRig(t, "services:\n  job:\n    image: busybox:1.37\n    volumes: [\"./job.conf:/job.conf:ro\"]\n")
	rt := &quickJob{Runtime: s.rt}
	s.rec.Runtime = rt
	s.rec.BindState = sync.FileBindState{Dir: t.TempDir()}
	conf := filepath.Join(s.src.dir, "job.conf")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(conf, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	forget := func() {
		if err := os.Remove(s.recordPath()); err != nil {
			t.Fatal(err)
		}
	}
	for i, prepare := range []func(){func() {}, forget, func() { write("two") }} {
		prepare()
		for range 3 {
			st := s.pass(t, true)
			if st.Sync != model.SyncSynced || st.Health != model.HealthHealthy || !st.Live[0].Finished || s.rec.NotConverged != "" {
				t.Fatalf("step %d: %+v (held %q), want Synced, Healthy and finished", i, st, s.rec.NotConverged)
			}
		}
		if rt.applies != i+1 {
			t.Fatalf("step %d: %d applies, want %d", i, rt.applies, i+1)
		}
	}
}
