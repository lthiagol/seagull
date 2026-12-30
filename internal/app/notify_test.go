package app

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/notify"
	"github.com/lthiagol/seagull/internal/runtime"
)

// recordNotifier keeps the events it is handed.
type recordNotifier struct {
	evs []notify.Event
}

func (r *recordNotifier) Notify(ev notify.Event) { r.evs = append(r.evs, ev) }

// driftRuntime shows the live image as drifted while drift is set; an Up
// heals it.
type driftRuntime struct {
	runtime.Runtime
	drift bool
}

func (d *driftRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	cs, err := d.Runtime.ListContainers(ctx, project)
	if err != nil || !d.drift {
		return cs, err
	}
	for i := range cs {
		cs[i].Image = "busybox:0.0"
	}
	return cs, nil
}

func (d *driftRuntime) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	d.drift = false
	return d.Runtime.Up(ctx, app, proj, path)
}

// synced, pending, applied, failing and degraded build the statuses the
// tracker sees; the revision is passed to observe apart.
func synced() *model.AppStatus {
	return &model.AppStatus{App: "a", Host: "h", Sync: model.SyncSynced, Health: model.HealthHealthy}
}

func pending(field string) *model.AppStatus {
	st := synced()
	st.Sync = model.SyncOutOfSync
	st.Diff = &model.Diff{Items: []model.DiffItem{{Service: "web", Type: model.DiffUpdate,
		Changes: []model.FieldChange{{Field: field}}}}}
	return st
}

func applied(field string) *model.AppStatus {
	st := synced()
	st.Applied = []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: field}}}
	return st
}

func failing(text string) *model.AppStatus {
	st := synced()
	st.Sync = model.SyncError
	st.Error = text
	return st
}

func degraded() *model.AppStatus {
	st := synced()
	st.Health = model.HealthDegraded
	return st
}

// TestTrackerRules: each pass, its revision, whether it found something new,
// and the kinds it must raise.
func TestTrackerRules(t *testing.T) {
	type step struct {
		name    string
		stat    *model.AppStatus
		rev     string
		changed bool
		want    []notify.Kind
	}
	const A, B = "rev-a", "rev-b"
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"drift once per pending set", []step{
			{"synced", synced(), A, true, nil},
			{"drift", pending("image"), A, true, []notify.Kind{notify.Drift}},
			{"repeat finds nothing new", pending("image"), A, false, nil},
			{"same set repeated", pending("image"), A, true, nil},
			{"pending set changed", pending("env"), A, true, []notify.Kind{notify.Drift}},
			{"healed by a sync", applied("env"), A, true, []notify.Kind{notify.Healed}},
			{"back in sync", synced(), A, true, nil},
			{"drift again after a heal", pending("image"), A, true, []notify.Kind{notify.Drift}},
		}},
		{"git-driven deploy does not notify", []step{
			{"synced", synced(), A, true, nil},
			{"new revision pending", pending("image"), B, true, nil},
			{"new revision applied", applied("image"), B, true, nil},
			{"synced at the new revision", synced(), B, true, nil},
			{"drift at the new revision", pending("env"), B, true, []notify.Kind{notify.Drift}},
			{"sync of that drift heals", applied("env"), B, true, []notify.Kind{notify.Healed}},
		}},
		{"healed needs the revision last synced", []step{
			{"synced at A", synced(), A, true, nil},
			{"pending at a new revision", pending("image"), B, true, nil},
			{"applied at that revision, never synced there", applied("image"), B, true, nil},
		}},
		{"drift found on the first pass after start", []step{
			{"live drift at start", pending("image"), A, true, []notify.Kind{notify.Drift}},
			{"same drift again", pending("image"), A, true, nil},
		}},
		{"error with no revision, then drift", []step{
			{"git load failed at start", failing("boom"), "", true, []notify.Kind{notify.Failed}},
			{"git back, drift found", pending("image"), A, true, []notify.Kind{notify.Drift}},
			{"same drift again", pending("image"), A, true, nil},
		}},
		{"synced at start, then drift", []step{
			{"synced at start", synced(), A, true, nil},
			{"drift", pending("image"), A, true, []notify.Kind{notify.Drift}},
		}},
		{"no revision known, no drift", []step{
			{"synced", synced(), "", true, nil},
			{"pending", pending("image"), "", true, nil},
		}},
		{"failed once per failure, recovery silent", []step{
			{"synced", synced(), A, true, nil},
			{"failed", failing("boom"), A, true, []notify.Kind{notify.Failed}},
			{"identical repeat", failing("boom"), A, false, nil},
			{"same cause, other attempt", failing("boom 2024-01-02T03:04:05Z"), A, false, nil},
			{"other text", failing("other"), A, true, []notify.Kind{notify.Failed}},
			{"recovered", synced(), A, true, nil},
		}},
		{"degraded health is a failure", []step{
			{"synced", synced(), A, true, nil},
			{"degraded", degraded(), A, true, []notify.Kind{notify.Failed}},
			{"still degraded", degraded(), A, false, nil},
			{"healthy", synced(), A, true, nil},
		}},
		{"unchanged passes never notify", []step{
			{"synced", synced(), A, false, nil},
			{"pending found quietly", pending("image"), A, false, nil},
			{"same pending found again", pending("image"), A, true, nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTracker()
			for _, s := range tc.steps {
				var got []notify.Kind
				for _, ev := range tr.observe(s.stat, s.rev, s.changed) {
					got = append(got, ev.Kind)
				}
				if !reflect.DeepEqual(got, s.want) {
					t.Fatalf("%s: kinds = %v, want %v", s.name, got, s.want)
				}
			}
		})
	}
}

