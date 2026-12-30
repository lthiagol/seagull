package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

// fakeSocket serves b on a socket of the test's own.
func fakeSocket(t *testing.T, b server.Backend) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "acli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, sock, server.Handler(b)) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			return sock
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func appCmd(sock string, args ...string) (string, error) {
	var out bytes.Buffer
	err := appRun(append(args, "-socket", sock), &out)
	return out.String(), err
}

func exitOf(err error) int {
	var ee *exitErr
	if errors.As(err, &ee) {
		return ee.code
	}
	if err != nil {
		return 1
	}
	return 0
}

func TestAppCLIAddLsRm(t *testing.T) {
	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: "mock", Repo: "https://git/x.git", Ref: "main", Sync: model.SyncSynced}})
	fb.Drafts = []model.DraftInfo{{Name: "dr1"}}
	fb.Apps = append(fb.Apps, model.AppStatus{App: "dr1", Host: "mock"})
	sock := fakeSocket(t, fb)

	fb.AppCheck = &model.AppCheck{OK: true, Revision: "abc123", Services: []string{"api"},
		Notes: []string{"project api is already running on mock: adding adopts it"},
		Diff:  &model.Diff{Items: []model.DiffItem{{Service: "api", Type: model.DiffCreate, Reason: "no containers yet"}}}}
	out, err := appCmd(sock, "add", "api", "-repo", "file:///r", "-host", "mock", "-path", "docker-compose.yml")
	if err != nil || !strings.Contains(out, "abc123") || !strings.Contains(out, "  create api (no containers yet)\n") ||
		!strings.Contains(out, "note: project api is already running on mock: adding adopts it") || !strings.Contains(out, "added api (autoSync off)") {
		t.Fatalf("add: %q %v", out, err)
	}
	out, err = appCmd(sock, "ls")
	if err != nil || !strings.Contains(out, "https://git/x.git") || !strings.Contains(out, "api") || strings.Contains(out, "dr1") {
		t.Fatalf("ls: %q %v", out, err)
	}
	if _, err := appCmd(sock, "rm", "api"); exitOf(err) != 2 || !strings.Contains(err.Error(), "-yes") {
		t.Fatalf("rm without -yes: %v", err)
	}
	if out, err := appCmd(sock, "rm", "api", "-yes"); err != nil || !strings.Contains(out, "removed api") {
		t.Fatalf("rm: %q %v", out, err)
	}

	fb.AppCheck = &model.AppCheck{Problems: []string{"clash: port 8080"}}
	out, err = appCmd(sock, "add", "x", "-repo", "file:///r", "-host", "mock", "-path", "docker-compose.yml")
	if exitOf(err) != 1 || !strings.Contains(out, "problem: clash: port 8080") {
		t.Fatalf("refused add: %q %v", out, err)
	}
	if got := strings.Join(fb.AppCalls, ","); got != "check api,add api,rm api,check x" {
		t.Errorf("calls = %s", got)
	}
}

func TestAppCLIUsage(t *testing.T) {
	var out bytes.Buffer
	if err := appRun([]string{"add", "x", "-host", "h"}, &out); exitOf(err) != 2 {
		t.Errorf("add without -repo: %v", err)
	}
	if err := appRun(nil, &out); exitOf(err) != 2 {
		t.Errorf("no command: %v", err)
	}
	if err := appRun([]string{"sync"}, &out); exitOf(err) != 2 {
		t.Errorf("unknown command: %v", err)
	}
	if err := appRun([]string{"-h"}, &out); err != nil || !strings.Contains(out.String(), "usage: seagull app") {
		t.Errorf("-h: %q %v", out.String(), err)
	}
}

// TestAppAddNeedsPath: add without -path is a usage error, before any call.
func TestAppAddNeedsPath(t *testing.T) {
	var out bytes.Buffer
	err := appRun([]string{"add", "api", "-repo", "file:///r", "-host", "mock", "-socket", filepath.Join(t.TempDir(), "none.sock")}, &out)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "-path") {
		t.Fatalf("add without -path: %v (exit %d), want exit 2 naming -path", err, exitOf(err))
	}
}

