package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SSHTarget is an ssh:// attach address, ssh://[user@]host[:port][/socket][?bin=PATH].
// Each connection runs `ssh ... host BIN dial-stdio [socket]` (see DialStdio):
// the user's ssh config, keys and known_hosts apply, and BatchMode keeps ssh
// from prompting inside the TUI.
type SSHTarget struct {
	User   string
	Host   string
	Port   string
	Socket string // absolute socket path on the remote; "" = the remote default
	Bin    string // remote seagull command; "" = seagull on the remote PATH
}

// ParseSSH parses an ssh:// attach target. Passwords are refused: ssh runs
// in BatchMode, so keys (or ssh config) carry the credentials.
func ParseSSH(raw string) (SSHTarget, error) {
	// url.Parse's errors echo the URL, so they are not passed on.
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ssh" {
		return SSHTarget{}, errors.New("attach: not an ssh:// target (want ssh://[user@]host[:port][/socket])")
	}
	var t SSHTarget
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			return SSHTarget{}, errors.New("attach: an ssh:// target must not carry a password; use ssh keys")
		}
		t.User = u.User.Username()
	}
	t.Host = u.Hostname()
	if !validHost(t.Host) || !validUser(t.User) {
		return SSHTarget{}, errors.New("attach: bad ssh:// host or user")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return SSHTarget{}, errors.New("attach: bad ssh:// port")
		}
		t.Port = p
	}
	if u.Path != "/" {
		t.Socket = u.Path
	}
	t.Bin = u.Query().Get("bin")
	return t, nil
}

// Host and user are plain names (or an IPv6 literal). Anything else could
// carry shell syntax into ssh's ProxyCommand expansion (%h, %r).
var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	ipv6Re = regexp.MustCompile(`^[0-9A-Fa-f:.]+$`)
)

func validHost(h string) bool {
	if strings.Contains(h, ":") {
		return ipv6Re.MatchString(h)
	}
	return nameRe.MatchString(h) && !strings.HasPrefix(h, "-")
}

// validUser accepts "" (no user) and plain names not starting with "-".
func validUser(u string) bool {
	return u == "" || (nameRe.MatchString(u) && !strings.HasPrefix(u, "-"))
}

// String is the target for messages, its userinfo masked (as the docker
// runtime masks ssh:// hosts).
func (t SSHTarget) String() string {
	s := "ssh://"
	if t.User != "" {
		s += "***@"
	}
	host := t.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	s += host
	if t.Port != "" {
		s += ":" + t.Port
	}
	return s + t.Socket
}

// argv is the ssh command line for one connection. ssh joins the remote
// words for the remote shell, so the socket path is quoted and BIN is taken
// as shell words (it may be "sudo -u seagull seagull").
func (t SSHTarget) argv() []string {
	bin := t.Bin
	if bin == "" {
		bin = "seagull"
	}
	var args []string
	if t.User != "" {
		args = append(args, "-l", t.User)
	}
	if t.Port != "" {
		args = append(args, "-p", t.Port)
	}
	// The timeouts keep a dead link (no FIN) from holding a connection: a
	// blackholed host fails the dial in ConnectTimeout, and ServerAlive
	// drops the ssh after about 45s of silence.
	args = append(args, "-T", "-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"--", t.Host, bin, "dial-stdio")
	if t.Socket != "" {
		args = append(args, shellQuote(t.Socket))
	}
	return args
}

var plainWordRe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// shellQuote quotes s for a POSIX shell unless it is a plain word.
func shellQuote(s string) string {
	if plainWordRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const (
	// maxStderr caps the ssh stderr kept for error text.
	maxStderr = 512
	// maxErrText caps the ssh detail in an error.
	maxErrText = 200
	// sshExitWait bounds the wait for ssh to exit after its stdout ends, so
	// its stderr can be reported.
	sshExitWait = 2 * time.Second
	// sshWaitDelay bounds Wait when a child of ssh (ProxyCommand) still holds
	// its stdout after ssh exits.
	sshWaitDelay = 2 * time.Second
)

var errBackendClosed = errors.New("backend closed")

// userinfoRe matches the userinfo of a URL in text (as runtime/docker does
// for its ssh:// errors).
var userinfoRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

// sshDialer is the http transport's dialer for an ssh:// target: each
// connection is one ssh process. It tracks the live ones so Close can kill them.
type sshDialer struct {
	target SSHTarget
	mu     sync.Mutex
	live   map[*sshConn]bool
	closed bool
}

func newSSHDialer(t SSHTarget) *sshDialer {
	return &sshDialer{target: t, live: map[*sshConn]bool{}}
}

// DialContext starts ssh and returns its stdin and stdout as the connection.
// ssh is not bound to ctx: the connection lives until it is closed.
func (d *sshDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command("ssh", d.target.argv()...)
	// Own process group, so Close can kill ssh's children too (ProxyCommand).
	setProcGroup(cmd)
	cmd.WaitDelay = sshWaitDelay
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	c := &sshConn{cmd: cmd, stdin: stdin, out: pr, outW: pw, target: d.target.String(), dialer: d, exited: make(chan struct{})}
	cmd.Stdout = pw
	cmd.Stderr = &c.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}
	go c.wait()
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		c.Close()
		return nil, errBackendClosed
	}
	d.live[c] = true
	d.mu.Unlock()
	return c, nil
}

