package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/app"
	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/client/local"
	"github.com/lthiagol/seagull/internal/config"
	"github.com/lthiagol/seagull/internal/model"
)

func newFake() *fake.Backend {
	b := fake.New(
		[]model.HostPill{{Name: "h1", Transport: "mem"}, {Name: "h2", Transport: "mem"}},
		[]model.AppStatus{
			{App: "blog", Host: "h1", Sync: model.SyncOutOfSync},
			{App: "shop", Host: "h2", Sync: model.SyncSynced},
		})
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b.AddEvent(model.Event{Time: t0, App: "blog", Action: "check"})
	b.AddEvent(model.Event{Time: t0.Add(time.Minute), App: "shop", Action: "sync"})
	b.AddEvent(model.Event{Time: t0.Add(2 * time.Minute), App: "blog", Action: "sync"})
	b.OrphanItems = []model.Orphan{{Host: "h1", Kind: "volume", Name: "old_data", Project: "old"}}
	b.OrphansIncomplete = true
	b.LogLines = map[string][]model.LogLine{"blog-web-1": {{Stream: "stdout", Text: "a"}, {Stream: "stderr", Text: "b"}}}
	b.ComposeViews = map[string]model.ComposeView{"blog": {Path: "c.yml", Raw: "r", Rendered: "x",
		Marks: []model.ComposeMark{{Line: 2, Service: "web", Field: "image"}}}}
	return b
}

// call runs one request through the handler and returns the code and body.
func call(t *testing.T, h http.Handler, method, target, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func errText(t *testing.T, body string) string {
	t.Helper()
	var e ErrorResponse
	if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error == "" {
		t.Fatalf("body %q is not an error object", body)
	}
	return e.Error
}

func TestReadEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)

	code, body := call(t, h, "GET", "/v1/snapshot", "")
	var snap client.Snapshot
	if code != 200 || json.Unmarshal([]byte(body), &snap) != nil || len(snap.Apps) != 2 || len(snap.Hosts) != 2 || snap.EventTotal != 3 {
		t.Fatalf("snapshot: %d %s", code, body)
	}

	code, body = call(t, h, "GET", "/v1/events?app=blog&limit=1", "")
	var evs EventsResponse
	if code != 200 || json.Unmarshal([]byte(body), &evs) != nil || evs.Total != 2 || len(evs.Events) != 1 || evs.Events[0].Action != "sync" {
		t.Fatalf("events app/limit: %d %s", code, body)
	}
	// An old client's before= is ignored, not refused.
	code, body = call(t, h, "GET", "/v1/events?host=h2&before=yesterday", "")
	if code != 200 || json.Unmarshal([]byte(body), &evs) != nil || evs.Total != 1 || evs.Events[0].App != "shop" {
		t.Fatalf("events host: %d %s", code, body)
	}

	code, body = call(t, h, "GET", "/v1/orphans", "")
	var orph OrphansResponse
	if code != 200 || json.Unmarshal([]byte(body), &orph) != nil || len(orph.Orphans) != 1 || !orph.Incomplete {
		t.Fatalf("orphans: %d %s", code, body)
	}

	code, body = call(t, h, "GET", "/v1/logs?app=blog&container=blog-web-1&tail=1", "")
	var lines []model.LogLine
	if code != 200 || json.Unmarshal([]byte(body), &lines) != nil || len(lines) != 1 || lines[0].Text != "b" {
		t.Fatalf("logs: %d %s", code, body)
	}

	code, body = call(t, h, "GET", "/v1/apps/blog/compose", "")
	var cv model.ComposeView
	if code != 200 || json.Unmarshal([]byte(body), &cv) != nil || cv.Raw != "r" || len(cv.Marks) != 1 || cv.Marks[0].Line != 2 {
		t.Fatalf("compose: %d %s", code, body)
	}
}

