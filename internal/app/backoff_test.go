package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/runtime"
	orc "github.com/lthiagol/seagull/internal/sync"
)

// failingRuntime is a mock host whose Up fails with err while it is set, and does
// nothing while stuck is. noNet is an external network it does not have, down
// fails the listing, and workDir is where its containers say they came from.
type failingRuntime struct {
	runtime.Runtime
	err     error
	stuck   bool
	noNet   string
	down    bool
	workDir string
	onUp    func()
	onList  func()
	flaps   string // "": no; else web is restarting at every second listing, and runs this image then
	lists   int
	ups     int
}

func (r *failingRuntime) Up(ctx context.Context, app model.App, proj *model.ComposeProject, path string) error {
	r.ups++
	if r.onUp != nil {
		r.onUp()
	}
	if r.err != nil || r.stuck {
		return r.err
	}
	return r.Runtime.Up(ctx, app, proj, path)
}

func (r *failingRuntime) HasNetwork(_ context.Context, name string) (bool, error) {
	return name != r.noNet, nil
}

func (r *failingRuntime) ListContainers(ctx context.Context, project string) ([]model.Container, error) {
	if r.down {
		return nil, errors.New("docker is away")
	}
	if r.onList != nil {
		r.onList()
	}
	live, err := r.Runtime.ListContainers(ctx, project)
	if r.lists++; r.flaps != "" {
		live = slices.Clone(live)
		for i := range live {
			if r.lists%2 == 0 {
				live[i].State, live[i].Image = "restarting", r.flaps
			}
		}
	}
	if r.workDir != "" {
		live = slices.Clone(live)
		for i := range live {
			live[i].Labels = map[string]string{"com.docker.compose.project.working_dir": r.workDir}
		}
	}
	return live, err
}

const pullError = "pull web: manifest unknown"

// backoffFixture is an autoSync app that runs busybox:1.37, on a clock the test
// moves, with 1.38 committed and every apply failing.
type backoffFixture struct {
	t    *testing.T
	c    *Controller
	rt   *failingRuntime
	repo string
	now  time.Time
	sent *recordNotifier
}

func newBackoff(t *testing.T) *backoffFixture {
	t.Helper()
	f := &backoffFixture{t: t, repo: gitRepo(t, "app", secretCompose("busybox:1.37", "")),
		now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC), sent: &recordNotifier{}}
	cfg := secretSyncConfig("web", f.repo)
	cfg.Apps[0].AutoSync = true
	c, err := New(cfg, filepath.Join(t.TempDir(), "git"), WithNotifier(f.sent))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.now = func() time.Time { return f.now }
	f.c = c
	if st := c.Reconcile(context.Background(), "web", true); st == nil || st.Sync != model.SyncSynced {
		t.Fatalf("initial sync = %+v", st)
	}
	f.rt = &failingRuntime{Runtime: c.runtimes["mock"], err: errors.New(pullError)}
	c.runtimes["mock"] = f.rt
	commitCompose(t, f.repo, secretCompose("busybox:1.38", ""))
	return f
}

// poll runs one automatic pass and checks how many applies ran so far.
func (f *backoffFixture) poll(ups int) *model.AppStatus {
	f.t.Helper()
	st := f.c.reconcile(context.Background(), "web", true, true)
	if st == nil || f.rt.ups != ups {
		f.t.Fatalf("poll at %s: %d applies, want %d (status %+v)", f.now.Format("15:04:05"), f.rt.ups, ups, st)
	}
	return st
}

func (f *backoffFixture) wantError(st *model.AppStatus, next string) {
	f.t.Helper()
	want := "apply: " + pullError + "; next try at " + next + " UTC"
	if st == nil || st.Sync != model.SyncError || st.Error != want {
		f.t.Fatalf("status = %+v, want Error %q", st, want)
	}
}

func (f *backoffFixture) booked() int {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	n := 0
	for _, s := range f.c.states {
		if s.failed != nil {
			n++
		}
	}
	return n
}

// A failed apply is tried again after 1, 2, 4, 8, 16 and then every 30 minutes.
func TestFailedApplyWaitsLonger(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	for i, m := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		f.now = f.now.Add(m*time.Minute - time.Second)
		f.poll(i + 1)
		f.now = f.now.Add(time.Second)
		f.poll(i + 2)
	}
}

