// Package docker is the real backend: Engine API (SDK) for observation and
// `docker compose` for apply — the hybrid model. It talks to the daemon
// pointed at by DOCKER_HOST / docker context, so the same controller binary
// can target many hosts (local socket, tcp, ssh://).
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
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/docker/cli/cli/connhelper"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	dockerclient "github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/lthiagol/seagull/internal/model"
	"github.com/lthiagol/seagull/internal/procgroup"
	"github.com/lthiagol/seagull/internal/runtime"
)

type Runtime struct {
	// DockerHost overrides DOCKER_HOST for both the SDK client and the
	// compose CLI (e.g. ssh://deploy@prod-1). Empty = ambient docker.
	DockerHost string

	// One API client per Runtime, built on first use and shared by every
	// call: on an ssh:// host each new client is a new ssh session (and a
	// _ping to negotiate the API version), so per-call clients flooded sshd.
	// Dropped on a connection-level failure so the next call rebuilds it.
	mu      sync.Mutex
	cli     *dockerclient.Client
	pending *attempt // the build in flight, nil when none
	gen     int      // bumped by Close: a build started before it is discarded
	// newClient builds the client; nil means build. A test seam.
	newClient func() (*dockerclient.Client, error)

	// The volume sizes of the last disk usage read that worked (see refreshSizes).
	// Under mu.
	sizes      map[volumeKey]int64
	sizesNext  time.Time          // no new read before it
	sizesStop  context.CancelFunc // ends the read in flight, nil when none
	sizesEnded bool               // set by Close: no more reads
	// now is the clock of sizesNext; nil means time.Now. A test seam.
	now func() time.Time
}

// Optional capabilities are found by type assertion: a lost one is silent.
var _ runtime.MountInspector = (*Runtime)(nil)

func (r *Runtime) Name() string { return "docker" }

// attempt is one client build, shared by every caller that waits on it.
type attempt struct {
	done chan struct{} // closed when cli/err are set
	cli  *dockerclient.Client
	err  error
	gen  int
}

// pingTimeout bounds the version-negotiation ping of a new client. It is
// independent of any caller's ctx: the build is shared, so one caller giving
// up must not fail it for the others.
var pingTimeout = 10 * time.Second

// Transport limits for the shared client. All calls here are short (logs is
// a bounded tail read), so a small cap bounds the ssh sessions a burst of
// polls opens on an ssh:// host, and the idle pool keeps them across polls:
// the idle timeout sits above the default 30s poll interval.
const (
	maxConnsPerHost = 8
	idleConnTimeout = 90 * time.Second
)

// client returns the Runtime's shared API client, building it on first use.
// Callers must not Close it; they hand it back through release.
//
// No network I/O runs under r.mu: one goroutine builds and pings while
// callers wait on the attempt or their own ctx. The API version is
// negotiated there, once, before the client is shared: the SDK's lazy
// negotiation writes the version unguarded while concurrent requests read
// it (a data race), and costs a _ping on every fresh client. A failed build
// is not cached; the next call starts another.
func (r *Runtime) client(ctx context.Context) (*dockerclient.Client, error) {
	r.mu.Lock()
	if r.cli != nil {
		cli := r.cli
		r.mu.Unlock()
		return cli, nil
	}
	a := r.pending
	if a == nil {
		a = &attempt{done: make(chan struct{}), gen: r.gen}
		r.pending = a
		go r.connect(a)
	}
	r.mu.Unlock()
	select {
	case <-a.done:
		return a.cli, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// connect runs attempt a: build, ping under pingTimeout, then publish.
func (r *Runtime) connect(a *attempt) {
	build := r.newClient
	if build == nil {
		build = r.build
	}
	cli, err := build()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
		var ping types.Ping
		ping, err = cli.Ping(ctx)
		cancel()
		if err != nil {
			_ = cli.Close()
			cli = nil
		} else {
			cli.NegotiateAPIVersionPing(ping)
		}
	}
	r.mu.Lock()
	if r.pending == a {
		r.pending = nil
	}
	if cli != nil && a.gen != r.gen { // closed meanwhile: hand out, don't keep
		defer cli.Close()
	} else if cli != nil {
		r.cli = cli
	}
	r.mu.Unlock()
	a.cli, a.err = cli, err
	close(a.done)
}

// release ends one call on cli. A connection-level failure (daemon or ssh
// helper gone) or a version mismatch (daemon downgraded) drops the client,
// so the next call starts from a fresh one instead of reusing a broken one
// forever.
func (r *Runtime) release(cli *dockerclient.Client, err *error) {
	if err == nil || !(connFailure(*err) || versionMismatch(*err)) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cli == cli {
		r.cli = nil
		_ = cli.Close() // closes idle connections; in-flight calls finish
	}
}

// versionMismatch reports the daemon refusing the negotiated API version:
// it was downgraded since the client negotiated, so negotiate again.
func versionMismatch(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "is too new. Maximum supported API version") ||
		strings.Contains(msg, "client version") && strings.Contains(msg, "too old")
}

