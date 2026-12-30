package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/lthiagol/seagull/internal/model"
)

// TestLogWriterSplitsAndStamps: lines split on newlines across writes, each
// stamped by its RFC3339 prefix, CRLF trimmed, and a last line without a
// newline flushed at the end.
func TestLogWriterSplitsAndStamps(t *testing.T) {
	var lines []model.LogLine
	w := &logWriter{stream: "stdout", lines: &lines}
	w.Write([]byte("2026-12-18T18:40:20.5Z first\n2026-12-18T18:40:2"))
	w.Write([]byte("1Z second\r\n"))
	w.Write([]byte("no timestamp here\n"))
	w.Write([]byte("2026-12-18T18:40:22Z tail without newline"))
	w.flush()

	at := func(sec int, nsec int) time.Time {
		return time.Date(2026, 12, 18, 18, 40, sec, nsec, time.UTC)
	}
	want := []model.LogLine{
		{Time: at(20, 500_000_000), Stream: "stdout", Text: "first"},
		{Time: at(21, 0), Stream: "stdout", Text: "second"},
		{Stream: "stdout", Text: "no timestamp here"},
		{Time: at(22, 0), Stream: "stdout", Text: "tail without newline"},
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(lines), len(want), lines)
	}
	for i := range want {
		if !lines[i].Time.Equal(want[i].Time) || lines[i].Stream != want[i].Stream || lines[i].Text != want[i].Text {
			t.Errorf("line %d = %+v, want %+v", i, lines[i], want[i])
		}
	}
}

// TestLogWriterStderrStream: the writer tags every line with its stream.
func TestLogWriterStderrStream(t *testing.T) {
	var lines []model.LogLine
	w := &logWriter{stream: "stderr", lines: &lines}
	w.Write([]byte("2026-12-18T18:40:20Z boom\n"))
	if len(lines) != 1 || lines[0].Stream != "stderr" || lines[0].Text != "boom" {
		t.Fatalf("lines = %+v", lines)
	}
}

// TestLogWriterCutsLongLine: a line past maxLogLine keeps its prefix and "…",
// the bytes after the cut are dropped up to the newline, the buffer never
// grows past the cap while the line is open, and the next line is intact.
func TestLogWriterCutsLongLine(t *testing.T) {
	var lines []model.LogLine
	w := &logWriter{stream: "stdout", lines: &lines}
	long := strings.Repeat("x", 10_000)
	for i := 0; i < len(long); i += 1000 {
		w.Write([]byte(long[i : i+1000]))
		if len(w.partial) > maxLogLine {
			t.Fatalf("partial grew to %d bytes, cap %d", len(w.partial), maxLogLine)
		}
	}
	w.Write([]byte("\nnext\n"))
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if want := strings.Repeat("x", maxLogLine) + "…"; lines[0].Text != want {
		t.Errorf("long line = %d bytes, want the %d-byte prefix and …", len(lines[0].Text), maxLogLine)
	}
	if lines[1].Text != "next" {
		t.Errorf("line after the long one = %q, want %q", lines[1].Text, "next")
	}
}

// TestLogWriterExactLimitNotCut: a line of exactly maxLogLine bytes is kept
// whole, with no "…".
func TestLogWriterExactLimitNotCut(t *testing.T) {
	var lines []model.LogLine
	w := &logWriter{stream: "stdout", lines: &lines}
	w.Write([]byte(strings.Repeat("y", maxLogLine) + "\n"))
	if len(lines) != 1 || lines[0].Text != strings.Repeat("y", maxLogLine) {
		t.Fatalf("exact-size line: %d lines, text %d bytes", len(lines), len(lines[0].Text))
	}
}

// TestReadLogsKeepsNewestOfLargeStream: a stream of short lines larger than
// 4 MiB (the old byte cap) is read to its end, so the newest lines are kept.
func TestReadLogsKeepsNewestOfLargeStream(t *testing.T) {
	var buf bytes.Buffer
	const n = 50000
	for i := 0; i < n; i++ {
		fmt.Fprintf(&buf, "2026-12-18T18:40:20Z %06d %s\n", i, strings.Repeat("z", 90))
	}
	if buf.Len() <= 4<<20 {
		t.Fatalf("stream is %d bytes, want more than 4 MiB", buf.Len())
	}
	lines, err := readLogs(&buf, true)
	if err != nil {
		t.Fatalf("readLogs: %v", err)
	}
	if len(lines) != n {
		t.Fatalf("got %d lines, want %d", len(lines), n)
	}
	if last := lines[n-1].Text; !strings.HasPrefix(last, fmt.Sprintf("%06d ", n-1)) {
		t.Errorf("last line = %.20q, want the newest", last)
	}
}