func TestCommandEndpoints(t *testing.T) {
	b := newFake()
	h := Handler(b)
	for _, tc := range []struct{ path, body string }{
		{"/v1/apps/blog/sync", ""},
		{"/v1/apps/blog/refresh", ""},
		{"/v1/apps/blog/lifecycle", `{"action":"stop"}`},
		{"/v1/apps/shop/paused", `{"paused":true}`},
	} {
		if code, body := call(t, h, "POST", tc.path, tc.body); code != http.StatusNoContent {
			t.Errorf("%s: %d %s", tc.path, code, body)
		}
	}
	snap, _ := b.Snapshot(context.Background())
	if b.Syncs != 1 || b.Refreshes != 1 || len(b.LifecycleCalls) != 1 || b.LifecycleCalls[0] != "blog:stop" || !snap.Apps[1].Paused {
		t.Fatalf("commands not applied: syncs %d refreshes %d lifecycle %v shop paused %v",
			b.Syncs, b.Refreshes, b.LifecycleCalls, snap.Apps[1].Paused)
	}
}

func TestErrorMapping(t *testing.T) {
	b := newFake()
	h := Handler(b)
	for _, tc := range []struct {
		method, target, body string
		code                 int
		want                 string
	}{
		{"GET", "/v1/nope", "", 404, "no such endpoint"},
		{"DELETE", "/v1/snapshot", "", 405, ""},
		{"GET", "/v1/events?limit=x", "", 400, "bad limit"},
		{"GET", "/v1/logs?app=blog", "", 400, "missing container"},
		{"GET", "/v1/logs?app=blog&container=c&tail=-x", "", 400, "bad tail"},
		{"GET", "/v1/logs?app=ghost&container=c", "", 404, "unknown app"},
		{"POST", "/v1/apps/ghost/sync", "", 404, "unknown app"},
		{"GET", "/v1/apps/ghost/compose", "", 404, "unknown app"},
		{"POST", "/v1/apps/blog/compose", "", 405, ""},
		{"GET", "/v1/apps/shop/compose", "", 500, "unknown app"},
		{"POST", "/v1/apps/blog/lifecycle", `{"action":"explode"}`, 400, "unknown lifecycle action"},
		{"POST", "/v1/apps/blog/lifecycle", `{`, 400, "bad JSON"},
		{"POST", "/v1/apps/blog/paused", `[]`, 400, "bad JSON"},
	} {
		code, body := call(t, h, tc.method, tc.target, tc.body)
		if code != tc.code {
			t.Errorf("%s %s: code %d, want %d (%s)", tc.method, tc.target, code, tc.code, body)
			continue
		}
		if tc.want != "" && !strings.Contains(errText(t, body), tc.want) {
			t.Errorf("%s %s: error %q, want it to contain %q", tc.method, tc.target, body, tc.want)
		}
	}

	// A backend failure is a 500 carrying the backend's text.
	b.Err = errors.New("compose up failed")
	for _, target := range []string{"/v1/apps/blog/sync"} {
		code, body := call(t, h, "POST", target, "")
		if code != 500 || errText(t, body) != "compose up failed" {
			t.Errorf("%s: %d %s, want 500 compose up failed", target, code, body)
		}
	}
	code, body := call(t, h, "GET", "/v1/orphans", "")
	if code != 500 || errText(t, body) != "compose up failed" {
		t.Errorf("orphans: %d %s", code, body)
	}
}

func TestBodyLimit(t *testing.T) {
	h := Handler(newFake())
	big := `{"action":"stop","pad":"` + strings.Repeat("x", MaxBody) + `"}`
	for _, path := range []string{"/v1/apps/blog/lifecycle", "/v1/apps/blog/paused", "/v1/apps/blog/sync", "/v1/apps/blog/refresh"} {
		if code, body := call(t, h, "POST", path, big); code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %d %s, want 413", path, code, body)
		}
	}
}