// connFailure reports whether err is the transport failing rather than the
// daemon answering (not found, conflict, ...) or the caller cancelling.
func connFailure(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var opErr *net.OpError
	return dockerclient.IsErrConnectionFailed(err) || errors.As(err, &opErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		strings.Contains(err.Error(), "error during connect") ||
		strings.Contains(err.Error(), "has exited with") // the ssh helper died
}

// Close releases the shared client: its idle connections and, on an ssh://
// host, the helper ssh processes behind them. It ends the background read of
// the volume sizes, and no other one starts. The Runtime stays usable; a later
// call builds a new client.
func (r *Runtime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sizesEnded = true
	if r.sizesStop != nil {
		r.sizesStop()
	}
	r.gen++
	r.pending = nil
	if r.cli == nil {
		return nil
	}
	err := r.cli.Close()
	r.cli = nil
	return err
}

// build creates an API client for the configured endpoint.
func (r *Runtime) build() (*dockerclient.Client, error) {
	// FromEnv honors DOCKER_HOST / DOCKER_TLS_VERIFY / DOCKER_CERT_PATH,
	// matching what the docker CLI sees; an explicit DockerHost wins.
	// Its own transport first, so FromEnv/WithHost/WithDialContext configure
	// it rather than the SDK default (2 idle conns, 30s idle, no cap).
	// WithHost(defaultHost) restores the local-socket dialer the SDK's own
	// client had; FromEnv, DockerHost and ssh override it below.
	opts := []dockerclient.Opt{dockerclient.WithHTTPClient(newHTTPClient()),
		dockerclient.WithHost(defaultHost), dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation()}
	if r.DockerHost != "" {
		opts = append(opts, dockerclient.WithHost(r.DockerHost))
	}
	// The SDK has no ssh transport. The docker CLI's connection helper dials
	// `ssh <host> docker system dial-stdio`, the ssh the compose subprocess
	// runs through, so both share ssh config, keys and known_hosts. Each
	// connection's helper process exits when the connection closes (idle
	// connections are closed by the transport's idle timeout or Close).
	if host := r.endpoint(); strings.HasPrefix(host, "ssh://") {
		helper, err := connhelper.GetConnectionHelper(host)
		if err != nil {
			return nil, scrubErr(err, host)
		}
		opts = append(opts, dockerclient.WithHost(helper.Host),
			dockerclient.WithDialContext(scrubDialer(helper.Dialer, host)))
	}
	return dockerclient.NewClientWithOpts(opts...)
}

// defaultHost is the daemon used when nothing names one. A test seam.
var defaultHost = dockerclient.DefaultDockerHost

// newHTTPClient is the shared client's HTTP client (see maxConnsPerHost).
// DOCKER_CERT_PATH (TLS) replaces it with the SDK's own.
func newHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			// MaxIdleConns must be set: left 0, the SDK's host setup
			// overwrites it with 6 and the idle timeout with 30s.
			MaxIdleConns:        maxConnsPerHost,
			MaxConnsPerHost:     maxConnsPerHost,
			MaxIdleConnsPerHost: maxConnsPerHost,
			IdleConnTimeout:     idleConnTimeout,
		},
		CheckRedirect: dockerclient.CheckRedirect,
	}
}

// endpoint is the configured daemon URL: DockerHost, else DOCKER_HOST, else
// empty (the local socket).
func (r *Runtime) endpoint() string {
	if r.DockerHost != "" {
		return r.DockerHost
	}
	return os.Getenv("DOCKER_HOST")
}

// scrubDialer returns dial with the credentials masked in what its ssh
// process reports: the start error, and the read and write errors that carry
// ssh's exit and stderr (they can echo the ssh:// URL, userinfo included).
func scrubDialer(dial func(ctx context.Context, network, addr string) (net.Conn, error), host string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, scrubErr(err, host)
		}
		return scrubConn{Conn: conn, host: host}, nil
	}
}

// scrubConn is a helper connection whose read and write errors are scrubbed.
type scrubConn struct {
	net.Conn
	host string
}

func (c scrubConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, scrubErr(err, c.host)
}

func (c scrubConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, scrubErr(err, c.host)
}

// scrubErr is err with its credentials masked. err itself comes back when
// there is nothing to mask, so io.EOF keeps its identity.
func scrubErr(err error, host string) error {
	if err == nil {
		return nil
	}
	if msg := scrubWire(err.Error(), host); msg != err.Error() {
		return errors.New(msg)
	}
	return err
}

var userinfoRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`) })

// scrubWire masks the userinfo of host and of every other URL in text.
func scrubWire(text, host string) string {
	if host != "" {
		text = strings.ReplaceAll(text, host, userinfoRe().ReplaceAllString(host, "${1}***@"))
	}
	return userinfoRe().ReplaceAllString(text, "${1}***@")
}

// daemonHost is the endpoint the SDK client resolves: DockerHost, else
// DOCKER_HOST, else the local socket. An ssh:// endpoint is reported as
// configured: the SDK sees the connection helper's dummy host instead.
func (r *Runtime) daemonHost() (string, error) {
	if host := r.endpoint(); strings.HasPrefix(host, "ssh://") {
		return host, nil
	}
	// Only the resolved address is needed: a throwaway client, no ping.
	cli, err := r.build()
	if err != nil {
		return "", err
	}
	defer cli.Close()
	return cli.DaemonHost(), nil
}

// env pins the compose subprocess to the SDK's endpoint. Without this a
// docker context (DOCKER_CONTEXT or config.json) would send compose to a
// different daemon than the one observed and checked for remote binds.
func (r *Runtime) env() ([]string, error) {
	host, err := r.daemonHost()
	if err != nil {
		return nil, err
	}
	env := []string{"DOCKER_HOST=" + host}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "DOCKER_HOST=") || strings.HasPrefix(kv, "DOCKER_CONTEXT=") {
			continue
		}
		env = append(env, kv)
	}
	return env, nil
}

// Remote reports whether the daemon runs on another machine: an ssh:// or
// tcp:// endpoint, the same host env() pins compose to.
func (r *Runtime) Remote() bool {
	host, err := r.daemonHost()
	if err != nil {
		return false
	}
	return strings.HasPrefix(host, "ssh://") || strings.HasPrefix(host, "tcp://")
}

// Up applies the project via the compose CLI: pull, then up (the pinned-tag
// policy treats `compose pull` as part of every deploy), which owns the
// semantics: create, recreate on config change, remove orphans.
func (r *Runtime) Up(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string) error {
	if err := r.composeServices(ctx, app, proj, composePath, "pull", "--quiet", "--ignore-buildable"); err != nil {
		return err
	}
	return r.UpNoPull(ctx, app, proj, composePath)
}

// UpNoPull is Up without the pull (Verifier interface).
func (r *Runtime) UpNoPull(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string) error {
	return r.composeServices(ctx, app, proj, composePath, "up", "-d", "--remove-orphans")
}

// Recreate force-recreates specific services: `compose up -d
// --force-recreate <services>` (Recreator interface) — how bind-mounted file
// content changes reach the containers.
func (r *Runtime) Recreate(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "up", append([]string{"-d", "--force-recreate"}, services...)...)
}

// Lifecycle actions over the compose CLI — one command per action, services
// as arguments (compose applies them in service dependency order).
func (r *Runtime) Stop(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "stop", services...)
}

func (r *Runtime) Start(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "start", services...)
}

func (r *Runtime) Pause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "pause", services...)
}

func (r *Runtime) Unpause(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "unpause", services...)
}

func (r *Runtime) Restart(ctx context.Context, app model.App, proj *model.ComposeProject, composePath string, services []string) error {
	return r.composeServices(ctx, app, proj, composePath, "restart", services...)
}

// composeServices runs `docker compose -p P -f F <verb> [flags] services...`.
func (r *Runtime) composeServices(ctx context.Context, app model.App, proj *model.ComposeProject, composePath, verb string, args ...string) error {
	if composePath == "" {
		return fmt.Errorf("docker runtime needs a compose file on disk")
	}
	project := model.ProjectOf(app, proj)
	base := []string{"docker", "compose", "-p", project, "-f", composePath}
	env, err := r.env()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, base[0], append(append(base[1:], verb), args...)...)
	cmd.Env = env
	procgroup.Detach(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("compose %s: %v: %s", verb, err, shortOutput(out))
	}
	return nil
}

const (
	maxOutput     = 4 * 1024  // bytes of a failed command's output an error keeps
	maxOutputLine = 32 * 1024 // a longer last line is left out
	outputCut     = "\n(output cut, this is its end)"
)

// shortOutput is the end of a failed command's output: the cause comes last,
// after the progress. It is cut at a line start only. The controller masks the
// secrets later, and half a value would not be found; it masks a value of
// several lines line by line. So a last line over maxOutput is kept whole, or
// left out when it is over maxOutputLine. Output of several lines starts on a
// line of its own: progress must not get into the first line of the error, which
// the controller compares between tries.
func shortOutput(out []byte) string {
	s := strings.TrimSpace(string(out))
	if len(s) <= maxOutput {
		if strings.Contains(s, "\n") {
			return "\n" + s
		}
		return s
	}
	start := len(s) - maxOutput
	if i := strings.IndexByte(s[start-1:], '\n'); i >= 0 {
		return outputCut + "\n" + s[start+i:]
	}
	line := s[strings.LastIndexByte(s, '\n')+1:]
	if len(line) > maxOutputLine {
		return fmt.Sprintf("(output left out: its last line has %d bytes)", len(line))
	}
	if len(line) == len(s) {
		return s
	}
	return outputCut + "\n" + line
}

// HasNetwork reports whether a named network exists on the host
// (NetworkChecker), used for the external-network preflight.
func (r *Runtime) HasNetwork(ctx context.Context, name string) (_ bool, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return false, err
	}
	defer r.release(cli, &err)
	if _, err := cli.NetworkInspect(ctx, name, network.InspectOptions{}); err != nil {
		if dockerclient.IsErrNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Down removes the project's containers and networks, never its volumes.
func (r *Runtime) Down(ctx context.Context, project string) error {
	// Down must work even if the compose file is gone: compose can remove a
	// project by name with a dummy file.
	tmp, err := os.CreateTemp("", "orc-down-*.yml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	fmt.Fprintln(tmp, "services: {}")
	tmp.Close()

	env, err := r.env()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", "compose",
		"-p", project, "-f", tmp.Name(), "down", "--remove-orphans")
	cmd.Env = env
	procgroup.Detach(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("compose down: %v: %s", err, shortOutput(out))
	}
	return r.removeProjectNetworks(ctx, project)
}

// removeProjectNetworks cleans up what the dummy-file `compose down` cannot
// see: the project network(s). Without this, every apply cycle leaks a
// network and test daemons exhaust their address pools.
func (r *Runtime) removeProjectNetworks(ctx context.Context, project string) (err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return err
	}
	defer r.release(cli, &err)

	nets, err := cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(
			filters.Arg("label", "com.docker.compose.project="+project)),
	})
	if err != nil {
		return fmt.Errorf("list project networks: %w", err)
	}
	for _, n := range nets {
		// Endpoints may take a moment to detach after container removal.
		for attempt := 0; attempt < 5; attempt++ {
			err = cli.NetworkRemove(ctx, n.ID)
			if err == nil {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("remove network %s: %w", n.Name, err)
		}
	}
	return nil
}

