package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lthiagol/seagull/internal/config"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/client/fake"
	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/server"
)

func newFake() *fake.Backend {
	b := fake.New([]model.HostPill{{Name: "h1", Transport: "mem"}},
		[]model.AppStatus{{App: "blog", Host: "h1", Sync: model.SyncOutOfSync}})
	b.AddEvent(model.Event{Time: time.Now(), App: "blog", Action: "check"})
	b.LogLines = map[string][]model.LogLine{"blog-web-1": {{Stream: "stdout", Text: "hello"}}}
	b.ComposeViews = map[string]model.ComposeView{"blog": {Path: "c.yml", Raw: "raw", Rendered: "rendered",
		Marks: []model.ComposeMark{{Line: 3, Service: "web", Field: "env"}}, Err: "e"}}
	return b
}

func sockPath(t *testing.T) string {
	d, err := os.MkdirTemp("", "orc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return filepath.Join(d, "seagull.sock")
}

// start serves b on path until the returned stop is called.
func start(t *testing.T, path string, b server.Backend) (stop func()) {
	t.Helper()
	return startHandler(t, path, server.Handler(b))
}

// startHandler serves h on path until the returned stop is called.
func startHandler(t *testing.T, path string, h http.Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, path, h) }()
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			break
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	return stop
}

func waitChange(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatal("watch closed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no change within 5s")
	}
}

func drain(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func TestRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	snap, err := r.Snapshot(ctx)
	if err != nil || len(snap.Apps) != 1 || snap.Apps[0].Sync != model.SyncOutOfSync || snap.Hosts[0].Name != "h1" {
		t.Fatalf("snapshot %+v, %v", snap, err)
	}
	evs, total, err := r.Events(ctx, client.EventQuery{App: "blog", Limit: 5})
	if err != nil || total != 1 || len(evs) != 1 {
		t.Fatalf("events %v %d %v", evs, total, err)
	}
	lines, err := r.Logs(ctx, "blog", "blog-web-1", 10)
	if err != nil || len(lines) != 1 || lines[0].Text != "hello" {
		t.Fatalf("logs %v %v", lines, err)
	}
	cv, err := r.Compose(ctx, "blog")
	if err != nil || cv.Rendered != "rendered" || cv.Raw != "raw" || cv.Err != "e" || len(cv.Marks) != 1 || cv.Marks[0] != (model.ComposeMark{Line: 3, Service: "web", Field: "env"}) {
		t.Fatalf("compose %+v %v", cv, err)
	}
	if _, err := r.Compose(ctx, "ghost"); err == nil {
		t.Fatal("compose of unknown app succeeded")
	}
	if _, _, err := r.Orphans(ctx); err != nil {
		t.Fatal(err)
	}

	if err := r.Sync(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if err := r.Lifecycle(ctx, "blog", "restart"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetPaused(ctx, "blog", true); err != nil {
		t.Fatal(err)
	}
	if err := r.Refresh(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	snap, _ = r.Snapshot(ctx)
	if fb.Syncs != 1 || fb.Refreshes != 1 || snap.Apps[0].Sync != model.SyncSynced || !snap.Apps[0].Paused {
		t.Fatalf("commands not applied: %+v", snap.Apps[0])
	}

	// A command that ran and failed carries the server's text, not ErrUnreachable.
	fb.Err = errors.New("compose up failed")
	err = r.Sync(ctx, "blog")
	if err == nil || err.Error() != "compose up failed" || errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("failed sync: %v", err)
	}
	if err := r.Sync(ctx, "ghost"); err == nil || errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("unknown app: %v", err)
	}
}

// TestWatchReconnects: the watch delivers changes, survives a server
// restart on the same socket and delivers changes from the new server.
func TestWatchReconnects(t *testing.T) {
	oldMin := BackoffMin
	BackoffMin = 10 * time.Millisecond
	defer func() { BackoffMin = oldMin }()

	path := sockPath(t)
	fb := newFake()
	stop := start(t, path, fb)
	r := New(path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := r.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitChange(t, ch) // connected
	time.Sleep(50 * time.Millisecond)
	drain(ch)
	fb.Changed()
	waitChange(t, ch)

	stop()
	if _, err := r.Snapshot(context.Background()); !errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("read with the server down: %v, want ErrUnreachable", err)
	}

	fb2 := newFake()
	start(t, path, fb2)
	waitChange(t, ch) // reconnected
	time.Sleep(50 * time.Millisecond)
	drain(ch)
	fb2.Changed()
	waitChange(t, ch)

	cancel()
	for range ch {
	}
}

// TestWatchStallReconnects: a watch stream that goes silent (no heartbeat, no
// change, no FIN) is dropped after StallAfter and reconnected, as a half-dead
// ssh link would be.
func TestWatchStallReconnects(t *testing.T) {
	oldMin, oldStall := BackoffMin, StallAfter
	BackoffMin = 10 * time.Millisecond
	StallAfter = 100 * time.Millisecond
	defer func() { BackoffMin, StallAfter = oldMin, oldStall }()

	path := sockPath(t)
	var watches atomic.Int32
	srv, stopSrv := context.WithCancel(context.Background())
	defer stopSrv()
	go server.Serve(srv, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/watch" {
			http.NotFound(w, r)
			return
		}
		watches.Add(1)
		io.WriteString(w, ": connected\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // silent: nothing more, until the client gives up
	}))
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			break
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := New(path).Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for watches.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("%d watch requests after 1s of silence, want a reconnect", watches.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	for range ch {
	}
}