// Between the tries, and at a next try that fails the same way, the status keeps
// the error, and no event or notification is made. A check by hand shows it too.
func TestFailedApplyStatusIsStable(t *testing.T) {
	f := newBackoff(t)
	f.rt.workDir = "/opt/other" // a warning that only the live containers give
	f.sent.evs = nil
	first := f.poll(1)
	f.wantError(first, "12:01:00")
	if len(first.Warnings) != 1 || !strings.Contains(first.Warnings[0], "/opt/other") {
		t.Fatalf("warnings = %q, want the one about the other folder", first.Warnings)
	}
	events := len(f.c.Store.Events("web", 50))
	for range 2 {
		f.now = f.now.Add(20 * time.Second)
		st := f.poll(1)
		f.wantError(st, "12:01:00")
		if !slices.Equal(st.Warnings, first.Warnings) || st.Diff.Empty() || st.Health != first.Health {
			t.Fatalf("waiting status = %+v, want it as after the failure", st)
		}
	}
	f.now = f.now.Add(20 * time.Second)
	f.wantError(f.poll(2), "12:03:00")
	f.wantError(f.poll(2), "12:03:00")
	if n := len(f.c.Store.Events("web", 50)); n != events {
		t.Errorf("%d events, want still %d", n, events)
	}
	if len(f.sent.evs) != 1 {
		t.Errorf("notifications = %+v, want one", f.sent.evs)
	}
	f.wantError(f.c.Reconcile(context.Background(), "web", false), "12:03:00")
	f.wantError(f.poll(2), "12:03:00")
	if len(f.sent.evs) != 1 {
		t.Errorf("notifications after a check by hand = %+v, want one", f.sent.evs)
	}
}

// A manual sync applies during the wait; when it works the wait is over.
func TestManualSyncIgnoresFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.wantError(f.c.Reconcile(context.Background(), "web", true), "12:02:00") // the second failure
	f.poll(2)
	f.rt.err = nil
	if st := f.c.Reconcile(context.Background(), "web", true); st.Sync != model.SyncSynced || f.rt.ups != 3 || f.booked() != 0 {
		t.Fatalf("manual sync = %+v, %d applies, %d booked; want Synced, 3, 0", st, f.rt.ups, f.booked())
	}
}

// A new commit is tried at once and starts the waits again, also when it changes
// nothing in the compose file: it can be the fix of a file beside it.
func TestNewCommitIgnoresFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.now = f.now.Add(time.Minute)
	f.wantError(f.poll(2), "12:03:00")
	commitCompose(t, f.repo, "# a note\n"+secretCompose("busybox:1.38", ""))
	f.wantError(f.poll(3), "12:02:00")
	f.poll(3)
}

// Changes that are gone without seagull leave the app Synced at the next check.
func TestFailedApplyFixedByHand(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	st, _ := f.c.Store.Get("web")
	app, _ := f.c.appFor("web")
	if err := f.rt.Runtime.Up(context.Background(), app, st.Desired, ""); err != nil {
		t.Fatal(err)
	}
	f.rt.err = nil
	if st := f.poll(1); st.Sync == model.SyncError || !st.Diff.Empty() || st.Error != "" {
		t.Fatalf("status = %+v, want no error", st)
	}
	f.now = f.now.Add(firstRetry + maxRetry + time.Second)
	if f.poll(1); f.booked() != 0 {
		t.Error("the failed apply is kept although nothing was pending for long")
	}
}

// A pause takes the next try out of the status, and the resume tries at once.
func TestResumeIgnoresFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	if err := f.c.SetReconcilePaused("web", true); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.c.Store.Get("web"); st.Error != "apply: "+pullError {
		t.Errorf("paused error = %q, want it without a next try", st.Error)
	}
	if err := f.c.SetReconcilePaused("web", false); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.poll(2), "12:01:00")
}

// Docker not answering says nothing about the apply: the wait goes on after it.
func TestFailedApplyOutlastsObserveError(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.rt.down = true
	if st := f.poll(1); st.Error != "observe live state: docker is away" {
		t.Fatalf("error = %q, want the one of this pass", st.Error)
	}
	f.rt.down = false
	f.wantError(f.poll(1), "12:01:00")
}

// A git outage does not end the wait, even past the time of the next try: such
// a pass applies nothing. The try comes with git.
func TestFailedApplyOutlastsGitOutage(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	dir := strings.TrimPrefix(f.repo, "file://")
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(2 * time.Minute)
	st := f.poll(1)
	f.wantError(st, "12:01:00")
	if !slices.Contains(st.Warnings, orc.NotAppliedGitDown) {
		t.Errorf("warnings = %q, want the one about git", st.Warnings)
	}
	// A sync by hand cannot apply either: it does not end the wait.
	f.wantError(f.c.Reconcile(context.Background(), "web", true), "12:01:00")
	if err := os.Rename(dir+".gone", dir); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.poll(2), "12:04:00")
}

// A pause during an apply that then fails: there is no next try to tell of, and
// the resume tries at once.
func TestPauseDuringFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.rt.onUp = func() {
		if err := f.c.SetReconcilePaused("web", true); err != nil {
			t.Error(err)
		}
	}
	if st := f.poll(1); st.Error != "apply: "+pullError || f.booked() != 0 {
		t.Fatalf("error = %q, %d booked; want the plain error and none", st.Error, f.booked())
	}
	f.rt.onUp = nil
	if err := f.c.SetReconcilePaused("web", false); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.poll(2), "12:01:00")
}

