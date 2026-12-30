package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client/fake"
)

// blockingSync's Sync blocks until released or its ctx is cancelled.
type blockingSync struct {
	*fake.Backend
	started  chan struct{}
	release  chan struct{}
	finished chan error // ctx.Err() at return: nil when released normally
}

func newBlockingSync() *blockingSync {
	return &blockingSync{Backend: newFake(), started: make(chan struct{}, 1),
		release: make(chan struct{}), finished: make(chan error, 1)}
}

func (b *blockingSync) Sync(ctx context.Context, app string) error {
	b.started <- struct{}{}
	select {
	case <-b.release:
		b.finished <- nil
		return nil
	case <-ctx.Done():
		b.finished <- ctx.Err()
		return ctx.Err()
	}
}

// startSync serves b and POSTs a sync, then drops the client connection once
// Sync is running.
func startSync(t *testing.T, b *blockingSync) (stop context.CancelFunc, done chan error) {
	t.Helper()
	path := filepath.Join(sockDir(t), "o.sock")
	sctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	done = make(chan error, 1)
	go func() { done <- Serve(sctx, path, Handler(b)) }()
	waitSocket(t, path)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	rctx, rcancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(rctx, http.MethodPost, "http://seagull/v1/apps/blog/sync", nil)
	go func() {
		if resp, err := (&http.Client{Transport: tr}).Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-b.started:
	case <-time.After(5 * time.Second):
		t.Fatal("sync never started")
	}
	rcancel()
	tr.CloseIdleConnections()
	return stop, done
}

// TestSyncOutlivesClient: a dropped client does not cancel a running sync.
func TestSyncOutlivesClient(t *testing.T) {
	b := newBlockingSync()
	stop, done := startSync(t, b)
	select {
	case err := <-b.finished:
		t.Fatalf("sync ended after client left: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(b.release)
	if err := <-b.finished; err != nil {
		t.Fatalf("sync ctx: %v", err)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestSyncCancelledAtShutdown: serve shutting down cancels a detached sync.
func TestSyncCancelledAtShutdown(t *testing.T) {
	b := newBlockingSync()
	stop, done := startSync(t, b)
	stop()
	select {
	case err := <-b.finished:
		if err == nil {
			t.Fatal("sync was not cancelled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sync still running after shutdown")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("ServeOn did not return")
	}
}

// TestDetachNeedsServeCtx: without ServeOn the request ctx is passed through.
func TestDetachNeedsServeCtx(t *testing.T) {
	b := newBlockingSync()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/apps/blog/sync", nil).WithContext(ctx)
	Handler(b).ServeHTTP(httptest.NewRecorder(), req)
	if err := <-b.finished; err == nil {
		t.Fatal("backend did not see the cancelled ctx")
	}
}