// TestLogsDeadlineReturnsLinesRead: a log stream that stalls is cut at the
// read deadline; the lines read so far come back with an error.
func TestLogsDeadlineReturnsLinesRead(t *testing.T) {
	old := logReadTimeout
	logReadTimeout = 200 * time.Millisecond
	defer func() { logReadTimeout = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/_ping"):
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
		case strings.HasSuffix(p, "/containers/shop-web-1/json"):
			fmt.Fprint(w, `{"Id":"abc123","Config":{"Tty":true,"Labels":{"com.docker.compose.project":"shop"}}}`)
		case strings.HasSuffix(p, "/containers/abc123/logs"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "2026-12-18T18:40:20Z one\n2026-12-18T18:40:21Z two\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	lines, err := rt.Logs(context.Background(), "shop", "shop-web-1", 10)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if len(lines) != 2 || lines[1].Text != "two" {
		t.Errorf("lines = %+v, want the two read", lines)
	}
}

// TestLogsBoundTheInspect: a daemon that never answers the inspect before a log
// read ends the read at its deadline too.
func TestLogsBoundTheInspect(t *testing.T) {
	old := logReadTimeout
	logReadTimeout = 50 * time.Millisecond
	defer func() { logReadTimeout = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}
	for name, read := range map[string]func(context.Context) error{
		"Logs": func(ctx context.Context) error {
			_, err := rt.Logs(ctx, "shop", "shop-web-1", 10)
			return err
		},
		"ContainerLogs": func(ctx context.Context) error {
			_, err := rt.ContainerLogs(ctx, "abc123", 10)
			return err
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- read(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s = %v, want the deadline", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s still waits for the inspect", name)
		}
		cancel()
	}
}

// failingReader fails before any byte.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("socket closed") }

// TestReadLogsKeepsRealErrors: a failed read is an error.
func TestReadLogsKeepsRealErrors(t *testing.T) {
	if _, err := readLogs(failingReader{}, true); err == nil {
		t.Fatal("a failed read returned no error")
	}
}

// fakeDaemon answers the Engine API calls Logs makes: the inspect of one
// container by name, and its logs by ID. It records the log requests.
type fakeDaemon struct {
	mu       sync.Mutex
	project  string // the project label the inspected container carries
	logsHits []string
}

func (d *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/shop-web-1/json"):
		fmt.Fprintf(w, `{"Id":"abc123","Config":{"Labels":{"com.docker.compose.project":%q}}}`, d.project)
	case strings.HasSuffix(p, "/containers/abc123/logs"):
		d.logsHits = append(d.logsHits, r.URL.Query().Get("tail"))
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

// TestLogsReadsCheckedContainerByIDWithClampedTail: after the label check the
// logs are read by the inspected container's ID, and the tail is clamped:
// 0 is the default, a huge tail is the maximum.
func TestLogsReadsCheckedContainerByIDWithClampedTail(t *testing.T) {
	d := &fakeDaemon{project: "shop"}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	for _, tail := range []int{0, 5000} {
		if _, err := rt.Logs(context.Background(), "shop", "shop-web-1", tail); err != nil {
			t.Fatalf("logs tail %d: %v", tail, err)
		}
	}
	if want := []string{"200", "1000"}; fmt.Sprint(d.logsHits) != fmt.Sprint(want) {
		t.Errorf("log reads tails = %v, want %v", d.logsHits, want)
	}

	d.project = "other"
	if _, err := rt.Logs(context.Background(), "shop", "shop-web-1", 10); err == nil {
		t.Error("a container of another project was read")
	}
	if len(d.logsHits) != 2 {
		t.Errorf("a refused container still read logs: %v", d.logsHits)
	}
}

// imageDaemon answers the calls InspectImage makes: the container inspect
// (image ID sha256:old, while the tag nginx:1.27 now points at sha256:new)
// and both images. It records the image inspects.
type imageDaemon struct {
	mu        sync.Mutex
	project   string
	imageHits []string
}

func (d *imageDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/shop-web-1/json"):
		fmt.Fprintf(w, `{"Id":"abc123","Image":"sha256:old","Config":{"Image":"nginx:1.27","Labels":{"com.docker.compose.project":%q}}}`, d.project)
	case strings.HasSuffix(p, "/images/sha256:old/json"):
		d.imageHits = append(d.imageHits, "old")
		fmt.Fprint(w, `{"Id":"sha256:old","RepoDigests":["nginx@sha256:d1","nginx@sha256:d2"],
			"Created":"2026-01-02T03:04:05.123Z","Size":1234,
			"Config":{"Entrypoint":["/e.sh"],"Cmd":["nginx","-g","daemon off;"],
			"ExposedPorts":{"443/tcp":{},"80/tcp":{}},"Labels":{"a":"b"},
			"Env":["PATH=/usr/bin","DB_PASSWORD=hunter2"]}}`)
	case strings.HasSuffix(p, "/images/nginx:1.27/json"), strings.HasSuffix(p, "/images/sha256:new/json"):
		d.imageHits = append(d.imageHits, "new")
		fmt.Fprint(w, `{"Id":"sha256:new"}`)
	default:
		if strings.Contains(p, "/images/") {
			d.imageHits = append(d.imageHits, p)
		}
		http.NotFound(w, r)
	}
}

// TestInspectImage: the image is read by the ID the container runs, not by
// its tag (moved to another image here), and maps to ImageInfo: first repo
// digest, parsed Created, sorted ports, env names without values.
func TestInspectImage(t *testing.T) {
	d := &imageDaemon{project: "shop"}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	info, err := rt.InspectImage(context.Background(), "shop", "shop-web-1")
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if info.ID != "sha256:old" || info.Digest != "nginx@sha256:d1" || info.Size != 1234 ||
		!info.Created.Equal(time.Date(2026, 1, 2, 3, 4, 5, 123e6, time.UTC)) {
		t.Errorf("info = %+v, want the image the container runs", info)
	}
	if fmt.Sprint(info.Entrypoint, info.Cmd, info.ExposedPorts, info.Labels, info.EnvNames) !=
		"[/e.sh] [nginx -g daemon off;] [443/tcp 80/tcp] map[a:b] [PATH DB_PASSWORD]" {
		t.Errorf("config = %+v", info)
	}
	if strings.Contains(fmt.Sprint(info), "hunter2") {
		t.Error("an env value left the runtime")
	}
	if _, err := rt.InspectImage(context.Background(), "shop", "missing-1"); err == nil || !strings.Contains(err.Error(), "no container") {
		t.Errorf("missing container: err = %v", err)
	}
}

// TestInspectImageRefusesOtherProject: a container of another project is
// refused before any image is inspected.
func TestInspectImageRefusesOtherProject(t *testing.T) {
	d := &imageDaemon{project: "other"}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	if _, err := rt.InspectImage(context.Background(), "shop", "shop-web-1"); err == nil || !strings.Contains(err.Error(), "not part of project") {
		t.Errorf("err = %v, want a refusal", err)
	}
	if len(d.imageHits) != 0 {
		t.Errorf("image inspects for a refused container: %v", d.imageHits)
	}
}

// TestRemote: ssh:// and tcp:// endpoints are remote, explicit or ambient.
func TestRemote(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	cases := []struct {
		host, ambient string
		want          bool
	}{
		{"", "", false},
		{"unix:///var/run/docker.sock", "", false},
		{"ssh://deploy@prod-1", "", true},
		{"tcp://10.0.0.5:2375", "", true},
		{"", "ssh://deploy@prod-1", true},
		{"unix:///var/run/docker.sock", "tcp://10.0.0.5:2375", false},
	}
	for _, c := range cases {
		t.Setenv("DOCKER_HOST", c.ambient)
		rt := &Runtime{DockerHost: c.host}
		if got := rt.Remote(); got != c.want {
			t.Errorf("DockerHost=%q ambient=%q: Remote()=%v, want %v", c.host, c.ambient, got, c.want)
		}
	}
}

// TestEnvPinsSDKEndpoint: compose runs against the endpoint the SDK client
// resolved, never a docker context: DOCKER_CONTEXT is dropped and DOCKER_HOST
// is set to the SDK's host (the local socket when nothing is configured).
func TestEnvPinsSDKEndpoint(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "prod")
	env, err := (&Runtime{}).env()
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	hosts := envValues(env, "DOCKER_HOST=")
	if len(hosts) != 1 || hosts[0] != "unix:///var/run/docker.sock" {
		t.Errorf("DOCKER_HOST entries = %q, want the local socket once", hosts)
	}
	if ctx := envValues(env, "DOCKER_CONTEXT="); len(ctx) != 0 {
		t.Errorf("DOCKER_CONTEXT leaked to compose: %q", ctx)
	}

	t.Setenv("DOCKER_HOST", "tcp://10.0.0.9:2375")
	env, err = (&Runtime{DockerHost: "ssh://deploy@prod-1"}).env()
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	if hosts := envValues(env, "DOCKER_HOST="); len(hosts) != 1 || hosts[0] != "ssh://deploy@prod-1" {
		t.Errorf("explicit DockerHost: DOCKER_HOST entries = %q, want ssh://deploy@prod-1 once", hosts)
	}
}

// TestSSHHostUsesConnectionHelper: an ssh:// endpoint is dialed through the
// docker CLI's connection helper, `ssh <host> docker system dial-stdio`. A
// fake ssh on PATH records its argv and fails with a stderr that echoes the
// URL's password: the error keeps the cause but not the password.
func TestSSHHostUsesConnectionHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	// The fake ssh reads the request's header block (up to the blank line)
	// before it fails: the client has written the whole request by then, so
	// the write never races the exit into a broken pipe.
	script := "#!/bin/sh\necho \"$@\" >> " + argv + "\n" +
		"while IFS= read -r line && [ \"$line\" != \"$(printf '\\r')\" ]; do :; done\n" +
		"echo 'refused ssh://deploy:hunter2@prod-1' >&2\nexit 255\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_HOST", "")

	rt := &Runtime{DockerHost: "ssh://deploy@prod-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // a hang fails, not blocks
	defer cancel()
	_, err := rt.ListContainers(ctx, "shop")
	if err == nil {
		t.Fatal("ListContainers over a failing ssh: want an error")
	}
	calls, _ := os.ReadFile(argv)
	if !strings.Contains(string(calls), "docker system dial-stdio") || !strings.Contains(string(calls), "prod-1") {
		t.Errorf("ssh argv = %q, want the dial-stdio helper to prod-1", calls)
	}
	if strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "ssh://***@prod-1") {
		t.Errorf("error = %v, want the ssh stderr with the password masked", err)
	}
}