// ListNetworks returns networks carrying the project's compose label
// (optional EnvInspector interface).
func (r *Runtime) ListNetworks(ctx context.Context, project string) (_ []model.Network, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	nets, err := cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(
			filters.Arg("label", "com.docker.compose.project="+project)),
	})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	out := make([]model.Network, 0, len(nets))
	for _, n := range nets {
		out = append(out, model.Network{
			Name:    n.Name,
			Project: n.Labels["com.docker.compose.project"],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AllNetworks returns every compose-labelled network on the host
// (ResourceInspector).
func (r *Runtime) AllNetworks(ctx context.Context) (_ []model.Network, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	nets, err := cli.NetworkList(ctx, network.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", "com.docker.compose.project")),
	})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	out := make([]model.Network, 0, len(nets))
	for _, n := range nets {
		out = append(out, model.Network{Name: n.Name, Project: n.Labels["com.docker.compose.project"]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AllVolumes returns every compose-labelled volume on the host
// (ResourceInspector).
func (r *Runtime) AllVolumes(ctx context.Context) (_ []model.Volume, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	vols, err := cli.VolumeList(ctx, volume.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", "com.docker.compose.project")),
	})
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	out := make([]model.Volume, 0, len(vols.Volumes))
	for _, v := range vols.Volumes {
		out = append(out, model.Volume{
			Name:    v.Name,
			Project: v.Labels["com.docker.compose.project"],
			Driver:  v.Driver,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// AllBinds lists the bind-mount sources of every container on the host, any
// state and any project (BindLister). The list carries each container's
// mounts, so no inspect is needed.
func (r *Runtime) AllBinds(ctx context.Context) (_ []model.Bind, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	listed, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var out []model.Bind
	for _, c := range listed {
		mc := toModel(c)
		for _, m := range c.Mounts {
			if m.Type == "bind" && m.Source != "" {
				out = append(out, model.Bind{Project: mc.Project, Container: mc.Name, Source: m.Source})
			}
		}
	}
	return out, nil
}

// ContainerMounts reads the mounts of a container by ID (MountInspector). A
// container the host does not have is model.ErrNoContainer.
func (r *Runtime) ContainerMounts(ctx context.Context, id string) (_ []model.Mount, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	insp, err := cli.ContainerInspect(ctx, id)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return nil, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
		}
		return nil, fmt.Errorf("inspect %s: %w", id, err)
	}
	out := make([]model.Mount, 0, len(insp.Mounts))
	for _, m := range insp.Mounts {
		out = append(out, model.Mount{Source: m.Source, Destination: m.Destination})
	}
	return out, nil
}

// For the volume sizes the daemon walks the files of every volume, which can
// take minutes on a big disk. So they are read rarely, and never in a caller's
// time.
const (
	volumeSizesTTL   = 10 * time.Minute // how long the sizes are kept
	volumeSizesRetry = time.Minute      // the wait after a read that failed, but not on its bound
)

// volumeSizesBound bounds one read of the volume sizes. A var for the tests.
var volumeSizesBound = 2 * time.Minute

// inspectConcurrency bounds the container inspects one call runs at a time. It
// leaves two of the connections (maxConnsPerHost) to the other calls.
const inspectConcurrency = maxConnsPerHost - 2

// inspectAll inspects the containers ids, a few at a time: one round trip each,
// which a remote transport makes slow. Answers and errors are in the order of ids.
func inspectAll(ctx context.Context, cli *dockerclient.Client, ids []string) ([]container.InspectResponse, []error) {
	out := make([]container.InspectResponse, len(ids))
	errs := make([]error, len(ids))
	sem := make(chan struct{}, inspectConcurrency)
	var wg sync.WaitGroup
	for i, id := range ids {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			out[i], errs[i] = cli.ContainerInspect(ctx, id)
		}()
	}
	wg.Wait()
	return out, errs
}

// Inventory lists every container (any state), image, volume and network on
// the host (Inventorier). Only what the Docker view shows is kept: no env, and
// labels only as the compose project and service. Owners are left to the
// controller; usage is linked by model.HostInventory.LinkUsage.
func (r *Runtime) Inventory(ctx context.Context) (_ model.HostInventory, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return model.HostInventory{}, err
	}
	defer r.release(cli, &err)

	r.refreshSizes(cli)

	listed, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return model.HostInventory{}, fmt.Errorf("list containers: %w", err)
	}
	imgs, err := cli.ImageList(ctx, image.ListOptions{})
	if err != nil {
		return model.HostInventory{}, fmt.Errorf("list images: %w", err)
	}
	vols, err := cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return model.HostInventory{}, fmt.Errorf("list volumes: %w", err)
	}
	nets, err := cli.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return model.HostInventory{}, fmt.Errorf("list networks: %w", err)
	}

	// The list carries the health (in its status) but not the start time: each
	// container is inspected for that. A container removed since the list is
	// simply gone.
	ids := make([]string, len(listed))
	for i, c := range listed {
		ids[i] = c.ID
	}
	insps, errs := inspectAll(ctx, cli, ids)
	var inv model.HostInventory
	for i, c := range listed {
		if dockerclient.IsErrNotFound(errs[i]) {
			continue
		}
		mc := toModel(c)
		if errs[i] != nil {
			return model.HostInventory{}, fmt.Errorf("inspect %s: %w", mc.Name, errs[i])
		}
		ic := model.InvContainer{
			ID: mc.ID, Name: mc.Name, Image: c.Image, ImageID: c.ImageID, State: c.State,
			Health: healthOf(c.Status), Project: mc.Project, Service: mc.Service, Ports: mc.Ports,
			Volumes: inventoryVolumes(c.Mounts),
		}
		if c.NetworkSettings != nil {
			for name := range c.NetworkSettings.Networks {
				ic.Networks = append(ic.Networks, name)
			}
			sort.Strings(ic.Networks)
		}
		if insp := insps[i]; insp.State != nil {
			if t, err := time.Parse(time.RFC3339Nano, insp.State.StartedAt); err == nil {
				ic.StartedAt = t
			}
		}
		inv.Containers = append(inv.Containers, ic)
	}

	for _, img := range imgs {
		ii := model.InvImage{ID: img.ID, Size: img.Size, Created: time.Unix(img.Created, 0).UTC()}
		for _, tag := range img.RepoTags {
			if tag != "<none>:<none>" {
				ii.Tags = append(ii.Tags, tag)
			}
		}
		inv.Images = append(inv.Images, ii)
	}

	sizes := r.volumeSizes()
	for _, v := range vols.Volumes {
		iv := model.InvVolume{Name: v.Name, Driver: v.Driver, Project: v.Labels["com.docker.compose.project"], Size: -1}
		if s, ok := sizes[volumeKey{v.Name, v.CreatedAt}]; ok {
			iv.Size = s
		}
		// Some volume plugins give no date: it then stays zero.
		if t, err := time.Parse(time.RFC3339Nano, v.CreatedAt); err == nil {
			iv.Created = t.UTC()
		}
		inv.Volumes = append(inv.Volumes, iv)
	}

	for _, n := range nets {
		inv.Networks = append(inv.Networks, model.InvNetwork{
			Name: n.Name, Driver: n.Driver, Project: n.Labels["com.docker.compose.project"],
			Builtin: n.Name == "bridge" || n.Name == "host" || n.Name == "none",
			Created: n.Created.UTC(),
		})
	}
	inv.LinkUsage()
	return inv, nil
}

// volumeKey is one volume: one made again under the same name has another date,
// and not the size of the old one.
type volumeKey struct{ name, created string }

// volumeSizes is the last known size of each volume in bytes. A volume not in it has no known size. The map is replaced by a read, never changed.
func (r *Runtime) volumeSizes() map[volumeKey]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sizes
}

// refreshSizes starts a background read of the volume sizes when they are due
// and none runs. It does not wait for the read, which ends at volumeSizesBound
// or at Close, not with the caller. One that fails leaves the sizes as they were.
func (r *Runtime) refreshSizes(cli *dockerclient.Client) {
	now := r.now
	if now == nil {
		now = time.Now
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sizesEnded || r.sizesStop != nil || now().Before(r.sizesNext) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), volumeSizesBound)
	r.sizesStop = cancel
	go func() {
		defer cancel()
		sizes, err := readVolumeSizes(ctx, cli)
		r.release(cli, &err)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sizesStop = nil
		if err != nil {
			wait := volumeSizesRetry
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				wait = volumeSizesTTL // too big to size in time: do not walk it all day
			}
			r.sizesNext = now().Add(wait)
			return
		}
		r.sizes, r.sizesNext = sizes, now().Add(volumeSizesTTL)
	}()
}