// TestReadTimeout: a hung server fails reads after ReadTimeout with
// ErrUnreachable.
func TestReadTimeout(t *testing.T) {
	old := ReadTimeout
	ReadTimeout = 50 * time.Millisecond
	defer func() { ReadTimeout = old }()

	path := sockPath(t)
	hang := make(chan struct{})
	defer close(hang)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Serve(ctx, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}))
	for i := 0; i < 300; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t0 := time.Now()
	_, err := New(path).Snapshot(context.Background())
	if !errors.Is(err, client.ErrUnreachable) || time.Since(t0) > 2*time.Second {
		t.Fatalf("hung read: %v after %v", err, time.Since(t0))
	}
}

// TestImageRoundTrip: image metadata survives the wire, and a runtime without
// image inspection stays model.ErrImageUnsupported on the client side.
func TestImageRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := model.ImageInfo{ID: "sha256:abc", Digest: "nginx@sha256:def", Created: created,
		Entrypoint: []string{"/e.sh"}, Cmd: []string{"nginx", "-g", "daemon off;"}, ExposedPorts: []string{"80/tcp"},
		Labels: map[string]string{"a": "b"}, EnvNames: []string{"PATH"}, Size: 42,
		Command: []string{"/e.sh", "nginx"}}
	fb.Images = map[string]model.ImageInfo{"blog-web-1": want}
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	got, err := r.Image(ctx, "blog", "blog-web-1")
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) || !got.Created.Equal(created) {
		t.Fatalf("image %+v, %v; want %+v", got, err, want)
	}
	if _, err := r.Image(ctx, "ghost", "blog-web-1"); err == nil {
		t.Fatal("image of unknown app succeeded")
	}
	fb.Images = nil
	if _, err := r.Image(ctx, "blog", "blog-web-1"); !errors.Is(err, model.ErrImageUnsupported) {
		t.Fatalf("unsupported: err = %v, want ErrImageUnsupported", err)
	}
}

// TestInventoryRoundTrip: a host's inventory crosses the socket; an unknown
// host is model.ErrNoHost and a runtime that cannot list one is
// model.ErrInventoryUnsupported.
func TestInventoryRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	want := model.HostInventory{Host: "h1", Containers: []model.InvContainer{{Name: "blog-web-1", Owner: model.OwnerApp, OwnerName: "blog"}},
		Volumes:  []model.InvVolume{{Name: "data", Created: time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)}, {Name: "undated"}},
		Networks: []model.InvNetwork{{Name: "blog_default", Created: time.Date(2026, 12, 2, 2, 3, 4, 0, time.UTC)}}}
	fb.Inventories = map[string]model.HostInventory{"h1": want}
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	got, err := r.Inventory(ctx, "h1")
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("inventory %+v, %v; want %+v", got, err, want)
	}
	if _, err := r.Inventory(ctx, "nowhere"); !errors.Is(err, model.ErrNoHost) {
		t.Fatalf("unknown host: err = %v, want ErrNoHost", err)
	}
	fb.InventoryErr = model.ErrInventoryUnsupported
	if _, err := r.Inventory(ctx, "h1"); !errors.Is(err, model.ErrInventoryUnsupported) {
		t.Fatalf("unsupported: err = %v, want ErrInventoryUnsupported", err)
	}
}

// TestScanAndLogTimeoutsOutlastTheServer: an orphan report and an image read may
// take the server 30 s, and a log read 10 s; ReadTimeout is shorter and must
// not end them.
func TestScanAndLogTimeoutsOutlastTheServer(t *testing.T) {
	if ScanTimeout <= 30*time.Second {
		t.Errorf("ScanTimeout = %v, want above the server's 30s", ScanTimeout)
	}
	if HostContainerTimeout <= 10*time.Second {
		t.Errorf("HostContainerTimeout = %v, want above the server's 10s", HostContainerTimeout)
	}
	old := ReadTimeout
	ReadTimeout = 20 * time.Millisecond
	defer func() { ReadTimeout = old }()

	path := sockPath(t)
	h := server.Handler(newFake())
	startHandler(t, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * ReadTimeout)
		h.ServeHTTP(w, r)
	}))
	r := New(path)
	ctx := context.Background()
	if _, _, err := r.Orphans(ctx); err != nil {
		t.Errorf("orphans: %v", err)
	}
	if lines, err := r.Logs(ctx, "blog", "blog-web-1", 0); err != nil || len(lines) != 1 {
		t.Errorf("logs: %v, %v", lines, err)
	}
	if _, err := r.Image(ctx, "blog", "blog-web-1"); !errors.Is(err, model.ErrImageUnsupported) {
		t.Errorf("image: %v, want the server's own answer", err)
	}
}

