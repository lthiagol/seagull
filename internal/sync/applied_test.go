package sync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/manifest"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	"github.com/lthiagol/seagull/internal/runtime/mem"
	"github.com/lthiagol/seagull/internal/sync"
)

// specSource serves the compose text the test sets, parsed as the git source
// parses it, so the digests are the real ones.
type specSource struct {
	dir     string
	content string
}

func (s *specSource) Load(context.Context, model.App) (*model.ComposeProject, string, error) {
	proj, err := manifest.ParseCompose([]byte(s.content), "spec")
	return proj, filepath.Join(s.dir, "compose.yaml"), err
}

const specBase = `services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    mem_limit: 64m
    environment:
      FOO: bar
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`

// specRig is one app whose compose text the test edits between passes.
type specRig struct {
	src      *specSource
	rt       *mem.Runtime
	stateDir string
	rec      *sync.Reconciler
	app      model.App
}

func newSpecRig(t *testing.T, content string) *specRig {
	t.Helper()
	stateDir := t.TempDir()
	src := &specSource{dir: t.TempDir(), content: content}
	rt := mem.New()
	rec := &sync.Reconciler{Source: src, Runtime: rt, Applied: sync.FileAppliedState{Dir: stateDir}}
	return &specRig{src: src, rt: rt, stateDir: stateDir, rec: rec, app: model.App{Name: "spec", Host: "test"}}
}

func (s *specRig) pass(t *testing.T, sync bool) *model.AppStatus {
	t.Helper()
	st, err := s.rec.Reconcile(context.Background(), s.app, sync)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return st
}

// settle syncs the current content and checks that it converged.
func (s *specRig) settle(t *testing.T) {
	t.Helper()
	if st := s.pass(t, true); st.Sync != model.SyncSynced {
		t.Fatalf("settle: %+v", st)
	}
}

func (s *specRig) containerID(t *testing.T, service string) string {
	t.Helper()
	live, err := s.rt.ListContainers(context.Background(), s.app.Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range live {
		if c.Service == service {
			return c.ID
		}
	}
	t.Fatalf("no container for %s", service)
	return ""
}

func (s *specRig) recordPath() string {
	return filepath.Join(s.stateDir, "spec.applied.json")
}

func (s *specRig) recordBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(s.recordPath())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// onlyUpdate asserts the diff is one Update of service with the given fields
// and returns it.
func onlyUpdate(t *testing.T, d *model.Diff, service string, fields []model.FieldChange) model.DiffItem {
	t.Helper()
	if d == nil || len(d.Items) != 1 {
		t.Fatalf("diff %+v, want one item", d)
	}
	it := d.Items[0]
	if it.Service != service || it.Type != model.DiffUpdate || !reflect.DeepEqual(it.Changes, fields) {
		t.Fatalf("item %+v, want Update of %s with changes %+v", it, service, fields)
	}
	return it
}

// A changed compose key is an Update naming it; a sync applies it through
// compose (a new container) and the next check is clean.
func TestAppliedSpecChangeIsUpdateAndApplies(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	before := s.containerID(t, "web")
	ups := s.rt.UPCalls

	s.src.content = `services:
  web:
    image: busybox:1.37
    command: ["sleep", "infinity"]
    mem_limit: 128m
    healthcheck:
      test: ["CMD", "true"]
    environment:
      FOO: bar
  db:
    image: busybox:1.37
    command: ["sleep", "infinity"]
`
	st := s.pass(t, false)
	if st.Sync != model.SyncOutOfSync {
		t.Fatalf("check: sync %s, want OutOfSync", st.Sync)
	}
	it := onlyUpdate(t, st.Diff, "web", []model.FieldChange{{Field: "healthcheck"}, {Field: "mem_limit"}})
	if it.Reason != "healthcheck changed in git; mem_limit changed in git" {
		t.Fatalf("reason %q", it.Reason)
	}
	if s.rt.UPCalls != ups {
		t.Fatalf("a check applied (%d Up calls)", s.rt.UPCalls-ups)
	}

	st = s.pass(t, true)
	if st.Sync != model.SyncSynced || st.Error != "" || !st.Diff.Empty() {
		t.Fatalf("sync: %+v", st)
	}
	if s.rt.UPCalls != ups+1 {
		t.Fatalf("sync ran %d Up calls, want 1", s.rt.UPCalls-ups)
	}
	if after := s.containerID(t, "web"); after == before {
		t.Fatalf("web kept container %s after a mem_limit change", before)
	}
	if st := s.pass(t, false); st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("next check: %+v", st)
	}
}

