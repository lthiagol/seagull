package scenarios

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/runtime/docker"
)

// What real docker daemons answered about one app (recordedFixture), kept in
// testdata/recorded/<docker version>/requests.json. The quick tests replay it
// to the docker runtime, so its reading of docker is checked without a daemon.
// `make record` writes the files again.

// recordedApp is the fixture as recorded. The bind sources in the answers lie
// under its dir; the checks only compare the paths, so replay needs no such
// dir. The recorder makes it, in its throwaway container.
var recordedApp = recordedFixture{project: "orc-recorded", dir: "/orc-recorded", port: 20000}

const recordedDir = "testdata/recorded"

// recordedSocket is the daemon the recorder reads.
const recordedSocket = "/var/run/docker.sock"

// exchange is one recorded request and its answer. A JSON body is kept as
// such, any other one (logs are binary) as a quoted Go string.
type exchange struct {
	Request string            `json:"request"` // see requestKey
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	JSON    json.RawMessage   `json:"json,omitempty"`
	Raw     string            `json:"raw,omitempty"`
}

// recordedHeaders are the answer's headers the client reads.
var recordedHeaders = []string{"Api-Version", "Content-Type"}

var apiPrefix = regexp.MustCompile(`^/v[0-9.]+/`)

// requestKey names a request: method, path without the API version, and the
// query, sorted and decoded.
func requestKey(r *http.Request) string {
	key := r.Method + " " + apiPrefix.ReplaceAllString(r.URL.Path, "/")
	if q, err := url.QueryUnescape(r.URL.Query().Encode()); err == nil && q != "" {
		key += "?" + q
	}
	return key
}

func TestRecordedReplay(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(recordedDir, "*", "requests.json"))
	must(t, err)
	if len(files) == 0 {
		t.Fatalf("no recording in %s: run make record", recordedDir)
	}
	// The client reads these; the replay server is plain HTTP.
	for _, k := range []string{"DOCKER_CERT_PATH", "DOCKER_API_VERSION"} {
		t.Setenv(k, "")
	}
	for _, file := range files {
		t.Run(filepath.Base(filepath.Dir(file)), func(t *testing.T) {
			checkRecorded(t, replayRuntime(t, file), recordedApp)
		})
	}
}

// replayRuntime is a docker runtime whose daemon answers from file. A request
// that was not recorded fails the test.
func replayRuntime(t *testing.T, file string) *docker.Runtime {
	t.Helper()
	data, err := os.ReadFile(file)
	must(t, err)
	var list []exchange
	must(t, json.Unmarshal(data, &list))
	answers := map[string]exchange{}
	for _, e := range list {
		answers[e.Request] = e
	}
	return serveDocker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e, ok := answers[requestKey(r)]
		if !ok {
			t.Errorf("request not recorded in %s (make record): %s", file, requestKey(r))
			http.Error(w, "not recorded", http.StatusNotImplemented)
			return
		}
		body := []byte(e.JSON)
		if e.Raw != "" {
			s, err := strconv.Unquote(e.Raw)
			if err != nil {
				t.Errorf("%s: raw body of %s: %v", file, e.Request, err)
			}
			body = []byte(s)
		}
		for k, v := range e.Headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(e.Status)
		_, _ = w.Write(body)
	}))
}