// TestSSHHostRejectsPassword: the connection helper refuses a password in the
// ssh:// URL, and the error does not echo it.
func TestSSHHostRejectsPassword(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	_, err := (&Runtime{DockerHost: "ssh://deploy:hunter2@prod-1"}).ListContainers(context.Background(), "shop")
	if err == nil || !strings.Contains(err.Error(), "plain-text password") {
		t.Fatalf("err = %v, want the plain-text password refusal", err)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error leaks the password: %v", err)
	}
}

// envValues returns the values of env entries with the given prefix.
func envValues(env []string, prefix string) []string {
	var out []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, prefix); ok {
			out = append(out, v)
		}
	}
	return out
}

// pingServer is a fake daemon that answers _ping and an empty container
// list, counting the pings.
func pingServer(t *testing.T, pings *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			pings.Add(1)
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			fmt.Fprint(w, "[]")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// countingRuntime is a Runtime whose client factory counts constructions.
func countingRuntime(host *string, builds *atomic.Int32) *Runtime {
	rt := &Runtime{}
	rt.newClient = func() (*dockerclient.Client, error) {
		builds.Add(1)
		return dockerclient.NewClientWithOpts(dockerclient.WithHost(*host), dockerclient.WithAPIVersionNegotiation())
	}
	return rt
}

// TestClientReusedAcrossCalls: many calls, concurrent ones included, build
// one client and negotiate the API version once (one ping per client).
func TestClientReusedAcrossCalls(t *testing.T) {
	var pings, builds atomic.Int32
	srv := pingServer(t, &pings)
	host := "tcp://" + strings.TrimPrefix(srv.URL, "http://")
	rt := countingRuntime(&host, &builds)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := rt.AllNetworks(context.Background()); err == nil {
		t.Error("AllNetworks: want the fake's 404") // a daemon answer, not a conn failure
	}
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	if n := builds.Load(); n != 1 {
		t.Errorf("clients built = %d, want 1", n)
	}
	if n := pings.Load(); n != 1 {
		t.Errorf("pings = %d, want negotiation once per client", n)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	if n := builds.Load(); n != 2 {
		t.Errorf("clients built after Close = %d, want 2", n)
	}
}

// TestClientRebuiltAfterConnectionFailure: once the daemon behind a cached
// client dies (as an ssh helper can), the client is dropped and the next
// call builds a fresh one instead of reusing the broken one forever.
func TestClientRebuiltAfterConnectionFailure(t *testing.T) {
	var pings, builds atomic.Int32
	first := httptest.NewServer(http.NotFoundHandler())
	host := "tcp://" + strings.TrimPrefix(first.URL, "http://")
	first.Close()
	rt := countingRuntime(&host, &builds)

	// A failed first build is not cached.
	if _, err := rt.ListContainers(context.Background(), "shop"); err == nil || !connFailure(err) {
		t.Fatalf("err = %v, want a connection failure", err)
	}
	srv := pingServer(t, &pings)
	host = "tcp://" + strings.TrimPrefix(srv.URL, "http://")
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	// The cached client's daemon dies mid-life: that call fails and drops it.
	srv.CloseClientConnections()
	srv.Close()
	if _, err := rt.ListContainers(context.Background(), "shop"); err == nil || !connFailure(err) {
		t.Fatalf("err = %v, want a connection failure", err)
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("clients built = %d, want 2 (cached until the failure)", n)
	}
	next := pingServer(t, &pings)
	host = "tcp://" + strings.TrimPrefix(next.URL, "http://")
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatalf("after the failure: %v", err)
	}
	if n := builds.Load(); n != 3 {
		t.Errorf("clients built = %d, want 3 (one rebuild after the failure)", n)
	}
}

// TestConnFailureIgnoresDaemonAnswers: a daemon's error answer or a
// cancelled call keeps the client.
func TestConnFailureIgnoresDaemonAnswers(t *testing.T) {
	for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, errors.New("no such container")} {
		if connFailure(err) {
			t.Errorf("connFailure(%v) = true, want false", err)
		}
	}
}

// TestBurstsShareConnections: lockstep bursts of polls reuse a bounded pool
// of connections (on ssh://, one ssh session each) instead of dialing per
// call: 15 concurrent calls x 3 cycles through build's real options open at
// most maxConnsPerHost connections.
func TestBurstsShareConnections(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			time.Sleep(50 * time.Millisecond) // calls overlap
			fmt.Fprint(w, "[]")
		default:
			http.NotFound(w, r)
		}
	}))
	var conns atomic.Int32
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}
	for cycle := 0; cycle < 3; cycle++ {
		var wg sync.WaitGroup
		for i := 0; i < 15; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	if n := conns.Load(); n > maxConnsPerHost {
		t.Errorf("connections = %d over 3 bursts, want <= %d", n, maxConnsPerHost)
	}
}

// TestBuildDefaultsToLocalSocket: no DockerHost and no DOCKER_HOST reach the
// local unix socket, as the SDK's own client does.
func TestBuildDefaultsToLocalSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
			return
		}
		fmt.Fprint(w, "[]")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	old := defaultHost
	defaultHost = "unix://" + sock
	defer func() { defaultHost = old }()
	t.Setenv("DOCKER_HOST", "")

	if _, err := (&Runtime{}).ListContainers(context.Background(), "shop"); err != nil {
		t.Fatalf("local socket: %v", err)
	}
}

// TestHungPingHonoursCallerCtx: while one build hangs on the daemon's
// _ping, another caller gives up on its own ctx instead of queueing behind
// it, and the hung build fails at pingTimeout, uncached.
func TestHungPingHonoursCallerCtx(t *testing.T) {
	old := pingTimeout
	pingTimeout = time.Second
	defer func() { pingTimeout = old }()
	release := make(chan struct{})
	var hang atomic.Bool
	hang.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			if hang.Load() {
				select {
				case <-release:
				case <-r.Context().Done():
				}
				return
			}
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
			return
		}
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	host := "tcp://" + strings.TrimPrefix(srv.URL, "http://")
	var builds atomic.Int32
	rt := countingRuntime(&host, &builds)

	first := make(chan error, 1)
	go func() {
		_, err := rt.ListContainers(context.Background(), "shop")
		first <- err
	}()
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := rt.ListContainers(ctx, "shop")
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("second caller: err = %v after %s, want its own deadline promptly", err, time.Since(start))
	}
	if err := <-first; err == nil {
		t.Fatal("first caller: want the ping timeout")
	}
	hang.Store(false)
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatalf("after the hung build: %v", err)
	}
	if n := builds.Load(); n != 2 {
		t.Errorf("builds = %d, want 2 (the hung one not cached)", n)
	}
}