// A missing external network costs no pull: it is checked at each poll, and the
// apply follows as soon as the network is there.
func TestMissingNetworkIsNotBackedOff(t *testing.T) {
	f := newBackoff(t)
	f.rt.err, f.rt.noNet = nil, "proxy"
	commitCompose(t, f.repo, secretCompose("busybox:1.38", "")+"    networks: [proxy]\nnetworks:\n  proxy:\n    external: true\n")
	for range 2 {
		st := f.poll(0)
		if want := `external network "proxy" does not exist on host "mock"; create it before applying`; st.Error != want || f.booked() != 0 {
			t.Fatalf("error = %q, %d booked; want %q and none", st.Error, f.booked(), want)
		}
	}
	f.rt.noNet = ""
	f.poll(1)
}

// An apply that worked but left the changes pending is held, not backed off.
func TestUnconvergedApplyEndsBackoff(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.rt.err, f.rt.stuck = nil, true
	f.now = f.now.Add(time.Minute)
	if st := f.poll(2); st.Sync != model.SyncOutOfSync || f.booked() != 0 || holds(f.c) != 1 {
		t.Fatalf("status = %+v, %d booked, %d held; want OutOfSync, 0, 1", st, f.booked(), holds(f.c))
	}
	f.now = f.now.Add(time.Hour)
	f.poll(2)
	// A manual sync that fails takes the hold away and books the wait.
	f.rt.err = errors.New(pullError)
	f.wantError(f.c.Reconcile(context.Background(), "web", true), "13:02:00")
	if f.booked() != 1 || holds(f.c) != 0 {
		t.Fatalf("%d booked, %d held; want 1, 0", f.booked(), holds(f.c))
	}
}

// An app without autoSync has no next try to tell of.
func TestFailedManualSyncWithoutAutoSync(t *testing.T) {
	f := newBackoff(t)
	f.c.mu.Lock()
	f.c.apps[0].AutoSync = false
	f.c.mu.Unlock()
	if st := f.c.Reconcile(context.Background(), "web", true); st.Error != "apply: "+pullError || f.booked() != 0 {
		t.Fatalf("error = %q, %d booked; want the plain error and none", st.Error, f.booked())
	}
}

// The content of a watched file is part of what was tried: a second edit of a file
// that is already pending is tried at once.
func TestWatchedFileEditIgnoresFailedApply(t *testing.T) {
	f := newBackoff(t)
	compose := secretCompose("busybox:1.38", "") + "    volumes: [\"./web.conf:/etc/web.conf:ro\"]\n"
	commitCompose(t, f.repo, compose)
	f.poll(1)
	app, _ := f.c.appFor("web")
	file := filepath.Join(f.c.git.CacheDir, f.c.git.CheckoutKey(app), "web.conf")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a")
	f.poll(2)
	f.poll(2)
	write("b")
	f.poll(3)
	f.poll(3)
}

// A container that crashes and starts changes what is pending at every check: to
// another set, or to nothing when it runs what git wants. Each set is tried once
// at once, and then they wait together.
func TestFlappingContainerIsBackedOff(t *testing.T) {
	for _, tc := range []struct {
		wants string // git's image; web runs 1.37
		flaps string
	}{{"busybox:1.38", "busybox:1.38"}, {"busybox:1.37", "busybox:1.37"}} {
		f := newBackoff(t)
		commitCompose(t, f.repo, "# again\n"+secretCompose(tc.wants, ""))
		f.rt.flaps = tc.flaps
		for range 20 {
			f.c.reconcile(context.Background(), "web", true, true)
			f.now = f.now.Add(30 * time.Second)
		}
		if f.rt.ups < 2 || f.rt.ups > 4 {
			t.Errorf("git wants %s: %d applies in 10 minutes, want 2 to 4", tc.wants, f.rt.ups)
		}
	}
}

// Other pending changes are tried at once, also during the wait: here the
// container is gone.
func TestOtherChangesIgnoreFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.poll(1)
	if err := f.rt.Runtime.Down(context.Background(), "web"); err != nil {
		t.Fatal(err)
	}
	f.wantError(f.poll(2), "12:02:00")
	f.poll(2)
}

// A pause while a pass waits: the paused app has no next try to tell of.
func TestPauseDuringWait(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	f.rt.onList = func() {
		if err := f.c.SetReconcilePaused("web", true); err != nil {
			t.Error(err)
		}
	}
	if st := f.poll(1); st.Error != "apply: "+pullError || f.booked() != 0 {
		t.Fatalf("error = %q, %d booked; want the plain error and none", st.Error, f.booked())
	}
}

// An app whose settings changed is tried at once.
func TestChangedAppIgnoresFailedApply(t *testing.T) {
	f := newBackoff(t)
	f.poll(1)
	cfg := secretSyncConfig("web", f.repo)
	cfg.Apps[0].AutoSync = true
	cfg.Apps[0].Interval = config.Duration(time.Hour)
	if _, err := f.c.ReloadBy("test", cfg, false); err != nil {
		t.Fatal(err)
	}
	if f.booked() != 0 {
		t.Error("a changed app keeps its failed apply")
	}
}