// readVolumeSizes is each volume's size in bytes, from the daemon's disk usage.
func readVolumeSizes(ctx context.Context, cli *dockerclient.Client) (map[volumeKey]int64, error) {
	du, err := cli.DiskUsage(ctx, types.DiskUsageOptions{Types: []types.DiskUsageObject{types.VolumeObject}})
	if err != nil {
		return nil, err
	}
	out := map[volumeKey]int64{}
	for _, v := range du.Volumes {
		if v.UsageData != nil {
			out[volumeKey{v.Name, v.CreatedAt}] = v.UsageData.Size
		}
	}
	return out, nil
}

// healthOf reads a container's health from its list status ("Up 2 minutes
// (healthy)"); "" when it has no health check.
func healthOf(status string) string {
	switch {
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return ""
}

// inventoryVolumes names a container's mounts as the inventory lists them: a
// volume by its name (anonymous ones too, so their use is seen), a bind by its
// destination (its source is a host path).
func inventoryVolumes(mounts []container.MountPoint) []string {
	var out []string
	for _, m := range mounts {
		switch {
		case m.Type == "volume" && m.Name != "":
			out = append(out, m.Name)
		case m.Type == "bind" && m.Destination != "":
			out = append(out, "bind:"+m.Destination)
		}
	}
	sort.Strings(out)
	return out
}

func (r *Runtime) ListContainers(ctx context.Context, project string) (_ []model.Container, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	listed, err := cli.ContainerList(ctx, container.ListOptions{
		All: true,
		Filters: filters.NewArgs(
			filters.Arg("label", "com.docker.compose.project="+project)),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	kept := make([]container.Summary, 0, len(listed))
	var ids []string
	for _, c := range listed {
		// One-off containers (`docker compose run` leftovers) carry the same
		// project/service labels but are not part of the desired state; they
		// would report as extra replicas forever.
		if c.Labels["com.docker.compose.oneoff"] == "True" {
			continue
		}
		kept = append(kept, c)
		ids = append(ids, c.ID)
	}
	// The list endpoint does not carry env/cmd/networks; inspect for the
	// fields the diff engine needs. A container removed since the list is
	// simply gone. Any other inspect failure is an error, not an empty
	// config: empty Command/Env would fabricate config drift.
	insps, errs := inspectAll(ctx, cli, ids)
	out := make([]model.Container, 0, len(kept))
	for i, c := range kept {
		if dockerclient.IsErrNotFound(errs[i]) {
			continue
		}
		mc, insp := toModel(c), insps[i]
		if errs[i] != nil {
			return nil, fmt.Errorf("inspect %s: %w", mc.Name, errs[i])
		}
		if insp.Config != nil {
			mc.Command = insp.Config.Cmd
			mc.Entrypoint = insp.Config.Entrypoint
			mc.Env = envMap(insp.Config.Env)
			mc.Volumes = mountStrings(insp.Mounts)
		}
		if insp.HostConfig != nil {
			rp := insp.HostConfig.RestartPolicy
			mc.RestartPolicy = string(rp.Name)
			if rp.Name == "on-failure" && rp.MaximumRetryCount > 0 {
				mc.RestartPolicy = fmt.Sprintf("on-failure:%d", rp.MaximumRetryCount)
			}
		}
		if insp.NetworkSettings != nil {
			for name := range insp.NetworkSettings.Networks {
				mc.Networks = append(mc.Networks, name)
			}
			sort.Strings(mc.Networks)
		}
		if insp.State != nil {
			if insp.State.Health != nil {
				mc.Health = insp.State.Health.Status
			}
			mc.ExitCode = insp.State.ExitCode
			if t, err := time.Parse(time.RFC3339Nano, insp.State.StartedAt); err == nil {
				mc.StartedAt = t
			}
		}
		out = append(out, mc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// mountStrings renders docker mounts in the same normalized form the diff
// engine computes for the desired state: "source:destination[:ro]" for
// binds, "volume-name:destination" for named volumes. Anonymous volumes
// (image VOLUME declarations, compose single-path form) are skipped: the
// desired side has no comparable entry for them, and their random names
// would fabricate drift. So are image and tmpfs mounts.
func mountStrings(mounts []container.MountPoint) []string {
	out := make([]string, 0, len(mounts))
	for _, m := range mounts {
		if m.Destination == "" || m.Type == "image" {
			continue // an image's source is a path docker makes up
		}
		src := m.Source
		if m.Type == "volume" || (src == "" && m.Name != "") {
			if isAnonymousVolume(m.Name) {
				continue
			}
			src = m.Name
		}
		if src == "" {
			continue
		}
		mode := ""
		if !m.RW {
			mode = ":ro"
		}
		out = append(out, src+":"+m.Destination+mode)
	}
	sort.Strings(out)
	return out
}

// isAnonymousVolume detects docker's anonymous volume naming: a 64-char
// lowercase hex ID. Compose-created named volumes carry project prefixes.
func isAnonymousVolume(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// A log line longer than maxLogLine bytes is cut there, so one read holds at
// most the clamped tail times maxLogLine.
const maxLogLine = 4096

// logReadTimeout bounds one log read, with the inspect before it; on the
// deadline the lines read so far come back with an error.
var logReadTimeout = 10 * time.Second

// Logs reads a container's log lines with their timestamps (Logger). The
// container must belong to the project. Non-TTY streams are demultiplexed into
// stdout and stderr; a TTY container has one merged stream, all stdout.
func (r *Runtime) Logs(ctx context.Context, project, name string, tail int) (_ []model.LogLine, err error) {
	ctx, cancel := context.WithTimeout(ctx, logReadTimeout)
	defer cancel()
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	insp, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return nil, fmt.Errorf("no container %q", name)
		}
		return nil, fmt.Errorf("inspect %s: %w", name, err)
	}
	if insp.Config == nil || insp.Config.Labels["com.docker.compose.project"] != project {
		return nil, fmt.Errorf("container %q is not part of project %q", name, project)
	}
	// The read targets the container the labels were checked on, by ID: a
	// name could meanwhile point at another container.
	return readContainerLogs(ctx, cli, insp.ID, name, insp.Config.Tty, tail)
}

// ContainerLogs reads a container's log lines by ID or name, whatever project
// it belongs to (HostContainers). A container the host does not have is
// model.ErrNoContainer.
func (r *Runtime) ContainerLogs(ctx context.Context, id string, tail int) (_ []model.LogLine, err error) {
	ctx, cancel := context.WithTimeout(ctx, logReadTimeout)
	defer cancel()
	cli, err := r.client(ctx)
	if err != nil {
		return nil, err
	}
	defer r.release(cli, &err)

	insp, err := cli.ContainerInspect(ctx, id)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return nil, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
		}
		return nil, fmt.Errorf("inspect %s: %w", id, err)
	}
	tty := insp.Config != nil && insp.Config.Tty
	return readContainerLogs(ctx, cli, insp.ID, id, tty, tail)
}

// readContainerLogs reads the newest tail lines of the container with ID id
// (name is for the messages). The caller bounds ctx by logReadTimeout.
func readContainerLogs(ctx context.Context, cli *dockerclient.Client, id, name string, tty bool, tail int) (_ []model.LogLine, err error) {
	rc, err := cli.ContainerLogs(ctx, id, container.LogsOptions{
		ShowStdout: true, ShowStderr: true, Timestamps: true, Tail: strconv.Itoa(runtime.LogTail(tail)),
	})
	if err != nil {
		return nil, fmt.Errorf("logs %s: %w", name, err)
	}
	defer rc.Close()

	lines, err := readLogs(rc, tty)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return lines, fmt.Errorf("log read of %s timed out after %s; showing %d lines read", name, logReadTimeout, len(lines))
		}
		return lines, fmt.Errorf("read logs %s: %w", name, err)
	}
	return lines, nil
}

// ContainerStats takes one CPU and memory sample of a running container
// (HostContainers): a single docker stats read, not a stream. A container that
// is not running is model.ErrNotRunning.
func (r *Runtime) ContainerStats(ctx context.Context, id string) (_ model.ContainerStats, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return model.ContainerStats{}, err
	}
	defer r.release(cli, &err)

	insp, err := cli.ContainerInspect(ctx, id)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNoContainer, id)
		}
		return model.ContainerStats{}, fmt.Errorf("inspect %s: %w", id, err)
	}
	if insp.State == nil || !insp.State.Running {
		return model.ContainerStats{}, fmt.Errorf("%w: %q", model.ErrNotRunning, id)
	}
	// Not one-shot: one-shot leaves precpu empty, which turns CPU % into the
	// average since boot. stream=false waits for two samples (about a second).
	rsp, err := cli.ContainerStats(ctx, insp.ID, false)
	if err != nil {
		return model.ContainerStats{}, fmt.Errorf("stats %s: %w", id, err)
	}
	defer rsp.Body.Close()
	var v container.StatsResponse
	if err := json.NewDecoder(rsp.Body).Decode(&v); err != nil {
		return model.ContainerStats{}, fmt.Errorf("read stats %s: %w", id, err)
	}
	return statsOf(v), nil
}