// TestDropClassification: which errors drop the shared client.
func TestDropClassification(t *testing.T) {
	cases := []struct {
		err  error
		drop bool
	}{
		{io.EOF, true},
		{fmt.Errorf("read: %w", io.ErrUnexpectedEOF), true},
		{fmt.Errorf("read: %w", syscall.ECONNRESET), true},
		{fmt.Errorf("write: %w", syscall.EPIPE), true},
		{&net.OpError{Op: "dial", Err: errors.New("refused")}, true},
		{errors.New("command [ssh -- prod-1 docker system dial-stdio] has exited with exit status 255"), true},
		{errors.New("Error response from daemon: client version 1.51 is too new. Maximum supported API version is 1.43"), true},
		{errors.New("Error response from daemon: No such container: web"), false},
		{context.Canceled, false},
		{fmt.Errorf("list: %w", context.DeadlineExceeded), false},
		{nil, false},
	}
	for _, c := range cases {
		if got := connFailure(c.err) || versionMismatch(c.err); got != c.drop {
			t.Errorf("drop(%v) = %v, want %v", c.err, got, c.drop)
		}
	}
}

// TestVersionMismatchDropsClient: a daemon downgraded under a cached client
// answers "too new"; the client is dropped and the next call renegotiates.
func TestVersionMismatchDropsClient(t *testing.T) {
	var tooNew atomic.Bool
	var pings atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			pings.Add(1)
			w.Header().Set("Api-Version", "1.41")
			fmt.Fprint(w, "OK")
		case tooNew.Load():
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"message":"client version 1.41 is too new. Maximum supported API version is 1.40"}`)
		default:
			fmt.Fprint(w, "[]")
		}
	}))
	t.Cleanup(srv.Close)
	host := "tcp://" + strings.TrimPrefix(srv.URL, "http://")
	var builds atomic.Int32
	rt := countingRuntime(&host, &builds)
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	tooNew.Store(true)
	if _, err := rt.ListContainers(context.Background(), "shop"); err == nil {
		t.Fatal("want the version refusal")
	}
	tooNew.Store(false)
	if _, err := rt.ListContainers(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
	if n := builds.Load(); n != 2 {
		t.Errorf("builds = %d, want 2 (renegotiated after the refusal)", n)
	}
}

// bindDaemon answers the one container list AllBinds makes: a project's
// container with a bind and a volume mount, and an unlabelled one with a bind.
// It refuses a list that is not all states.
type bindDaemon struct{}

func (bindDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/json"):
		if r.URL.Query().Get("all") != "1" {
			http.Error(w, "stopped containers not listed", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `[
			{"Id":"c1","Names":["/shop-web-1"],"Labels":{"com.docker.compose.project":"shop"},
			 "Mounts":[{"Type":"bind","Source":"/srv/repos/abc/hello.txt","Destination":"/x"},
			           {"Type":"volume","Name":"data","Source":"/var/lib/docker/volumes/data/_data","Destination":"/d"}]},
			{"Id":"c2","Names":["/loose"],"Labels":{},
			 "Mounts":[{"Type":"bind","Source":"/srv/repos/def","Destination":"/y"}]}]`)
	default:
		http.NotFound(w, r)
	}
}

// TestAllBindsListsBindMountsOnly: every container's bind sources, in any
// state and project; named volumes are not bind sources.
func TestAllBindsListsBindMountsOnly(t *testing.T) {
	srv := httptest.NewServer(bindDaemon{})
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	got, err := rt.AllBinds(context.Background())
	if err != nil {
		t.Fatalf("AllBinds: %v", err)
	}
	want := []model.Bind{
		{Project: "shop", Container: "shop-web-1", Source: "/srv/repos/abc/hello.txt"},
		{Project: "", Container: "loose", Source: "/srv/repos/def"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("binds = %+v, want %+v", got, want)
	}
}

// TestInventoryDaemon: a real daemon lists a compose-labelled container with
// its project and service set, a standalone one with neither, and the image
// both run as used. The two containers are removed afterwards. Skips in short
// mode and without a daemon.
func TestInventoryDaemon(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping daemon test")
	}
	rt := &Runtime{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := rt.ListContainers(ctx, "orc-ping"); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}

	suffix := fmt.Sprint(time.Now().UnixNano())
	project := "inv-" + suffix
	labelled, loose := "inv-"+suffix+"-web", "inv-"+suffix+"-loose"
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", labelled, loose).Run() })
	for _, args := range [][]string{
		{"--name", labelled, "--label", "com.docker.compose.project=" + project, "--label", "com.docker.compose.service=web"},
		{"--name", loose},
	} {
		run := append([]string{"run", "-d"}, append(args, "busybox:1.37", "sleep", "infinity")...)
		if out, err := exec.Command("docker", run...).CombinedOutput(); err != nil {
			t.Fatalf("docker run %v: %v: %s", args, err, out)
		}
	}

	inv, err := rt.Inventory(ctx)
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	ct := map[string]model.InvContainer{}
	for _, c := range inv.Containers {
		ct[c.Name] = c
	}
	web, ok := ct[labelled]
	if !ok || web.Project != project || web.Service != "web" || web.State != "running" || web.StartedAt.IsZero() {
		t.Errorf("labelled container = %+v (listed %v), want project %s, service web, running", web, ok, project)
	}
	if l, ok := ct[loose]; !ok || l.Project != "" || l.Service != "" {
		t.Errorf("standalone container = %+v (listed %v), want no project or service", l, ok)
	}
	for _, img := range inv.Images {
		if img.ID == web.ImageID {
			// Other containers on the host may run the same image too.
			if img.Unused || !slices.Contains(img.UsedBy, labelled) || !slices.Contains(img.UsedBy, loose) {
				t.Errorf("busybox image = %+v, want used by both containers", img)
			}
			return
		}
	}
	t.Errorf("image %s of the labelled container is not listed", web.ImageID)
}

// inventoryDaemon answers the reads Inventory makes for one host: a compose
// container with a bind and a volume mount, a stopped standalone one, and one
// that is gone by the time it is inspected. Its disk usage gives data's size.
type inventoryDaemon struct{}

func (inventoryDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/json"):
		fmt.Fprint(w, `[
			{"Id":"c1","Names":["/shop-web-1"],"Image":"nginx:1.27","ImageID":"sha256:img1","State":"running",
			 "Status":"Up 2 minutes (healthy)","Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web"},
			 "NetworkSettings":{"Networks":{"shop_default":{}}},
			 "Mounts":[{"Type":"bind","Source":"/srv/repos/abc/hello.txt","Destination":"/x"},
			           {"Type":"volume","Name":"data","Source":"/var/lib/docker/volumes/data/_data","Destination":"/d"}]},
			{"Id":"c2","Names":["/loose"],"Image":"busybox:1.37","ImageID":"sha256:img2","State":"exited",
			 "Status":"Exited (0) 1 hour ago","Labels":{},"NetworkSettings":{"Networks":{}},"Mounts":[]},
			{"Id":"c3","Names":["/gone"],"Image":"busybox:1.37","ImageID":"sha256:img2","State":"running",
			 "Status":"Up 1 second (health: starting)","Labels":{},"NetworkSettings":{"Networks":{}},"Mounts":[]}]`)
	case strings.Contains(p, "/containers/") && strings.HasSuffix(p, "/json"):
		parts := strings.Split(p, "/")
		if parts[len(parts)-2] == "c3" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"No such container: c3"}`)
			return
		}
		fmt.Fprint(w, `{"Id":"c1","State":{"Status":"running","StartedAt":"2026-01-02T03:04:05.123456789Z"}}`)
	case strings.HasSuffix(p, "/images/json"):
		fmt.Fprint(w, `[
			{"Id":"sha256:img1","RepoTags":["nginx:1.27"],"Size":100,"Created":1767225845},
			{"Id":"sha256:img2","RepoTags":["busybox:1.37","<none>:<none>"],"Size":50,"Created":1767225845}]`)
	case strings.HasSuffix(p, "/volumes"):
		fmt.Fprint(w, `{"Volumes":[{"Name":"data","Driver":"local","CreatedAt":"2026-01-02T05:04:05+02:00","Labels":{"com.docker.compose.project":"shop"}},
			{"Name":"cache","Driver":"local"},{"Name":"odd","Driver":"plug","CreatedAt":"yesterday"}],"Warnings":null}`)
	case strings.HasSuffix(p, "/networks"):
		fmt.Fprint(w, `[{"Name":"bridge","Driver":"bridge","Created":"2026-01-02T03:04:05.5Z"},{"Name":"host","Driver":"host"},{"Name":"none","Driver":"null"},
			{"Name":"shop_default","Driver":"bridge","Labels":{"com.docker.compose.project":"shop"}},
			{"Name":"old_net","Driver":"bridge"}]`)
	case strings.HasSuffix(p, "/system/df"):
		fmt.Fprint(w, `{"Volumes":[{"Name":"data","CreatedAt":"2026-01-02T05:04:05+02:00","UsageData":{"Size":42,"RefCount":1}}]}`)
	default:
		http.NotFound(w, r)
	}
}