// TestWatchStream: the SSE stream sends a change event per signal and
// heartbeat comments.
func TestWatchStream(t *testing.T) {
	old := Heartbeat
	Heartbeat = 20 * time.Millisecond
	defer func() { Heartbeat = old }()
	b := newFake()
	srv := httptest.NewServer(Handler(b))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/v1/watch")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Scan() // ": connected"
	b.Changed()
	var change, beat bool
	deadline := time.After(5 * time.Second)
	lines := make(chan string)
	go func() {
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	for !change || !beat {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			change = change || l == "event: change"
			beat = beat || l == ": heartbeat"
		case <-deadline:
			t.Fatalf("change %v heartbeat %v", change, beat)
		}
	}
}

// countingWatch counts live Watch subscriptions.
type countingWatch struct {
	*fake.Backend
	live atomic.Int32
}

func (c *countingWatch) Watch(ctx context.Context) (<-chan struct{}, error) {
	ch, err := c.Backend.Watch(ctx)
	if err == nil {
		c.live.Add(1)
		go func() { <-ctx.Done(); c.live.Add(-1) }()
	}
	return ch, err
}

// TestWatchClientGone: when the client drops a watch stream, the handler
// releases its backend subscription, and Serve still shuts down promptly.
func TestWatchClientGone(t *testing.T) {
	b := &countingWatch{Backend: newFake()}
	path := filepath.Join(sockDir(t), "o.sock")
	sctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(sctx, path, Handler(b)) }()
	waitSocket(t, path)
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}

	waitLive := func(want int32) {
		t.Helper()
		for i := 0; i < 500; i++ {
			if b.live.Load() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("live watches %d, want %d", b.live.Load(), want)
	}
	open := func() context.CancelFunc {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://seagull/v1/watch", nil)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return cancel
	}
	cancel := open()
	waitLive(1)
	cancel()
	waitLive(0)

	open() // left open: shutdown must still end it
	waitLive(1)
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return with a watch open")
	}
	waitLive(0)
}

// sockDir is a short temp dir (unix socket paths are limited to ~104 bytes).
func sockDir(t *testing.T) string {
	d, err := os.MkdirTemp("", "orc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestListenPermsAndStaleSocket(t *testing.T) {
	path := filepath.Join(sockDir(t), "run", "seagull.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, path, Handler(newFake())) }()
	waitSocket(t, path)

	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode %o, want %o", p, got, want)
		}
	}
	// A second server refuses while the first answers.
	if _, err := Listen(path, 0o600); err == nil || !strings.Contains(err.Error(), "another seagull serve holds "+path+".lock") {
		t.Fatalf("second Listen on a live socket: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("socket left after shutdown: %v", err)
	}

	// A dead socket (nothing listening) is replaced.
	deadSocket(t, path)
	ln, err := Listen(path, 0o600)
	if err != nil {
		t.Fatalf("Listen over a stale socket: %v", err)
	}
	ln.Close()
}

// deadSocket leaves a socket file at path that nothing listens on.
func deadSocket(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
}

// TestListenRefusesNonSocket: a regular file, a symlink or a dir at the path
// is refused and left in place.
func TestListenRefusesNonSocket(t *testing.T) {
	d := sockDir(t)
	file := filepath.Join(d, "notes.txt")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A symlink to a dead socket: dial would fail and the old code removed it.
	target := filepath.Join(d, "dead.sock")
	deadSocket(t, target)
	link := filepath.Join(d, "link.sock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(d, "adir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, link, dir} {
		before, _ := os.Lstat(p)
		_, err := Listen(p, 0o600)
		if err == nil || !strings.Contains(err.Error(), "not a socket") || !strings.Contains(err.Error(), p) {
			t.Errorf("Listen(%s): %v", p, err)
		}
		after, err := os.Lstat(p)
		if err != nil || after.Mode() != before.Mode() {
			t.Errorf("%s changed: %v", p, err)
		}
	}
	if b, _ := os.ReadFile(file); string(b) != "keep" {
		t.Errorf("file content %q", b)
	}
}

// TestListenExistingDir: an existing parent dir is never chmodded; a group-
// or world-writable one is refused.
func TestListenExistingDir(t *testing.T) {
	d := sockDir(t)
	if err := os.Chmod(d, 0o750); err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(filepath.Join(d, "o.sock"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o750 {
		t.Errorf("existing dir mode changed to %o", fi.Mode().Perm())
	}
	if ents, _ := os.ReadDir(d); len(ents) != 1 {
		t.Errorf("temp bind dir left behind: %v", ents)
	}
	for _, m := range []os.FileMode{0o770, 0o777, 0o1777} {
		if err := os.Chmod(d, m); err != nil {
			t.Fatal(err)
		}
		if _, err := Listen(filepath.Join(d, "p.sock"), 0o600); err == nil || !strings.Contains(err.Error(), "writable") {
			t.Errorf("dir mode %o: %v", m, err)
		}
		if fi, _ := os.Stat(d); fi.Mode()&(os.ModePerm|os.ModeSticky) != m&(os.ModePerm|os.ModeSticky) {
			t.Errorf("dir mode %o changed to %o", m, fi.Mode())
		}
	}
	os.Chmod(d, 0o700)
	// A parent that is a file is refused.
	f := filepath.Join(d, "f")
	os.WriteFile(f, nil, 0o600)
	if _, err := Listen(filepath.Join(f, "o.sock"), 0o600); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("file parent: %v", err)
	}
}

// TestListenUmask: the socket is 0600 even under a permissive umask (it is
// bound in a private dir and renamed into place).
func TestListenUmask(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	path := filepath.Join(sockDir(t), "new", "o.sock")
	ln, err := Listen(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %o", p, fi.Mode(), err, want)
		}
	}
}

// TestListenMode: the socket gets the mode asked for, 0660 for a group that
// may attach, under a permissive umask too (the chmod is on the temp path,
// before the rename).
func TestListenMode(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	for _, mode := range []os.FileMode{0o600, 0o660} {
		path := filepath.Join(sockDir(t), "m.sock")
		ln, err := Listen(path, mode)
		if err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("mode %o: socket %v %v", mode, fi.Mode(), err)
		}
		ln.Close()
	}
}