// apiServer serves fb as a daemon that reports API number api, and lists the
// requests it got.
func apiServer(t *testing.T, fb *fake.Backend, api int) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var reqs []string
	h := server.Handler(fb)
	path := sockPath(t)
	startHandler(t, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.URL.Path != snapPath {
			h.ServeHTTP(w, r)
			return
		}
		snap, _ := fb.Snapshot(r.Context())
		snap.API = api
		json.NewEncoder(w).Encode(snap)
	}))
	return path, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs)
	}
}

// TestCommandsNeedTheSameAPI: a daemon on another API gets reads but no command,
// also when the command is the client's first request. No number at all is another
// API too. A daemon on the same one is asked for its number once.
func TestCommandsNeedTheSameAPI(t *testing.T) {
	ctx := context.Background()
	path, reqs := apiServer(t, newFake(), client.APIVersion+1)
	r := New(path)
	want := fmt.Sprintf("the seagull daemon runs API %d, this client API %d: action refused", client.APIVersion+1, client.APIVersion)
	if err := r.Sync(ctx, "blog"); err == nil || err.Error() != want {
		t.Errorf("sync: %v, want %q", err, want)
	}
	if _, err := r.DraftWrite(ctx, "web", "compose.yaml", "x", ""); err == nil || err.Error() != want {
		t.Errorf("draft write: %v, want %q", err, want)
	}
	if _, _, err := r.Events(ctx, client.EventQuery{}); err != nil {
		t.Errorf("events: %v", err)
	}
	if got := reqs(); !slices.Equal(got, []string{"GET /v1/snapshot", "GET /v1/events"}) {
		t.Errorf("another API: requests = %v", got)
	}

	fb := newFake()
	path, _ = apiServer(t, fb, 0)
	want = fmt.Sprintf("the seagull daemon runs API 0, this client API %d: action refused", client.APIVersion)
	if err := New(path).Sync(ctx, "blog"); err == nil || err.Error() != want || fb.Syncs != 0 {
		t.Errorf("sync without an API number: %v, %d syncs; want %q", err, fb.Syncs, want)
	}

	path, reqs = apiServer(t, fb, client.APIVersion)
	r = New(path)
	for range 2 {
		if err := r.Sync(ctx, "blog"); err != nil {
			t.Errorf("sync on a daemon with the same API: %v", err)
		}
	}
	if got := reqs(); fb.Syncs != 2 || !slices.Equal(got, []string{"GET /v1/snapshot", "POST /v1/apps/blog/sync", "POST /v1/apps/blog/sync"}) {
		t.Errorf("the same API: %d syncs, requests = %v", fb.Syncs, got)
	}
}

// TestCommandWhenTheSnapshotFails: a daemon that answers the API question with
// an error still gets the command, whose own answer says more.
func TestCommandWhenTheSnapshotFails(t *testing.T) {
	fb := newFake()
	h := server.Handler(fb)
	path := sockPath(t)
	startHandler(t, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == snapPath {
			http.Error(w, "broken", http.StatusInternalServerError)
			return
		}
		h.ServeHTTP(w, r)
	}))
	if err := New(path).Sync(context.Background(), "blog"); err != nil || fb.Syncs != 1 {
		t.Errorf("sync = %v, %d syncs; want it sent", err, fb.Syncs)
	}
}

// TestInventoryTimeoutOutlastsServer: the client waits longer than the server
// reads a host (the controller's 10 s inventory bound), so a read the server
// finishes still reaches the client.
func TestInventoryTimeoutOutlastsServer(t *testing.T) {
	const serverBound = 10 * time.Second
	if InventoryTimeout <= serverBound {
		t.Fatalf("InventoryTimeout = %v, want above the server's %v", InventoryTimeout, serverBound)
	}
}

// TestEventChangesRoundTrip: an event's applied changes and the count of
// dropped ones cross the socket.
func TestEventChangesRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	want := model.Event{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), App: "blog", Action: "sync",
		Result: string(model.SyncSynced), Summary: "no changes",
		Changes: []model.EventChange{
			{Service: "web", FieldChange: model.FieldChange{Field: "image", Old: "nginx:1.26", New: "nginx:1.27"}},
			{Service: "web", FieldChange: model.FieldChange{Field: "env", Keys: []string{"DB_PASSWORD"}, Added: []string{"DB_PASSWORD"}}},
		},
		ChangesMore: 4}
	fb.AddEvent(want)
	start(t, path, fb)
	r := New(path)

	evs, _, err := r.Events(context.Background(), client.EventQuery{App: "blog", Limit: 5})
	if err != nil || len(evs) != 2 {
		t.Fatalf("events %+v, %v", evs, err)
	}
	got := evs[0]
	if fmt.Sprint(got.Changes) != fmt.Sprint(want.Changes) || got.ChangesMore != want.ChangesMore {
		t.Fatalf("changes %+v (+%d), want %+v (+%d)", got.Changes, got.ChangesMore, want.Changes, want.ChangesMore)
	}
}