// inventoryRuntime is a runtime on a fake daemon serving d.
func inventoryRuntime(t *testing.T, d http.Handler) *Runtime {
	t.Helper()
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

// checkInventoryShape pins what the inventory keeps of the fake daemon's host:
// the sizes the walk gave (shop's data, cache unknown), health from the list,
// the start time from the inspect, bind sources reduced to destinations, the
// gone container dropped, and builtin networks never unused.
func checkInventoryShape(t *testing.T, inv model.HostInventory, size int64) {
	t.Helper()
	ct := map[string]model.InvContainer{}
	for _, c := range inv.Containers {
		ct[c.Name] = c
	}
	web := ct["shop-web-1"]
	if len(inv.Containers) != 2 || web.Health != "healthy" || web.Project != "shop" || web.Service != "web" ||
		!web.StartedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)) ||
		fmt.Sprint(web.Volumes) != "[bind:/x data]" || fmt.Sprint(web.Networks) != "[shop_default]" {
		t.Errorf("shop-web-1 = %+v (containers %d), want healthy, started 2026-01-02T03:04:05.123456789Z, volumes [bind:/x data]", web, len(inv.Containers))
	}
	if strings.Contains(fmt.Sprint(inv), "/srv/repos") {
		t.Error("a bind source (a host path) left the runtime")
	}
	if loose := ct["loose"]; loose.Health != "" || loose.Project != "" || loose.State != "exited" {
		t.Errorf("loose = %+v, want exited, no health, no project", loose)
	}
	for _, img := range inv.Images {
		if img.ID == "sha256:img2" && fmt.Sprint(img.Tags) != "[busybox:1.37]" {
			t.Errorf("busybox image tags = %v, want the <none> tag dropped", img.Tags)
		}
	}
	vol := map[string]model.InvVolume{}
	for _, v := range inv.Volumes {
		vol[v.Name] = v
	}
	if vol["data"].Size != size || vol["data"].Project != "shop" || vol["data"].Unused || vol["cache"].Size != -1 || !vol["cache"].Unused {
		t.Errorf("volumes = %+v, want data of size %d (in use), cache of size -1 (unused)", vol, size)
	}
	if want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC); vol["data"].Created != want || !vol["cache"].Created.IsZero() || !vol["odd"].Created.IsZero() {
		t.Errorf("volumes made at %v, %v and %v, want %v and none for no date and a bad one", vol["data"].Created, vol["cache"].Created, vol["odd"].Created, want)
	}
	for _, n := range inv.Networks {
		want := time.Time{}
		if n.Name == "bridge" {
			want = time.Date(2026, 1, 2, 3, 4, 5, 500_000_000, time.UTC)
		}
		if n.Created != want {
			t.Errorf("network %s made at %v, want %v", n.Name, n.Created, want)
		}
		switch n.Name {
		case "bridge", "host", "none":
			if !n.Builtin || n.Unused {
				t.Errorf("builtin network %s = %+v, want builtin and never unused", n.Name, n)
			}
		case "old_net":
			if !n.Unused {
				t.Errorf("old_net = %+v, want unused", n)
			}
		}
	}
}

// readInventory is one inventory read that must work.
func readInventory(t *testing.T, rt *Runtime) model.HostInventory {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel() // the caller is gone once it has its answer
	inv, err := rt.Inventory(ctx)
	if err != nil {
		t.Fatalf("Inventory: %v", err)
	}
	return inv
}

// readingSizes reports whether rt reads the volume sizes now.
func readingSizes(rt *Runtime) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sizesStop != nil
}

// waitSizes waits for the end of rt's read of the volume sizes.
func waitSizes(t *testing.T, rt *Runtime) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); readingSizes(rt); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the read of the volume sizes did not end")
		}
	}
}

// TestInventoryShapesTheHost: with disk usage read, the inventory keeps the
// sizes, health, start times, redacted binds, dropped gone containers and
// never-unused builtin networks.
func TestInventoryShapesTheHost(t *testing.T) {
	rt := inventoryRuntime(t, inventoryDaemon{})
	readInventory(t, rt)
	waitSizes(t, rt)
	checkInventoryShape(t, readInventory(t, rt), 42)
}

// sizesDaemon is an inventoryDaemon whose disk usage waits for the test: it
// answers with the size of data sent on answer (-1: it fails), or tells on
// ended that the client gave up.
type sizesDaemon struct {
	inventoryDaemon
	reads  atomic.Int32
	answer chan int64
	ended  chan struct{}
}