// TestListenSymlinkedParent: a symlinked parent is resolved; the target is
// checked and the socket is bound there.
func TestListenSymlinkedParent(t *testing.T) {
	d := sockDir(t)
	real := filepath.Join(d, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(filepath.Join(link, "o.sock"), 0o600)
	if err != nil {
		t.Fatalf("symlinked parent: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(real, "o.sock")); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Errorf("socket not in target dir: %v", err)
	}
	if ln.Addr().String() == "" || !strings.HasPrefix(ln.Addr().String(), real+"/") {
		t.Errorf("bound at %q, want under %s", ln.Addr(), real)
	}
	ln.Close()
	// A symlink to a world-writable dir is refused.
	open := filepath.Join(d, "open")
	os.Mkdir(open, 0o700)
	os.Chmod(open, 0o777)
	olink := filepath.Join(d, "olink")
	os.Symlink(open, olink)
	if _, err := Listen(filepath.Join(olink, "o.sock"), 0o600); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Errorf("symlink to 0777 dir: %v", err)
	}
}

// TestListenPathTooLong: a path that (or whose temp bind path) does not fit
// sun_path gets a plain error naming the user's path.
func TestListenPathTooLong(t *testing.T) {
	d := sockDir(t)
	limit := len(syscall.RawSockaddrUnix{}.Path)
	// long/o.sock fits (< limit) but long/.oXXXXXX/s does not.
	long := filepath.Join(d, strings.Repeat("a", limit-len("/o.sock")-1-len(d)-1))
	fits := filepath.Join(long, "o.sock")
	if len(fits) >= limit {
		t.Fatalf("test path %d bytes", len(fits))
	}
	for _, p := range []string{fits, filepath.Join(long, "o-much-longer.sock")} {
		_, err := Listen(p, 0o600)
		if err == nil || !strings.Contains(err.Error(), "socket path too long") || !strings.Contains(err.Error(), p) {
			t.Errorf("Listen(%d bytes): %v", len(p), err)
		}
	}
}

// TestListenConcurrent: of two concurrent Listen calls on one path, exactly
// one wins and the other refuses.
func TestListenConcurrent(t *testing.T) {
	for i := 0; i < 20; i++ {
		path := filepath.Join(sockDir(t), "o.sock")
		start := make(chan struct{})
		type res struct {
			ln  net.Listener
			err error
		}
		out := make(chan res, 2)
		for j := 0; j < 2; j++ {
			go func() {
				<-start
				ln, err := Listen(path, 0o600)
				out <- res{ln, err}
			}()
		}
		close(start)
		a, b := <-out, <-out
		if (a.err == nil) == (b.err == nil) {
			t.Fatalf("round %d: errs %v / %v, want exactly one success", i, a.err, b.err)
		}
		win, lose := a, b
		if a.err != nil {
			win, lose = b, a
		}
		if !strings.Contains(lose.err.Error(), "another seagull serve") {
			t.Errorf("loser: %v", lose.err)
		}
		if c, err := net.Dial("unix", path); err != nil {
			t.Errorf("winner unreachable: %v", err)
		} else {
			c.Close()
		}
		win.ln.Close()
	}
}

func waitSocket(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("socket %s never answered", path)
}

// TestSnapshotCarriesNotifyNames: the channel names the setup checklist reads
// survive the trip over the socket API.
func TestSnapshotCarriesNotifyNames(t *testing.T) {
	b := newFake()
	b.Notify = []string{"ntfy"}
	code, body := call(t, Handler(b), http.MethodGet, "/v1/snapshot", "")
	var snap client.Snapshot
	if code != http.StatusOK || json.Unmarshal([]byte(body), &snap) != nil || len(snap.Notify) != 1 || snap.Notify[0] != "ntfy" {
		t.Fatalf("snapshot notify: %d %s", code, body)
	}
}

// TestSnapshotStampsAPIAndVersion: the snapshot says which API generation and
// seagull version serves it, so a multi-daemon client can refuse a mismatch.
func TestSnapshotStampsAPIAndVersion(t *testing.T) {
	old := Version
	Version = "v9.9.9-test"
	defer func() { Version = old }()
	code, body := call(t, Handler(newFake()), http.MethodGet, "/v1/snapshot", "")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	var snap client.Snapshot
	if err := json.Unmarshal([]byte(body), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.API != client.APIVersion || snap.Version != "v9.9.9-test" {
		t.Errorf("api=%d version=%q, want %d and the stamped version", snap.API, snap.Version, client.APIVersion)
	}
}

// TestEnvValuesStayOffTheWire: a secret env value never leaves the controller
// on the snapshot, the events or the watch stream. The snapshot leaves the env
// out; the events keep the changed keys.
func TestEnvValuesStayOffTheWire(t *testing.T) {
	const secret = "s3cr3t-7f2c9e1a"
	base := t.TempDir()
	cfg := &config.Config{
		Drafts: config.Drafts{Dir: filepath.Join(base, "drafts")},
		Hosts:  []config.Host{{Name: "mock", Runtime: "mem"}},
	}
	ctrl, err := app.New(cfg, filepath.Join(base, "repos"))
	if err != nil {
		t.Fatal(err)
	}
	ctrl.Store.Set(&model.AppStatus{App: "blog", Host: "mock", Sync: model.SyncOutOfSync,
		Desired: &model.ComposeProject{Services: map[string]model.Service{
			"web": {Image: "busybox", Env: map[string]string{"GREETING": secret}},
		}},
		Live: []model.Container{{Name: "blog-web-1", Service: "web", Env: map[string]string{"GREETING": secret}}},
	})
	ctrl.Store.AppendEvent(model.Event{Time: time.Now(), App: "blog", Action: "sync", Result: string(model.SyncOutOfSync),
		Summary: "applied 1 change(s)", Changes: []model.EventChange{{Service: "web", FieldChange: model.FieldChange{Field: "env", Keys: []string{"GREETING"}}}}})
	h := Handler(local.New(ctrl))

	for _, target := range []string{"/v1/snapshot", "/v1/events"} {
		code, body := call(t, h, http.MethodGet, target, "")
		if code != http.StatusOK || strings.Contains(body, secret) {
			t.Errorf("GET %s = %d, body leaks the secret: %s", target, code, body)
		}
		if target == "/v1/snapshot" && strings.Contains(body, "GREETING") {
			t.Errorf("GET %s = %s, want the env left out", target, body)
		}
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/watch", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// The stream says ": connected" once it subscribes; then a change is sent.
	var wire strings.Builder
	sc := bufio.NewScanner(resp.Body)
	connected := false
	for sc.Scan() {
		line := sc.Text()
		wire.WriteString(line + "\n")
		if !connected {
			if strings.HasPrefix(line, ": connected") {
				connected = true
				ctrl.Store.Notify()
			}
			continue
		}
		if line == "event: change" {
			break
		}
	}
	if !connected || strings.Contains(wire.String(), secret) {
		t.Errorf("watch: connected %v, stream %q", connected, wire.String())
	}
}

// TestSnapshotCarriesConfigAppCount: the config app count reaches a client over
// the socket API, where the setup checklist reads it.
func TestSnapshotCarriesConfigAppCount(t *testing.T) {
	b := newFake()
	one := 1
	b.ConfigApps = &one
	code, body := call(t, Handler(b), http.MethodGet, "/v1/snapshot", "")
	var snap client.Snapshot
	if code != http.StatusOK || json.Unmarshal([]byte(body), &snap) != nil || snap.ConfigApps == nil || *snap.ConfigApps != 1 {
		t.Fatalf("snapshot configApps: %d %s", code, body)
	}
}

// TestInventoryEndpoint: a host's inventory is served as JSON; a missing host
// is 400, an unknown one 404, a runtime that cannot list its host 501.
func TestInventoryEndpoint(t *testing.T) {
	b := newFake()
	b.Inventories = map[string]model.HostInventory{"h1": {Host: "h1",
		Containers: []model.InvContainer{{Name: "blog-web-1", Owner: model.OwnerApp, OwnerName: "blog", Networks: []string{"blog_default"}}}}}
	h := Handler(b)

	code, body := call(t, h, "GET", "/v1/inventory?host=h1", "")
	var inv model.HostInventory
	if code != 200 || json.Unmarshal([]byte(body), &inv) != nil || inv.Host != "h1" ||
		len(inv.Containers) != 1 || inv.Containers[0].Owner != model.OwnerApp || inv.Containers[0].OwnerName != "blog" {
		t.Fatalf("inventory: %d %s", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/inventory", ""); code != 400 || !strings.Contains(errText(t, body), "missing host") {
		t.Errorf("no host: %d %s, want 400", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/inventory?host=nowhere", ""); code != 404 || !strings.Contains(errText(t, body), "no such host") {
		t.Errorf("unknown host: %d %s, want 404", code, body)
	}
	b.InventoryErr = model.ErrInventoryUnsupported
	if code, body := call(t, h, "GET", "/v1/inventory?host=h1", ""); code != 501 {
		t.Errorf("runtime without inventory: %d %s, want 501", code, body)
	}
}

// TestHostContainerEndpoints: a container's logs (tail as /v1/logs reads it)
// and one stats sample are served by ID; a stopped container is 409, a missing
// one 404, a bad id 400 and a bad tail 400. A host name with a slash is one
// path segment.
func TestHostContainerEndpoints(t *testing.T) {
	b := newFake()
	b.HostLogs = map[string][]model.LogLine{
		"abc123": {{Stream: "stdout", Text: "one"}, {Stream: "stdout", Text: "two"}, {Stream: "stderr", Text: "three"}},
		"stop1":  nil,
	}
	b.HostStats = map[string]model.ContainerStats{"abc123": {CPUPercent: 2.5, MemUsage: 1024, MemLimit: 4096, MemPercent: 25}}
	h := Handler(b)

	code, body := call(t, h, "GET", "/v1/hosts/h1/containers/abc123/logs?tail=2", "")
	var lines []model.LogLine
	if code != 200 || json.Unmarshal([]byte(body), &lines) != nil || len(lines) != 2 || lines[1].Text != "three" {
		t.Errorf("logs tail 2: %d %s, want the newest two", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/abc123/logs", ""); code != 200 || strings.Count(body, `"text"`) != 3 {
		t.Errorf("logs without tail: %d %s, want all three", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/abc123/logs?tail=x", ""); code != 400 || !strings.Contains(errText(t, body), "bad tail") {
		t.Errorf("bad tail: %d %s, want 400", code, body)
	}
	code, body = call(t, h, "GET", "/v1/hosts/h1/containers/abc123/stats", "")
	var st model.ContainerStats
	if code != 200 || json.Unmarshal([]byte(body), &st) != nil || st.CPUPercent != 2.5 || st.MemUsage != 1024 {
		t.Errorf("stats: %d %s, want the sample", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/stop1/stats", ""); code != 409 || !strings.Contains(errText(t, body), "not running") {
		t.Errorf("stopped: %d %s, want 409", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/nope/logs", ""); code != 404 || !strings.Contains(errText(t, body), "no such container") {
		t.Errorf("missing container: %d %s, want 404", code, body)
	}
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/nope/stats", ""); code != 404 {
		t.Errorf("missing container stats: %d %s, want 404", code, body)
	}
	if code, _ := call(t, h, "GET", "/v1/hosts/a%2Fb/containers/abc123/stats", ""); code != 200 {
		t.Errorf("host with a slash: %d, want 200 (one path segment)", code)
	}

	b.HostContainerErr = model.ErrBadContainer
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/-x/logs", ""); code != 400 {
		t.Errorf("bad id: %d %s, want 400", code, body)
	}
	b.HostContainerErr = model.ErrNoHost
	if code, body := call(t, h, "GET", "/v1/hosts/nowhere/containers/abc123/stats", ""); code != 404 || !strings.Contains(errText(t, body), "no such host") {
		t.Errorf("unknown host: %d %s, want 404", code, body)
	}
	b.HostContainerErr = model.ErrInventoryUnsupported
	if code, body := call(t, h, "GET", "/v1/hosts/h1/containers/abc123/logs", ""); code != 501 {
		t.Errorf("runtime without host containers: %d %s, want 501", code, body)
	}
}

// TestRoutes405 pins the route table: every route answers any other verb it
// has no route for with a JSON 405, and its own verbs never 405. DELETE on
// /v1/apps/check and /v1/credentials/check is the wildcard's removal of an app
// or host named "check", not a 405.
func TestRoutes405(t *testing.T) {
	rt := newRoutes(&handler{b: newFake()})
	samples := strings.NewReplacer("{app}", "blog", "{name}", "x", "{host}", "h1", "{id}", "c")
	seen := map[string]bool{}
	for _, r := range rt.list {
		if seen[r.path] {
			continue
		}
		seen[r.path] = true
		target := samples.Replace(r.path)
		for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			registered := false
			for _, o := range rt.list {
				registered = registered || (o.method == m && o.path == r.path)
			}
			if r.path == "/v1/watch" {
				continue // a stream: it never ends on its own
			}
			if registered {
				if code, _ := call(t, rt.mux, m, target, ""); code == http.StatusMethodNotAllowed {
					t.Errorf("%s %s is registered but answers 405", m, target)
				}
				continue
			}
			code, body := call(t, rt.mux, m, target, "")
			if m == "DELETE" && (r.path == "/v1/apps/check" || r.path == "/v1/credentials/check") {
				if code == http.StatusMethodNotAllowed {
					t.Errorf("DELETE %s is the wildcard's removal, got 405", target)
				}
				continue
			}
			if code != http.StatusMethodNotAllowed || !strings.Contains(errText(t, body), "not allowed") {
				t.Errorf("%s %s = %d %q, want a JSON 405", m, target, code, body)
			}
		}
	}
	if code, _ := call(t, rt.mux, "GET", "/v1/nope", ""); code != http.StatusNotFound {
		t.Errorf("unknown path = %d, want 404", code)
	}
}

// TestNameCheckSkipsSnapshot: a logs or compose read checks its app's name
// without building the whole snapshot; an unknown name still answers 404.
func TestNameCheckSkipsSnapshot(t *testing.T) {
	b := newFake()
	h := Handler(b)
	if code, _ := call(t, h, "GET", "/v1/logs?app=blog&container=blog-web-1", ""); code != http.StatusOK {
		t.Fatalf("logs = %d", code)
	}
	if b.SnapshotCalls != 0 {
		t.Fatalf("snapshot reads = %d, want 0", b.SnapshotCalls)
	}
	code, body := call(t, h, "GET", "/v1/apps/nope/compose", "")
	if code != http.StatusNotFound || errText(t, body) != `unknown app "nope"` {
		t.Fatalf("unknown app = %d %q", code, body)
	}
}

// TestSnapshotAndEventsETag: a read that sends the tag of the state it holds
// is answered 304 with no body, even though the fake stamps a new At on every
// snapshot; a changed state answers 200 with a new tag. Other reads carry none.
func TestSnapshotAndEventsETag(t *testing.T) {
	b := newFake()
	h := Handler(b)
	get := func(target, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", target, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	first := get("/v1/snapshot", "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || len(tag) != 18 || tag[0] != '"' || tag[17] != '"' {
		t.Fatalf("snapshot = %d, ETag %q; want 200 with a 16-hex tag", first.Code, tag)
	}
	same := get("/v1/snapshot", tag)
	if same.Code != http.StatusNotModified || same.Body.Len() != 0 || same.Header().Get("ETag") != tag {
		t.Fatalf("unchanged snapshot = %d, %d bytes, ETag %q; want 304, no body, %s", same.Code, same.Body.Len(), same.Header().Get("ETag"), tag)
	}

	b.Apps[0].Sync = model.SyncSynced
	changed := get("/v1/snapshot", tag)
	var snap client.Snapshot
	if changed.Code != http.StatusOK || changed.Header().Get("ETag") == tag || json.Unmarshal(changed.Body.Bytes(), &snap) != nil || snap.Apps[0].Sync != model.SyncSynced {
		t.Fatalf("changed snapshot = %d, ETag %q, body %s; want 200 with a new tag and the new state", changed.Code, changed.Header().Get("ETag"), changed.Body.String())
	}

	// A pass that begins changes the tag; that it goes on does not.
	b.Apps[0].InFlight, b.Apps[0].InFlightSince, b.Apps[0].InFlightAction = true, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC), "sync"
	runs := get("/v1/snapshot", "").Header().Get("ETag")
	if code := get("/v1/snapshot", runs).Code; code != http.StatusNotModified {
		t.Fatalf("the same pass = %d, want 304", code)
	}
	b.Apps[0].InFlightSince = b.Apps[0].InFlightSince.Add(time.Second)
	if code := get("/v1/snapshot", runs).Code; code != http.StatusOK {
		t.Fatalf("the next pass = %d, want 200 with a new tag", code)
	}

	evTag := get("/v1/events?app=blog", "").Header().Get("ETag")
	if len(evTag) != 18 {
		t.Fatalf("events ETag %q, want a 16-hex tag", evTag)
	}
	if code := get("/v1/events?app=blog", evTag).Code; code != http.StatusNotModified {
		t.Fatalf("unchanged events = %d, want 304", code)
	}
	b.AddEvent(model.Event{Time: time.Now(), App: "blog", Action: "check"})
	if code := get("/v1/events?app=blog", evTag).Code; code != http.StatusOK {
		t.Fatalf("events after a new one = %d, want 200", code)
	}

	if rec := get("/v1/orphans", ""); rec.Header().Get("ETag") != "" {
		t.Fatalf("orphans carry ETag %q, want none", rec.Header().Get("ETag"))
	}
}