// statsOf turns one stats response into a sample the way the docker CLI
// computes its columns: CPU from the delta against the previous sample the
// response carries, memory without the inactive page cache.
func statsOf(v container.StatsResponse) model.ContainerStats {
	s := model.ContainerStats{
		At:       v.Read,
		MemUsage: memNoCache(v.MemoryStats),
		MemLimit: v.MemoryStats.Limit,
		PIDs:     v.PidsStats.Current,
	}
	cpuDelta := float64(v.CPUStats.CPUUsage.TotalUsage) - float64(v.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(v.CPUStats.SystemUsage) - float64(v.PreCPUStats.SystemUsage)
	cpus := float64(v.CPUStats.OnlineCPUs)
	if cpus == 0 {
		cpus = float64(len(v.CPUStats.CPUUsage.PercpuUsage))
	}
	if v.PreCPUStats.SystemUsage > 0 && sysDelta > 0 && cpuDelta > 0 {
		s.CPUPercent = cpuDelta / sysDelta * cpus * 100
	}
	if s.MemLimit > 0 {
		s.MemPercent = float64(s.MemUsage) / float64(s.MemLimit) * 100
	}
	for _, n := range v.Networks {
		s.NetRx += n.RxBytes
		s.NetTx += n.TxBytes
	}
	for _, e := range v.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(e.Op) {
		case "read":
			s.BlockRead += e.Value
		case "write":
			s.BlockWrite += e.Value
		}
	}
	return s
}