func (d *sizesDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/system/df") {
		d.inventoryDaemon.ServeHTTP(w, r)
		return
	}
	d.reads.Add(1)
	select {
	case size := <-d.answer:
		if size < 0 {
			http.Error(w, "disk usage broke", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"Volumes":[{"Name":"data","CreatedAt":"2026-01-02T05:04:05+02:00","UsageData":{"Size":%d,"RefCount":1}}]}`, size)
	case <-r.Context().Done():
		d.ended <- struct{}{}
	}
}

// send answers the disk usage read in flight and waits until rt has taken it.
func (d *sizesDaemon) send(t *testing.T, rt *Runtime, size int64) {
	t.Helper()
	select {
	case d.answer <- size:
	case <-time.After(10 * time.Second):
		t.Fatal("no disk usage read to answer")
	}
	waitSizes(t, rt)
}

// waitEnded waits for the client to give up a disk usage read.
func (d *sizesDaemon) waitEnded(t *testing.T) {
	t.Helper()
	select {
	case <-d.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the disk usage read was not ended")
	}
}

func newSizesDaemon() *sizesDaemon {
	return &sizesDaemon{answer: make(chan int64), ended: make(chan struct{}, 8)}
}

// TestInventoryDoesNotWaitForVolumeSizes: while the daemon sizes its volumes,
// inventory reads answer with the sizes unknown and start no second walk. The
// walk goes on after the read that started it, and gives the sizes.
func TestInventoryDoesNotWaitForVolumeSizes(t *testing.T) {
	d := newSizesDaemon()
	rt := inventoryRuntime(t, d)
	for range 3 {
		checkInventoryShape(t, readInventory(t, rt), -1)
	}
	d.send(t, rt, 42)
	checkInventoryShape(t, readInventory(t, rt), 42)
	if n := d.reads.Load(); n != 1 {
		t.Errorf("disk usage reads = %d, want 1", n)
	}
}

// TestVolumeSizesAreKept: the sizes serve for volumeSizesTTL, and go on doing so
// during the next read and after one that failed, which is tried again only
// after volumeSizesRetry.
func TestVolumeSizesAreKept(t *testing.T) {
	d := newSizesDaemon()
	rt := inventoryRuntime(t, d)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var passed atomic.Int64
	rt.now = func() time.Time { return start.Add(time.Duration(passed.Load())) }

	readInventory(t, rt)
	d.send(t, rt, 42)
	for _, step := range []struct {
		wait   time.Duration
		size   int64
		reads  bool
		answer int64
	}{
		{wait: 10*time.Minute - time.Second, size: 42},
		{wait: time.Second, size: 42, reads: true, answer: -1},
		{wait: time.Minute - time.Second, size: 42},
		{wait: time.Second, size: 42, reads: true, answer: 50},
		{wait: 10*time.Minute - time.Second, size: 50},
	} {
		at := time.Duration(passed.Add(int64(step.wait)))
		checkInventoryShape(t, readInventory(t, rt), step.size)
		if got := readingSizes(rt); got != step.reads {
			t.Fatalf("after %v: reading the sizes = %t, want %t", at, got, step.reads)
		}
		if step.reads {
			d.send(t, rt, step.answer)
		}
	}
}

// TestVolumeMadeAgainHasNoSize: the kept size is of the volume that was measured,
// not of a new one with its name.
func TestVolumeMadeAgainHasNoSize(t *testing.T) {
	d := newSizesDaemon()
	rt := inventoryRuntime(t, d)
	readInventory(t, rt)
	d.send(t, rt, 42)
	rt.mu.Lock()
	rt.sizes = map[volumeKey]int64{{"data", "2025-12-01T05:04:05+02:00"}: 42}
	rt.mu.Unlock()
	checkInventoryShape(t, readInventory(t, rt), -1)
}

// TestBrokenVolumeSizesReadDropsTheClient: as after any other call whose
// connection broke, the next call builds a new client.
func TestBrokenVolumeSizesReadDropsTheClient(t *testing.T) {
	d := inventoryDaemon{}
	rt := inventoryRuntime(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/system/df") {
			panic(http.ErrAbortHandler) // cuts the connection
		}
		d.ServeHTTP(w, r)
	}))
	readInventory(t, rt)
	waitSizes(t, rt)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.cli != nil {
		t.Error("the client whose connection broke is kept")
	}
}

// TestVolumeSizesReadIsBounded: a disk usage that hangs is given up at
// volumeSizesBound. The sizes stay unknown and it is not tried again at once.
func TestVolumeSizesReadIsBounded(t *testing.T) {
	old := volumeSizesBound
	volumeSizesBound = 50 * time.Millisecond
	t.Cleanup(func() { volumeSizesBound = old })
	d := newSizesDaemon()
	rt := inventoryRuntime(t, d)
	readInventory(t, rt)
	waitSizes(t, rt)
	checkInventoryShape(t, readInventory(t, rt), -1)
	if readingSizes(rt) {
		t.Error("the sizes are read again right after a read that failed")
	}
	// Volumes too big to size in time wait as long as after a good read.
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if wait := time.Until(rt.sizesNext); wait < volumeSizesTTL/2 {
		t.Errorf("next read in %v, want about %v", wait, volumeSizesTTL)
	}
}

// TestCloseEndsVolumeSizesRead: Close ends the read in flight, and a caller that
// still holds the Runtime starts no other one.
func TestCloseEndsVolumeSizesRead(t *testing.T) {
	d := newSizesDaemon()
	rt := inventoryRuntime(t, d)
	readInventory(t, rt)
	for deadline := time.Now().Add(10 * time.Second); d.reads.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no disk usage read started")
		}
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	d.waitEnded(t)
	waitSizes(t, rt)
	rt.mu.Lock()
	rt.sizesNext = time.Time{} // due
	rt.mu.Unlock()
	checkInventoryShape(t, readInventory(t, rt), -1)
	if readingSizes(rt) {
		t.Error("a closed Runtime reads the volume sizes")
	}
}

// inspectDaemon lists n containers, c00 named w00 and so on, each started that
// many seconds past the minute, and counts the inspects in flight. The inspects
// take a moment, so concurrent ones overlap.
type inspectDaemon struct {
	n        int
	hold     chan struct{}            // when set, inspects wait until it closes
	fail     map[string]time.Duration // the inspects that fail, after that long
	inFlight atomic.Int32
	maxSeen  atomic.Int32
}

func (d *inspectDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/json"):
		var list []string
		for i := range d.n {
			list = append(list, fmt.Sprintf(`{"Id":"c%02d","Names":["/w%02d"],"Image":"busybox:1.37","ImageID":"sha256:img","State":"running","Status":"Up","NetworkSettings":{"Networks":{}},"Mounts":[]}`, i, i))
		}
		fmt.Fprint(w, "["+strings.Join(list, ",")+"]")
	case strings.Contains(p, "/containers/") && strings.HasSuffix(p, "/json"):
		now := d.inFlight.Add(1)
		defer d.inFlight.Add(-1)
		for {
			m := d.maxSeen.Load()
			if now <= m || d.maxSeen.CompareAndSwap(m, now) {
				break
			}
		}
		id := path.Base(path.Dir(p))
		if wait, ok := d.fail[id]; ok {
			time.Sleep(wait)
			http.Error(w, "no "+id, http.StatusInternalServerError)
			return
		}
		if d.hold != nil {
			<-d.hold
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		fmt.Fprintf(w, `{"Id":%q,"State":{"Status":"running","StartedAt":"2026-01-02T03:04:%sZ"}}`, id, id[1:])
	case strings.HasSuffix(p, "/images/json"):
		fmt.Fprint(w, `[]`)
	case strings.HasSuffix(p, "/volumes"):
		fmt.Fprint(w, `{"Volumes":[],"Warnings":null}`)
	case strings.HasSuffix(p, "/networks"):
		fmt.Fprint(w, `[]`)
	case strings.HasSuffix(p, "/system/df"):
		fmt.Fprint(w, `{"Volumes":[]}`)
	default:
		http.NotFound(w, r)
	}
}

// inspectCalls are the calls that inspect every container they list; each
// returns "name start-second" per container, in the order of the answer.
var inspectCalls = map[string]func(context.Context, *Runtime) ([]string, error){
	"ListContainers": func(ctx context.Context, rt *Runtime) (out []string, err error) {
		cs, err := rt.ListContainers(ctx, "shop")
		for _, c := range cs {
			out = append(out, fmt.Sprintf("%s %02d", c.Name, c.StartedAt.Second()))
		}
		return out, err
	},
	"Inventory": func(ctx context.Context, rt *Runtime) (out []string, err error) {
		inv, err := rt.Inventory(ctx)
		for _, c := range inv.Containers {
			out = append(out, fmt.Sprintf("%s %02d", c.Name, c.StartedAt.Second()))
		}
		return out, err
	},
}

// TestInspectsInBoundedConcurrency: the inspects of many containers run a few
// at a time, never more than inspectConcurrency, and not one by one. Each
// container gets its own answer, in the order of the list.
func TestInspectsInBoundedConcurrency(t *testing.T) {
	var want []string
	for i := range 24 {
		want = append(want, fmt.Sprintf("w%02d %02d", i, i))
	}
	for name, call := range inspectCalls {
		t.Run(name, func(t *testing.T) {
			d := &inspectDaemon{n: 24}
			got, err := call(context.Background(), inventoryRuntime(t, d))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("containers = %v, want %v", got, want)
			}
			if m := d.maxSeen.Load(); m <= 1 || m > inspectConcurrency {
				t.Errorf("most inspects in flight = %d, want between 2 and %d", m, inspectConcurrency)
			}
		})
	}
}

// TestInspectsLeaveConnectionsToOthers: with every inspect of a call hanging,
// another call on the host is still answered.
func TestInspectsLeaveConnectionsToOthers(t *testing.T) {
	for name, call := range inspectCalls {
		t.Run(name, func(t *testing.T) {
			d := &inspectDaemon{n: 24, hold: make(chan struct{})}
			rt := inventoryRuntime(t, d)
			done := make(chan error, 1)
			go func() {
				_, err := call(context.Background(), rt)
				done <- err
			}()
			for deadline := time.Now().Add(10 * time.Second); d.inFlight.Load() < inspectConcurrency; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Errorf("inspects in flight = %d, want %d", d.inFlight.Load(), inspectConcurrency)
					break
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if _, err := rt.AllNetworks(ctx); err != nil {
				t.Errorf("AllNetworks beside the inspects: %v", err)
			}
			close(d.hold)
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// TestInspectFailureNamesTheFirstContainer: of several failed inspects, the
// error is that of the first container listed, whichever failed first.
func TestInspectFailureNamesTheFirstContainer(t *testing.T) {
	for name, call := range inspectCalls {
		t.Run(name, func(t *testing.T) {
			d := &inspectDaemon{n: 6, fail: map[string]time.Duration{"c01": 30 * time.Millisecond, "c02": 0}}
			got, err := call(context.Background(), inventoryRuntime(t, d))
			if want := "inspect w01: Error response from daemon: no c01"; err == nil || err.Error() != want || len(got) != 0 {
				t.Errorf("%v, error %v; want only the error %q", got, err, want)
			}
		})
	}
}

// TestListContainersLeavesOutGoneContainer: a container removed between the
// list and its inspect is left out, and the others are read.
func TestListContainersLeavesOutGoneContainer(t *testing.T) {
	got, err := inventoryRuntime(t, inventoryDaemon{}).ListContainers(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	if want := []string{"loose", "shop-web-1"}; !slices.Equal(names, want) {
		t.Errorf("containers = %v, want %v", names, want)
	}
}

// containerDaemon answers the reads ContainerLogs and ContainerStats make:
// abc123 is a running container of another project, stop1 a stopped one, and
// anything else is not found. It records the log and stats reads it serves.
type containerDaemon struct {
	mu   sync.Mutex
	hits []string // "logs:<tail>" and "stats:<stream>", in call order
}

// statsV2 is one sample of a cgroup v2 container: CPU 50% of four CPUs (the
// delta is an eighth of the system's), memory 100 MiB less 20 MiB of inactive
// file, two network interfaces and block reads by two spellings of the op.
const statsV2 = `{"read":"2026-12-23T10:00:00Z",
	"cpu_stats":{"cpu_usage":{"total_usage":1500000000},"system_cpu_usage":14000000000,"online_cpus":4},
	"precpu_stats":{"cpu_usage":{"total_usage":1000000000},"system_cpu_usage":10000000000},
	"memory_stats":{"usage":104857600,"limit":1073741824,"stats":{"inactive_file":20971520,"file":50331648}},
	"pids_stats":{"current":7},
	"networks":{"eth0":{"rx_bytes":1000,"tx_bytes":2000},"eth1":{"rx_bytes":500,"tx_bytes":0}},
	"blkio_stats":{"io_service_bytes_recursive":[{"op":"Read","value":4096},{"op":"write","value":8192},{"op":"Total","value":12288},{"op":"read","value":1024}]}}`

// statsV1 is a cgroup v1 container with no online_cpus: its CPUs are the
// per-CPU list (two), and its memory drops total_inactive_file, not cache.
const statsV1 = `{"read":"2026-12-23T10:00:01Z",
	"cpu_stats":{"cpu_usage":{"total_usage":1500000000,"percpu_usage":[1,2]},"system_cpu_usage":14000000000},
	"precpu_stats":{"cpu_usage":{"total_usage":1000000000},"system_cpu_usage":10000000000},
	"memory_stats":{"usage":104857600,"limit":1073741824,"stats":{"total_inactive_file":31457280,"cache":52428800}}}`

func (d *containerDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/_ping"):
		w.Header().Set("Api-Version", "1.41")
		fmt.Fprint(w, "OK")
	case strings.HasSuffix(p, "/containers/abc123/json"):
		fmt.Fprint(w, `{"Id":"abc123","State":{"Running":true},"Config":{"Labels":{"com.docker.compose.project":"other"}}}`)
	case strings.HasSuffix(p, "/containers/stop1/json"):
		fmt.Fprint(w, `{"Id":"stop1","State":{"Running":false},"Config":{}}`)
	case strings.HasSuffix(p, "/containers/abc123/logs"):
		d.hits = append(d.hits, "logs:"+r.URL.Query().Get("tail"))
		w.WriteHeader(http.StatusOK)
		// A non-TTY log is multiplexed: each frame names its stream.
		io.WriteString(stdcopy.NewStdWriter(w, stdcopy.Stdout), "2026-12-18T18:40:20Z one\n")
		io.WriteString(stdcopy.NewStdWriter(w, stdcopy.Stderr), "2026-12-18T18:40:21Z two\n")
	case strings.HasSuffix(p, "/containers/abc123/stats"):
		d.hits = append(d.hits, "stats:"+r.URL.Query().Get("stream"))
		if r.URL.Query().Get("one-shot") == "1" || r.URL.Query().Get("one-shot") == "true" {
			// The real daemon sends no previous sample on one-shot.
			fmt.Fprint(w, `{"read":"2026-12-18T18:40:20Z","cpu_stats":{"cpu_usage":{"total_usage":400000000},"system_cpu_usage":800000000000,"online_cpus":2},"precpu_stats":{}}`)
			return
		}
		fmt.Fprint(w, statsV2)
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"No such container"}`)
	}
}