// An env value change is one env Update; values never reach the record.
func TestAppliedEnvValueChangeIsEnvUpdateAndStoresNoValues(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)

	s.src.content = strings.Replace(specBase, "FOO: bar", "FOO: baz", 1)
	st := s.pass(t, false)
	onlyUpdate(t, st.Diff, "web", []model.FieldChange{{Field: "env", Keys: []string{"FOO"}}})
	if st.Diff.Items[0].Reason != "env changed" {
		t.Fatalf("reason %q, want %q", st.Diff.Items[0].Reason, "env changed")
	}

	if st := s.pass(t, true); st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v", st)
	}
	raw := string(s.recordBytes(t))
	for _, secret := range []string{"FOO", "bar", "baz"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("record holds %q: %s", secret, raw)
		}
	}
}

// A key removed from git is drift, though the live container still has it:
// live-only keys that git never set stay not drift (AGENTS rule 3).
func TestAppliedEnvKeyRemovedFromGitIsUpdate(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	before := s.containerID(t, "web")

	s.src.content = strings.Replace(specBase, "    environment:\n      FOO: bar\n", "", 1)
	st := s.pass(t, false)
	it := onlyUpdate(t, st.Diff, "web", []model.FieldChange{{Field: "environment"}})
	if it.Reason != "environment changed in git" {
		t.Fatalf("reason %q", it.Reason)
	}
	if st := s.pass(t, true); st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v", st)
	}
	if s.containerID(t, "web") == before {
		t.Fatal("web kept its container after the env key was removed")
	}
}

// Comments, quoting, whitespace and key order are not changes.
func TestAppliedFormattingIsNoDiff(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)

	s.src.content = `# the same stack, written differently
services:
  db:
    command: [sleep, infinity]   # same argv
    image: 'busybox:1.37'
  web:
    environment: {FOO: "bar"}
    mem_limit: 64m
    command: ["sleep", "infinity"]
    image: busybox:1.37
`
	st := s.pass(t, false)
	if st.Sync != model.SyncSynced || !st.Diff.Empty() {
		t.Fatalf("reformatted file: %+v", st)
	}
}