// memNoCache is a container's memory use without its inactive page cache, the
// docker CLI's rule: cgroup v1 reports total_inactive_file, v2 inactive_file.
// A cache figure above the usage leaves the usage as it is.
func memNoCache(m container.MemoryStats) uint64 {
	for _, key := range []string{"total_inactive_file", "inactive_file"} {
		if inactive, ok := m.Stats[key]; ok {
			if inactive < m.Usage {
				return m.Usage - inactive
			}
			return m.Usage
		}
	}
	return m.Usage
}

// InspectImage reads the metadata of the image a container runs
// (ImageInspector), by the image ID the container was created from. The
// container must belong to the project. Env values are dropped here: only
// the names leave the runtime.
func (r *Runtime) InspectImage(ctx context.Context, project, name string) (_ model.ImageInfo, err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return model.ImageInfo{}, err
	}
	defer r.release(cli, &err)
	ci, err := cli.ContainerInspect(ctx, name)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return model.ImageInfo{}, fmt.Errorf("no container %q", name)
		}
		return model.ImageInfo{}, fmt.Errorf("inspect %s: %w", name, err)
	}
	if ci.Config == nil || ci.Config.Labels["com.docker.compose.project"] != project {
		return model.ImageInfo{}, fmt.Errorf("container %q is not part of project %q", name, project)
	}
	insp, err := cli.ImageInspect(ctx, ci.Image)
	if err != nil {
		if dockerclient.IsErrNotFound(err) {
			return model.ImageInfo{}, fmt.Errorf("no image %q", ci.Image)
		}
		return model.ImageInfo{}, fmt.Errorf("inspect image %s: %w", ci.Image, err)
	}
	info := model.ImageInfo{ID: insp.ID, Size: insp.Size}
	if len(insp.RepoDigests) > 0 {
		info.Digest = insp.RepoDigests[0]
		info.RepoDigests = append([]string(nil), insp.RepoDigests...)
	}
	if t, err := time.Parse(time.RFC3339Nano, insp.Created); err == nil {
		info.Created = t
	}
	if c := insp.Config; c != nil {
		info.Entrypoint = c.Entrypoint
		info.Cmd = c.Cmd
		for p := range c.ExposedPorts {
			info.ExposedPorts = append(info.ExposedPorts, p)
		}
		sort.Strings(info.ExposedPorts)
		if len(c.Labels) > 0 {
			info.Labels = c.Labels
		}
		for _, kv := range c.Env {
			name, _, _ := strings.Cut(kv, "=")
			info.EnvNames = append(info.EnvNames, name)
		}
	}
	return info, nil
}