// TestWarningsRoundTrip: an app's advisory warnings cross the socket with the
// snapshot.
func TestWarningsRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	want := "bind mount under the seagull state dir: /var/lib/seagull/blog/data; move it to the data-root"
	fb.Apps[0].Warnings = []string{want}
	start(t, path, fb)

	snap, err := New(path).Snapshot(context.Background())
	if err != nil || len(snap.Apps) != 1 || fmt.Sprint(snap.Apps[0].Warnings) != fmt.Sprint([]string{want}) {
		t.Fatalf("warnings: snapshot %+v, %v", snap.Apps, err)
	}
}

// TestDraftRoundTrip sends each draft call through the socket and back.
func TestDraftRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	info, err := r.CreateDraft(ctx, model.DraftSpec{Name: "web", Host: "h1", Starter: "minimal"})
	if err != nil || info.Name != "web" {
		t.Fatalf("create: %+v, %v", info, err)
	}
	fb.DraftDetails = map[string]model.DraftDetail{"web": {Lines: map[string]int{"compose.yaml": 18, "empty": 0}}}
	if det, err := r.DraftDetail(ctx, "web"); err != nil || !maps.Equal(det.Lines, map[string]int{"compose.yaml": 18, "empty": 0}) {
		t.Errorf("detail: %v, %v", det.Lines, err)
	}
	ver, err := r.DraftWrite(ctx, "web", "compose.yaml", "services: {}\n", "")
	if err != nil || ver == "" {
		t.Fatalf("write: %q, %v", ver, err)
	}
	if _, err := r.DraftWrite(ctx, "web", "compose.yaml", "x", "stale"); err == nil || err.Error() != "file changed, reopen" {
		t.Errorf("stale write error = %v, want the conflict text", err)
	}
	// Not UTF-8: refused before JSON can change it, so nothing is sent.
	calls := len(fb.DraftCalls)
	if _, err := r.DraftWrite(ctx, "web", "l1.conf", "k=caf\xe9", ""); err == nil || err.Error() != `path "l1.conf": text files only` {
		t.Errorf("write of a file that is not UTF-8: %v", err)
	}
	if len(fb.DraftCalls) != calls {
		t.Errorf("the bad content was sent: %v", fb.DraftCalls[calls:])
	}
	f, err := r.DraftRead(ctx, "web", "compose.yaml")
	if err != nil || f.Content != "services: {}\n" {
		t.Errorf("read: %+v, %v", f, err)
	}
	if _, err := r.SealPreview(ctx, "web"); err != nil {
		t.Errorf("preview: %v", err)
	}
	if _, err := r.SealDraft(ctx, "web", "tok", "first"); err != nil {
		t.Errorf("seal: %v", err)
	}
	if err := r.RollbackDraft(ctx, "web", "abc", "web"); err != nil {
		t.Errorf("rollback: %v", err)
	}
	if err := r.SetDraftAutoSync(ctx, "web", true); err != nil {
		t.Errorf("autosync: %v", err)
	}
	res, err := r.PublishDraft(ctx, "web", model.PublishSpec{URL: "file:///srv/web.git", Branch: "main", Confirm: "web"})
	if err != nil || res.Commit == "" || !strings.Contains(res.Snippet, "name: web") {
		t.Errorf("publish: %+v, %v", res, err)
	}
	if _, err := r.PublishDraft(ctx, "web", model.PublishSpec{URL: "file:///srv/web.git", Branch: "main", Confirm: "other"}); err == nil {
		t.Error("publish with another confirm: want refusal")
	}
	if err := r.DiscardDraft(ctx, "web", "web"); err != nil {
		t.Errorf("discard: %v", err)
	}
	if len(fb.DraftCalls) < 9 {
		t.Errorf("draft calls reached the backend: %v", fb.DraftCalls)
	}
}

