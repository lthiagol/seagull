package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// serveFor serves h on a socket until stop; done gets what Serve returned.
func serveFor(t *testing.T, h http.HandlerFunc) (path string, stop context.CancelFunc, done chan error) {
	t.Helper()
	path = filepath.Join(sockDir(t), "o.sock")
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	done = make(chan error, 1)
	go func() { done <- Serve(ctx, path, h) }()
	waitSocket(t, path)
	return path, stop, done
}

// answer is what a request got: its body, or why it failed.
type answer struct {
	body string
	err  error
}

// get sends one request on the socket at path, in the background.
func get(path string) chan answer {
	out := make(chan answer, 1)
	hc := &http.Client{Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}}
	go func() {
		resp, err := hc.Get("http://seagull/")
		if err != nil {
			out <- answer{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		out <- answer{string(b), err}
	}()
	return out
}

// TestShutdownClosesUnusedConnections: connections that sent no request do not
// hold up the stop, and a request in flight still gets its answer.
func TestShutdownClosesUnusedConnections(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	path, stop, done := serveFor(t, func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "late")
	})
	unused, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer unused.Close()
	got := get(path)
	<-started // accepted after the unused one, so the server has both
	stop()

	// The server closes the unused connection while the request still runs.
	unused.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := unused.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("unused connection: %v, want it closed by the server", err)
	}
	select {
	case err := <-done:
		t.Fatalf("Serve returned %v with a request in flight", err)
	default:
	}
	close(release)
	if a := <-got; a.err != nil || a.body != "late" {
		t.Errorf("request in flight got %q, %v; want its answer", a.body, a.err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve still waits")
	}
}

// TestShutdownTimeoutIsNoFailure: a request that never ends is cut when its time
// is up, and Serve returns nil: the stop was asked for.
func TestShutdownTimeoutIsNoFailure(t *testing.T) {
	old := shutdownWait
	shutdownWait = 50 * time.Millisecond
	defer func() { shutdownWait = old }()

	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	path, stop, done := serveFor(t, func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	})
	got := get(path)
	<-started
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve still waits")
	}
	select {
	case a := <-got:
		if a.err == nil {
			t.Error("the cut request got an answer")
		}
	case <-time.After(3 * time.Second):
		t.Error("the request's connection is still open")
	}
}

// A connection accepted while the server stops is closed too.
func TestConnectionDuringTheStopIsClosed(t *testing.T) {
	u := &unusedConns{conns: map[net.Conn]bool{}}
	u.close()
	c, peer := net.Pipe()
	defer peer.Close()
	u.track(c, http.StateNew)
	_ = c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)) // nobody reads
	if _, err := c.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		c.Close()
		t.Errorf("write = %v, want a closed connection", err)
	}
}