// TestContainerLogsByIDFakeDaemon: a container is read by its ID whatever its
// project (abc123 is another project's), its multiplexed stream splits into
// stdout and stderr, and an unknown one is model.ErrNoContainer.
func TestContainerLogsByIDFakeDaemon(t *testing.T) {
	d := &containerDaemon{}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}

	lines, err := rt.ContainerLogs(context.Background(), "abc123", 0)
	if err != nil {
		t.Fatalf("ContainerLogs: %v", err)
	}
	if len(lines) != 2 || lines[0].Stream != "stdout" || lines[0].Text != "one" ||
		lines[1].Stream != "stderr" || lines[1].Text != "two" || lines[1].Time.IsZero() {
		t.Errorf("lines = %+v, want stdout one then stderr two", lines)
	}
	if want := []string{"logs:200"}; fmt.Sprint(d.hits) != fmt.Sprint(want) {
		t.Errorf("reads = %v, want %v (tail 0 is the default)", d.hits, want)
	}
	if _, err := rt.ContainerLogs(context.Background(), "missing", 0); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("unknown container: err = %v, want ErrNoContainer", err)
	}
}

// TestContainerStatsFakeDaemon: one sample of a cgroup v2 container: CPU 50%
// of four CPUs, memory 100 MiB less the inactive file (80 MiB of 1 GiB), the
// network and block totals by op. A cgroup v1 container with no online_cpus
// counts its per-CPU list and leaves total_inactive_file out of its memory.
func TestContainerStatsFakeDaemon(t *testing.T) {
	d := &containerDaemon{}
	srv := httptest.NewServer(d)
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}
	ctx := context.Background()

	st, err := rt.ContainerStats(ctx, "abc123")
	if err != nil {
		t.Fatalf("ContainerStats: %v", err)
	}
	want := model.ContainerStats{
		At:         time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
		CPUPercent: 50, MemUsage: 83886080, MemLimit: 1073741824, MemPercent: 7.8125,
		PIDs: 7, NetRx: 1500, NetTx: 2000, BlockRead: 5120, BlockWrite: 8192,
	}
	if st != want {
		t.Errorf("v2 sample = %+v, want %+v", st, want)
	}
	if fmt.Sprint(d.hits) != "[stats:0]" {
		t.Errorf("stats read = %v, want one non-streamed read", d.hits)
	}

	// The v1 figures, through the same rule: memory 100 MiB less 30 MiB of
	// inactive file, two CPUs from the per-CPU list.
	v1 := statsOf(v1Stats(t))
	if v1.CPUPercent != 25 || v1.MemUsage != 73400320 || v1.MemPercent != 6.8359375 {
		t.Errorf("v1 sample = %+v, want 25%% CPU and 70 MiB (6.8359375%%)", v1)
	}

	if _, err := rt.ContainerStats(ctx, "stop1"); !errors.Is(err, model.ErrNotRunning) {
		t.Errorf("stopped: err = %v, want ErrNotRunning", err)
	}
	if fmt.Sprint(d.hits) != "[stats:0]" {
		t.Errorf("a stopped container was sampled: %v", d.hits)
	}
	if _, err := rt.ContainerStats(ctx, "missing"); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("unknown: err = %v, want ErrNoContainer", err)
	}
}