// TestPreviewRoundTrip sends each preview call through the socket and back.
func TestPreviewRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	info, err := r.CreatePreview(ctx, model.PreviewSpec{App: "blog", Branch: "feature/x", Expire: "24h"})
	if err != nil || info.Name != "blog-feature-x" || info.Branch != "feature/x" {
		t.Fatalf("create: %+v, %v", info, err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil || len(snap.Previews) != 1 {
		t.Fatalf("snapshot previews: %+v, %v", snap.Previews, err)
	}
	if err := r.SetPreviewExpiry(ctx, "blog-feature-x", ""); err != nil {
		t.Errorf("expiry: %v", err)
	}
	if err := r.DiscardPreview(ctx, "blog-feature-x", "other"); err == nil {
		t.Error("discard with another confirm: want refusal")
	}
	if err := r.DiscardPreview(ctx, "blog-feature-x", "blog-feature-x"); err != nil {
		t.Errorf("discard: %v", err)
	}
	if len(fb.PreviewCalls) != 4 {
		t.Errorf("preview calls reached the backend: %v", fb.PreviewCalls)
	}
}

// deniedSocket is a socket inside a 0000 dir: dialling it is EACCES, as for a
// user outside the seagull group.
func deniedSocket(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 dir")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "seagull.sock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return path
}

// TestAccessHint: a permission-denied dial names the service socket and how
// to get access, and stays client.ErrUnreachable; a plain missing socket
// keeps the plain error.
func TestAccessHint(t *testing.T) {
	path := deniedSocket(t)
	_, err := New(path).Snapshot(context.Background())
	if err == nil || !strings.Contains(err.Error(), "is not accessible to") || !strings.Contains(err.Error(), "usermod -aG seagull") {
		t.Fatalf("denied dial: %v", err)
	}
	if !errors.Is(err, client.ErrUnreachable) {
		t.Errorf("denied dial lost ErrUnreachable: %v", err)
	}

	missing := filepath.Join(t.TempDir(), "absent.sock")
	_, err = New(missing).Snapshot(context.Background())
	if err == nil || strings.Contains(err.Error(), "not accessible") || !errors.Is(err, client.ErrUnreachable) {
		t.Errorf("missing socket: %v", err)
	}

	// A stopped service (the system socket is missing) gets no group hint.
	if _, serr := os.Stat(config.SystemSocketPath); errors.Is(serr, fs.ErrNotExist) {
		_, err = New(config.SystemSocketPath).Snapshot(context.Background())
		if err == nil || strings.Contains(err.Error(), "not accessible") {
			t.Errorf("missing system socket: %v", err)
		}
	}

	err = DialStdio(path, strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "usermod -aG seagull") {
		t.Errorf("dial-stdio on a denied socket: %v", err)
	}
}

// TestAppEditRoundTrip sends check, add and remove through the socket.
func TestAppEditRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()
	spec := model.AppSpec{Name: "api", Repo: "file:///r", Host: "h1"}
	fb.AppCheck = &model.AppCheck{OK: true, Revision: "abc", Services: []string{"api"}}
	chk, err := r.CheckApp(ctx, spec)
	if err != nil || !chk.OK || chk.Revision != "abc" {
		t.Fatalf("check: %+v, %v", chk, err)
	}
	if _, err := r.AddApp(ctx, spec); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := r.RemoveApp(ctx, "api", "other"); err == nil {
		t.Error("remove with another confirm: want refusal")
	}
	if err := r.RemoveApp(ctx, "api", "api"); err != nil {
		t.Errorf("remove: %v", err)
	}
	fb.AppCheck = &model.AppCheck{Services: []string{"api"}, Notes: []string{"adopts a running project"},
		Problems: []string{"no such ref", "clash: port 8080 is published by web-1", "path is required"}}
	chk, err = r.AddApp(ctx, spec)
	if !errors.Is(err, model.ErrAppRefused) || err.Error() != "app refused: no such ref; clash: port 8080 is published by web-1; path is required" ||
		!slices.Equal(chk.Problems, fb.AppCheck.Problems) || !slices.Equal(chk.Services, fb.AppCheck.Services) ||
		!slices.Equal(chk.Notes, fb.AppCheck.Notes) || chk.OK {
		t.Errorf("refused add: %+v, %v", chk, err)
	}
	if want := []string{"check api", "add api", "rm api", "rm api", "add api"}; strings.Join(fb.AppCalls, ",") != strings.Join(want, ",") {
		t.Errorf("calls = %v", fb.AppCalls)
	}
}

func TestCredentialRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()
	spec := model.CredSpec{Host: "git.example", Username: "bot", Token: "tok"}
	if chk, err := r.CheckCredential(ctx, spec); err != nil || !chk.OK {
		t.Fatalf("check: %+v, %v", chk, err)
	}
	if _, err := r.SaveCredential(ctx, spec); err != nil {
		t.Fatalf("save: %v", err)
	}
	list, err := r.Credentials(ctx)
	if err != nil || len(list) != 1 || list[0].Host != "git.example" || list[0].Username != "bot" {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if err := r.RemoveCredential(ctx, "git.example", "git.example"); err != nil {
		t.Errorf("remove: %v", err)
	}
	fb.CredCheck = &model.CredCheck{TestedRepo: "https://git.example/r.git", Problems: []string{"token refused"},
		Notes: []string{"https://git.example/r.git is readable without a token, so the token was not tested"}}
	chk, err := r.SaveCredential(ctx, spec)
	if !errors.Is(err, model.ErrCredRefused) || !strings.Contains(err.Error(), "token refused") ||
		chk.TestedRepo != "https://git.example/r.git" || len(chk.Problems) != 1 ||
		!slices.Equal(chk.Notes, fb.CredCheck.Notes) {
		t.Errorf("refused save: %+v, %v", chk, err)
	}
	if want := "check git.example,save git.example,rm git.example,save git.example"; strings.Join(fb.CredCalls, ",") != want {
		t.Errorf("calls = %v", fb.CredCalls)
	}
}