// TestAppArgErrorsUsage: a wrong count or a missing required flag is a usage
// error (exit 2) that names the command's usage line and flags.
func TestAppArgErrorsUsage(t *testing.T) {
	var out bytes.Buffer
	err := appRun([]string{"add"}, &out)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "want NAME") || !strings.Contains(err.Error(), "usage: seagull app add") {
		t.Errorf("add without a name: %v (exit %d), want want NAME and the usage", err, exitOf(err))
	}
	err = appRun([]string{"add", "x"}, &out)
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "-repo, -host and -path are required") ||
		!strings.Contains(err.Error(), "usage: seagull app add NAME -repo URL") || !strings.Contains(err.Error(), "-repo string") {
		t.Errorf("add without -repo: %v (exit %d), want the required flags and the usage with its flags", err, exitOf(err))
	}
}

// TestPrintCheckDiffLines: the check's diff lines are the lower-case change
// type, the service, and the reason in parentheses when there is one.
func TestPrintCheckDiffLines(t *testing.T) {
	var buf bytes.Buffer
	printCheck(&buf, model.AppCheck{OK: true, Revision: "abc123", Services: []string{"api", "web"},
		Diff: &model.Diff{Items: []model.DiffItem{
			{Service: "api", Type: model.DiffCreate, Reason: "no containers yet"},
			{Service: "web", Type: model.DiffUpdate, Reason: "image changed"},
			{Service: "old", Type: model.DiffRemove},
		}}})
	want := "revision: abc123\nservices: api, web\n" +
		"  create api (no containers yet)\n" +
		"  update web (image changed)\n" +
		"  remove old\n"
	if got := buf.String(); got != want {
		t.Errorf("check output:\n%s\nwant:\n%s", got, want)
	}
}

func TestAppLsColumns(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	snap := client.Snapshot{
		GitInterval: "30m",
		Apps: []model.AppStatus{
			{App: "web", Host: "mock", Repo: "https://git/x.git", Ref: "main", Revision: "abcdef1234567",
				AutoSync: true, Interval: "15m", Sync: model.SyncSynced, Health: model.HealthHealthy, LastSync: now.Add(-12 * time.Second)},
			{App: "api", Host: "mock", Sync: model.SyncOutOfSync},
			{App: "dr1", Host: "mock"},
		},
		Drafts: []model.DraftInfo{{Name: "dr1"}},
	}
	var out bytes.Buffer
	if err := writeAppLs(&out, snap, now); err != nil {
		t.Fatal(err)
	}
	// INTERVAL is the app's own, "-" for one on the global interval.
	want := `NAME  HOST  REPO               REF   REV      AUTOSYNC  INTERVAL  SYNC       HEALTH   LAST SYNC
web   mock  https://git/x.git  main  abcdef1  on        15m       Synced     Healthy  12s ago
api   mock  -                  -     -        off       -         OutOfSync  -        never
`
	if out.String() != want {
		t.Errorf("ls =\n%s\nwant\n%s", out.String(), want)
	}
	// An older daemon reports no interval at all: that is not "none set".
	snap.GitInterval, snap.Apps[0].Interval = "", ""
	out.Reset()
	if err := writeAppLs(&out, snap, now); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), " ? "); got != 2 {
		t.Errorf("ls of an older daemon marks %d intervals unknown, want 2:\n%s", got, out.String())
	}
}

// TestAppLsPausedAutoSync: a paused app says so in the AUTOSYNC cell, whether
// its autoSync is on or off, so ls does not suggest it syncs.
func TestAppLsPausedAutoSync(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	snap := client.Snapshot{
		GitInterval: "30m",
		Apps: []model.AppStatus{
			{App: "web", Host: "mock", AutoSync: true, Paused: true, Sync: model.SyncSynced},
			{App: "api", Host: "mock", Paused: true, Sync: model.SyncSynced},
		},
	}
	var out bytes.Buffer
	if err := writeAppLs(&out, snap, now); err != nil {
		t.Fatal(err)
	}
	want := `NAME  HOST  REPO  REF  REV  AUTOSYNC      INTERVAL  SYNC    HEALTH  LAST SYNC
web   mock  -     -    -    on (paused)   -         Synced  -       never
api   mock  -     -    -    off (paused)  -         Synced  -       never
`
	if out.String() != want {
		t.Errorf("ls =\n%s\nwant\n%s", out.String(), want)
	}
}

