//go:build unix

package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lthiagol/seagull/internal/client"
	"github.com/lthiagol/seagull/internal/server"
)

// fakeSSHRemote marks a test-binary run as the remote side of the fake ssh.
const fakeSSHRemote = "SEAGULL_FAKE_SSH_REMOTE"

func TestMain(m *testing.M) {
	if os.Getenv(fakeSSHRemote) == "1" {
		os.Exit(fakeRemote(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeRemote is the remote command the fake ssh runs: `[seagull] dial-stdio SOCKET`.
func fakeRemote(args []string) int {
	if len(args) > 0 && args[0] == "seagull" {
		args = args[1:]
	}
	if len(args) != 2 || args[0] != "dial-stdio" {
		fmt.Fprintf(os.Stderr, "fake remote: unexpected command %q\n", args)
		return 2
	}
	if err := DialStdio(args[1], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// fakeSSH puts an ssh on PATH. It logs each call's argv (one arg per line,
// then "===") to dir/argv, records its pid in dir/pids, can fail with
// $FAKE_SSH_FAIL on stderr, can start a background child (recorded in
// dir/children) with $FAKE_SSH_CHILD, and otherwise runs this test binary
// as the remote dial-stdio.
func fakeSSH(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
{ printf '%%s\n' "$@"; echo ===; } >> '%[1]s/argv'
if [ -n "$FAKE_SSH_FAIL" ]; then echo "$FAKE_SSH_FAIL" >&2; exit 255; fi
while [ $# -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift; shift
echo $$ >> '%[1]s/pids'
if [ -n "$FAKE_SSH_CHILD" ]; then sleep 300 & echo $! >> '%[1]s/children'; fi
exec env %[2]s=1 '%[3]s' "$@"
`, dir, fakeSSHRemote, self)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// sshCalls is the argv of each fake ssh call, in order.
func sshCalls(t *testing.T, dir string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, call := range strings.Split(string(data), "===\n") {
		if call == "" {
			continue
		}
		calls = append(calls, strings.Split(strings.TrimSuffix(call, "\n"), "\n"))
	}
	return calls
}

// lastPid waits for the fake ssh to record its pid (the script writes it
// just before it execs the remote).
func lastPid(t *testing.T, dir string) int {
	t.Helper()
	return recordedPid(t, dir, "pids")
}

// recordedPid waits for the newest pid in dir/file.
func recordedPid(t *testing.T, dir, file string) int {
	t.Helper()
	for i := 0; i < 300; i++ {
		data, _ := os.ReadFile(filepath.Join(dir, file))
		if lines := strings.Fields(string(data)); len(lines) > 0 {
			var pid int
			if _, err := fmt.Sscan(lines[len(lines)-1], &pid); err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fake ssh never recorded a pid")
	return 0
}

// waitGone fails unless process pid exits within a few seconds. A zombie
// counts as gone: its parent may be init, which reaps it later.
func waitGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if processGone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d still running", pid)
}

func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// The state follows the ")" that ends the command name.
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

func TestParseSSH(t *testing.T) {
	good := map[string]SSHTarget{
		"ssh://host": {Host: "host"},
		"ssh://deploy@prod-1:2222/var/lib/seagull/seagull.sock?bin=/opt/seagull/bin/seagull": {
			User: "deploy", Host: "prod-1", Port: "2222",
			Socket: "/var/lib/seagull/seagull.sock", Bin: "/opt/seagull/bin/seagull",
		},
		"ssh://[::1]:22": {Host: "::1", Port: "22"},
		"ssh://host/":    {Host: "host"},
		"ssh://deploy.ops-1_x@my-host.example.com": {User: "deploy.ops-1_x", Host: "my-host.example.com"},
		"ssh://[fe80::1]:22":                       {Host: "fe80::1", Port: "22"},
	}
	for raw, want := range good {
		got, err := ParseSSH(raw)
		if err != nil || got != want {
			t.Errorf("ParseSSH(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	bad := []string{
		"ssh://u:s3cret@host", // no passwords
		"ssh://host:0", "ssh://host:70000", "ssh://host:abc",
		"ssh://", "ssh://:22",
		"ssh://-oProxyCommand=x", "ssh://-x@host",
		"unix:///run/seagull.sock", "/run/seagull.sock",
		// Shell syntax and %-expansion characters in host or user.
		"ssh://a;b", "ssh://a$(id)", "ssh://a'b", "ssh://a%20b",
		"ssh://us%0Aer@h", "ssh://us;er@h", "ssh://us$(id)@h",
		"ssh://h%25eth0", "ssh://[fe80::1%25eth0]:22", "ssh://[::1;x]",
	}
	for _, raw := range bad {
		_, err := ParseSSH(raw)
		if err == nil {
			t.Errorf("ParseSSH(%q) accepted", raw)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("ParseSSH(%q) error echoes the password: %v", raw, err)
		}
	}
}

func TestSSHArgv(t *testing.T) {
	cases := []struct {
		t    SSHTarget
		want []string
	}{
		{SSHTarget{Host: "h"}, []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "--", "h", "seagull", "dial-stdio"}},
		{SSHTarget{User: "deploy", Port: "2222", Host: "h", Socket: "/s.sock"},
			[]string{"-l", "deploy", "-p", "2222", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "--", "h", "seagull", "dial-stdio", "/s.sock"}},
		{SSHTarget{Host: "h", Bin: "sudo -u seagull seagull", Socket: "/var/lib/my sock/x'y"},
			[]string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "--", "h", "sudo -u seagull seagull", "dial-stdio", `'/var/lib/my sock/x'\''y'`}},
	}
	for _, c := range cases {
		if got := c.t.argv(); strings.Join(got, "\x00") != strings.Join(c.want, "\x00") {
			t.Errorf("argv(%+v) = %q, want %q", c.t, got, c.want)
		}
	}
}

func TestSSHTargetString(t *testing.T) {
	got := SSHTarget{User: "deploy", Host: "::1", Port: "22", Socket: "/s.sock"}.String()
	if got != "ssh://***@[::1]:22/s.sock" {
		t.Errorf("String() = %q", got)
	}
}

// TestSSHRoundTrip: reads and a command run through the fake ssh, with the
// argv each call was started with.
func TestSSHRoundTrip(t *testing.T) {
	dir := fakeSSH(t)
	path := sockPath(t)
	fb := newFake()
	start(t, path, fb)
	r := NewSSH(SSHTarget{User: "deploy", Port: "2222", Host: "prod-1", Socket: path})
	defer r.Close()
	ctx := context.Background()

	snap, err := r.Snapshot(ctx)
	if err != nil || len(snap.Apps) != 1 || snap.Hosts[0].Name != "h1" {
		t.Fatalf("snapshot %+v, %v", snap, err)
	}
	if evs, total, err := r.Events(ctx, client.EventQuery{App: "blog", Limit: 5}); err != nil || total != 1 || len(evs) != 1 {
		t.Fatalf("events %v %d %v", evs, total, err)
	}
	if err := r.Sync(ctx, "blog"); err != nil || fb.Syncs != 1 {
		t.Fatalf("sync: %v (syncs %d)", err, fb.Syncs)
	}

	calls := sshCalls(t, dir)
	if len(calls) == 0 {
		t.Fatal("no ssh call")
	}
	want := []string{"-l", "deploy", "-p", "2222", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3", "--", "prod-1", "seagull", "dial-stdio", shellQuote(path)}
	for _, call := range calls {
		if strings.Join(call, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("argv %q, want %q", call, want)
		}
	}
}

// TestSSHWatchReconnects: the watch follows the change stream over ssh,
// survives a server restart and dials ssh again to reconnect.
func TestSSHWatchReconnects(t *testing.T) {
	oldMin := BackoffMin
	BackoffMin = 10 * time.Millisecond
	defer func() { BackoffMin = oldMin }()
	fakeSSH(t)

	path := sockPath(t)
	fb := newFake()
	stop := start(t, path, fb)
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	defer r.Close()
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

// TestSSHErrorsScrubbed: ssh's stderr is shown with credentials masked and
// length-capped, and the target names only its masked form.
func TestSSHErrorsScrubbed(t *testing.T) {
	fakeSSH(t)
	t.Setenv("FAKE_SSH_FAIL", "ssh://bob:s3cret@mirror/x: Permission denied (publickey).")
	r := NewSSH(SSHTarget{User: "alice", Host: "prod-1"})
	defer r.Close()
	_, err := r.Snapshot(context.Background())
	if !errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("want ErrUnreachable, got %v", err)
	}
	msg := err.Error()
	for _, secret := range []string{"s3cret", "bob", "alice"} {
		if strings.Contains(msg, secret) {
			t.Errorf("error leaks %q: %s", secret, msg)
		}
	}
	if !strings.Contains(msg, "ssh://***@mirror/x: Permission denied (publickey).") {
		t.Errorf("stderr not shown: %s", msg)
	}

	t.Setenv("FAKE_SSH_FAIL", strings.Repeat("e", 1000))
	_, err = r.Snapshot(context.Background())
	if err == nil || len(err.Error()) > 300 {
		t.Errorf("long stderr not capped: %d bytes", len(fmt.Sprint(err)))
	}
}

// readTogether runs n snapshot reads that are all on the server at once, so
// each needs a connection of its own: the server must be gated to n.
func readTogether(t *testing.T, r *Backend, n int) {
	t.Helper()
	errs := make(chan error, n)
	for range n {
		go func() {
			_, err := r.Snapshot(context.Background())
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// gated answers through h only once n requests are waiting, n at a time.
func gated(h http.Handler, n int) http.Handler {
	var mu sync.Mutex
	waiting, open := 0, make(chan struct{})
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		gate := open
		if waiting++; waiting == n {
			close(open)
			waiting, open = 0, make(chan struct{})
		}
		mu.Unlock()
		select {
		case <-gate:
			h.ServeHTTP(w, req)
		case <-req.Context().Done():
		}
	})
}

// sshPids is the pid of each fake ssh that got to run the remote command.
// Parallel calls are counted here, not in sshCalls: their argv lines mix.
func sshPids(t *testing.T, dir string) []int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "pids"))
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, f := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// TestSSHKeepsConnections: reads that run side by side, tick after tick, use
// the connections of the first tick, as each new one is a whole ssh login.
// Close ends the idle ones and their ssh.
func TestSSHKeepsConnections(t *testing.T) {
	dir := fakeSSH(t)
	path := sockPath(t)
	const reads = 6
	startHandler(t, path, gated(server.Handler(newFake()), reads))
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	defer r.Close()
	for range 10 {
		readTogether(t, r, reads)
	}
	pids := sshPids(t, dir)
	if len(pids) != reads {
		t.Fatalf("10 rounds of %d reads started %d ssh, want %d", reads, len(pids), reads)
	}
	for _, pid := range pids {
		if processGone(pid) {
			t.Errorf("idle ssh %d is gone before Close", pid)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
}

// TestSSHDeadLinkCostsOneRead: when the link dies in silence, one read waits
// out its time. The next one logs in again instead of trying the other idle
// connections in turn.
func TestSSHDeadLinkCostsOneRead(t *testing.T) {
	dir := fakeSSH(t)
	path := sockPath(t)
	const reads = 4
	h := server.Handler(newFake())
	gate := gated(h, reads)
	var open atomic.Bool
	startHandler(t, path, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if open.Load() {
			h.ServeHTTP(w, req)
			return
		}
		gate.ServeHTTP(w, req)
	}))
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	defer r.Close()
	readTogether(t, r, reads)
	open.Store(true)
	for _, pid := range sshPids(t, dir) {
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		defer syscall.Kill(pid, syscall.SIGCONT)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := r.Snapshot(ctx); !errors.Is(err, client.ErrUnreachable) {
		t.Fatalf("a read over a dead link: %v, want unreachable", err)
	}
	if _, err := r.Snapshot(context.Background()); err != nil {
		t.Fatalf("the read after it: %v", err)
	}
	if n := len(sshPids(t, dir)); n != reads+1 {
		t.Errorf("%d ssh started, want %d: the first ones and a new one", n, reads+1)
	}
}

// TestSSHIdleTimeout: an ssh no read uses any more ends by itself.
func TestSSHIdleTimeout(t *testing.T) {
	if SSHIdleTimeout != 90*time.Second {
		t.Errorf("SSHIdleTimeout = %v, want 90s", SSHIdleTimeout)
	}
	old := SSHIdleTimeout
	SSHIdleTimeout = 20 * time.Millisecond
	defer func() { SSHIdleTimeout = old }()
	dir := fakeSSH(t)
	path := sockPath(t)
	start(t, path, newFake())
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	defer r.Close()
	if _, err := r.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitGone(t, lastPid(t, dir))
}

// TestSSHCloseKillsProcess: Close kills a live ssh, and a closed backend
// dials nothing.
func TestSSHCloseKillsProcess(t *testing.T) {
	dir := fakeSSH(t)
	path := sockPath(t)
	start(t, path, newFake())
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	ctx := context.Background()

	conn, err := r.ssh.DialContext(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	pid := lastPid(t, dir)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	waitGone(t, pid)
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("read after Close succeeded")
	}
	conn.Close()
	if _, err := r.Snapshot(ctx); !errors.Is(err, client.ErrUnreachable) {
		t.Errorf("snapshot after Close: %v, want ErrUnreachable", err)
	}
}

// TestSSHCloseKillsProcessGroup: ssh's children die with it (a ProxyCommand
// would hold the connection otherwise), and they do not hold Close up.
func TestSSHCloseKillsProcessGroup(t *testing.T) {
	dir := fakeSSH(t)
	t.Setenv("FAKE_SSH_CHILD", "1")
	path := sockPath(t)
	start(t, path, newFake())
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: path})
	defer r.Close()

	conn, err := r.ssh.DialContext(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	pid := lastPid(t, dir)
	child := recordedPid(t, dir, "children")
	conn.Close()
	waitGone(t, pid)
	waitGone(t, child)
}

// TestSSHMissingBinary: without ssh on PATH the read fails as unreachable.
func TestSSHMissingBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	r := NewSSH(SSHTarget{Host: "prod-1", Socket: "/s.sock"})
	defer r.Close()
	_, err := r.Snapshot(context.Background())
	if !errors.Is(err, client.ErrUnreachable) || !strings.Contains(err.Error(), "start ssh") {
		t.Fatalf("missing ssh: %v", err)
	}
}

// TestDialStdioRelaysHTTP: a request written to stdin gets the server's
// answer on stdout; the relay ends when the server closes.
func TestDialStdioRelaysHTTP(t *testing.T) {
	path := sockPath(t)
	start(t, path, newFake())
	pr, pw := io.Pipe()
	defer pw.Close()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- DialStdio(path, pr, &out) }()
	io.WriteString(pw, "GET /v1/snapshot HTTP/1.1\r\nHost: seagull\r\nConnection: close\r\n\r\n")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not end when the server closed")
	}
	if !strings.HasPrefix(out.String(), "HTTP/1.1 200") || !strings.Contains(out.String(), "blog") {
		t.Errorf("stdout: %q", out.String())
	}
}

// TestDialStdioStdinEOFEnds: when stdin closes (the ssh side is gone) the
// relay ends and so does its socket, even though the server keeps it open.
func TestDialStdioStdinEOFEnds(t *testing.T) {
	path := sockPath(t)
	start(t, path, newFake())
	done := make(chan error, 1)
	go func() { done <- DialStdio(path, strings.NewReader(""), io.Discard) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay kept running after stdin closed")
	}
}

func TestDialStdioMissingSocket(t *testing.T) {
	err := DialStdio(filepath.Join(t.TempDir(), "nope.sock"), strings.NewReader(""), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "is `seagull serve` running?") {
		t.Fatalf("missing socket: %v", err)
	}
}