// serveDocker is a docker runtime talking to h on a loopback port.
func serveDocker(t *testing.T, h http.Handler) *docker.Runtime {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rt := &docker.Runtime{DockerHost: "tcp://" + srv.Listener.Addr().String()}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

// TestScenariosDockerRecorded runs the checks of the recordings on a live
// daemon: a wrong expectation, or a daemon that answers otherwise now, fails
// here.
func TestScenariosDockerRecorded(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping docker conformance suite")
	}
	rt := &docker.Runtime{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := rt.ListContainers(ctx, "orc-ping"); err != nil {
		t.Skipf("docker daemon unavailable: %v", err)
	}
	f := recordedFixture{project: fmt.Sprintf("orc-docker-%06d", rand.Intn(1_000_000)),
		dir: t.TempDir(), port: freePortRange(t, recordedPorts), sizeOptional: true,
		noMemory: strings.TrimSpace(dockerOut(t, "info", "--format", "{{.MemoryLimit}}")) == "false"}
	upRecorded(t, rt, f)
	checkRecorded(t, rt, f)
}

// upRecorded brings the fixture up: the app, its job stopped, and a one-off
// `docker compose run` container beside it.
func upRecorded(t *testing.T, rt *docker.Runtime, f recordedFixture) {
	t.Helper()
	ctx := context.Background()
	for name, content := range recordedFiles {
		must(t, os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o644))
	}
	must(t, os.WriteFile(f.composePath(), []byte(f.compose()), 0o644))
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", f.oneoff()).Run()
		if err := downWithVolumes(ctx, rt, f.project); err != nil {
			t.Errorf("down: %v", err)
		}
	})
	proj := f.proj(t)
	must(t, rt.Up(ctx, f.app(), proj, f.composePath()))
	must(t, rt.Stop(ctx, f.app(), proj, f.composePath(), []string{"job"}))
	dockerRun(t, "compose", "-p", f.project, "-f", f.composePath(), "run", "-T", "--no-deps", "--name", f.oneoff(), "workers", "true")

	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		live, err := rt.ListContainers(ctx, f.project)
		must(t, err)
		for _, c := range live {
			if c.Service == "web" && c.Health == "healthy" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("web did not become healthy")
		}
	}
}

// TestRecordDocker writes the recording of the local daemon. make record runs
// it inside a throwaway docker:dind container; it refuses a daemon that holds
// anything, as a recording must show nothing of a real host.
func TestRecordDocker(t *testing.T) {
	if os.Getenv("SEAGULL_RECORD") != "1" {
		t.Skip("SEAGULL_RECORD=1 not set (see make record)")
	}
	// The runtime, the docker CLI and the proxy all use this one daemon.
	t.Setenv("DOCKER_HOST", "unix://"+recordedSocket)
	ctx, direct := context.Background(), &docker.Runtime{}
	inv, err := direct.Inventory(ctx)
	must(t, err)
	if len(inv.Containers)+len(inv.Images)+len(inv.Volumes) > 0 || len(inv.Networks) != 3 {
		t.Fatalf("the daemon is not empty: %d containers, %d images, %d volumes, %d networks; record in a throwaway one (make record)",
			len(inv.Containers), len(inv.Images), len(inv.Volumes), len(inv.Networks))
	}
	must(t, os.MkdirAll(recordedApp.dir, 0o755))
	upRecorded(t, direct, recordedApp)

	rec := &recorder{seen: map[string]exchange{}}
	checkRecorded(t, serveDocker(t, rec.proxy()), recordedApp)
	if t.Failed() {
		t.Fatal("the checks fail on this daemon: nothing written")
	}
	rec.write(t, strings.TrimSpace(dockerOut(t, "version", "--format", "{{.Server.Version}}")))
}

// recorder keeps the first answer to each request it forwards.
type recorder struct {
	mu   stdsync.Mutex
	seen map[string]exchange
}

// proxy forwards to the daemon's local socket.
func (r *recorder) proxy() http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) { p.Out.URL.Scheme, p.Out.URL.Host = "http", "docker" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", recordedSocket)
		}},
		ModifyResponse: r.save,
	}
}

func (r *recorder) save(rsp *http.Response) error {
	if m := rsp.Request.Method; m != http.MethodGet && m != http.MethodHead {
		return fmt.Errorf("%s is not a read", m)
	}
	body, err := io.ReadAll(rsp.Body)
	if err != nil {
		return err
	}
	_ = rsp.Body.Close()
	rsp.Body = io.NopCloser(bytes.NewReader(body))
	e := exchange{Request: requestKey(rsp.Request), Status: rsp.StatusCode, Headers: map[string]string{}}
	for _, h := range recordedHeaders {
		if v := rsp.Header.Get(h); v != "" {
			e.Headers[h] = v
		}
	}
	if json.Valid(body) {
		e.JSON = body
	} else if len(body) > 0 {
		e.Raw = strconv.Quote(string(body))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.seen[e.Request]; !ok {
		r.seen[e.Request] = e
	}
	return nil
}

func (r *recorder) write(t *testing.T, version string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var list []exchange
	for _, e := range r.seen {
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b exchange) int { return cmp.Compare(a.Request, b.Request) })
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	must(t, enc.Encode(list))
	dir := filepath.Join(recordedDir, version)
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "requests.json"), out.Bytes(), 0o644))
}