func TestLastSyncAgo(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		age  time.Duration
		want string
	}{
		{12 * time.Second, "12s ago"},
		{3 * time.Minute, "3m ago"},
		{2*time.Hour + 30*time.Minute, "2h ago"},
	} {
		if got := lastSyncAgo(now.Add(-tt.age), now); got != tt.want {
			t.Errorf("lastSyncAgo(%v) = %q, want %q", tt.age, got, tt.want)
		}
	}
	if got := lastSyncAgo(time.Time{}, now); got != "never" {
		t.Errorf("zero time = %q, want never", got)
	}
	if got := shortSha("abcdef1234567"); got != "abcdef1" {
		t.Errorf("shortSha = %q", got)
	}
}

// TestAppCLISetSync: set sends the settings it names and says what it changed;
// sync prints the app's state and last event, and a failed sync exits 1.
func TestAppCLISetSync(t *testing.T) {
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync,
		Health: model.HealthHealthy, Revision: "13b390d0a1b2c3d"}})
	fb.AddEvent(model.Event{Time: time.Now(), App: "mockenv", Action: "sync", Summary: "applied 1 change"})
	sock := fakeSocket(t, &passBackend{Backend: fb})

	if out, err := appCmd(sock, "set", "mockenv", "-autosync", "on", "-interval", "30s"); err != nil || out != "mockenv: autoSync on, interval 30s\n" {
		t.Fatalf("set: %q %v", out, err)
	}
	if out, err := appCmd(sock, "set", "mockenv", "-autosync", "off"); err != nil || out != "mockenv: autoSync off\n" {
		t.Fatalf("set off: %q %v", out, err)
	}
	for _, args := range [][]string{{"set", "mockenv"}, {"set", "mockenv", "-autosync", "maybe"}} {
		if _, err := appCmd(sock, args...); exitOf(err) != 2 {
			t.Errorf("%v: exit %d, want 2 (%v)", args, exitOf(err), err)
		}
	}
	if got := strings.Join(fb.AppCalls, ","); got != "set mockenv autosync=true interval=30s,set mockenv autosync=false" {
		t.Errorf("calls = %s", got)
	}

	if out, err := appCmd(sock, "sync", "mockenv"); err != nil || out != "mockenv: Synced / Healthy at 13b390d\napplied 1 change\n" {
		t.Fatalf("sync: %q %v", out, err)
	}
	// A preview with a blocking clash refuses its sync: the status is Error and
	// the sync fails.
	fb.Previews = []model.PreviewInfo{{Name: "mockenv", App: "mockenv", Clashes: []model.DraftClash{{Blocking: true, Message: "port 8080 in use"}}}}
	out, err := appCmd(sock, "sync", "mockenv")
	if exitOf(err) != 1 || !strings.Contains(err.Error(), "port 8080 in use") || out != "mockenv: Error / Healthy, still running 13b390d\napplied 1 change\n" {
		t.Fatalf("failed sync: %q %v (exit %d)", out, err, exitOf(err))
	}
	if _, err := appCmd(sock, "sync", "ghost"); exitOf(err) != 1 {
		t.Errorf("sync of an unknown app: exit %d (%v), want 1", exitOf(err), err)
	}
}

// passBackend is a fake whose sync pass takes a few snapshots to end: after a
// Sync, the next inFlight snapshots of the app report its pass running, then
// the app shows final (or the fake's state) with a LastSync of now.
type passBackend struct {
	*fake.Backend
	inFlight int
	final    *model.AppStatus
	app      string
}

func (p *passBackend) Sync(ctx context.Context, app string) error {
	p.app = app
	return p.Backend.Sync(ctx, app)
}

func (p *passBackend) Snapshot(ctx context.Context) (client.Snapshot, error) {
	snap, err := p.Backend.Snapshot(ctx)
	a := appStatus(snap, p.app)
	if a == nil {
		return snap, err
	}
	if p.inFlight > 0 {
		p.inFlight--
		a.InFlight = true
		return snap, err
	}
	if p.final != nil {
		*a = *p.final
	}
	a.LastSync = time.Now()
	return snap, err
}