func (d *sshDialer) forget(c *sshConn) {
	d.mu.Lock()
	delete(d.live, c)
	d.mu.Unlock()
}

// close refuses new connections and closes the live ones (killing their ssh).
func (d *sshDialer) close() {
	d.mu.Lock()
	d.closed = true
	conns := make([]*sshConn, 0, len(d.live))
	for c := range d.live {
		conns = append(conns, c)
	}
	d.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// sshConn is a net.Conn over one ssh process: reads come from its stdout,
// writes go to its stdin.
type sshConn struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *io.PipeReader
	outW   *io.PipeWriter
	stderr capBuf
	target string
	dialer *sshDialer
	exited chan struct{} // closed after Wait; waitErr is set before
	// waitErr is ssh's exit error, nil for a clean exit.
	waitErr error
	once    sync.Once
}

// wait reaps the process once it exits and ends the read side. Wait also
// returns only after the stdout copy is done, so the pipe is drained first.
func (c *sshConn) wait() {
	err := c.cmd.Wait()
	c.waitErr = err
	close(c.exited)
	c.outW.Close()
}

func (c *sshConn) Read(p []byte) (int, error) {
	n, err := c.out.Read(p)
	if err == io.EOF {
		return n, c.exitErr()
	}
	return n, err
}

// exitErr is the read error when ssh's stdout ends: ssh's stderr when it
// failed, else a plain io.EOF.
func (c *sshConn) exitErr() error {
	select {
	case <-c.exited:
	case <-time.After(sshExitWait):
		return io.EOF
	}
	if c.waitErr == nil {
		return io.EOF
	}
	detail := strings.TrimSpace(c.stderr.String())
	if detail == "" {
		detail = c.waitErr.Error()
	}
	detail = strings.ReplaceAll(userinfoRe.ReplaceAllString(detail, "${1}***@"), "\n", "; ")
	if len(detail) > maxErrText {
		detail = detail[:maxErrText] + "..."
	}
	return errors.New("ssh: " + detail)
}

func (c *sshConn) Write(p []byte) (int, error) {
	n, err := c.stdin.Write(p)
	if err != nil {
		// A broken pipe means ssh exited, and its stderr says why.
		if sshErr := c.exitErr(); sshErr != io.EOF {
			return n, sshErr
		}
	}
	return n, err
}

// Close ends the connection and kills its ssh and the ssh's children. It is
// safe to call twice.
func (c *sshConn) Close() error {
	c.once.Do(func() {
		c.stdin.Close()
		killTree(c.cmd)
		c.out.CloseWithError(io.ErrClosedPipe)
		c.dialer.forget(c)
	})
	return nil
}

type sshAddr struct{ target string }

func (a sshAddr) Network() string { return "ssh" }
func (a sshAddr) String() string  { return a.target }

func (c *sshConn) LocalAddr() net.Addr  { return sshAddr{"local"} }
func (c *sshConn) RemoteAddr() net.Addr { return sshAddr{c.target} }

// The deadline methods are no-ops: reads are bounded by the request context
// (and ReadTimeout), and a cancelled request closes the connection.
func (c *sshConn) SetDeadline(time.Time) error      { return nil }
func (c *sshConn) SetReadDeadline(time.Time) error  { return nil }
func (c *sshConn) SetWriteDeadline(time.Time) error { return nil }

// capBuf keeps the first maxStderr bytes written to it and drops the rest.
type capBuf struct {
	mu sync.Mutex
	b  []byte
}

func (c *capBuf) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := maxStderr - len(c.b); room > 0 {
		c.b = append(c.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (c *capBuf) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.b)
}