// TestSetAppRoundTrip sends the settings of a config app through the socket:
// only the fields set are sent, and a refusal comes back as an error.
func TestSetAppRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()
	on, poll := true, "30s"
	if err := r.SetApp(ctx, "blog", model.AppSettings{AutoSync: &on, Interval: &poll}); err != nil {
		t.Fatalf("set: %v", err)
	}
	fb.Err = model.ErrNoConfigFile
	if err := r.SetApp(ctx, "blog", model.AppSettings{AutoSync: &on}); err == nil || !strings.Contains(err.Error(), "no config file") {
		t.Errorf("set without a config file: %v", err)
	}
	if want := "set blog autosync=true interval=30s,set blog autosync=true"; strings.Join(fb.AppCalls, ",") != want {
		t.Errorf("calls = %v, want %s", fb.AppCalls, want)
	}
}

// TestHostContainerRoundTrip: a container's log lines and stats sample cross
// the socket; the server's answers map back to the model sentinels, and a
// runtime that cannot read containers by ID is model.ErrInventoryUnsupported.
func TestHostContainerRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	fb.HostLogs = map[string][]model.LogLine{
		"abc123": {{Stream: "stdout", Text: "one"}, {Stream: "stderr", Text: "two"}},
		"stop1":  nil,
	}
	fb.HostStats = map[string]model.ContainerStats{"abc123": {CPUPercent: 2.5, MemUsage: 1024, MemLimit: 4096, MemPercent: 25, PIDs: 4}}
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()

	lines, err := r.HostContainerLogs(ctx, "h1", "abc123", 1)
	if err != nil || len(lines) != 1 || lines[0].Text != "two" {
		t.Fatalf("logs tail 1 = %+v, %v; want the newest line", lines, err)
	}
	st, err := r.HostContainerStats(ctx, "h1", "abc123")
	if err != nil || st.CPUPercent != 2.5 || st.MemUsage != 1024 || st.PIDs != 4 {
		t.Fatalf("stats = %+v, %v; want the sample", st, err)
	}
	if _, err := r.HostContainerLogs(ctx, "h1", "nope", 0); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("missing container: err = %v, want ErrNoContainer", err)
	}
	if _, err := r.HostContainerStats(ctx, "h1", "stop1"); !errors.Is(err, model.ErrNotRunning) {
		t.Errorf("stopped container: err = %v, want ErrNotRunning", err)
	}
	fb.HostContainerErr = model.ErrNoHost
	if _, err := r.HostContainerStats(ctx, "nowhere", "abc123"); !errors.Is(err, model.ErrNoHost) {
		t.Errorf("unknown host: err = %v, want ErrNoHost", err)
	}
	fb.HostContainerErr = model.ErrInventoryUnsupported
	if _, err := r.HostContainerLogs(ctx, "h1", "abc123", 0); !errors.Is(err, model.ErrInventoryUnsupported) {
		t.Errorf("unsupported: err = %v, want ErrInventoryUnsupported", err)
	}

	// Any other 404 keeps the server's words.
	other := sockPath(t)
	startHandler(t, other, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":"no such endpoint"}`)
	}))
	if _, err := New(other).HostContainerStats(ctx, "h1", "abc123"); err == nil || err.Error() != "no such endpoint" {
		t.Errorf("another 404: err = %v, want the server's text", err)
	}
}

// TestResponseCapRefusesOversizedAnswer: an answer of exactly the cap decodes;
// one byte more is refused with the size error, not decoded unbounded.
func TestResponseCapRefusesOversizedAnswer(t *testing.T) {
	old := maxResponse
	maxResponse = 1 << 10
	defer func() { maxResponse = old }()

	path := sockPath(t)
	var size atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Serve(ctx, path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A JSON string of exactly size bytes.
		_, _ = w.Write([]byte(`"` + strings.Repeat("x", int(size.Load())-2) + `"`))
	}))
	for i := 0; ; i++ {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			break
		}
		if i > 300 {
			t.Fatal("server never came up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	be := New(path)

	size.Store(maxResponse)
	var s string
	if err := be.do(context.Background(), http.MethodGet, "/x", nil, &s, 0); err != nil || int64(len(s)) != maxResponse-2 {
		t.Fatalf("answer of the cap: len %d, err %v", len(s), err)
	}
	size.Store(maxResponse + 1)
	err := be.do(context.Background(), http.MethodGet, "/x", nil, &s, 0)
	if err == nil || !strings.Contains(err.Error(), "larger than 64 MiB") || errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("answer over the cap: err %v", err)
	}
}

// seenRead is one request a recordingHandler served: the tag it sent and the
// status it got back.
type seenRead struct {
	path, ifNoneMatch string
	code              int
}

// recordingHandler serves h and keeps what each request sent and got.
type recordingHandler struct {
	h    http.Handler
	mu   sync.Mutex
	reqs []seenRead
}