// pollClock runs the sync wait on a clock the test owns: each poll advances it
// by the poll interval. It returns the poll count.
func pollClock(t *testing.T) *int {
	t.Helper()
	now := time.Now()
	polls := 0
	saveNow, saveSleep := syncNow, syncSleep
	t.Cleanup(func() { syncNow, syncSleep = saveNow, saveSleep })
	syncNow = func() time.Time { return now }
	syncSleep = func(d time.Duration) {
		polls++
		now = now.Add(d)
	}
	return &polls
}

// TestAppSyncWaitsForPass: a sync waits while the app's pass is in flight and
// prints the state the pass ended in, not the one before it.
func TestAppSyncWaitsForPass(t *testing.T) {
	polls := pollClock(t)
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync, Health: model.HealthHealthy}})
	fb.AddEvent(model.Event{Time: time.Now(), App: "mockenv", Action: "sync", Summary: "applied 1 change"})
	pb := &passBackend{Backend: fb, inFlight: 2, final: &model.AppStatus{App: "mockenv", Host: "mock",
		Sync: model.SyncSynced, Health: model.HealthHealthy, Revision: "13b390d0a1b2c3d"}}
	out, err := appCmd(fakeSocket(t, pb), "sync", "mockenv")
	if err != nil || out != "mockenv: Synced / Healthy at 13b390d\napplied 1 change\n" || *polls != 2 {
		t.Fatalf("sync: %q %v (%d polls, want 2)", out, err, *polls)
	}
}

// TestAppSyncPausedNeverSyncs: a paused app runs nothing, so the sync is not
// sent and the command exits 1 saying so.
func TestAppSyncPausedNeverSyncs(t *testing.T) {
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync}})
	fb.Paused["mockenv"] = true
	out, err := appCmd(fakeSocket(t, fb), "sync", "mockenv")
	if exitOf(err) != 1 || err.Error() != "mockenv is paused: nothing synced (resume it first)" || out != "" || fb.Syncs != 0 {
		t.Fatalf("paused sync: %q %v (exit %d), syncs %d", out, err, exitOf(err), fb.Syncs)
	}
}

// TestAppSyncErrorAfterQuietSync: a sync that returns nil but ends in error
// prints the state and its last event, and exits 1 with the app's error.
func TestAppSyncErrorAfterQuietSync(t *testing.T) {
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync, Health: model.HealthDegraded}})
	fb.AddEvent(model.Event{Time: time.Now(), App: "mockenv", Action: "sync", Summary: "sync failed"})
	pb := &passBackend{Backend: fb, final: &model.AppStatus{App: "mockenv", Host: "mock",
		Sync: model.SyncError, Health: model.HealthDegraded, Error: "compose up exited 1"}}
	out, err := appCmd(fakeSocket(t, pb), "sync", "mockenv")
	if exitOf(err) != 1 || err.Error() != "compose up exited 1" || out != "mockenv: Error / Degraded\nsync failed\n" {
		t.Fatalf("error sync: %q %v (exit %d)", out, err, exitOf(err))
	}
}

// TestAppSyncTimeout: a pass still running at -timeout exits 1 after polling
// until the deadline (2s at 500ms: four polls).
func TestAppSyncTimeout(t *testing.T) {
	polls := pollClock(t)
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync}})
	pb := &passBackend{Backend: fb, inFlight: 1 << 30}
	out, err := appCmd(fakeSocket(t, pb), "sync", "mockenv", "-timeout", "2s")
	if exitOf(err) != 1 || err.Error() != "still syncing after 2s" || out != "" || *polls != 4 {
		t.Fatalf("timeout: %q %v (exit %d), %d polls, want 4", out, err, exitOf(err), *polls)
	}
}