// A stack with no record is Synced with a warning, not drift. The first sync
// runs compose once and keeps the containers, which compose finds unchanged.
func TestAppliedUnrecordedStackIsWarnedThenVerifiedWithoutRecreate(t *testing.T) {
	ctx := context.Background()
	s := newSpecRig(t, specBase)
	proj, path, err := s.src.Load(ctx, s.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.rt.Up(ctx, s.app, proj, path); err != nil {
		t.Fatal(err)
	}
	webID, dbID := s.containerID(t, "web"), s.containerID(t, "db")
	ups := s.rt.UPCalls

	const warning = "db, web not verified against git: limits, healthcheck and similar settings are checked from the first sync"
	st := s.pass(t, false)
	if st.Sync != model.SyncSynced || !st.Diff.Empty() || !slices.Equal(st.Warnings, []string{warning}) {
		t.Fatalf("check: %+v, want Synced with the verification warning", st)
	}
	if _, err := os.Stat(s.recordPath()); !os.IsNotExist(err) {
		t.Fatalf("a check wrote the applied record: %v", err)
	}
	if s.rt.UPCalls != ups {
		t.Fatal("a check ran Up")
	}

	st = s.pass(t, true)
	if st.Sync != model.SyncSynced || st.Error != "" || len(st.Warnings) != 0 {
		t.Fatalf("sync: %+v, want Synced without warnings", st)
	}
	if s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 1 {
		t.Fatalf("sync ran %d Up and %d UpNoPull calls, want 0 and 1", s.rt.UPCalls-ups, s.rt.UpNoPullCalls)
	}
	if s.containerID(t, "web") != webID || s.containerID(t, "db") != dbID {
		t.Fatal("verifying an unrecorded stack recreated its containers")
	}
}

// A service whose live container is not the one recorded (another tool
// replaced it) is unverified, not drift; a sync verifies it.
func TestAppliedAnotherContainerIsUnverifiedNotDrift(t *testing.T) {
	ctx := context.Background()
	s := newSpecRig(t, specBase)
	s.settle(t)
	proj, path, err := s.src.Load(ctx, s.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.rt.Recreate(ctx, s.app, proj, path, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	replaced := s.containerID(t, "web")
	ups := s.rt.UPCalls

	st := s.pass(t, false)
	if st.Sync != model.SyncSynced || !st.Diff.Empty() || !slices.Equal(st.Warnings, []string{"web not verified against git: limits, healthcheck and similar settings are checked from the first sync"}) {
		t.Fatalf("check: %+v, want Synced with a warning for web", st)
	}
	st = s.pass(t, true)
	if st.Sync != model.SyncSynced || len(st.Warnings) != 0 || s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 1 {
		t.Fatalf("sync: %+v (Up calls %d, UpNoPull calls %d, want 0 and 1)", st, s.rt.UPCalls-ups, s.rt.UpNoPullCalls)
	}
	if s.containerID(t, "web") != replaced {
		t.Fatal("sync recreated the verified container")
	}
}

// An unreadable record stops the pass before anything is applied (AGENTS rule 5).
func TestAppliedCorruptRecordStopsPass(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	if err := os.WriteFile(s.recordPath(), []byte("{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	ups := s.rt.UPCalls

	st := s.pass(t, true)
	if st.Sync != model.SyncError || !strings.Contains(st.Error, "read applied-config state") {
		t.Fatalf("sync: %+v, want SyncError naming the applied state", st)
	}
	if s.rt.UPCalls != ups {
		t.Fatal("Up ran after the record failed to load")
	}
	if got := string(s.recordBytes(t)); got != "{truncated" {
		t.Fatalf("corrupt record was rewritten: %q", got)
	}
}

// A failed apply saves nothing: the record still names the old containers.
func TestAppliedUpFailureKeepsRecord(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	before := s.recordBytes(t)

	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	s.rt.FailUp = errors.New("boom")
	st := s.pass(t, true)
	if st.Sync != model.SyncError || st.Error != "apply: boom" {
		t.Fatalf("sync: %+v", st)
	}
	if got := s.recordBytes(t); string(got) != string(before) {
		t.Fatalf("record changed after a failed apply:\n%s\n%s", before, got)
	}
	if st := s.pass(t, true); st.Sync != model.SyncSynced {
		t.Fatalf("retry: %+v", st)
	}
}

// A check never writes the record, whatever it finds.
func TestAppliedCheckPassWritesNothing(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	before := s.recordBytes(t)

	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	if st := s.pass(t, false); st.Sync != model.SyncOutOfSync {
		t.Fatalf("check: %+v", st)
	}
	if got := s.recordBytes(t); string(got) != string(before) {
		t.Fatal("a check rewrote the applied record")
	}
}

// Only a spec changes while the app is held: the hold key covers the digests,
// so the second change applies rather than being ignored.
func TestAppliedHeldAppRunsOnSecondSpecChange(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)

	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	s.pass(t, false)
	s.rec.Hold = s.rec.Key
	ups := s.rt.UPCalls
	st := s.pass(t, true)
	if s.rt.UPCalls != ups || st.Sync != model.SyncOutOfSync || len(st.Warnings) == 0 {
		t.Fatalf("held pass: Up calls %d, %+v; want no Up and the not-applied warning", s.rt.UPCalls-ups, st)
	}

	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 256m", 1)
	st = s.pass(t, true)
	if s.rt.UPCalls != ups+1 || st.Sync != model.SyncSynced {
		t.Fatalf("second spec change: Up calls %d, %+v; want one Up and Synced", s.rt.UPCalls-ups, st)
	}
}

// An env key added beside a changed value is one env Update: the spec's env
// name change is the same field ConfigChanges reports.
func TestAppliedSpecKeyReportedByConfigIsNotDuplicated(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)

	s.src.content = strings.Replace(specBase, "FOO: bar", "FOO: baz\n      BAR: x", 1)
	st := s.pass(t, false)
	onlyUpdate(t, st.Diff, "web", []model.FieldChange{{Field: "env", Keys: []string{"BAR", "FOO"}, Added: []string{"BAR"}}})
}

// Removing ports from git is drift: ConfigChanges compares ports only when
// the file sets some, so only the spec sees it.
func TestAppliedRemovedPortsIsUpdateAndApplies(t *testing.T) {
	withPorts := strings.Replace(specBase, "    mem_limit: 64m\n", "    mem_limit: 64m\n    ports:\n      - \"18080:80\"\n", 1)
	s := newSpecRig(t, withPorts)
	s.settle(t)
	before := s.containerID(t, "web")

	s.src.content = specBase
	st := s.pass(t, false)
	onlyUpdate(t, st.Diff, "web", []model.FieldChange{{Field: "ports"}})
	if st := s.pass(t, true); st.Sync != model.SyncSynced {
		t.Fatalf("sync: %+v", st)
	}
	if s.containerID(t, "web") == before {
		t.Fatal("web kept its container after its ports were removed")
	}
}

// The record file: atomic 0600 JSON per app, a hash in the name when it had to
// be sanitized, and corruption is an error.
func TestFileAppliedStateRoundTripAndCorruption(t *testing.T) {
	dir := t.TempDir()
	st := sync.FileAppliedState{Dir: dir}
	if m, err := st.LoadApplied("a/b"); m != nil || err != nil {
		t.Fatalf("missing record: (%v, %v), want nil,nil", m, err)
	}
	want := map[string]sync.AppliedService{"web": {Container: "c1", Keys: map[string]string{"image": "abc"}}}
	if err := st.SaveApplied("a/b", want); err != nil {
		t.Fatalf("save: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "a_b-c14cddc0.applied.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record file: %v, %v; want mode 0600 at a_b-c14cddc0.applied.json", info, err)
	}
	got, err := st.LoadApplied("a/b")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip: (%v, %v), want %v", got, err, want)
	}
	if err := os.WriteFile(filepath.Join(dir, "a_b-c14cddc0.applied.json"), []byte("{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadApplied("a/b"); err == nil {
		t.Fatal("corrupt record loaded without error")
	}
}

// Names that sanitize alike have their own records; a plain name has no hash.
func TestFileAppliedStateNamesDoNotCollide(t *testing.T) {
	dir := t.TempDir()
	st := sync.FileAppliedState{Dir: dir}
	for _, app := range []string{"my app", "my_app", "my/app"} {
		if err := st.SaveApplied(app, map[string]sync.AppliedService{"web": {Container: app}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, app := range []string{"my app", "my_app", "my/app"} {
		if m, err := st.LoadApplied(app); err != nil || m["web"].Container != app {
			t.Fatalf("record of %q: %v, %v", app, m, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "my_app.applied.json")); err != nil {
		t.Fatalf("a name that needs no sanitizing has a hash: %v", err)
	}
}

// saveFailApplied is an applied store whose saves fail from the failFrom-th on
// (1 is the next one; 0 never fails).
type saveFailApplied struct {
	sync.AppliedStore
	failFrom, saves int
}

func (s *saveFailApplied) SaveApplied(app string, m map[string]sync.AppliedService) error {
	s.saves++
	if s.failFrom > 0 && s.saves >= s.failFrom {
		return errors.New("state dir full")
	}
	return s.AppliedStore.SaveApplied(app, m)
}

// unrecord replaces web's container behind the record's back, so web is
// unverified with nothing pending.
func (s *specRig) unrecord(t *testing.T) {
	t.Helper()
	proj, path, err := s.src.Load(context.Background(), s.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.rt.Recreate(context.Background(), s.app, proj, path, []string{"web"}); err != nil {
		t.Fatal(err)
	}
}

// A verify that fails leaves the app Synced with a warning naming the error,
// and is held: no compose on the next polls, until the desired state changes.
func TestVerifyFailureIsWarnedAndHeld(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.unrecord(t)
	before := s.recordBytes(t)
	ups := s.rt.UPCalls

	s.rt.FailUpNoPull = errors.New("boom")
	st := s.pass(t, true)
	want := "web not verified against git: boom; not tried again until the compose file changes (sync by hand to retry)"
	if st.Sync != model.SyncSynced || st.Error != "" || !st.Diff.Empty() || !slices.Equal(st.Warnings, []string{want}) {
		t.Fatalf("failed verify: %+v, want Synced with warning %q", st, want)
	}
	if s.rec.NotConverged == "" || s.rec.NotConverged != s.rec.Key {
		t.Fatalf("NotConverged %q, want this pass's key %q", s.rec.NotConverged, s.rec.Key)
	}
	if string(s.recordBytes(t)) != string(before) {
		t.Fatal("a failed verify changed the record")
	}

	s.rec.Hold = s.rec.NotConverged
	want = "web not verified against git: the last try failed (its error is in the app's history); not tried again until the compose file changes (sync by hand to retry)"
	for _, doSync := range []bool{true, false} {
		st = s.pass(t, doSync)
		if s.rt.UpNoPullCalls != 1 || s.rt.UPCalls != ups || st.Sync != model.SyncSynced || !slices.Equal(st.Warnings, []string{want}) {
			t.Fatalf("held pass (sync=%v): UpNoPull calls %d, Up calls %d, %+v; want none more and warning %q", doSync, s.rt.UpNoPullCalls, s.rt.UPCalls-ups, st, want)
		}
	}

	// web is unverified, so a change to it is no diff item: the new desired
	// state releases the hold and compose applies it.
	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	st = s.pass(t, true)
	if s.rt.UpNoPullCalls != 2 || st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
		t.Fatalf("changed file: UpNoPull calls %d, %+v; want one more and no warning", s.rt.UpNoPullCalls, st)
	}
}

// brokenVerify is a runtime whose verify stops web and then fails.
type brokenVerify struct{ *mem.Runtime }

func (r *brokenVerify) UpNoPull(ctx context.Context, app model.App, _ *model.ComposeProject, _ string) error {
	if err := r.KillContainer(ctx, app.Name, "web"); err != nil {
		return err
	}
	return errors.New("boom")
}

// A failed verify reports what it left behind, not what was live before it.
func TestVerifyFailureReportsLiveStateAfterIt(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.unrecord(t)
	s.rec.Runtime = &brokenVerify{s.rt}

	st := s.pass(t, true)
	if st.Sync != model.SyncOutOfSync || len(st.Diff.Items) != 1 || st.Diff.Items[0].Type != model.DiffStart || st.Health != model.HealthDegraded {
		t.Fatalf("status %+v, want OutOfSync and Degraded with web to start", st)
	}
	if !hasWarning(st, "web not verified against git: boom") {
		t.Fatalf("warnings %q, want the verify error", st.Warnings)
	}
}

// A runtime that cannot run up without a pull is never verified with a pulling
// Up: the warning stays.
func TestUnverifiedWithoutVerifierKeepsWarning(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.unrecord(t)
	ups := s.rt.UPCalls
	s.rec.Runtime = struct{ runtime.Runtime }{s.rt}

	st := s.pass(t, true)
	if s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 0 || st.Sync != model.SyncSynced || !hasWarning(st, "web not verified against git") {
		t.Fatalf("Up calls %d, UpNoPull calls %d, %+v; want neither and the warning", s.rt.UPCalls-ups, s.rt.UpNoPullCalls, st)
	}
}

// While the record cannot be written, every pass is an error and none runs
// compose; once it can, the next pass verifies.
func TestVerifyWithUnwritableRecordRunsNoCompose(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.unrecord(t)
	ups := s.rt.UPCalls
	store := &saveFailApplied{AppliedStore: s.rec.Applied, failFrom: 1}
	s.rec.Applied = store

	for i := 1; i <= 3; i++ {
		st := s.pass(t, true)
		if st.Sync != model.SyncError || st.Error != "record applied config: state dir full" {
			t.Fatalf("pass %d: %+v, want SyncError for the record", i, st)
		}
		s.rec.Hold = s.rec.NotConverged
	}
	if s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 0 {
		t.Fatalf("Up calls %d, UpNoPull calls %d, want none", s.rt.UPCalls-ups, s.rt.UpNoPullCalls)
	}
	store.failFrom = 0
	if st := s.pass(t, true); st.Sync != model.SyncSynced || len(st.Warnings) != 0 || s.rt.UpNoPullCalls != 1 {
		t.Fatalf("writable again: %+v (UpNoPull calls %d), want verified once", st, s.rt.UpNoPullCalls)
	}
}

// A record that fails to save only after the verify is an error, and held.
func TestSaveFailureAfterVerifyIsErrorAndHeld(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.unrecord(t)
	s.rec.Applied = &saveFailApplied{AppliedStore: s.rec.Applied, failFrom: 2}

	st := s.pass(t, true)
	if st.Sync != model.SyncError || st.Error != "record applied config: state dir full" || s.rec.NotConverged != s.rec.Key {
		t.Fatalf("status %+v, NotConverged %q; want SyncError, held", st, s.rec.NotConverged)
	}
	s.rec.Hold = s.rec.NotConverged
	s.pass(t, true)
	if s.rt.UpNoPullCalls != 1 {
		t.Fatalf("UpNoPull calls %d, want 1", s.rt.UpNoPullCalls)
	}
}

// A record that fails to save after a real apply is an error, not held; the
// next pass that can write it converges.
func TestSaveFailureAfterApplyIsErrorAndRetried(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	store := &saveFailApplied{AppliedStore: s.rec.Applied, failFrom: 1}
	s.rec.Applied = store

	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	st := s.pass(t, true)
	if st.Sync != model.SyncError || st.Error != "record applied config: state dir full" || s.rec.NotConverged != "" {
		t.Fatalf("status %+v, NotConverged %q; want SyncError, not held", st, s.rec.NotConverged)
	}
	if !s.rec.ApplyFailed { // else each poll would apply it again
		t.Error("an apply whose record is not saved does not count as failed")
	}
	store.failFrom = 0
	if st := s.pass(t, true); st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
		t.Fatalf("retry: %+v, want Synced", st)
	}
}

// A pass that only recreates (a bind file changed) records the new container.
func TestRecreateOnlyPassSavesRecord(t *testing.T) {
	s := newSpecRig(t, strings.Replace(specBase, "    mem_limit: 64m\n", "    mem_limit: 64m\n    volumes: [\"./hello.txt:/srv/hello.txt\"]\n", 1))
	s.rec.BindState = &mapBindState{}
	file := filepath.Join(s.src.dir, "hello.txt")
	if err := os.WriteFile(file, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.settle(t)
	before, ups := s.containerID(t, "web"), s.rt.UPCalls

	if err := os.WriteFile(file, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := s.pass(t, true)
	if st.Sync != model.SyncSynced || len(st.Warnings) != 0 || s.containerID(t, "web") == before {
		t.Fatalf("bind edit sync: %+v, want web recreated and no warning", st)
	}
	st = s.pass(t, true)
	if st.Sync != model.SyncSynced || len(st.Warnings) != 0 || s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 0 {
		t.Fatalf("next pass: %+v (Up calls %d, UpNoPull calls %d), want nothing to do", st, s.rt.UPCalls-ups, s.rt.UpNoPullCalls)
	}
}

// A bind file commit on an app with no record verifies it without a pull: the
// commit did not ask for new images.
func TestBindOnlyPassVerifiesWithoutPull(t *testing.T) {
	s := newSpecRig(t, strings.Replace(specBase, "    mem_limit: 64m\n", "    mem_limit: 64m\n    volumes: [\"./hello.txt:/srv/hello.txt\"]\n", 1))
	s.rec.BindState = &mapBindState{}
	file := filepath.Join(s.src.dir, "hello.txt")
	if err := os.WriteFile(file, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.settle(t)
	if err := os.Remove(s.recordPath()); err != nil {
		t.Fatal(err)
	}
	before, ups := s.containerID(t, "web"), s.rt.UPCalls
	if err := os.WriteFile(file, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := s.pass(t, true)
	if st.Sync != model.SyncSynced || len(st.Warnings) != 0 || s.containerID(t, "web") == before {
		t.Fatalf("bind edit sync: %+v, want web recreated and no warning", st)
	}
	if s.rt.UPCalls != ups || s.rt.UpNoPullCalls != 1 {
		t.Fatalf("Up calls %d, UpNoPull calls %d, want 0 and 1", s.rt.UPCalls-ups, s.rt.UpNoPullCalls)
	}
}

// A spec change joins the Update the diff already has for the service.
func TestSpecChangeJoinsUpdate(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	s.src.content = strings.NewReplacer("FOO: bar", "FOO: baz", "mem_limit: 64m", "mem_limit: 128m").Replace(specBase)
	it := onlyUpdate(t, s.pass(t, false).Diff, "web", []model.FieldChange{{Field: "env", Keys: []string{"FOO"}}, {Field: "mem_limit"}})
	if it.Reason != "env changed; mem_limit changed in git" {
		t.Fatalf("reason %q", it.Reason)
	}
}

// A spec change on a stopped service makes its Start one Update.
func TestSpecChangeJoinsStart(t *testing.T) {
	s := newSpecRig(t, specBase)
	s.settle(t)
	if err := s.rt.KillContainer(context.Background(), s.app.Name, "web"); err != nil {
		t.Fatal(err)
	}
	s.src.content = strings.Replace(specBase, "mem_limit: 64m", "mem_limit: 128m", 1)
	it := onlyUpdate(t, s.pass(t, false).Diff, "web", []model.FieldChange{{Field: "mem_limit"}})
	if it.Reason != "container is exited, want running; mem_limit changed in git" {
		t.Fatalf("reason %q", it.Reason)
	}
}

// Compose keeps a container whose top-level config or secret changed, so the
// sync recreates it, once, and leaves the other services alone.
func TestTopLevelConfigAndSecretChangesRecreate(t *testing.T) {
	const base = `services:
  web:
    image: busybox:1.37
    configs: [motd]
    secrets: [{source: token, target: t}]
  db:
    image: busybox:1.37
configs:
  motd: {content: hello}
secrets:
  token: {file: ./a.txt}
`
	for _, tc := range []struct{ old, new, field string }{
		{"content: hello", "content: bye", "configs (top level)"},
		{"./a.txt", "./b.txt", "secrets (top level)"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			s := newSpecRig(t, base)
			s.settle(t)
			web, db := s.containerID(t, "web"), s.containerID(t, "db")

			s.src.content = strings.Replace(base, tc.old, tc.new, 1)
			onlyUpdate(t, s.pass(t, false).Diff, "web", []model.FieldChange{{Field: tc.field}})
			if st := s.pass(t, true); st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
				t.Fatalf("sync: %+v", st)
			}
			if s.containerID(t, "web") == web || s.containerID(t, "db") != db {
				t.Fatal("want web recreated and db kept")
			}
			if st := s.pass(t, false); st.Sync != model.SyncSynced || len(st.Warnings) != 0 {
				t.Fatalf("next check: %+v", st)
			}
		})
	}
}