// statusWriter keeps the status a handler wrote.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (r *recordingHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	sw := &statusWriter{ResponseWriter: w}
	r.h.ServeHTTP(sw, req)
	code := sw.code
	if code == 0 {
		code = http.StatusOK
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, seenRead{path: req.URL.Path, ifNoneMatch: req.Header.Get("If-None-Match"), code: code})
}

// seen returns the requests served on path, oldest first.
func (r *recordingHandler) seen(path string) []seenRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []seenRead
	for _, q := range r.reqs {
		if q.path == path {
			out = append(out, q)
		}
	}
	return out
}

// TestSnapshotNotModifiedOverTheSocket: the second read sends the tag of the
// first, gets 304 and returns the same value with the same Tag. After a change
// the read is 200 with the new state and a new Tag.
func TestSnapshotNotModifiedOverTheSocket(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	rec := &recordingHandler{h: server.Handler(fb)}
	startHandler(t, path, rec)
	r := New(path)
	ctx := context.Background()

	first, err := r.Snapshot(ctx)
	if err != nil || first.Tag == "" {
		t.Fatalf("first read: tag %q, %v; want a tag", first.Tag, err)
	}
	second, err := r.Snapshot(ctx)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("second read: %+v, %v; want the first value again", second, err)
	}
	reads := rec.seen("/v1/snapshot")
	if len(reads) != 2 || reads[0].ifNoneMatch != "" || reads[0].code != http.StatusOK ||
		reads[1].ifNoneMatch != first.Tag || reads[1].code != http.StatusNotModified {
		t.Fatalf("snapshot reads = %+v; want a plain 200, then a 304 for tag %s", reads, first.Tag)
	}

	if err := r.SetPaused(ctx, "blog", true); err != nil {
		t.Fatal(err)
	}
	third, err := r.Snapshot(ctx)
	if err != nil || third.Tag == first.Tag || len(third.Apps) != 1 || !third.Apps[0].Paused {
		t.Fatalf("changed read: tag %q, apps %+v, %v; want the new state under a new tag", third.Tag, third.Apps, err)
	}
	if reads = rec.seen("/v1/snapshot"); reads[2].code != http.StatusOK {
		t.Fatalf("read after a change = %d, want 200", reads[2].code)
	}

	// A read the caller discards still moves the cache on: the next read is
	// a 304 for that newer state, with its tag and value.
	discarded, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.Snapshot(ctx)
	if err != nil || again.Tag != discarded.Tag || !again.Apps[0].Paused {
		t.Fatalf("read after a discarded one: tag %q, paused %v, %v; want the newer state", again.Tag, again.Apps[0].Paused, err)
	}
	if reads = rec.seen("/v1/snapshot"); reads[len(reads)-1].code != http.StatusNotModified {
		t.Fatalf("read after a discarded one = %d, want 304", reads[len(reads)-1].code)
	}
}