// TestAppSyncWaitsForALongPull: without -timeout, a sync waits for a pass that
// applies for 30 minutes and for its own behind it.
func TestAppSyncWaitsForALongPull(t *testing.T) {
	polls := pollClock(t)
	every := syncPollEvery
	t.Cleanup(func() { syncPollEvery = every })
	syncPollEvery = time.Minute
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync}})
	pb := &passBackend{Backend: fb, inFlight: 59, final: &model.AppStatus{App: "mockenv", Host: "mock",
		Sync: model.SyncSynced, Health: model.HealthHealthy}}
	out, err := appCmd(fakeSocket(t, pb), "sync", "mockenv")
	if err != nil || out != "mockenv: Synced / Healthy\n" || *polls != 59 {
		t.Fatalf("sync: %q %v (%d polls, want 59)", out, err, *polls)
	}
}

// pauseOnSync pauses the app as its sync is sent: the controller then drops
// the sync and no pass runs.
type pauseOnSync struct{ *fake.Backend }

func (p pauseOnSync) Sync(ctx context.Context, app string) error {
	err := p.Backend.Sync(ctx, app)
	p.Backend.Paused[app] = true
	return err
}

// TestAppSyncPausedWhileWaiting: a pause that lands after the pre-check ends
// the wait at once with the paused error, not a timeout.
func TestAppSyncPausedWhileWaiting(t *testing.T) {
	polls := pollClock(t)
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync}})
	out, err := appCmd(fakeSocket(t, pauseOnSync{fb}), "sync", "mockenv")
	if exitOf(err) != 1 || err.Error() != "mockenv is paused: nothing synced (resume it first)" || out != "" || *polls != 0 {
		t.Fatalf("paused while waiting: %q %v (exit %d), %d polls", out, err, exitOf(err), *polls)
	}
}

// slowSync is a fake whose sync runs until release is closed. running gets the
// context the daemon runs it with.
type slowSync struct {
	*fake.Backend
	running chan context.Context
	release chan struct{}
}

func (s slowSync) Sync(ctx context.Context, app string) error {
	s.running <- ctx
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return ctx.Err()
}

// TestAppSyncTimeoutEndsTheWait: -timeout also ends the wait for a sync that
// has not answered yet, and the daemon goes on with the sync.
func TestAppSyncTimeoutEndsTheWait(t *testing.T) {
	fb := fake.New(nil, []model.AppStatus{{App: "mockenv", Host: "mock", Sync: model.SyncOutOfSync}})
	sb := slowSync{Backend: fb, running: make(chan context.Context, 1), release: make(chan struct{})}
	sock := fakeSocket(t, sb)
	// Frees the sync if the command waits for it: the test then fails, and
	// does not hang.
	free := time.AfterFunc(5*time.Second, func() { close(sb.release) })
	out, err := appCmd(sock, "sync", "mockenv", "-timeout", "100ms")
	if !free.Stop() {
		t.Fatal("the command waited for the sync to end")
	}
	defer close(sb.release)
	if exitOf(err) != 1 || err.Error() != "still syncing after 100ms" || out != "" {
		t.Fatalf("timeout: %q %v (exit %d)", out, err, exitOf(err))
	}
	select {
	case ctx := <-sb.running:
		if ctx.Err() != nil {
			t.Errorf("the daemon's sync was stopped: %v", ctx.Err())
		}
	default:
		t.Error("the sync was never sent")
	}
}

// TestAppSyncTimeoutMustBePositive: with no time to wait the sync might not be
// sent, so that is a usage error.
func TestAppSyncTimeoutMustBePositive(t *testing.T) {
	_, err := appCmd("none.sock", "sync", "mockenv", "-timeout", "0")
	if exitOf(err) != 2 || !strings.Contains(err.Error(), "-timeout must be more than 0") {
		t.Errorf("-timeout 0: %v (exit %d), want exit 2", err, exitOf(err))
	}
}

// lateApp is a fake whose app has no status until missing snapshots after the
// first were read, as an app just added has none until its first pass ends.
type lateApp struct {
	*fake.Backend
	reads, missing int
}

func (l *lateApp) HasApp(context.Context, string) (bool, error) { return true, nil }

func (l *lateApp) Snapshot(ctx context.Context) (client.Snapshot, error) {
	snap, err := l.Backend.Snapshot(ctx)
	if l.reads++; l.reads <= 1+l.missing {
		snap.Apps = nil
	}
	return snap, err
}