// v1Stats decodes statsV1.
func v1Stats(t *testing.T) container.StatsResponse {
	t.Helper()
	var v container.StatsResponse
	if err := json.Unmarshal([]byte(statsV1), &v); err != nil {
		t.Fatalf("decode v1 sample: %v", err)
	}
	return v
}

// TestContainerLogsAndStatsDaemon: against a real daemon, a busybox container
// that echoes a line has it in its logs, and a running one has a memory sample.
func TestContainerLogsAndStatsDaemon(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping daemon test")
	}
	rt := &Runtime{}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := rt.ListContainers(ctx, "orc-ping"); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}

	name := "hc-" + fmt.Sprint(time.Now().UnixNano())
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	if out, err := exec.Command("docker", "run", "-d", "--name", name, "busybox:1.37",
		"sh", "-c", "echo seagull-line; while :; do :; done").CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	// The echo runs before the sleep: wait until the line is in the log.
	var lines []model.LogLine
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		var err error
		if lines, err = rt.ContainerLogs(ctx, name, 0); err != nil {
			t.Fatalf("ContainerLogs: %v", err)
		}
		if strings.Contains(fmt.Sprint(lines), "seagull-line") {
			break
		}
	}
	if !strings.Contains(fmt.Sprint(lines), "seagull-line") {
		t.Errorf("logs = %+v, want the echoed line", lines)
	}

	st, err := rt.ContainerStats(ctx, name)
	if err != nil {
		t.Fatalf("ContainerStats: %v", err)
	}
	if st.At.IsZero() {
		t.Errorf("stats = %+v, want a sample time", st)
	}
	// A rootless daemon without cgroup delegation (the CI runner's) has no
	// memory accounting, and says so.
	mem, err := exec.Command("docker", "info", "--format", "{{.MemoryLimit}}").Output()
	if err != nil {
		t.Fatalf("docker info: %v", err)
	}
	if strings.TrimSpace(string(mem)) != "false" && (st.MemUsage == 0 || st.MemLimit == 0) {
		t.Errorf("stats = %+v, want a memory sample", st)
	}
	// The container spins one CPU: the sample must show current load, not the
	// average since boot.
	if st.CPUPercent < 50 {
		t.Errorf("CPU = %.2f%% for a busy loop, want > 50%%", st.CPUPercent)
	}
	if _, err := rt.ContainerStats(ctx, name+"-missing"); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("missing container: err = %v, want ErrNoContainer", err)
	}
}

func TestContainerMounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("Api-Version", "1.44")
		case strings.HasSuffix(r.URL.Path, "/containers/me/json"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"Id":"me","Mounts":[{"Type":"bind","Source":"/host/x","Destination":"/x"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	rt := &Runtime{DockerHost: "tcp://" + strings.TrimPrefix(srv.URL, "http://")}
	defer rt.Close()

	got, err := rt.ContainerMounts(context.Background(), "me")
	if err != nil {
		t.Fatal(err)
	}
	if want := (model.Mount{Source: "/host/x", Destination: "/x"}); len(got) != 1 || got[0] != want {
		t.Errorf("mounts = %v, want [%v]", got, want)
	}
	if _, err := rt.ContainerMounts(context.Background(), "other"); !errors.Is(err, model.ErrNoContainer) {
		t.Errorf("unknown container: %v, want ErrNoContainer", err)
	}
}

// TestMountStrings: what docker lists per mount, as the diff compares it.
func TestMountStrings(t *testing.T) {
	got := mountStrings([]container.MountPoint{
		{Type: "volume", Name: "p_data", Source: "/var/lib/docker/volumes/p_data/_data", Destination: "/data", RW: true},
		{Type: "volume", Name: strings.Repeat("0a", 32), Source: "/x", Destination: "/anon", RW: true},
		{Type: "bind", Source: "/srv/x", Destination: "/x"},
		{Type: "tmpfs", Destination: "/t", RW: true},
		{Type: "image", Name: "busybox", Source: "/docker/rootfs/5a8a", Destination: "/img"},
	})
	if want := []string{"/srv/x:/x:ro", "p_data:/data"}; !slices.Equal(got, want) {
		t.Errorf("mounts = %q, want %q", got, want)
	}
}