// readLogs demultiplexes a log stream into lines. On a read error the lines
// read so far come back with it.
func readLogs(rc io.Reader, tty bool) ([]model.LogLine, error) {
	var lines []model.LogLine
	out := &logWriter{stream: "stdout", lines: &lines}
	errOut := &logWriter{stream: "stderr", lines: &lines}
	var err error
	if tty {
		_, err = io.Copy(out, rc)
	} else {
		_, err = stdcopy.StdCopy(out, errOut, rc)
	}
	out.flush()
	errOut.flush()
	return lines, err
}

// logWriter splits one stream into lines, each stamped by the daemon's
// RFC3339 prefix ("2026-12-18T18:41:00.123Z text"). A line longer than
// maxLogLine keeps its first maxLogLine bytes and "…"; the rest of it is
// dropped, so a line never holds more than that in memory.
type logWriter struct {
	stream  string
	lines   *[]model.LogLine
	partial []byte
	cut     bool // the current line passed maxLogLine
}

func (w *logWriter) Write(p []byte) (int, error) {
	n := len(p)
	for {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			w.add(p)
			return n, nil
		}
		w.add(p[:end])
		w.newline()
		p = p[end+1:]
	}
}

// add appends bytes to the current line up to maxLogLine.
func (w *logWriter) add(b []byte) {
	if w.cut {
		return
	}
	if room := maxLogLine - len(w.partial); len(b) > room {
		w.partial = append(w.partial, b[:room]...)
		w.cut = true
		return
	}
	w.partial = append(w.partial, b...)
}

// newline ends the current line.
func (w *logWriter) newline() {
	w.emit(w.partial)
	w.partial, w.cut = nil, false
}

// flush emits a last line that has no newline.
func (w *logWriter) flush() {
	if len(w.partial) > 0 {
		w.newline()
	}
}

func (w *logWriter) emit(raw []byte) {
	line := model.LogLine{Stream: w.stream, Text: string(bytes.TrimSuffix(raw, []byte("\r")))}
	if w.cut {
		line.Text += "…"
	}
	if ts, text, ok := strings.Cut(line.Text, " "); ok {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			line.Time, line.Text = t, text
		}
	}
	*w.lines = append(*w.lines, line)
}

// KillContainer force-stops a service's container (Chaos interface).
func (r *Runtime) KillContainer(ctx context.Context, project, service string) (err error) {
	cli, err := r.client(ctx)
	if err != nil {
		return err
	}
	defer r.release(cli, &err)

	listed, err := cli.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(
			filters.Arg("label", "com.docker.compose.project="+project),
			filters.Arg("label", "com.docker.compose.service="+service)),
	})
	if err != nil {
		return err
	}
	if len(listed) == 0 {
		return fmt.Errorf("no container for service %q in project %q", service, project)
	}
	return cli.ContainerKill(ctx, listed[0].ID, "KILL")
}

func toModel(c container.Summary) model.Container {
	out := model.Container{
		ID:      shortID(c.ID),
		Image:   c.Image,
		State:   c.State,
		Labels:  c.Labels,
		Project: c.Labels["com.docker.compose.project"],
		Service: c.Labels["com.docker.compose.service"],
	}
	for _, n := range c.Names {
		out.Name = strings.TrimPrefix(n, "/")
		break
	}
	out.Ports = portMap(c)
	return out
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func envMap(kv []string) map[string]string {
	m := map[string]string{}
	for _, e := range kv {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func portMap(c container.Summary) []model.Port {
	var out []model.Port
	for _, p := range c.Ports {
		if p.PublicPort == 0 {
			continue
		}
		out = append(out, model.Port{
			Host:   int(p.PublicPort),
			HostIP: p.IP,
			Ctl:    int(p.PrivatePort),
			Proto:  string(p.Type),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Ctl < out[j].Ctl
	})
	return out
}