// TestAppSyncWaitsForFirstStatus: after an accepted sync a missing status means
// "not yet": the command waits for it, up to the timeout.
func TestAppSyncWaitsForFirstStatus(t *testing.T) {
	polls := pollClock(t)
	app := model.AppStatus{App: "web", Host: "mock", Sync: model.SyncSynced, Health: model.HealthHealthy, LastSync: time.Now().Add(time.Hour)}
	out, err := appCmd(fakeSocket(t, &lateApp{Backend: fake.New(nil, []model.AppStatus{app}), missing: 2}), "sync", "web")
	if err != nil || out != "web: Synced / Healthy\n" || *polls != 2 {
		t.Errorf("sync: %q %v, %d polls, want the state after 2", out, err, *polls)
	}
	*polls = 0
	out, err = appCmd(fakeSocket(t, &lateApp{Backend: fake.New(nil, nil), missing: 1 << 30}), "sync", "web", "-timeout", "2s")
	if exitOf(err) != 1 || err.Error() != "still syncing after 2s" || out != "" || *polls != 4 {
		t.Errorf("no status at all: %q %v, %d polls, want 4", out, err, *polls)
	}
}

// TestAppSyncUnknownFailsAtOnce: a name the daemon does not know is refused
// with no wait, and so is an app removed while its sync is awaited.
func TestAppSyncUnknownFailsAtOnce(t *testing.T) {
	polls := pollClock(t)
	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: "mock"}})
	if _, err := appCmd(fakeSocket(t, fb), "sync", "ghost"); exitOf(err) != 1 || !strings.Contains(err.Error(), `unknown app "ghost"`) || *polls != 0 {
		t.Errorf("unknown app: %v, %d polls", err, *polls)
	}
	if _, err := appCmd(fakeSocket(t, removeOnSync{fb}), "sync", "web"); exitOf(err) != 1 || err.Error() != "no app named web" || *polls != 0 {
		t.Errorf("removed app: %v, %d polls", err, *polls)
	}
}

// removeOnSync removes the app as its sync is sent.
type removeOnSync struct{ *fake.Backend }

func (r removeOnSync) Sync(ctx context.Context, app string) error {
	return r.Backend.RemoveApp(ctx, app, app)
}

// TestAppSyncTimeoutIsNotOverslept: the last wait between polls ends at the
// deadline, not a poll interval after it.
func TestAppSyncTimeoutIsNotOverslept(t *testing.T) {
	polls := pollClock(t)
	start := syncNow()
	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: "mock"}})
	_, err := appCmd(fakeSocket(t, &passBackend{Backend: fb, inFlight: 1 << 30}), "sync", "web", "-timeout", "1200ms")
	if waited := syncNow().Sub(start); exitOf(err) != 1 || waited != 1200*time.Millisecond || *polls != 3 {
		t.Errorf("%v after %v and %d polls, want 1.2s and 3", err, waited, *polls)
	}
}

// briefApp is a fake whose app has a status in the second poll only: it was
// added, seen, and removed while its sync was awaited.
type briefApp struct {
	*fake.Backend
	reads int
}

func (b *briefApp) HasApp(context.Context, string) (bool, error) { return true, nil }

func (b *briefApp) Snapshot(ctx context.Context) (client.Snapshot, error) {
	snap, err := b.Backend.Snapshot(ctx)
	if b.reads++; b.reads != 3 { // the first read is the one before the sync
		snap.Apps = nil
	}
	return snap, err
}

// TestAppSyncRemovedAfterFirstStatus: an app that showed up during the wait and
// is gone again was removed: the command ends, and does not wait for it.
func TestAppSyncRemovedAfterFirstStatus(t *testing.T) {
	polls := pollClock(t)
	fb := fake.New(nil, []model.AppStatus{{App: "web", Host: "mock"}})
	_, err := appCmd(fakeSocket(t, &briefApp{Backend: fb}), "sync", "web", "-timeout", "5s")
	if exitOf(err) != 1 || err.Error() != "no app named web" || *polls != 2 {
		t.Errorf("sync: %v after %d polls, want no app after 2", err, *polls)
	}
}