// TestEventsCacheHoldsFourQueries: a repeated events read is answered 304 and
// returns the same slice (what the TUI compares); the cache keeps the four
// newest queries, so a fifth pushes out the oldest, which is read in full again.
func TestEventsCacheHoldsFourQueries(t *testing.T) {
	path := sockPath(t)
	rec := &recordingHandler{h: server.Handler(newFake())}
	startHandler(t, path, rec)
	r := New(path)
	ctx := context.Background()

	q := client.EventQuery{App: "blog", Limit: 5}
	first, _, err := r.Events(ctx, q)
	if err != nil || len(first) != 1 {
		t.Fatalf("events %v, %v", first, err)
	}
	again, _, err := r.Events(ctx, q)
	if err != nil || len(again) != 1 || &again[0] != &first[0] {
		t.Fatalf("unchanged events returned a new slice: %v", err)
	}

	others := []client.EventQuery{{App: "a2"}, {App: "a3"}, {App: "a4"}, {App: "a5"}}
	for _, o := range others {
		if _, _, err := r.Events(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.Events(ctx, q); err != nil {
		t.Fatal(err)
	}
	reads := rec.seen("/v1/events")
	last := reads[len(reads)-1]
	if last.ifNoneMatch != "" || last.code != http.StatusOK {
		t.Fatalf("evicted query read = %+v; want a plain 200", last)
	}
	if _, _, err := r.Events(ctx, others[3]); err != nil {
		t.Fatal(err)
	}
	reads = rec.seen("/v1/events")
	if last = reads[len(reads)-1]; last.ifNoneMatch == "" || last.code != http.StatusNotModified {
		t.Fatalf("newest query read = %+v; want a conditional 304", last)
	}
}

// TestConcurrentReadsShareTheCache: reads from several goroutines see the same
// state (run with -race: the cache is shared).
func TestConcurrentReadsShareTheCache(t *testing.T) {
	path := sockPath(t)
	start(t, path, newFake())
	r := New(path)
	ctx := context.Background()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				snap, err := r.Snapshot(ctx)
				if err != nil || len(snap.Apps) != 1 || snap.Apps[0].App != "blog" {
					t.Errorf("snapshot %+v, %v", snap.Apps, err)
					return
				}
				if _, _, err := r.Events(ctx, client.EventQuery{Limit: 5}); err != nil {
					t.Errorf("events: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestSetSettingsRoundTrip sends the settings through the socket and reads the
// new interval back; a server without the endpoint answers 404, which says to
// update it.
func TestSetSettingsRoundTrip(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := New(path)
	ctx := context.Background()
	every := "15m"
	// The app only picks a daemon: it is not sent.
	if err := r.SetSettings(ctx, "blog", model.Settings{Interval: &every}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if snap, err := r.Snapshot(ctx); err != nil || snap.GitInterval != "15m" {
		t.Errorf("snapshot: %q, %v", snap.GitInterval, err)
	}
	fb.Err = model.ErrNoConfigFile
	if err := r.SetSettings(ctx, "", model.Settings{Interval: &every}); err == nil || !strings.Contains(err.Error(), "no config file") {
		t.Errorf("set without a config file: %v", err)
	}
	if want := "settings  interval=15m,settings  interval=15m"; strings.Join(fb.AppCalls, ",") != want {
		t.Errorf("calls = %q, want %q", fb.AppCalls, want)
	}

	old := sockPath(t)
	startHandler(t, old, http.NotFoundHandler())
	err := New(old).SetSettings(ctx, "", model.Settings{Interval: &every})
	if !errors.Is(err, client.ErrOldDaemon) || err.Error() != "this seagull daemon is too old for that: update it" {
		t.Errorf("set on an old daemon: %v", err)
	}
}

// TestTimesReachTheClient: the times of passes and who asked for them arrive as the
// daemon sent them.
func TestTimesReachTheClient(t *testing.T) {
	path := sockPath(t)
	fb := newFake()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	fb.Apps[0].InFlight, fb.Apps[0].InFlightSince, fb.Apps[0].InFlightAction, fb.Apps[0].LastDeploy = true, at, "sync", at.Add(-time.Hour)
	fb.AddEvent(model.Event{Time: at, App: "blog", Action: "sync", TookMs: 14200, By: model.ByRequest})
	start(t, path, fb)
	r := New(path)
	snap, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a := snap.Apps[0]; !a.InFlightSince.Equal(at) || a.InFlightAction != "sync" || !a.LastDeploy.Equal(at.Add(-time.Hour)) {
		t.Errorf("since %v, %q, last deploy %v", a.InFlightSince, a.InFlightAction, a.LastDeploy)
	}
	evs, _, err := r.Events(context.Background(), client.EventQuery{App: "blog", Limit: 1})
	if err != nil || len(evs) != 1 || evs[0].TookMs != 14200 || evs[0].By != model.ByRequest {
		t.Errorf("events %+v, %v", evs, err)
	}
}

// TestFieldsCrossTheSocket: a clash's parts, the added keys, a create's image and a
// draft's secret env file reach the client.
func TestFieldsCrossTheSocket(t *testing.T) {
	path, fb := sockPath(t), newFake()
	clash := model.DraftClash{Kind: "port", Blocking: true, Message: "m", Subject: "port 1/tcp", UsedBy: "web", Fix: "move"}
	diff := &model.Diff{App: "blog", Items: []model.DiffItem{{Service: "db", Type: model.DiffCreate, Image: "a:1"},
		{Service: "web", Type: model.DiffUpdate, Changes: []model.FieldChange{{Field: "env", Keys: []string{"A", "B"}, Added: []string{"B"}}}}}}
	fb.Apps[0].Diff, fb.CreateClashes = diff, []model.DraftClash{clash}
	fb.Previews = []model.PreviewInfo{{Name: "p", Clashes: []model.DraftClash{clash}}}
	fb.Preview = model.SealPreview{Clashes: []model.DraftClash{clash}}
	start(t, path, fb)
	r, ctx := New(path), context.Background()

	info, err := r.CreateDraft(ctx, model.DraftSpec{Name: "d", Host: "h1", SecretEnv: "~/d.env"})
	if err != nil || info.SecretEnv != "~/d.env" || len(info.Clashes) != 1 || info.Clashes[0] != clash {
		t.Errorf("create: %+v, %v", info, err)
	}
	if pv, err := r.SealPreview(ctx, "d"); err != nil || len(pv.Clashes) != 1 || pv.Clashes[0] != clash {
		t.Errorf("seal preview: %+v, %v", pv, err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snap.Apps[0].Diff, diff) {
		t.Errorf("diff: %+v", snap.Apps[0].Diff)
	}
	if len(snap.Previews) != 1 || snap.Previews[0].Clashes[0] != clash || len(snap.Drafts) != 1 || snap.Drafts[0].SecretEnv != "~/d.env" {
		t.Errorf("previews %+v, drafts %+v", snap.Previews, snap.Drafts)
	}
}