// TestTrackerEventFields: the events name the app and host, carry the pass
// summary and the changes as service · field (no values).
func TestTrackerEventFields(t *testing.T) {
	tr := newTracker()
	tr.observe(synced(), "A", true)
	evs := tr.observe(pending("image"), "A", true)
	if len(evs) != 1 {
		t.Fatalf("events = %+v, want one drift", evs)
	}
	ev := evs[0]
	if ev.App != "a" || ev.Host != "h" || ev.Summary != "1 pending change(s): web · image" || !reflect.DeepEqual(ev.Changes, []string{"web · image"}) {
		t.Errorf("drift event = %+v", ev)
	}

	evs = tr.observe(failing("boom"), "A", true)
	if len(evs) != 1 || evs[0].Kind != notify.Failed || evs[0].Degraded || evs[0].Summary != "boom" {
		t.Errorf("failed event = %+v", evs)
	}
	evs = tr.observe(degraded(), "A", true)
	if len(evs) != 1 || !evs[0].Degraded || evs[0].Summary != "containers degraded" {
		t.Errorf("degraded event = %+v", evs)
	}
}

// TestNotifyThroughReconcile: the controller's passes raise the events of
// the rules: drift on a live change, healed on the sync that fixes it, a
// git-driven deploy silent, a failure once.
func TestNotifyThroughReconcile(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	c, err := New(secretSyncConfig("nt", repo), filepath.Join(t.TempDir(), "git"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := &recordNotifier{}
	WithNotifier(rec)(c)
	ctx := context.Background()
	kinds := func() []notify.Kind {
		var out []notify.Kind
		for _, ev := range rec.evs {
			out = append(out, ev.Kind)
		}
		rec.evs = nil
		return out
	}

	if st := c.Reconcile(ctx, "nt", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	if got := kinds(); got != nil {
		t.Fatalf("initial sync notified %v", got)
	}

	dr := &driftRuntime{Runtime: c.runtimes["mock"], drift: true}
	c.runtimes["mock"] = dr
	c.reconcile(ctx, "nt", false, true)
	if got := kinds(); !reflect.DeepEqual(got, []notify.Kind{notify.Drift}) {
		t.Fatalf("live drift: kinds = %v, want drift", got)
	}
	c.reconcile(ctx, "nt", false, true)
	if got := kinds(); got != nil {
		t.Fatalf("repeated drift notified %v", got)
	}

	c.Reconcile(ctx, "nt", true)
	if got := kinds(); !reflect.DeepEqual(got, []notify.Kind{notify.Healed}) {
		t.Fatalf("sync of the drift: kinds = %v, want healed", got)
	}

	// A git change applied by autoSync is a deploy: no notification.
	commitCompose(t, repo, secretCompose("busybox:1.38", ""))
	c.reconcile(ctx, "nt", false, true)
	c.reconcile(ctx, "nt", true, true)
	if got := kinds(); got != nil {
		t.Fatalf("git-driven deploy notified %v", got)
	}

	// A failing observe is one failure, however often it repeats.
	er := &errRuntime{Runtime: dr, err: errors.New("daemon down")}
	c.runtimes["mock"] = er
	c.reconcile(ctx, "nt", false, true)
	c.reconcile(ctx, "nt", false, true)
	if got := kinds(); !reflect.DeepEqual(got, []notify.Kind{notify.Failed}) {
		t.Fatalf("failing polls: kinds = %v, want one failed", got)
	}
	if !strings.Contains(c.Store.Events("nt", 1)[0].Summary, "daemon down") {
		t.Errorf("failed summary lost the error text")
	}
}

// TestNotifyDriftAtStart: a controller restarted while the app has drifted
// notifies the drift once, on its first pass; the passes after it are quiet.
func TestNotifyDriftAtStart(t *testing.T) {
	repo := gitRepo(t, "app", secretCompose("busybox:1.37", ""))
	cache := filepath.Join(t.TempDir(), "git")
	c1, err := New(secretSyncConfig("ds", repo), cache)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if st := c1.Reconcile(ctx, "ds", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}

	// The restarted controller shares the runtime, so its live state is the
	// drifted one.
	dr := &driftRuntime{Runtime: c1.runtimes["mock"], drift: true}
	c2, err := New(secretSyncConfig("ds", repo), cache)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c2.runtimes["mock"] = dr
	rec := &recordNotifier{}
	WithNotifier(rec)(c2)

	c2.reconcile(ctx, "ds", false, true)
	if len(rec.evs) != 1 || rec.evs[0].Kind != notify.Drift {
		t.Fatalf("first pass: events = %+v, want one drift", rec.evs)
	}
	c2.reconcile(ctx, "ds", false, true)
	c2.reconcile(ctx, "ds", false, true)
	if len(rec.evs) != 1 {
		t.Fatalf("later passes notified again: %+v", rec.evs)
	}
}

// TestSummaryNamesPendingChanges: the event and log summary says why an app
// is OutOfSync (S9), naming a file edited on disk and capping the list.
func TestSummaryNamesPendingChanges(t *testing.T) {
	edited := pending("")
	edited.Diff.Items[0].Changes = []model.FieldChange{{Field: model.FieldBindEdited, Keys: []string{"./hello.txt"}}}
	if got, want := eventSummary(edited, ""), "1 pending change(s): web · ./hello.txt edited on disk"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	if got := pendingNames(edited); !reflect.DeepEqual(got, []string{"web · ./hello.txt edited on disk"}) {
		t.Errorf("pendingNames = %q", got)
	}

	many := pending("image")
	many.Diff.Items = append(many.Diff.Items,
		model.DiffItem{Service: "db", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "env"}, {Field: "ports"}}},
		model.DiffItem{Service: "cache", Type: model.DiffCreate})
	if got, want := eventSummary(many, ""), "3 pending change(s): web · image, db · env, db · ports, 1 more"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}

	both := applied("image")
	both.Diff = pending("env").Diff
	if got, want := eventSummary(both, ""), "applied 1 change(s): web; 1 pending change(s): web · env"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// TestSummaryNamesAppliedServices: an applied sync's summary names the
// revision it read (seven characters) and the unique services it applied,
// sorted and capped like pending changes; warnings still follow.
func TestSummaryNamesAppliedServices(t *testing.T) {
	const rev = "13b390d0a1b2c3d4e5f60718293a4b5c6d7e8f90"
	st := synced()
	st.Applied = []model.EventChange{
		{Service: "web", FieldChange: model.FieldChange{Field: "image"}},
		{Service: "api", FieldChange: model.FieldChange{Field: "created"}},
		{Service: "web", FieldChange: model.FieldChange{Field: "env"}},
	}
	if got, want := eventSummary(st, rev), "applied 3 change(s) at 13b390d: api, web"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	if got, want := eventSummary(st, ""), "applied 3 change(s): api, web"; got != want {
		t.Errorf("no revision: summary = %q, want %q", got, want)
	}

	many := synced()
	for _, svc := range []string{"e", "d", "c", "b", "a"} {
		many.Applied = append(many.Applied, model.EventChange{Service: svc, FieldChange: model.FieldChange{Field: "created"}})
	}
	if got, want := eventSummary(many, ""), "applied 5 change(s): a, b, c, 2 more"; got != want {
		t.Errorf("five services: summary = %q, want %q", got, want)
	}

	both := applied("env")
	both.Diff = pending("image").Diff
	both.Warnings = []string{"bind moved"}
	if got, want := eventSummary(both, rev), "applied 1 change(s) at 13b390d: web; 1 pending change(s): web · image; bind moved"; got != want {
		t.Errorf("pending and warnings: summary = %q, want %q", got, want)
	}
}

// TestFailedEventKeepsErrorApart: the event of a failed pass has its warnings apart
// from the error, so that a short message can keep the cause.
func TestFailedEventKeepsErrorApart(t *testing.T) {
	st := synced()
	st.Sync, st.Error, st.Warnings = model.SyncError, "compose up: port taken", []string{"moved", "not verified"}
	evs := newTracker().observe(st, "", true)
	want := []notify.Event{{Kind: notify.Failed, App: "a", Host: "h", Summary: "compose up: port taken", Warnings: []string{"moved", "not verified"}}}
	if !reflect.DeepEqual(evs, want) {
		t.Errorf("events = %+v, want %+v", evs, want)
	}
}
